package server

import (
	"crypto/subtle"
	"encoding/json"
	"strings"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/session"
	"termvim/core/internal/store"
	"termvim/core/internal/tunnel"
)

func bad(format string, args ...any) error {
	return protocol.Errf(protocol.CodeBadRequest, format, args...)
}

var errForbidden = protocol.Errf(protocol.CodeForbidden, "not permitted")

func decode(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return bad("invalid request body")
	}
	return nil
}

// handleText dispatches one JSON request. Every operation is authorised
// here; browser connections can never reach desktop-only operations.
func (c *Conn) handleText(b []byte) {
	if len(b) > protocol.MaxControlMessage {
		c.close("message too large")
		return
	}
	var req protocol.Request
	if err := json.Unmarshal(b, &req); err != nil || req.T == "" {
		c.send(protocol.Fail(0, bad("malformed message")))
		return
	}
	c.mu.Lock()
	hello := c.hello
	c.mu.Unlock()
	if !hello && req.T != "hello" {
		c.send(protocol.Fail(req.ID, protocol.Errf(protocol.CodeUnauthorized, "hello required")))
		time.AfterFunc(200*time.Millisecond, func() { c.close("no hello") }) // let the error flush
		return
	}
	c.afterReply = c.afterReply[:0]
	data, err := c.dispatch(req)
	if err != nil {
		c.send(protocol.Fail(req.ID, err))
		return
	}
	c.send(protocol.OK(req.ID, data))
	for _, f := range c.afterReply {
		f()
	}
	c.afterReply = c.afterReply[:0]
}

func (c *Conn) dispatch(req protocol.Request) (any, error) {
	if h, ok := commonRoutes[req.T]; ok {
		return h(c, req.Data)
	}
	if h, ok := desktopRoutes[req.T]; ok {
		if !c.desktop {
			return nil, errForbidden
		}
		return h(c, req.Data)
	}
	return nil, protocol.Errf(protocol.CodeNotFound, "unknown request %q", req.T)
}

type handler func(c *Conn, raw json.RawMessage) (any, error)

var commonRoutes map[string]handler
var desktopRoutes map[string]handler

func init() {
	commonRoutes = map[string]handler{
		"hello":              (*Conn).hHello,
		"tree.get":           (*Conn).hTree,
		"session.create":     (*Conn).hSessionCreate,
		"session.start":      (*Conn).hSessionStart,
		"session.terminate":  (*Conn).hSessionTerminate,
		"session.foreground": (*Conn).hForeground,
		"attach":             (*Conn).hAttach,
		"detach":             (*Conn).hDetach,
		"resize":             (*Conn).hResize,
		"control.take":       (*Conn).hTakeControl,
		"clear":              (*Conn).hClear,
		"ping":               func(*Conn, json.RawMessage) (any, error) { return map[string]int64{"ts": time.Now().UnixMilli()}, nil },
	}
	desktopRoutes = map[string]handler{
		"session.update":   (*Conn).hSessionUpdate,
		"session.delete":   (*Conn).hSessionDelete,
		"sessions.reorder": (*Conn).hSessionsReorder,
		"group.create":     (*Conn).hGroupCreate,
		"group.update":     (*Conn).hGroupUpdate,
		"group.delete":     (*Conn).hGroupDelete,
		"groups.reorder":   (*Conn).hGroupsReorder,
		"profile.put":      (*Conn).hProfilePut,
		"profile.delete":   (*Conn).hProfileDelete,
		"settings.get":     (*Conn).hSettingsGet,
		"settings.put":     (*Conn).hSettingsPut,
		"pairing.create":   (*Conn).hPairingCreate,
		"pairing.cancel":   (*Conn).hPairingCancel,
		"pairing.pending":  (*Conn).hPairingPending,
		"pairing.approve":  (*Conn).hPairingApprove,
		"pairing.deny":     (*Conn).hPairingDeny,
		"devices.list":     (*Conn).hDevicesList,
		"device.update":    (*Conn).hDeviceUpdate,
		"device.revoke":    (*Conn).hDeviceRevoke,
		"device.disconnect": func(c *Conn, raw json.RawMessage) (any, error) {
			var r struct{ ID string }
			if err := decode(raw, &r); err != nil {
				return nil, err
			}
			c.srv.disconnectDevice(r.ID, "disconnected from desktop")
			c.srv.st.Audit("device.disconnected_by_owner", r.ID, nil)
			return nil, nil
		},
		"remote.status":  (*Conn).hRemoteStatus,
		"remote.enable":  (*Conn).hRemoteEnable,
		"remote.disable": (*Conn).hRemoteDisable,
		"tunnel.detect":  (*Conn).hTunnelDetect,
		"audit.list": func(c *Conn, raw json.RawMessage) (any, error) {
			var r struct{ Limit int }
			_ = decode(raw, &r)
			if r.Limit <= 0 || r.Limit > 1000 {
				r.Limit = 200
			}
			return c.srv.st.AuditEvents(r.Limit)
		},
	}
	registerAIRoutes()
}

// ---- hello / tree ----

func (c *Conn) hHello(raw json.RawMessage) (any, error) {
	var r struct {
		Token  string `json:"token"`
		Client string `json:"client"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if c.desktop && subtle.ConstantTimeCompare([]byte(r.Token), []byte(c.srv.ipcToken)) != 1 {
		time.AfterFunc(200*time.Millisecond, func() { c.close("bad token") })
		return nil, protocol.Errf(protocol.CodeUnauthorized, "bad token")
	}
	c.mu.Lock()
	c.hello = true
	c.mu.Unlock()
	out := map[string]any{"protocol": protocol.Version, "version": c.srv.version, "desktop": c.desktop}
	if p := c.principal; p != nil {
		out["device"] = map[string]any{
			"id": p.DeviceID, "name": p.DeviceName, "mode": p.Mode, "canCreate": p.CanCreate,
			"scoped": p.Sessions != nil, "expiresAt": p.ExpiresAt, "ai": p.AI,
		}
	}
	return out, nil
}

func (c *Conn) hTree(json.RawMessage) (any, error) {
	groups, err := c.srv.st.Groups()
	if err != nil {
		return nil, err
	}
	sessions := c.srv.sm.List()
	profiles, err := c.srv.st.Profiles()
	if err != nil {
		return nil, err
	}
	if c.principal != nil {
		// Only authorised sessions, and only the groups leading to them
		// (plus all groups when the device may create sessions anywhere).
		visible := sessions[:0:0]
		for _, s := range sessions {
			if c.principal.CanView(s.ID) {
				visible = append(visible, s)
			}
		}
		sessions = visible
		if !(c.principal.CanCreate && c.principal.Sessions == nil) {
			byID := map[string]protocol.GroupInfo{}
			for _, g := range groups {
				byID[g.ID] = g
			}
			keep := map[string]bool{}
			for _, s := range sessions {
				for gid, d := s.GroupID, 0; gid != "" && d < 32 && !keep[gid]; d++ {
					keep[gid] = true
					gid = byID[gid].ParentID
				}
			}
			filtered := groups[:0:0]
			for _, g := range groups {
				if keep[g.ID] {
					filtered = append(filtered, g)
				}
			}
			groups = filtered
		}
		// Remote clients only need profile names.
		slim := make([]protocol.ProfileInfo, 0, len(profiles))
		for _, p := range profiles {
			slim = append(slim, protocol.ProfileInfo{ID: p.ID, Name: p.Name})
		}
		profiles = slim
	}
	return map[string]any{"groups": groups, "sessions": sessions, "profiles": profiles}, nil
}

// ---- sessions ----

func (c *Conn) hSessionCreate(raw json.RawMessage) (any, error) {
	var o session.CreateOptions
	if err := decode(raw, &o); err != nil {
		return nil, err
	}
	if c.principal != nil {
		if !c.principal.CanCreate || !c.principal.Interactive() {
			return nil, errForbidden
		}
		o.Ephemeral = true // remote clients cannot add saved definitions
		o.CwdFrom = ""
		o.Cwd = ""
	}
	info, err := c.srv.sm.Create(o)
	if err != nil {
		return nil, err
	}
	if c.principal != nil {
		c.srv.auth.AddSession(c.principal.DeviceID, info.ID)
		if c.principal.Sessions != nil {
			c.principal.Sessions[info.ID] = true
		}
		c.srv.st.Audit("session.created_remote", c.principal.DeviceID, map[string]any{"session": info.ID})
	}
	return info, nil
}

type idReq struct {
	ID   string `json:"id"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

func (c *Conn) hSessionStart(raw json.RawMessage) (any, error) {
	var r idReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if c.principal != nil && !c.principal.CanInteract(r.ID) {
		return nil, errForbidden
	}
	if err := c.srv.sm.Start(r.ID, r.Cols, r.Rows); err != nil {
		return nil, err
	}
	info, _ := c.srv.sm.Info(r.ID)
	return info, nil
}

func (c *Conn) hSessionTerminate(raw json.RawMessage) (any, error) {
	var r idReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if c.principal != nil && !c.principal.CanInteract(r.ID) {
		return nil, errForbidden
	}
	if c.principal != nil {
		c.srv.st.Audit("session.terminated_remote", c.principal.DeviceID, map[string]any{"session": r.ID})
	}
	return nil, c.srv.sm.Terminate(r.ID)
}

func (c *Conn) hForeground(raw json.RawMessage) (any, error) {
	var r idReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if c.principal != nil && !c.principal.CanView(r.ID) {
		return nil, errForbidden
	}
	busy, name := c.srv.sm.Foreground(r.ID)
	return map[string]any{"busy": busy, "name": name}, nil
}

func (c *Conn) hSessionUpdate(raw json.RawMessage) (any, error) {
	var r struct {
		ID string `json:"id"`
		session.UpdateOptions
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return c.srv.sm.Update(r.ID, r.UpdateOptions)
}

func (c *Conn) hSessionDelete(raw json.RawMessage) (any, error) {
	var r struct {
		ID        string `json:"id"`
		Terminate bool   `json:"terminate"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return nil, c.srv.sm.Delete(r.ID, r.Terminate)
}

func (c *Conn) hSessionsReorder(raw json.RawMessage) (any, error) {
	var r struct {
		GroupID string   `json:"groupId"`
		IDs     []string `json:"ids"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return nil, c.srv.sm.Reorder(r.GroupID, r.IDs)
}

// ---- attach ----

type attachReq struct {
	Session     string  `json:"session"`
	Mode        string  `json:"mode"` // "interactive" | "view"
	Cols        int     `json:"cols"`
	Rows        int     `json:"rows"`
	TakeControl bool    `json:"takeControl"`
	Resume      *uint64 `json:"resume"`
	Start       bool    `json:"start"`
}

func (c *Conn) hAttach(raw json.RawMessage) (any, error) {
	var r attachReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	interactive := r.Mode != "view"
	if p := c.principal; p != nil {
		if !p.CanView(r.Session) {
			return nil, errForbidden
		}
		if !p.CanInteract(r.Session) {
			interactive = false
			r.TakeControl = false
		}
		if r.Start && !p.CanInteract(r.Session) {
			return nil, errForbidden
		}
	}
	c.mu.Lock()
	n := len(c.subs)
	c.mu.Unlock()
	if n >= 64 {
		return nil, protocol.Errf(protocol.CodeRateLimited, "too many attachments")
	}
	ch := c.allocCh()
	devID := ""
	if c.principal != nil {
		devID = c.principal.DeviceID
	}
	sub, err := c.srv.sm.Attach(r.Session, r.Start, session.AttachOptions{
		Ch: ch, Interactive: interactive, Remote: !c.desktop, Desktop: c.desktop, DeviceID: devID,
		TakeControl: r.TakeControl, Cols: r.Cols, Rows: r.Rows, Resume: r.Resume,
		Notify: c.notify,
		OnControl: func(isController bool) {
			c.send(protocol.NewEvent("control", map[string]any{"ch": ch, "controller": isController}))
		},
	})
	if err != nil {
		return nil, err
	}
	c.afterReply = append(c.afterReply, func() { c.addSub(sub) })
	info, _ := c.srv.sm.Info(r.Session)
	return map[string]any{
		"ch": ch, "session": info, "interactive": interactive, "controller": sub.IsController(),
	}, nil
}

type chReq struct {
	Ch   uint32 `json:"ch"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

func (c *Conn) hDetach(raw json.RawMessage) (any, error) {
	var r chReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if s := c.takeSub(r.Ch); s != nil {
		s.Detach()
	}
	return nil, nil
}

func (c *Conn) hResize(raw json.RawMessage) (any, error) {
	var r chReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	s := c.sub(r.Ch)
	if s == nil {
		return nil, protocol.Errf(protocol.CodeNotFound, "unknown channel")
	}
	return map[string]bool{"applied": s.Resize(r.Cols, r.Rows)}, nil
}

func (c *Conn) hTakeControl(raw json.RawMessage) (any, error) {
	var r chReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	s := c.sub(r.Ch)
	if s == nil {
		return nil, protocol.Errf(protocol.CodeNotFound, "unknown channel")
	}
	if c.principal != nil && !c.principal.CanInteract(s.Session().ID()) {
		return nil, errForbidden
	}
	return nil, s.TakeControl(r.Cols, r.Rows)
}

func (c *Conn) hClear(raw json.RawMessage) (any, error) {
	var r chReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	s := c.sub(r.Ch)
	if s == nil {
		return nil, protocol.Errf(protocol.CodeNotFound, "unknown channel")
	}
	if c.principal != nil && !c.principal.CanInteract(s.Session().ID()) {
		return nil, errForbidden
	}
	return nil, s.Clear()
}

// ---- groups / profiles / settings (desktop) ----

func (c *Conn) treeChanged() { c.srv.broadcast(protocol.NewEvent("tree.changed", nil), "") }

func (c *Conn) hGroupCreate(raw json.RawMessage) (any, error) {
	var g protocol.GroupInfo
	if err := decode(raw, &g); err != nil {
		return nil, err
	}
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		return nil, bad("name required")
	}
	if g.ParentID != "" {
		if _, err := c.srv.st.Group(g.ParentID); err != nil {
			return nil, protocol.Errf(protocol.CodeNotFound, "parent group not found")
		}
	}
	g.ID = store.NewID()
	groups, _ := c.srv.st.Groups()
	for _, o := range groups {
		if o.ParentID == g.ParentID && o.SortOrder >= g.SortOrder {
			g.SortOrder = o.SortOrder + 1
		}
	}
	if err := c.srv.st.PutGroup(g); err != nil {
		return nil, err
	}
	c.treeChanged()
	return g, nil
}

func (c *Conn) hGroupUpdate(raw json.RawMessage) (any, error) {
	var patch struct {
		ID         string  `json:"id"`
		ParentID   *string `json:"parentId"`
		Name       *string `json:"name"`
		Icon       *string `json:"icon"`
		Color      *string `json:"color"`
		DefaultCwd *string `json:"defaultCwd"`
		ProfileID  *string `json:"profileId"`
		SortOrder  *int    `json:"sortOrder"`
		Collapsed  *bool   `json:"collapsed"`
	}
	if err := decode(raw, &patch); err != nil {
		return nil, err
	}
	g, err := c.srv.st.Group(patch.ID)
	if err != nil {
		return nil, protocol.Errf(protocol.CodeNotFound, "group not found")
	}
	if patch.ParentID != nil {
		// Refuse cycles.
		groups, _ := c.srv.st.Groups()
		byID := map[string]protocol.GroupInfo{}
		for _, o := range groups {
			byID[o.ID] = o
		}
		for p, d := *patch.ParentID, 0; p != "" && d < 64; d++ {
			if p == g.ID {
				return nil, bad("a group cannot be moved into itself")
			}
			if _, ok := byID[p]; !ok {
				return nil, protocol.Errf(protocol.CodeNotFound, "parent group not found")
			}
			p = byID[p].ParentID
		}
		g.ParentID = *patch.ParentID
	}
	setS := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	setS(&g.Name, patch.Name)
	setS(&g.Icon, patch.Icon)
	setS(&g.Color, patch.Color)
	setS(&g.DefaultCwd, patch.DefaultCwd)
	setS(&g.ProfileID, patch.ProfileID)
	if patch.SortOrder != nil {
		g.SortOrder = *patch.SortOrder
	}
	if patch.Collapsed != nil {
		g.Collapsed = *patch.Collapsed
	}
	if g.Name == "" {
		return nil, bad("name required")
	}
	if err := c.srv.st.PutGroup(g); err != nil {
		return nil, err
	}
	c.treeChanged()
	return g, nil
}

// hGroupDelete refuses to delete a group containing running sessions unless
// the caller confirmed with terminate=true (desktop shows a dialog).
func (c *Conn) hGroupDelete(raw json.RawMessage) (any, error) {
	var r struct {
		ID        string `json:"id"`
		Terminate bool   `json:"terminate"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	groups, err := c.srv.st.Groups()
	if err != nil {
		return nil, err
	}
	sub := map[string]bool{r.ID: true}
	for changed := true; changed; {
		changed = false
		for _, g := range groups {
			if !sub[g.ID] && sub[g.ParentID] {
				sub[g.ID] = true
				changed = true
			}
		}
	}
	ids := c.srv.sm.SessionsInGroups(sub)
	var running []string
	for _, id := range ids {
		if c.srv.sm.IsRunning(id) {
			running = append(running, id)
		}
	}
	if len(running) > 0 && !r.Terminate {
		return nil, &protocol.Error{Code: protocol.CodeConflict,
			Message: strings.Join([]string{"group contains", itoa(len(running)), "running session(s)"}, " ")}
	}
	c.srv.sm.ForgetGroupSessions(sub)
	if err := c.srv.st.DeleteGroup(r.ID); err != nil {
		return nil, err
	}
	for _, id := range ids {
		c.srv.broadcast(protocol.NewEvent("session.removed", map[string]any{"id": id}), id)
	}
	c.treeChanged()
	return map[string]any{"terminated": len(running)}, nil
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (c *Conn) hGroupsReorder(raw json.RawMessage) (any, error) {
	var r struct {
		ParentID string   `json:"parentId"`
		IDs      []string `json:"ids"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	for i, id := range r.IDs {
		g, err := c.srv.st.Group(id)
		if err != nil {
			return nil, protocol.Errf(protocol.CodeNotFound, "group not found")
		}
		g.SortOrder = i
		g.ParentID = r.ParentID
		if err := c.srv.st.PutGroup(g); err != nil {
			return nil, err
		}
	}
	c.treeChanged()
	return nil, nil
}

func (c *Conn) hProfilePut(raw json.RawMessage) (any, error) {
	var r struct {
		protocol.ProfileInfo
		Order int `json:"order"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if strings.TrimSpace(r.Command) == "" || strings.TrimSpace(r.Name) == "" {
		return nil, bad("name and command are required")
	}
	if r.ID == "" {
		r.ID = store.NewID()
	}
	if err := c.srv.st.PutProfile(r.ProfileInfo, r.Order); err != nil {
		return nil, err
	}
	c.treeChanged()
	return r.ProfileInfo, nil
}

func (c *Conn) hProfileDelete(raw json.RawMessage) (any, error) {
	var r idReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.srv.st.DeleteProfile(r.ID); err != nil {
		return nil, err
	}
	c.treeChanged()
	return nil, nil
}

func (c *Conn) hSettingsGet(json.RawMessage) (any, error) { return c.srv.st.Settings() }

func (c *Conn) hSettingsPut(raw json.RawMessage) (any, error) {
	var r map[string]json.RawMessage
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	for k, v := range r {
		if len(k) == 0 || len(k) > 128 || len(v) > 256<<10 {
			return nil, bad("invalid setting %q", k)
		}
		if string(v) == "null" {
			if err := c.srv.st.DeleteSetting(k); err != nil {
				return nil, err
			}
			continue
		}
		if err := c.srv.st.PutSetting(k, v); err != nil {
			return nil, bad("invalid setting %q", k)
		}
	}
	c.srv.broadcast(protocol.NewEvent("settings.changed", map[string]any{"keys": keys(r)}), "")
	return nil, nil
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ---- pairing & devices (desktop) ----

func (c *Conn) hPairingCreate(raw json.RawMessage) (any, error) {
	var r struct {
		TTLSec int `json:"ttlSec"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	st := c.srv.remote.status()
	if !st.Enabled {
		return nil, protocol.Errf(protocol.CodeConflict, "enable remote access first")
	}
	tok, exp := c.srv.auth.CreatePairingToken(time.Duration(r.TTLSec) * time.Second)
	out := map[string]any{"expiresAt": exp.Unix()}
	// The token travels in the URL fragment, which browsers never send to
	// servers or proxies (so it cannot end up in tunnel or server logs).
	if st.Tunnel.PublicURL != "" && st.Tunnel.State == tunnel.StateOnline {
		out["url"] = strings.TrimRight(st.Tunnel.PublicURL, "/") + "/pair#t=" + tok
	}
	if st.LocalURL != "" {
		out["localUrl"] = st.LocalURL + "/pair#t=" + tok
	}
	return out, nil
}

func (c *Conn) hPairingCancel(json.RawMessage) (any, error) {
	c.srv.auth.CancelPairing()
	return nil, nil
}

func (c *Conn) hPairingPending(json.RawMessage) (any, error) { return c.srv.auth.Pending(), nil }

func (c *Conn) hPairingApprove(raw json.RawMessage) (any, error) {
	var r struct {
		ID    string         `json:"id"`
		Grant protocol.Grant `json:"grant"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return nil, c.srv.auth.Approve(r.ID, r.Grant)
}

func (c *Conn) hPairingDeny(raw json.RawMessage) (any, error) {
	var r idReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return nil, c.srv.auth.Deny(r.ID)
}

func (c *Conn) hDevicesList(json.RawMessage) (any, error) {
	ds, err := c.srv.auth.Devices()
	if err != nil {
		return nil, err
	}
	counts := c.srv.connectedCounts()
	for i := range ds {
		ds[i].Connected = counts[ds[i].ID]
	}
	return ds, nil
}

func (c *Conn) hDeviceUpdate(raw json.RawMessage) (any, error) {
	var r struct {
		ID    string         `json:"id"`
		Grant protocol.Grant `json:"grant"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return nil, c.srv.auth.UpdateGrant(r.ID, r.Grant)
}

func (c *Conn) hDeviceRevoke(raw json.RawMessage) (any, error) {
	var r idReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return nil, c.srv.auth.Revoke(r.ID)
}

// ---- remote access (desktop) ----

func (c *Conn) hRemoteStatus(json.RawMessage) (any, error) { return c.srv.remote.status(), nil }

func (c *Conn) hRemoteEnable(raw json.RawMessage) (any, error) {
	var r struct {
		Port   int           `json:"port"`
		Tunnel tunnel.Config `json:"tunnel"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.srv.remote.enable(r.Port, r.Tunnel); err != nil {
		return nil, err
	}
	return c.srv.remote.status(), nil
}

func (c *Conn) hRemoteDisable(json.RawMessage) (any, error) {
	c.srv.remote.disable("disabled by user")
	return c.srv.remote.status(), nil
}

func (c *Conn) hTunnelDetect(json.RawMessage) (any, error) { return c.srv.remote.detect(), nil }
