// Package delivery is the sidecar-owned durable store for user-directed
// deliveries (proactive messages, cron outputs, persona proposals, handoff
// results) and per-surface/per-instance delivery state.
package delivery

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const (
	// LevelSilent persists a delivery and updates badges only.
	LevelSilent = "silent"
	// LevelAware shows in-app toasts and OS notifications when not claimed elsewhere.
	LevelAware = "aware"
	// LevelImmediate notifies aggressively (OS notification + Telegram when configured).
	LevelImmediate = "immediate"

	SurfaceTelegram = "telegram"
	SurfaceTUI      = "tui"
	SurfaceDesktop  = "desktop"

	StatusPending = "pending"
	StatusSent    = "sent"
	StatusRead    = "read"
	StatusSkipped = "skipped"
	StatusFailed  = "failed"
)

// ErrNotFound is returned when a delivery id is unknown.
var ErrNotFound = errors.New("delivery: not found")

// Delivery is one user-directed message.
type Delivery struct {
	ID        string         `json:"id"`
	Agent     string         `json:"agent"`
	Workspace string         `json:"workspace"`
	Source    string         `json:"source"`
	SessionID string         `json:"sessionId,omitempty"`
	Title     string         `json:"title,omitempty"`
	Body      string         `json:"body"`
	Level     string         `json:"level"`
	Reply     map[string]any `json:"reply,omitempty"`
	DedupeKey string         `json:"dedupeKey,omitempty"`
	Revision  int64          `json:"revision"`
	CreatedAt time.Time      `json:"createdAt"`
	ReadAt    *time.Time     `json:"readAt,omitempty"`
}

// SurfaceState is the aggregate state of one delivery on one surface.
type SurfaceState struct {
	DeliveryID string     `json:"deliveryId"`
	Surface    string     `json:"surface"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason,omitempty"`
	Attempts   int        `json:"attempts"`
	Terminal   bool       `json:"terminal"`
	NotifiedAt *time.Time `json:"notifiedAt,omitempty"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// Ack is a per-instance acknowledgement or notification attempt.
type Ack struct {
	DeliveryID string    `json:"deliveryId"`
	ClientID   string    `json:"clientId"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason,omitempty"`
	At         time.Time `json:"at"`
}

// Claim is a notification claim lease for one delivery on one client.
type Claim struct {
	DeliveryID string    `json:"deliveryId"`
	ClientID   string    `json:"clientId"`
	LeaseUntil time.Time `json:"leaseUntil"`
	State      string    `json:"state"`
	Reason     string    `json:"reason,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// ListFilter selects deliveries for a caller scope.
type ListFilter struct {
	Workspace string
	Agent     string
	After     int64
	Limit     int
}

// Store is the durable delivery database.
type Store struct {
	db *sql.DB
}

// Open opens (and migrates) the delivery store at path.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("delivery: empty database path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("delivery: create dir: %w", err)
	}
	dsn := "file:" + path + "?_busy_timeout=5000"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("delivery: WAL: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the underlying handle for tests.
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS deliveries (
  id TEXT PRIMARY KEY,
  agent TEXT NOT NULL DEFAULT '',
  workspace TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  level TEXT NOT NULL DEFAULT 'aware',
  reply TEXT NOT NULL DEFAULT '{}',
  dedupe_key TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL,
  created_at DATETIME NOT NULL,
  read_at DATETIME
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_deliveries_dedupe ON deliveries(dedupe_key) WHERE dedupe_key <> '';
CREATE INDEX IF NOT EXISTS idx_deliveries_revision ON deliveries(revision);

CREATE TABLE IF NOT EXISTS delivery_surfaces (
  delivery_id TEXT NOT NULL,
  surface TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  reason TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  terminal INTEGER NOT NULL DEFAULT 0,
  notified_at DATETIME,
  updated_at DATETIME NOT NULL,
  PRIMARY KEY (delivery_id, surface)
);

CREATE TABLE IF NOT EXISTS delivery_acks (
  delivery_id TEXT NOT NULL,
  client_id TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  at DATETIME NOT NULL,
  PRIMARY KEY (delivery_id, client_id)
);

CREATE TABLE IF NOT EXISTS delivery_meta (
  key TEXT PRIMARY KEY,
  value INTEGER NOT NULL
);
INSERT OR IGNORE INTO delivery_meta (key, value)
  VALUES ('revision', (SELECT COALESCE(MAX(revision), 0) FROM deliveries));

CREATE TABLE IF NOT EXISTS delivery_claims (
  delivery_id TEXT PRIMARY KEY,
  client_id TEXT NOT NULL,
  lease_until DATETIME NOT NULL,
  state TEXT NOT NULL DEFAULT 'claimed',
  reason TEXT NOT NULL DEFAULT '',
  updated_at DATETIME NOT NULL
);
`)
	return err
}

func newID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("dlv_%d", time.Now().UnixNano())
	}
	return "dlv_" + hex.EncodeToString(buf)
}

// Add inserts a delivery idempotently by DedupeKey. It returns the stored
// delivery (an existing one when the dedupe key matches) and whether it was
// newly created.
func (s *Store) Add(d Delivery) (Delivery, bool, error) {
	if strings.TrimSpace(d.Body) == "" && strings.TrimSpace(d.Title) == "" {
		return Delivery{}, false, errors.New("delivery: body or title is required")
	}
	if d.Level == "" {
		d.Level = LevelAware
	}
	if d.Level != LevelSilent && d.Level != LevelAware && d.Level != LevelImmediate {
		return Delivery{}, false, fmt.Errorf("delivery: invalid level %q", d.Level)
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	} else {
		d.CreatedAt = d.CreatedAt.UTC()
	}
	if d.ID == "" {
		d.ID = newID()
	}
	if d.Reply == nil {
		d.Reply = map[string]any{}
	}
	replyJSON, err := json.Marshal(d.Reply)
	if err != nil {
		return Delivery{}, false, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Delivery{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if d.DedupeKey != "" {
		var existingID string
		err := tx.QueryRow(`SELECT id FROM deliveries WHERE dedupe_key = ?`, d.DedupeKey).Scan(&existingID)
		if err == nil {
			_ = tx.Rollback()
			existing, err := s.Get(existingID)
			return existing, false, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Delivery{}, false, err
		}
	}

	if _, err := tx.Exec(`UPDATE delivery_meta SET value = value + 1 WHERE key = 'revision'`); err != nil {
		return Delivery{}, false, err
	}
	var next int64
	if err := tx.QueryRow(`SELECT value FROM delivery_meta WHERE key = 'revision'`).Scan(&next); err != nil {
		return Delivery{}, false, err
	}
	_, err = tx.Exec(`INSERT INTO deliveries
		(id, agent, workspace, source, session_id, title, body, level, reply, dedupe_key, revision, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Agent, d.Workspace, d.Source, d.SessionID, d.Title, d.Body, d.Level,
		string(replyJSON), d.DedupeKey, next, d.CreatedAt)
	if err != nil {
		return Delivery{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Delivery{}, false, err
	}
	d.Revision = next
	return d, true, nil
}

func scanDelivery(scanner interface{ Scan(...any) error }) (Delivery, error) {
	var d Delivery
	var replyJSON string
	var readAt sql.NullTime
	err := scanner.Scan(&d.ID, &d.Agent, &d.Workspace, &d.Source, &d.SessionID, &d.Title, &d.Body,
		&d.Level, &replyJSON, &d.DedupeKey, &d.Revision, &d.CreatedAt, &readAt)
	if err != nil {
		return Delivery{}, err
	}
	if replyJSON != "" {
		_ = json.Unmarshal([]byte(replyJSON), &d.Reply)
	}
	if readAt.Valid {
		t := readAt.Time
		d.ReadAt = &t
	}
	return d, nil
}

const deliveryColumns = `id, agent, workspace, source, session_id, title, body, level, reply, dedupe_key, revision, created_at, read_at`

// Get returns one delivery with its surface states.
func (s *Store) Get(id string) (Delivery, error) {
	d, err := scanDelivery(s.db.QueryRow(`SELECT `+deliveryColumns+` FROM deliveries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, ErrNotFound
	}
	return d, err
}

// List returns deliveries matching filter ordered by revision, plus the latest revision.
func (s *Store) List(f ListFilter) ([]Delivery, int64, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 100
	}
	query := `SELECT ` + deliveryColumns + ` FROM deliveries WHERE revision > ?`
	args := []any{f.After}
	if f.Workspace != "" {
		query += ` AND workspace = ?`
		args = append(args, f.Workspace)
	}
	if f.Agent != "" {
		query += ` AND agent = ?`
		args = append(args, f.Agent)
	}
	query += ` ORDER BY revision ASC LIMIT ?`
	args = append(args, f.Limit)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rev, err := s.Revision()
	if err != nil {
		return nil, 0, err
	}
	return out, rev, nil
}

// Revision returns the durable delivery revision counter, which stays
// monotonic across pruning.
func (s *Store) Revision() (int64, error) {
	var rev int64
	err := s.db.QueryRow(`SELECT value FROM delivery_meta WHERE key = 'revision'`).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return rev, nil
}

// MarkRead marks a delivery read at the given time.
func (s *Store) MarkRead(id string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := s.db.Exec(`UPDATE deliveries SET read_at = COALESCE(read_at, ?) WHERE id = ?`, at.UTC(), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return s.SetSurface(id, SurfaceTUI, StatusRead, "", false, at)
}

// SetSurface upserts the aggregate surface state for a delivery.
func (s *Store) SetSurface(id, surface, status, reason string, terminal bool, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	terminalInt := 0
	if terminal {
		terminalInt = 1
	}
	_, err := s.db.Exec(`INSERT INTO delivery_surfaces
		(delivery_id, surface, status, reason, attempts, terminal, updated_at)
		VALUES (?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT(delivery_id, surface) DO UPDATE SET
			status = excluded.status,
			reason = excluded.reason,
			attempts = delivery_surfaces.attempts + 1,
			terminal = excluded.terminal,
			updated_at = excluded.updated_at`,
		id, surface, status, reason, terminalInt, at.UTC())
	return err
}

// Surfaces returns all surface states for a delivery.
func (s *Store) Surfaces(id string) ([]SurfaceState, error) {
	rows, err := s.db.Query(`SELECT delivery_id, surface, status, reason, attempts, terminal, notified_at, updated_at
		FROM delivery_surfaces WHERE delivery_id = ? ORDER BY surface`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SurfaceState
	for rows.Next() {
		var st SurfaceState
		var terminal int
		var notified sql.NullTime
		if err := rows.Scan(&st.DeliveryID, &st.Surface, &st.Status, &st.Reason, &st.Attempts, &terminal, &notified, &st.UpdatedAt); err != nil {
			return nil, err
		}
		st.Terminal = terminal != 0
		if notified.Valid {
			t := notified.Time
			st.NotifiedAt = &t
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// RecordAck upserts the per-instance ack row.
func (s *Store) RecordAck(id, clientID, status, reason string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.db.Exec(`INSERT INTO delivery_acks (delivery_id, client_id, status, reason, at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(delivery_id, client_id) DO UPDATE SET
			status = excluded.status, reason = excluded.reason, at = excluded.at`,
		id, clientID, status, reason, at.UTC())
	return err
}

// Acks returns per-instance acks for a delivery.
func (s *Store) Acks(id string) ([]Ack, error) {
	rows, err := s.db.Query(`SELECT delivery_id, client_id, status, reason, at FROM delivery_acks WHERE delivery_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Ack
	for rows.Next() {
		var a Ack
		if err := rows.Scan(&a.DeliveryID, &a.ClientID, &a.Status, &a.Reason, &a.At); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ErrClaimed is returned when another live claim already exists.
var ErrClaimed = errors.New("delivery: already claimed")

// Claim attempts a notification claim for delivery id by clientID until lease.
func (s *Store) Claim(id, clientID string, lease time.Time, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`INSERT INTO delivery_claims (delivery_id, client_id, lease_until, state, updated_at)
		VALUES (?, ?, ?, 'claimed', ?)
		ON CONFLICT(delivery_id) DO UPDATE SET
			client_id = excluded.client_id,
			lease_until = excluded.lease_until,
			state = 'claimed',
			reason = '',
			updated_at = excluded.updated_at
		WHERE (delivery_claims.state = 'claimed' AND delivery_claims.lease_until <= ?)
		   OR delivery_claims.state = 'released'`,
		id, clientID, lease.UTC(), now.UTC(), now.UTC())
	if err != nil {
		return err
	}
	var owner, state string
	if err := tx.QueryRow(`SELECT client_id, state FROM delivery_claims WHERE delivery_id = ?`, id).Scan(&owner, &state); err != nil {
		return err
	}
	if owner != clientID || state != "claimed" {
		return ErrClaimed
	}
	return tx.Commit()
}

// ClaimResult records the result of a claim: "dispatched" keeps it consumed,
// anything else releases it for re-offer.
func (s *Store) ClaimResult(id, clientID, result, reason string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if result == "dispatched" {
		_, err := s.db.Exec(`UPDATE delivery_claims SET state = 'dispatched', reason = ?, updated_at = ?
			WHERE delivery_id = ? AND client_id = ?`, reason, at.UTC(), id, clientID)
		return err
	}
	_, err := s.db.Exec(`UPDATE delivery_claims SET state = 'released', reason = ?, updated_at = ?
		WHERE delivery_id = ? AND client_id = ?`, reason, at.UTC(), id, clientID)
	if err == nil {
		_ = s.RecordAck(id, clientID, result, reason, at)
	}
	return err
}

// ClaimOf returns the current claim for a delivery, if any.
func (s *Store) ClaimOf(id string) (Claim, bool, error) {
	var c Claim
	err := s.db.QueryRow(`SELECT delivery_id, client_id, lease_until, state, reason, updated_at
		FROM delivery_claims WHERE delivery_id = ?`, id).Scan(&c.DeliveryID, &c.ClientID, &c.LeaseUntil, &c.State, &c.Reason, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, false, nil
	}
	if err != nil {
		return Claim{}, false, err
	}
	return c, true, nil
}

// PruneBefore deletes deliveries created before cutoff together with their
// surface states, acks, and claims. The durable revision counter is kept.
func (s *Store) PruneBefore(cutoff time.Time) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(`SELECT id FROM deliveries WHERE created_at < ?`, cutoff.UTC())
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	for _, id := range ids {
		for _, stmt := range []string{
			`DELETE FROM delivery_surfaces WHERE delivery_id = ?`,
			`DELETE FROM delivery_acks WHERE delivery_id = ?`,
			`DELETE FROM delivery_claims WHERE delivery_id = ?`,
			`DELETE FROM deliveries WHERE id = ?`,
		} {
			if _, err := tx.Exec(stmt, id); err != nil {
				return 0, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

// ErrInvalidReply is returned for reply requests that fail validation.
var ErrInvalidReply = errors.New("delivery: invalid reply")

// ReplyRequest asks the sidecar to send a user-authored reply to an agent's
// interactive session.
type ReplyRequest struct {
	DeliveryID     string `json:"id"`
	Text           string `json:"text"`
	IncludeContext bool   `json:"includeContext,omitempty"`
	DeliveryMode   string `json:"delivery,omitempty"`
}
