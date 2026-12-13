// Package store persists application metadata in SQLite. It never stores raw
// terminal input or output; AI conversations (what was sent to the AI
// provider: redacted and truncated) are kept only for the retention period.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"termvim/core/internal/protocol"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Store wraps the SQLite database.
type Store struct {
	db *sql.DB
}

var migrations = []string{
	// v1
	`CREATE TABLE groups(
		id TEXT PRIMARY KEY,
		parent_id TEXT REFERENCES groups(id) ON DELETE CASCADE,
		name TEXT NOT NULL,
		icon TEXT NOT NULL DEFAULT '',
		color TEXT NOT NULL DEFAULT '',
		default_cwd TEXT NOT NULL DEFAULT '',
		profile_id TEXT NOT NULL DEFAULT '',
		sort_order INTEGER NOT NULL DEFAULT 0,
		collapsed INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE sessions(
		id TEXT PRIMARY KEY,
		group_id TEXT NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
		name TEXT NOT NULL,
		icon TEXT NOT NULL DEFAULT '',
		color TEXT NOT NULL DEFAULT '',
		profile_id TEXT NOT NULL DEFAULT '',
		cwd TEXT NOT NULL DEFAULT '',
		sort_order INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE profiles(
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		command TEXT NOT NULL,
		args TEXT NOT NULL DEFAULT '[]',
		env TEXT NOT NULL DEFAULT '{}',
		cwd TEXT NOT NULL DEFAULT '',
		login INTEGER NOT NULL DEFAULT 1,
		sort_order INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
	CREATE TABLE devices(
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		user_agent TEXT NOT NULL DEFAULT '',
		mode TEXT NOT NULL,
		sessions TEXT,
		can_create INTEGER NOT NULL DEFAULT 0,
		trusted INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		last_seen_at INTEGER,
		expires_at INTEGER,
		revoked_at INTEGER
	);
	CREATE TABLE auth_sessions(
		token_hash BLOB PRIMARY KEY,
		device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
		created_at INTEGER NOT NULL,
		last_used_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL
	);
	CREATE INDEX auth_sessions_device ON auth_sessions(device_id);
	CREATE TABLE audit_events(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		ts INTEGER NOT NULL,
		kind TEXT NOT NULL,
		device_id TEXT,
		detail TEXT NOT NULL DEFAULT '{}'
	);`,
	// v2: AI conversations (redacted as sent to the provider) and the
	// per-device AI grant.
	`CREATE TABLE ai_conversations(
		session_id TEXT PRIMARY KEY,
		updated_at INTEGER NOT NULL,
		data TEXT NOT NULL
	);
	ALTER TABLE devices ADD COLUMN ai TEXT NOT NULL DEFAULT 'none';`,
}

// Open opens (creating if needed) the database at path and migrates it.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// NewID returns a random 16-character identifier.
func NewID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
}

func now() int64 { return time.Now().Unix() }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- Groups ----

func (s *Store) Groups() ([]protocol.GroupInfo, error) {
	rows, err := s.db.Query(`SELECT id, COALESCE(parent_id,''), name, icon, color, default_cwd, profile_id, sort_order, collapsed FROM groups ORDER BY sort_order, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []protocol.GroupInfo{}
	for rows.Next() {
		var g protocol.GroupInfo
		var collapsed int
		if err := rows.Scan(&g.ID, &g.ParentID, &g.Name, &g.Icon, &g.Color, &g.DefaultCwd, &g.ProfileID, &g.SortOrder, &collapsed); err != nil {
			return nil, err
		}
		g.Collapsed = collapsed != 0
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) Group(id string) (protocol.GroupInfo, error) {
	var g protocol.GroupInfo
	var collapsed int
	err := s.db.QueryRow(`SELECT id, COALESCE(parent_id,''), name, icon, color, default_cwd, profile_id, sort_order, collapsed FROM groups WHERE id=?`, id).
		Scan(&g.ID, &g.ParentID, &g.Name, &g.Icon, &g.Color, &g.DefaultCwd, &g.ProfileID, &g.SortOrder, &collapsed)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrNotFound
	}
	g.Collapsed = collapsed != 0
	return g, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Store) PutGroup(g protocol.GroupInfo) error {
	_, err := s.db.Exec(`INSERT INTO groups(id, parent_id, name, icon, color, default_cwd, profile_id, sort_order, collapsed)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET parent_id=excluded.parent_id, name=excluded.name, icon=excluded.icon, color=excluded.color,
		default_cwd=excluded.default_cwd, profile_id=excluded.profile_id, sort_order=excluded.sort_order, collapsed=excluded.collapsed`,
		g.ID, nullable(g.ParentID), g.Name, g.Icon, g.Color, g.DefaultCwd, g.ProfileID, g.SortOrder, b2i(g.Collapsed))
	return err
}

func (s *Store) DeleteGroup(id string) error {
	_, err := s.db.Exec(`DELETE FROM groups WHERE id=?`, id)
	return err
}

// ---- Session definitions ----

func (s *Store) SessionDefs() ([]protocol.SessionInfo, error) {
	rows, err := s.db.Query(`SELECT id, group_id, name, icon, color, profile_id, cwd, sort_order, created_at FROM sessions ORDER BY sort_order, created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []protocol.SessionInfo{}
	for rows.Next() {
		var d protocol.SessionInfo
		if err := rows.Scan(&d.ID, &d.GroupID, &d.Name, &d.Icon, &d.Color, &d.ProfileID, &d.Cwd, &d.SortOrder, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) PutSessionDef(d protocol.SessionInfo) error {
	_, err := s.db.Exec(`INSERT INTO sessions(id, group_id, name, icon, color, profile_id, cwd, sort_order, created_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET group_id=excluded.group_id, name=excluded.name, icon=excluded.icon, color=excluded.color,
		profile_id=excluded.profile_id, cwd=excluded.cwd, sort_order=excluded.sort_order`,
		d.ID, d.GroupID, d.Name, d.Icon, d.Color, d.ProfileID, d.Cwd, d.SortOrder, d.CreatedAt)
	return err
}

func (s *Store) DeleteSessionDef(id string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id=?`, id)
	return err
}

// ---- Profiles ----

func (s *Store) Profiles() ([]protocol.ProfileInfo, error) {
	rows, err := s.db.Query(`SELECT id, name, command, args, env, cwd, login FROM profiles ORDER BY sort_order, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []protocol.ProfileInfo{}
	for rows.Next() {
		var p protocol.ProfileInfo
		var args, env string
		var login int
		if err := rows.Scan(&p.ID, &p.Name, &p.Command, &args, &env, &p.Cwd, &login); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(args), &p.Args)
		_ = json.Unmarshal([]byte(env), &p.Env)
		p.Login = login != 0
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) Profile(id string) (protocol.ProfileInfo, error) {
	ps, err := s.Profiles()
	if err != nil {
		return protocol.ProfileInfo{}, err
	}
	for _, p := range ps {
		if p.ID == id {
			return p, nil
		}
	}
	return protocol.ProfileInfo{}, ErrNotFound
}

func (s *Store) PutProfile(p protocol.ProfileInfo, order int) error {
	args, _ := json.Marshal(p.Args)
	if p.Args == nil {
		args = []byte("[]")
	}
	env, _ := json.Marshal(p.Env)
	if p.Env == nil {
		env = []byte("{}")
	}
	_, err := s.db.Exec(`INSERT INTO profiles(id, name, command, args, env, cwd, login, sort_order) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, command=excluded.command, args=excluded.args, env=excluded.env,
		cwd=excluded.cwd, login=excluded.login`,
		p.ID, p.Name, p.Command, string(args), string(env), p.Cwd, b2i(p.Login), order)
	return err
}

func (s *Store) DeleteProfile(id string) error {
	_, err := s.db.Exec(`DELETE FROM profiles WHERE id=?`, id)
	return err
}

// ---- Settings (JSON values) ----

func (s *Store) Settings() (map[string]json.RawMessage, error) {
	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = json.RawMessage(v)
	}
	return out, rows.Err()
}

// Setting decodes one setting into v. It returns ErrNotFound if unset.
func (s *Store) Setting(key string, v any) error {
	var raw string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), v)
}

func (s *Store) PutSetting(key string, value json.RawMessage) error {
	if !json.Valid(value) {
		return errors.New("invalid JSON value")
	}
	_, err := s.db.Exec(`INSERT INTO settings(key, value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value))
	return err
}

func (s *Store) DeleteSetting(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE key=?`, key)
	return err
}

// ---- Devices ----

// Device is the persisted form of a paired device.
type Device struct {
	protocol.DeviceInfo
	RevokedAt int64
}

func scanDevice(sc interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var sessions sql.NullString
	var canCreate, trusted int
	var lastSeen, expires, revoked sql.NullInt64
	err := sc.Scan(&d.ID, &d.Name, &d.UserAgent, &d.Mode, &sessions, &canCreate, &trusted, &d.CreatedAt, &lastSeen, &expires, &revoked, &d.AI)
	if err != nil {
		return d, err
	}
	if sessions.Valid && sessions.String != "" {
		_ = json.Unmarshal([]byte(sessions.String), &d.Sessions)
	}
	d.CanCreate = canCreate != 0
	d.Trusted = trusted != 0
	d.LastSeenAt = lastSeen.Int64
	d.ExpiresAt = expires.Int64
	d.RevokedAt = revoked.Int64
	return d, nil
}

const deviceCols = `id, name, user_agent, mode, sessions, can_create, trusted, created_at, last_seen_at, expires_at, revoked_at, ai`

func (s *Store) Devices() ([]Device, error) {
	rows, err := s.db.Query(`SELECT ` + deviceCols + ` FROM devices WHERE revoked_at IS NULL ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) Device(id string) (Device, error) {
	d, err := scanDevice(s.db.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) PutDevice(d Device) error {
	var sessions any
	if d.Sessions != nil {
		b, _ := json.Marshal(d.Sessions)
		sessions = string(b)
	}
	nz := func(v int64) any {
		if v == 0 {
			return nil
		}
		return v
	}
	_, err := s.db.Exec(`INSERT INTO devices(`+deviceCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, mode=excluded.mode, sessions=excluded.sessions,
		can_create=excluded.can_create, trusted=excluded.trusted, last_seen_at=excluded.last_seen_at,
		expires_at=excluded.expires_at, revoked_at=excluded.revoked_at, ai=excluded.ai`,
		d.ID, d.Name, d.UserAgent, d.Mode, sessions, b2i(d.CanCreate), b2i(d.Trusted), d.CreatedAt,
		nz(d.LastSeenAt), nz(d.ExpiresAt), nz(d.RevokedAt), aiOrNone(d.AI))
	return err
}

func aiOrNone(ai string) string {
	if ai == "" {
		return "none"
	}
	return ai
}

func (s *Store) TouchDevice(id string, ts int64) error {
	_, err := s.db.Exec(`UPDATE devices SET last_seen_at=? WHERE id=?`, ts, id)
	return err
}

// RevokeDevice marks the device revoked and deletes its login sessions.
func (s *Store) RevokeDevice(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE devices SET revoked_at=? WHERE id=?`, now(), id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM auth_sessions WHERE device_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- Login sessions (hashed tokens) ----

type AuthSession struct {
	TokenHash  []byte
	DeviceID   string
	CreatedAt  int64
	LastUsedAt int64
	ExpiresAt  int64
}

func (s *Store) PutAuthSession(a AuthSession) error {
	_, err := s.db.Exec(`INSERT INTO auth_sessions(token_hash, device_id, created_at, last_used_at, expires_at) VALUES(?,?,?,?,?)`,
		a.TokenHash, a.DeviceID, a.CreatedAt, a.LastUsedAt, a.ExpiresAt)
	return err
}

func (s *Store) AuthSession(hash []byte) (AuthSession, error) {
	var a AuthSession
	err := s.db.QueryRow(`SELECT token_hash, device_id, created_at, last_used_at, expires_at FROM auth_sessions WHERE token_hash=?`, hash).
		Scan(&a.TokenHash, &a.DeviceID, &a.CreatedAt, &a.LastUsedAt, &a.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

func (s *Store) TouchAuthSession(hash []byte, ts int64) error {
	_, err := s.db.Exec(`UPDATE auth_sessions SET last_used_at=? WHERE token_hash=?`, ts, hash)
	return err
}

func (s *Store) DeleteAuthSession(hash []byte) error {
	_, err := s.db.Exec(`DELETE FROM auth_sessions WHERE token_hash=?`, hash)
	return err
}

// DeleteAuthSessionsExceptTrusted removes login sessions of non-trusted devices.
// DeleteAuthSessionsExceptTrusted ends every temporary device: its logins
// are deleted and the device is revoked (it would need to pair again, which
// creates a new device). Trusted devices are untouched.
func (s *Store) DeleteAuthSessionsExceptTrusted() error {
	if _, err := s.db.Exec(`DELETE FROM auth_sessions WHERE device_id IN (SELECT id FROM devices WHERE trusted=0)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE devices SET revoked_at=? WHERE trusted=0 AND revoked_at IS NULL`, time.Now().Unix())
	return err
}

// PurgeExpired removes expired login sessions and devices.
func (s *Store) PurgeExpired(ts int64) error {
	if _, err := s.db.Exec(`DELETE FROM auth_sessions WHERE expires_at <= ?`, ts); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE devices SET revoked_at=? WHERE revoked_at IS NULL AND expires_at IS NOT NULL AND expires_at <= ?`, ts, ts)
	return err
}

// ---- AI conversations ----

// LoadConversation returns a stored conversation, or nil if there is none.
func (s *Store) LoadConversation(id string) ([]byte, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM ai_conversations WHERE session_id=?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return []byte(data), err
}

func (s *Store) SaveConversation(id string, data []byte) error {
	_, err := s.db.Exec(`INSERT INTO ai_conversations(session_id, updated_at, data) VALUES(?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET updated_at=excluded.updated_at, data=excluded.data`, id, now(), string(data))
	return err
}

func (s *Store) DeleteConversation(id string) error {
	_, err := s.db.Exec(`DELETE FROM ai_conversations WHERE session_id=?`, id)
	return err
}

// PurgeConversations deletes conversations not updated since before.
func (s *Store) PurgeConversations(before time.Time) error {
	_, err := s.db.Exec(`DELETE FROM ai_conversations WHERE updated_at < ?`, before.Unix())
	return err
}

func (s *Store) ClearConversations() error {
	_, err := s.db.Exec(`DELETE FROM ai_conversations`)
	return err
}

// ---- Audit (metadata only) ----

type AuditEvent struct {
	ID       int64          `json:"id"`
	TS       int64          `json:"ts"`
	Kind     string         `json:"kind"`
	DeviceID string         `json:"deviceId,omitempty"`
	Detail   map[string]any `json:"detail,omitempty"`
}

func (s *Store) Audit(kind, deviceID string, detail map[string]any) {
	b, _ := json.Marshal(detail)
	if detail == nil {
		b = []byte("{}")
	}
	_, _ = s.db.Exec(`INSERT INTO audit_events(ts, kind, device_id, detail) VALUES(?,?,?,?)`, now(), kind, nullable(deviceID), string(b))
}

func (s *Store) AuditEvents(limit int) ([]AuditEvent, error) {
	rows, err := s.db.QueryContext(context.Background(), `SELECT id, ts, kind, COALESCE(device_id,''), detail FROM audit_events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEvent{}
	for rows.Next() {
		var e AuditEvent
		var detail string
		if err := rows.Scan(&e.ID, &e.TS, &e.Kind, &e.DeviceID, &detail); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(detail), &e.Detail)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Seed creates the default workspace and shell profiles on first run.
func (s *Store) Seed(shells []protocol.ProfileInfo) error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM groups`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if err := s.PutGroup(protocol.GroupInfo{ID: NewID(), Name: "Personal", Icon: "person"}); err != nil {
			return err
		}
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM profiles`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		for i, p := range shells {
			if err := s.PutProfile(p, i); err != nil {
				return err
			}
		}
	}
	return nil
}
