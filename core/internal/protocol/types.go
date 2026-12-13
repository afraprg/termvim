package protocol

// Session status values.
const (
	StatusStopped = "stopped" // definition only, no process
	StatusRunning = "running"
	StatusExited  = "exited" // process ended; screen retained while attached
)

// SessionInfo describes a session definition and its runtime state.
type SessionInfo struct {
	ID            string `json:"id"`
	GroupID       string `json:"groupId"`
	Name          string `json:"name"`
	Title         string `json:"title,omitempty"` // OSC 0/2 title from the program
	Icon          string `json:"icon,omitempty"`
	Color         string `json:"color,omitempty"`
	ProfileID     string `json:"profileId,omitempty"`
	Cwd           string `json:"cwd,omitempty"` // configured start directory
	CurrentDir    string `json:"currentDir,omitempty"`
	Ephemeral     bool   `json:"ephemeral"`
	SortOrder     int    `json:"sortOrder"`
	Status        string `json:"status"`
	ExitCode      *int   `json:"exitCode,omitempty"`
	Pid           int    `json:"pid,omitempty"`
	Cols          int    `json:"cols,omitempty"`
	Rows          int    `json:"rows,omitempty"`
	Clients       int    `json:"clients"`
	RemoteClients int    `json:"remoteClients"`
	CreatedAt     int64  `json:"createdAt"`
	// What a running session is doing, for session lists.
	Activity      string `json:"activity,omitempty"`      // ActivityBusy or ActivityIdle; empty when not running
	Program       string `json:"program,omitempty"`       // foreground program while busy, e.g. "vim"
	Command       string `json:"command,omitempty"`       // command line running now, or the last one run (shell integration)
	LastExit      *int   `json:"lastExit,omitempty"`      // exit code of the last finished command, when idle and known
	ActivitySince int64  `json:"activitySince,omitempty"` // unix ms: when it became busy or idle
}

// Session activity.
const (
	ActivityBusy = "busy" // a command or program is running in the foreground
	ActivityIdle = "idle" // the shell is waiting at its prompt
)

// GroupInfo is a node in the workspace tree. Top-level groups are workspaces.
type GroupInfo struct {
	ID         string `json:"id"`
	ParentID   string `json:"parentId,omitempty"`
	Name       string `json:"name"`
	Icon       string `json:"icon,omitempty"`
	Color      string `json:"color,omitempty"`
	DefaultCwd string `json:"defaultCwd,omitempty"`
	ProfileID  string `json:"profileId,omitempty"`
	SortOrder  int    `json:"sortOrder"`
	Collapsed  bool   `json:"collapsed"`
}

// ProfileInfo is a shell profile.
type ProfileInfo struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Login   bool              `json:"login"`
}

// DeviceInfo describes a paired remote device. Name and UserAgent are
// self-reported by the browser and are descriptive only.
type DeviceInfo struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	UserAgent  string   `json:"userAgent"`
	Mode       string   `json:"mode"`               // "read" | "interactive"
	Sessions   []string `json:"sessions,omitempty"` // nil = all sessions
	CanCreate  bool     `json:"canCreate"`
	Trusted    bool     `json:"trusted"`
	AI         string   `json:"ai"` // AI grant: none | view | prompt | approve
	CreatedAt  int64    `json:"createdAt"`
	LastSeenAt int64    `json:"lastSeenAt,omitempty"`
	ExpiresAt  int64    `json:"expiresAt,omitempty"`
	Connected  int      `json:"connected"` // live connections
}

// PairingRequest is shown in the desktop approval dialog.
type PairingRequest struct {
	ID         string `json:"id"`
	Code       string `json:"code"`
	DeviceName string `json:"deviceName"`
	UserAgent  string `json:"userAgent"`
	RemoteAddr string `json:"remoteAddr"` // descriptive; may come from proxy headers
	Via        string `json:"via"`        // "local" | tunnel provider name
	CreatedAt  int64  `json:"createdAt"`
	ExpiresAt  int64  `json:"expiresAt"`
}

// Grant is what the desktop user approves for a device.
type Grant struct {
	Mode      string   `json:"mode"`               // "read" | "interactive"
	Sessions  []string `json:"sessions,omitempty"` // nil/empty = all
	CanCreate bool     `json:"canCreate"`
	Trusted   bool     `json:"trusted"`
	// AI is the device's AI assistant grant: "" or "none" (default), "view",
	// "prompt" or "approve". Read-only devices are capped at "view".
	AI string `json:"ai,omitempty"`
	// DurationSec is the absolute lifetime of the device grant. 0 = default.
	DurationSec int64 `json:"durationSec,omitempty"`
}

// TunnelStatus is the state of the remote-access tunnel.
type TunnelStatus struct {
	Provider  string `json:"provider"`
	State     string `json:"state"` // stopped|starting|online|reconnecting|error
	PublicURL string `json:"publicUrl,omitempty"`
	Error     string `json:"error,omitempty"`
	Since     int64  `json:"since"`
}

// RemoteStatus is the overall remote access state.
type RemoteStatus struct {
	Enabled   bool         `json:"enabled"`
	LocalURL  string       `json:"localUrl,omitempty"`
	Tunnel    TunnelStatus `json:"tunnel"`
	Connected int          `json:"connected"` // live web connections
}

// AI grants, weakest first.
var aiGrants = []string{"none", "view", "prompt", "approve"}

// NormalizeAI validates an AI grant for a device mode: "" becomes "none",
// and read-only devices are capped at "view". ok is false for unknown values.
func NormalizeAI(ai, mode string) (string, bool) {
	if ai == "" {
		ai = "none"
	}
	known := false
	for _, g := range aiGrants {
		if g == ai {
			known = true
		}
	}
	if !known {
		return "none", false
	}
	if mode != "interactive" && (ai == "prompt" || ai == "approve") {
		ai = "view"
	}
	return ai, true
}

// AIAtLeast reports whether grant includes want.
func AIAtLeast(grant, want string) bool {
	rank := func(g string) int {
		for i, x := range aiGrants {
			if x == g {
				return i
			}
		}
		return 0
	}
	return rank(grant) >= rank(want)
}
