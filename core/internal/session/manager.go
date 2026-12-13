package session

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/ptyproc"
	"termvim/core/internal/shellint"
	"termvim/core/internal/store"
)

// Config tunes the session manager.
type Config struct {
	Version                    string
	ScrollbackLines            int // headless emulator scrollback
	SnapshotScrollback         int // scrollback lines in desktop snapshots
	RemoteSnapshotScrollback   int // scrollback lines in remote snapshots
	RingBytes                  int // raw output kept for resume
	PendingLimit               int // per-attachment backlog before resync
	DefaultCols, DefaultRows   int
	TerminateGrace             time.Duration
	DesktopTakesControlOnInput bool
	BaseEnv                    []string
	// ShellIntegrationDir holds the scripts installed by shellint.Install;
	// empty disables shell integration.
	ShellIntegrationDir string
}

// DefaultConfig returns production defaults.
func DefaultConfig(version string) Config {
	return Config{
		Version:                    version,
		ScrollbackLines:            5000,
		SnapshotScrollback:         2000,
		RemoteSnapshotScrollback:   500,
		RingBytes:                  1 << 20,
		PendingLimit:               2 << 20,
		DefaultCols:                100,
		DefaultRows:                30,
		TerminateGrace:             2 * time.Second,
		DesktopTakesControlOnInput: true,
		BaseEnv:                    os.Environ(),
	}
}

// Manager owns every session definition and live session.
type Manager struct {
	cfg   Config
	store *store.Store
	log   *slog.Logger

	mu        sync.Mutex
	defs      map[string]protocol.SessionInfo // saved and ephemeral
	ephemeral map[string]bool
	live      map[string]*Session
	emitFn    func(ev protocol.Event, sessionID string)
	closed    bool
}

// NewManager loads saved session definitions.
func NewManager(cfg Config, st *store.Store, log *slog.Logger) (*Manager, error) {
	m := &Manager{
		cfg: cfg, store: st, log: log,
		defs:      map[string]protocol.SessionInfo{},
		ephemeral: map[string]bool{},
		live:      map[string]*Session{},
		emitFn:    func(protocol.Event, string) {},
	}
	defs, err := st.SessionDefs()
	if err != nil {
		return nil, err
	}
	for _, d := range defs {
		m.defs[d.ID] = d
	}
	return m, nil
}

// SetEmitter installs the event sink. sessionID is "" for global events.
func (m *Manager) SetEmitter(fn func(ev protocol.Event, sessionID string)) {
	m.mu.Lock()
	m.emitFn = fn
	m.mu.Unlock()
}

func (m *Manager) emit(ev protocol.Event, sessionID string) {
	m.mu.Lock()
	fn := m.emitFn
	m.mu.Unlock()
	fn(ev, sessionID)
}

func (m *Manager) emitUpdated(id string) {
	info, ok := m.Info(id)
	if !ok {
		return
	}
	m.emit(protocol.NewEvent("session.updated", info), id)
}

func (m *Manager) runtimeInfo(def protocol.SessionInfo, s *Session) protocol.SessionInfo {
	info := def
	info.Status = protocol.StatusStopped
	if s == nil {
		return info
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	info.Status = s.status
	if s.status == protocol.StatusStopped {
		return info
	}
	if s.exitCode != nil {
		c := *s.exitCode
		info.ExitCode = &c
	}
	if s.proc != nil && s.status == protocol.StatusRunning {
		info.Pid = s.proc.Pid()
	}
	info.Cols, info.Rows = s.cols, s.rows
	info.Title = s.title
	info.CurrentDir = s.cwd
	if s.proc != nil && s.status == protocol.StatusRunning {
		s.activityInfoLocked(&info)
	}
	for sub := range s.subs {
		info.Clients++
		if sub.Remote {
			info.RemoteClients++
		}
	}
	return info
}

// Info returns one session's definition and runtime state.
func (m *Manager) Info(id string) (protocol.SessionInfo, bool) {
	m.mu.Lock()
	def, ok := m.defs[id]
	if ok {
		def.Ephemeral = m.ephemeral[id]
	}
	s := m.live[id]
	m.mu.Unlock()
	if !ok {
		return protocol.SessionInfo{}, false
	}
	return m.runtimeInfo(def, s), true
}

// List returns all sessions ordered by group order then sort order.
func (m *Manager) List() []protocol.SessionInfo {
	m.mu.Lock()
	type pair struct {
		def protocol.SessionInfo
		s   *Session
	}
	ps := make([]pair, 0, len(m.defs))
	for id, d := range m.defs {
		d.Ephemeral = m.ephemeral[id]
		ps = append(ps, pair{d, m.live[id]})
	}
	m.mu.Unlock()
	out := make([]protocol.SessionInfo, 0, len(ps))
	for _, p := range ps {
		out = append(out, m.runtimeInfo(p.def, p.s))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// CreateOptions describes a new session.
type CreateOptions struct {
	GroupID   string `json:"groupId"`
	Name      string `json:"name"`
	ProfileID string `json:"profileId"`
	Cwd       string `json:"cwd"`
	CwdFrom   string `json:"cwdFrom"` // start in this session's current directory
	Icon      string `json:"icon"`
	Color     string `json:"color"`
	Ephemeral bool   `json:"ephemeral"`
	Start     bool   `json:"start"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
}

// Create adds a session definition and optionally starts it.
func (m *Manager) Create(o CreateOptions) (protocol.SessionInfo, error) {
	groups, err := m.store.Groups()
	if err != nil {
		return protocol.SessionInfo{}, err
	}
	if o.GroupID == "" {
		for _, g := range groups {
			if g.ParentID == "" {
				o.GroupID = g.ID
				break
			}
		}
	}
	found := false
	for _, g := range groups {
		if g.ID == o.GroupID {
			found = true
		}
	}
	if !found {
		return protocol.SessionInfo{}, protocol.Errf(protocol.CodeNotFound, "group not found")
	}
	if o.CwdFrom != "" && o.Cwd == "" {
		o.Cwd = m.CurrentDir(o.CwdFrom)
	}
	def := protocol.SessionInfo{
		ID: store.NewID(), GroupID: o.GroupID, Name: strings.TrimSpace(o.Name), ProfileID: o.ProfileID,
		Cwd: o.Cwd, Icon: o.Icon, Color: o.Color, CreatedAt: time.Now().Unix(),
	}
	m.mu.Lock()
	maxOrder := 0
	for _, d := range m.defs {
		if d.GroupID == def.GroupID && d.SortOrder >= maxOrder {
			maxOrder = d.SortOrder + 1
		}
	}
	def.SortOrder = maxOrder
	m.mu.Unlock()
	if def.Name == "" {
		def.Name = "Terminal"
	}
	if !o.Ephemeral {
		if err := m.store.PutSessionDef(def); err != nil {
			return protocol.SessionInfo{}, err
		}
	}
	m.mu.Lock()
	m.defs[def.ID] = def
	if o.Ephemeral {
		m.ephemeral[def.ID] = true
	}
	m.mu.Unlock()
	m.emit(protocol.NewEvent("tree.changed", nil), "")
	if o.Start {
		if err := m.Start(def.ID, o.Cols, o.Rows); err != nil {
			if o.Ephemeral {
				m.mu.Lock()
				delete(m.defs, def.ID)
				delete(m.ephemeral, def.ID)
				m.mu.Unlock()
			}
			return protocol.SessionInfo{}, err
		}
	}
	info, _ := m.Info(def.ID)
	return info, nil
}

// UpdateOptions patches a session definition. Nil fields are unchanged.
type UpdateOptions struct {
	Name      *string `json:"name"`
	GroupID   *string `json:"groupId"`
	Icon      *string `json:"icon"`
	Color     *string `json:"color"`
	ProfileID *string `json:"profileId"`
	Cwd       *string `json:"cwd"`
	SortOrder *int    `json:"sortOrder"`
	Ephemeral *bool   `json:"ephemeral"` // false saves an ephemeral session
}

// Update patches a session definition.
func (m *Manager) Update(id string, u UpdateOptions) (protocol.SessionInfo, error) {
	if u.GroupID != nil {
		if _, err := m.store.Group(*u.GroupID); err != nil {
			return protocol.SessionInfo{}, protocol.Errf(protocol.CodeNotFound, "group not found")
		}
	}
	m.mu.Lock()
	def, ok := m.defs[id]
	if !ok {
		m.mu.Unlock()
		return protocol.SessionInfo{}, protocol.Errf(protocol.CodeNotFound, "session not found")
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&def.Name, u.Name)
	set(&def.GroupID, u.GroupID)
	set(&def.Icon, u.Icon)
	set(&def.Color, u.Color)
	set(&def.ProfileID, u.ProfileID)
	set(&def.Cwd, u.Cwd)
	if u.SortOrder != nil {
		def.SortOrder = *u.SortOrder
	}
	eph := m.ephemeral[id]
	if u.Ephemeral != nil && !*u.Ephemeral {
		eph = false
		delete(m.ephemeral, id)
	}
	if !eph && def.Name == "" {
		def.Name = "Terminal"
	}
	m.defs[id] = def
	m.mu.Unlock()
	if !eph {
		if err := m.store.PutSessionDef(def); err != nil {
			return protocol.SessionInfo{}, err
		}
	}
	m.emit(protocol.NewEvent("tree.changed", nil), "")
	m.emitUpdated(id)
	info, _ := m.Info(id)
	return info, nil
}

// Reorder sets the sort order of the given sessions (and optionally moves
// them into groupID).
func (m *Manager) Reorder(groupID string, ids []string) error {
	for i, id := range ids {
		order := i
		u := UpdateOptions{SortOrder: &order}
		if groupID != "" {
			g := groupID
			u.GroupID = &g
		}
		if _, err := m.Update(id, u); err != nil {
			return err
		}
	}
	return nil
}

// IsRunning reports whether the session has a running process.
func (m *Manager) IsRunning(id string) bool {
	m.mu.Lock()
	s := m.live[id]
	m.mu.Unlock()
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status == protocol.StatusRunning
}

// Delete removes a session definition. A running session is only removed
// when terminate is true; otherwise a conflict error is returned.
func (m *Manager) Delete(id string, terminate bool) error {
	m.mu.Lock()
	_, ok := m.defs[id]
	s := m.live[id]
	m.mu.Unlock()
	if !ok {
		return protocol.Errf(protocol.CodeNotFound, "session not found")
	}
	if m.IsRunning(id) {
		if !terminate {
			return protocol.Errf(protocol.CodeConflict, "session is running")
		}
		s.terminate()
	}
	m.mu.Lock()
	delete(m.defs, id)
	eph := m.ephemeral[id]
	delete(m.ephemeral, id)
	if s != nil {
		delete(m.live, id)
	}
	m.mu.Unlock()
	if s != nil {
		s.close()
	}
	if !eph {
		if err := m.store.DeleteSessionDef(id); err != nil {
			return err
		}
	}
	m.emit(protocol.NewEvent("session.removed", map[string]any{"id": id}), id)
	m.emit(protocol.NewEvent("tree.changed", nil), "")
	return nil
}

// SessionsInGroups returns ids of sessions whose group is in groupIDs.
func (m *Manager) SessionsInGroups(groupIDs map[string]bool) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for id, d := range m.defs {
		if groupIDs[d.GroupID] {
			out = append(out, id)
		}
	}
	return out
}

// ForgetGroupSessions drops in-memory definitions for deleted groups
// (saved ones are removed by the database cascade).
func (m *Manager) ForgetGroupSessions(groupIDs map[string]bool) {
	m.mu.Lock()
	var closing []*Session
	for id, d := range m.defs {
		if groupIDs[d.GroupID] {
			delete(m.defs, id)
			delete(m.ephemeral, id)
			if s := m.live[id]; s != nil {
				closing = append(closing, s)
				delete(m.live, id)
			}
		}
	}
	m.mu.Unlock()
	for _, s := range closing {
		s.terminate()
		s.close()
	}
}

// resolveSpec builds the process spec from profile, group and session.
func (m *Manager) resolveSpec(def protocol.SessionInfo, cols, rows int) ptyproc.Spec {
	groups, _ := m.store.Groups()
	byID := map[string]protocol.GroupInfo{}
	for _, g := range groups {
		byID[g.ID] = g
	}
	profileID, cwd := def.ProfileID, def.Cwd
	for gid, depth := def.GroupID, 0; gid != "" && depth < 32; depth++ {
		g, ok := byID[gid]
		if !ok {
			break
		}
		if profileID == "" {
			profileID = g.ProfileID
		}
		if cwd == "" {
			cwd = g.DefaultCwd
		}
		gid = g.ParentID
	}
	var prof protocol.ProfileInfo
	var defaultProfile string
	_ = m.store.Setting("defaultProfile", &defaultProfile)
	if profileID == "" {
		profileID = defaultProfile
	}
	if profileID != "" {
		prof, _ = m.store.Profile(profileID)
	}
	if prof.Command == "" {
		prof = protocol.ProfileInfo{Command: ptyproc.DefaultShell(), Login: true}
	}
	if cwd == "" {
		cwd = prof.Cwd
	}
	if cwd == "" {
		var defCwd string
		if m.store.Setting("defaultCwd", &defCwd) == nil {
			cwd = defCwd
		}
	}
	cwd = expandHome(cwd)
	if st, err := os.Stat(cwd); cwd == "" || err != nil || !st.IsDir() {
		cwd, _ = os.UserHomeDir()
	}
	if cols <= 0 || rows <= 0 {
		cols, rows = m.cfg.DefaultCols, m.cfg.DefaultRows
	}
	cols, rows = clampSize(cols, rows)
	command, args, login := expandHome(prof.Command), prof.Args, prof.Login
	env := map[string]string{}
	for k, v := range prof.Env {
		env[k] = v
	}
	integration := true
	_ = m.store.Setting("shellIntegration", &integration)
	if integration {
		args, login, _ = shellint.Inject(m.cfg.ShellIntegrationDir, command, args, login, env, func(k string) (string, bool) {
			for _, kv := range m.cfg.BaseEnv {
				if name, v, ok := strings.Cut(kv, "="); ok && name == k {
					return v, true
				}
			}
			return "", false
		})
	}
	return ptyproc.Spec{
		Command: command,
		Args:    args,
		Env:     ptyproc.BuildEnv(m.cfg.BaseEnv, env, m.cfg.Version),
		Dir:     cwd,
		Cols:    uint16(cols),
		Rows:    uint16(rows),
		Login:   login,
	}
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[1:])
		}
	}
	return p
}

// Start spawns the session's process if it is not running.
func (m *Manager) Start(id string, cols, rows int) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return protocol.Errf(protocol.CodeUnavailable, "shutting down")
	}
	def, ok := m.defs[id]
	s := m.live[id]
	if ok && s == nil {
		s = newSession(m, id)
		m.live[id] = s
	}
	m.mu.Unlock()
	if !ok {
		return protocol.Errf(protocol.CodeNotFound, "session not found")
	}
	s.mu.Lock()
	running := s.status == protocol.StatusRunning
	if cols <= 0 && s.cols > 0 {
		cols, rows = s.cols, s.rows
	}
	s.mu.Unlock()
	if running {
		return nil
	}
	spec := m.resolveSpec(def, cols, rows)
	if err := s.start(spec); err != nil {
		m.log.Warn("session start failed", "session", id, "err", err)
		m.mu.Lock()
		empty := len(s.subs) == 0
		if empty && m.live[id] == s {
			delete(m.live, id)
		}
		m.mu.Unlock()
		if empty {
			s.close()
		}
		return protocol.Errf(protocol.CodeInternal, "could not start shell: %v", err)
	}
	m.log.Info("session started", "session", id, "pid", s.proc.Pid())
	m.emitUpdated(id)
	return nil
}

// Terminate stops the session's process (explicit user action).
func (m *Manager) Terminate(id string) error {
	m.mu.Lock()
	s := m.live[id]
	m.mu.Unlock()
	if s == nil {
		return protocol.Errf(protocol.CodeNotFound, "session not running")
	}
	go s.terminate()
	return nil
}

// Attach attaches a client to a session, starting it if requested.
func (m *Manager) Attach(id string, start bool, o AttachOptions) (*Subscriber, error) {
	m.mu.Lock()
	_, ok := m.defs[id]
	s := m.live[id]
	m.mu.Unlock()
	if !ok {
		return nil, protocol.Errf(protocol.CodeNotFound, "session not found")
	}
	if s == nil {
		if !start {
			return nil, protocol.Errf(protocol.CodeConflict, "session is not running")
		}
		if err := m.Start(id, o.Cols, o.Rows); err != nil {
			return nil, err
		}
		m.mu.Lock()
		s = m.live[id]
		m.mu.Unlock()
		if s == nil {
			return nil, protocol.Errf(protocol.CodeConflict, "session exited")
		}
	}
	sub := s.attach(o)
	m.emitUpdated(id)
	return sub, nil
}

// reap removes an exited session with no attachments.
func (m *Manager) reap(s *Session) {
	m.mu.Lock()
	if m.live[s.id] != s {
		m.mu.Unlock()
		return
	}
	s.mu.Lock()
	ok := s.status == protocol.StatusExited && len(s.subs) == 0
	s.mu.Unlock()
	if !ok {
		m.mu.Unlock()
		return
	}
	delete(m.live, s.id)
	eph := m.ephemeral[s.id]
	if eph {
		delete(m.defs, s.id)
		delete(m.ephemeral, s.id)
	}
	m.mu.Unlock()
	s.close()
	if eph {
		m.emit(protocol.NewEvent("session.removed", map[string]any{"id": s.id}), s.id)
		m.emit(protocol.NewEvent("tree.changed", nil), "")
	} else {
		m.emitUpdated(s.id)
	}
}

// Live returns the live session, if any (tests).
func (m *Manager) Live(id string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[id]
}

// Foreground reports the foreground program of a running session.
func (m *Manager) Foreground(id string) (busy bool, name string) {
	m.mu.Lock()
	s := m.live[id]
	m.mu.Unlock()
	if s == nil {
		return false, ""
	}
	s.mu.Lock()
	p := s.proc
	running := s.status == protocol.StatusRunning
	s.mu.Unlock()
	if !running || p == nil {
		return false, ""
	}
	pgid, name, ok := p.ForegroundProcess()
	return ok && pgid != p.Pid(), name
}

// CurrentDir returns the session's current directory (OSC 7, else lsof).
func (m *Manager) CurrentDir(id string) string {
	m.mu.Lock()
	s := m.live[id]
	m.mu.Unlock()
	if s == nil {
		return ""
	}
	s.mu.Lock()
	cwd := s.cwd
	p := s.proc
	running := s.status == protocol.StatusRunning
	s.mu.Unlock()
	if cwd != "" {
		return cwd
	}
	if running && p != nil {
		if d, err := p.CurrentDir(); err == nil {
			return d
		}
	}
	return ""
}

// Shutdown terminates every running session.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	m.closed = true
	all := make([]*Session, 0, len(m.live))
	for _, s := range m.live {
		all = append(all, s)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range all {
		wg.Add(1)
		go func(s *Session) {
			defer wg.Done()
			s.terminate()
			s.close()
		}(s)
	}
	wg.Wait()
}
