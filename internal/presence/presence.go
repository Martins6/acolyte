// Package presence is the sidecar-owned registry of connected user-interface
// clients (TUI windows, Desktop windows). It is authoritative across servers
// and locations and expires stale clients with a TTL.
package presence

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// DefaultTTL is how long a client stays present without a heartbeat.
const DefaultTTL = 45 * time.Second

// Client is one connected UI incarnation.
type Client struct {
	ClientID        string         `json:"clientId"`
	InstallID       string         `json:"installId"`
	IncarnationID   string         `json:"incarnationId"`
	Surface         string         `json:"surface"` // tui | desktop
	Server          string         `json:"server,omitempty"`
	Location        string         `json:"location,omitempty"`
	Workspace       string         `json:"workspace,omitempty"`
	Focused         bool           `json:"focused"`
	Hidden          bool           `json:"hidden"`
	Minimized       bool           `json:"minimized"`
	ActiveSessionID string         `json:"activeSessionId,omitempty"`
	Capabilities    map[string]any `json:"capabilities,omitempty"`
	LastSeen        time.Time      `json:"lastSeen"`
}

// Store is the durable presence database.
type Store struct {
	db  *sql.DB
	TTL time.Duration
}

// Open opens and migrates the presence store at path.
func Open(path string, ttl time.Duration) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("presence: empty database path")
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("presence: create dir: %w", err)
	}
	db, err := sql.Open("sqlite3", "file:"+path+"?_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS presence (
		client_id TEXT PRIMARY KEY,
		install_id TEXT NOT NULL DEFAULT '',
		incarnation_id TEXT NOT NULL DEFAULT '',
		surface TEXT NOT NULL DEFAULT '',
		server TEXT NOT NULL DEFAULT '',
		location TEXT NOT NULL DEFAULT '',
		workspace TEXT NOT NULL DEFAULT '',
		focused INTEGER NOT NULL DEFAULT 0,
		hidden INTEGER NOT NULL DEFAULT 0,
		minimized INTEGER NOT NULL DEFAULT 0,
		active_session_id TEXT NOT NULL DEFAULT '',
		capabilities TEXT NOT NULL DEFAULT '{}',
		last_seen DATETIME NOT NULL
	)`); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, TTL: ttl}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the handle for tests.
func (s *Store) DB() *sql.DB { return s.db }

// Register upserts a client presence record.
func (s *Store) Register(c Client, now time.Time) error {
	if strings.TrimSpace(c.ClientID) == "" {
		return errors.New("presence: clientId is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// Never trust a client-supplied LastSeen: the server clock owns TTL.
	c.LastSeen = now.UTC()
	caps := "{}"
	if c.Capabilities != nil {
		if raw, err := json.Marshal(c.Capabilities); err == nil {
			caps = string(raw)
		}
	}
	focused, hidden, mini := boolInt(c.Focused), boolInt(c.Hidden), boolInt(c.Minimized)
	_, err := s.db.Exec(`INSERT INTO presence
		(client_id, install_id, incarnation_id, surface, server, location, workspace,
		 focused, hidden, minimized, active_session_id, capabilities, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(client_id) DO UPDATE SET
			install_id = excluded.install_id,
			incarnation_id = excluded.incarnation_id,
			surface = excluded.surface,
			server = excluded.server,
			location = excluded.location,
			workspace = excluded.workspace,
			focused = excluded.focused,
			hidden = excluded.hidden,
			minimized = excluded.minimized,
			active_session_id = excluded.active_session_id,
			capabilities = excluded.capabilities,
			last_seen = excluded.last_seen`,
		c.ClientID, c.InstallID, c.IncarnationID, c.Surface, c.Server, c.Location, c.Workspace,
		focused, hidden, mini, c.ActiveSessionID, caps, c.LastSeen.UTC())
	return err
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// Heartbeat updates last_seen for an existing client, returning false when it
// is unknown (callers should re-register).
func (s *Store) Heartbeat(clientID string, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := s.db.Exec(`UPDATE presence SET last_seen = ? WHERE client_id = ?`, now.UTC(), clientID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Get returns one client row regardless of TTL.
func (s *Store) Get(clientID string) (Client, bool, error) {
	var c Client
	var focused, hidden, mini int
	var caps string
	err := s.db.QueryRow(`SELECT client_id, install_id, incarnation_id, surface, server, location, workspace,
		focused, hidden, minimized, active_session_id, capabilities, last_seen
		FROM presence WHERE client_id = ?`, clientID).Scan(
		&c.ClientID, &c.InstallID, &c.IncarnationID, &c.Surface, &c.Server, &c.Location, &c.Workspace,
		&focused, &hidden, &mini, &c.ActiveSessionID, &caps, &c.LastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return Client{}, false, nil
	}
	if err != nil {
		return Client{}, false, err
	}
	c.Focused = focused != 0
	c.Hidden = hidden != 0
	c.Minimized = mini != 0
	if caps != "" {
		_ = json.Unmarshal([]byte(caps), &c.Capabilities)
	}
	return c, true, nil
}

// UpdateFields updates visibility fields for an existing client.
func (s *Store) UpdateFields(c Client, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if c.LastSeen.IsZero() {
		c.LastSeen = now
	}
	res, err := s.db.Exec(`UPDATE presence SET focused = ?, hidden = ?, minimized = ?,
		active_session_id = ?, location = ?, workspace = ?, surface = ?, server = ?, last_seen = ?
		WHERE client_id = ?`,
		boolInt(c.Focused), boolInt(c.Hidden), boolInt(c.Minimized), c.ActiveSessionID,
		c.Location, c.Workspace, c.Surface, c.Server, c.LastSeen.UTC(), c.ClientID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Unregister removes a client.
func (s *Store) Unregister(clientID string) error {
	_, err := s.db.Exec(`DELETE FROM presence WHERE client_id = ?`, clientID)
	return err
}

// List returns live clients ordered by surface and client id, pruning stale
// rows at the same time.
func (s *Store) List(now time.Time) ([]Client, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-s.TTL)
	if _, err := s.db.Exec(`DELETE FROM presence WHERE last_seen < ?`, cutoff.UTC()); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT client_id, install_id, incarnation_id, surface, server, location, workspace,
		focused, hidden, minimized, active_session_id, capabilities, last_seen
		FROM presence WHERE last_seen >= ? ORDER BY surface, client_id`, cutoff.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		var c Client
		var focused, hidden, mini int
		var caps string
		if err := rows.Scan(&c.ClientID, &c.InstallID, &c.IncarnationID, &c.Surface, &c.Server, &c.Location,
			&c.Workspace, &focused, &hidden, &mini, &c.ActiveSessionID, &caps, &c.LastSeen); err != nil {
			return nil, err
		}
		c.Focused = focused != 0
		c.Hidden = hidden != 0
		c.Minimized = mini != 0
		if caps != "" {
			_ = json.Unmarshal([]byte(caps), &c.Capabilities)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
