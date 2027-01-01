package orch

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Session maps a conversation/thread key to an OpenCode session.
type Session struct {
	ID                string    `json:"id"`
	Thread            string    `json:"thread"`
	OpenCodeSessionID string    `json:"opencode_session_id"`
	CreatedAt         time.Time `json:"created_at"`
	LastActiveAt      time.Time `json:"last_active_at"`
}

// ErrSessionNotFound means no session matches the thread.
var ErrSessionNotFound = errors.New("orch: session not found")

const sessionColumns = `id, thread, opencode_session_id, created_at, last_active_at`

// GetSessionByThread returns the mapping for a thread.
func (s *Store) GetSessionByThread(thread string) (Session, bool, error) {
	thread = strings.TrimSpace(thread)
	if thread == "" {
		return Session{}, false, fmt.Errorf("orch: session thread is required")
	}
	var session Session
	err := s.db.QueryRow(`SELECT `+sessionColumns+` FROM orch_sessions WHERE thread = ?`, thread).Scan(
		&session.ID, &session.Thread, &session.OpenCodeSessionID, &session.CreatedAt, &session.LastActiveAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("orch: get session %q: %w", thread, err)
	}
	return session, true, nil
}

// GetSessionByOpenCodeID returns a thread mapping for an OpenCode session.
func (s *Store) GetSessionByOpenCodeID(opencodeSessionID string) (Session, bool, error) {
	opencodeSessionID = strings.TrimSpace(opencodeSessionID)
	if opencodeSessionID == "" {
		return Session{}, false, nil
	}
	var session Session
	err := s.db.QueryRow(`SELECT `+sessionColumns+` FROM orch_sessions
		WHERE opencode_session_id = ? ORDER BY last_active_at DESC LIMIT 1`, opencodeSessionID).Scan(
		&session.ID, &session.Thread, &session.OpenCodeSessionID, &session.CreatedAt, &session.LastActiveAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("orch: get session by opencode id %q: %w", opencodeSessionID, err)
	}
	return session, true, nil
}

// GetTelegramSessionByOpenCodeID returns the newest Telegram-thread mapping for
// an OpenCode session, ignoring cron-owned mappings that may shadow it.
func (s *Store) GetTelegramSessionByOpenCodeID(opencodeSessionID string) (Session, bool, error) {
	opencodeSessionID = strings.TrimSpace(opencodeSessionID)
	if opencodeSessionID == "" {
		return Session{}, false, nil
	}
	var session Session
	err := s.db.QueryRow(`SELECT `+sessionColumns+` FROM orch_sessions
		WHERE opencode_session_id = ? AND thread LIKE 'telegram:%'
		ORDER BY last_active_at DESC LIMIT 1`, opencodeSessionID).Scan(
		&session.ID, &session.Thread, &session.OpenCodeSessionID, &session.CreatedAt, &session.LastActiveAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("orch: get telegram session by opencode id %q: %w", opencodeSessionID, err)
	}
	return session, true, nil
}

// ListSessions returns every thread mapping ordered by last activity.
func (s *Store) ListSessions() ([]Session, error) {
	rows, err := s.db.Query(`SELECT ` + sessionColumns + ` FROM orch_sessions
		ORDER BY last_active_at DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("orch: list sessions: %w", err)
	}
	defer rows.Close()

	var sessions []Session
	for rows.Next() {
		var session Session
		if err := rows.Scan(&session.ID, &session.Thread, &session.OpenCodeSessionID,
			&session.CreatedAt, &session.LastActiveAt); err != nil {
			return nil, fmt.Errorf("orch: scan session: %w", err)
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orch: list sessions: %w", err)
	}
	return sessions, nil
}

// LatestSession returns the most recently active session.
func (s *Store) LatestSession() (Session, bool, error) {
	var session Session
	err := s.db.QueryRow(`SELECT `+sessionColumns+` FROM orch_sessions
		ORDER BY last_active_at DESC LIMIT 1`).Scan(
		&session.ID, &session.Thread, &session.OpenCodeSessionID, &session.CreatedAt, &session.LastActiveAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("orch: get latest session: %w", err)
	}
	return session, true, nil
}

// LatestUserSession returns the most recently active non-cron, non-board
// session. Dedicated board/routine sessions are deliberately excluded: they
// are background workers, not the agent's main conversation.
func (s *Store) LatestUserSession() (Session, bool, error) {
	var session Session
	err := s.db.QueryRow(`SELECT `+sessionColumns+` FROM orch_sessions
		WHERE thread NOT LIKE 'cron:%' AND thread NOT LIKE 'heartbeat:%'
		  AND thread NOT LIKE 'board:%'
		ORDER BY last_active_at DESC LIMIT 1`).Scan(
		&session.ID, &session.Thread, &session.OpenCodeSessionID, &session.CreatedAt, &session.LastActiveAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("orch: get latest user session: %w", err)
	}
	return session, true, nil
}

// UpsertSession creates or updates the thread mapping and returns it.
func (s *Store) UpsertSession(thread, opencodeSessionID string, at time.Time) (Session, error) {
	thread = strings.TrimSpace(thread)
	opencodeSessionID = strings.TrimSpace(opencodeSessionID)
	if thread == "" {
		return Session{}, fmt.Errorf("orch: session thread is required")
	}
	if opencodeSessionID == "" {
		return Session{}, fmt.Errorf("orch: opencode session id is required")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}

	id := newID()
	_, err := s.db.Exec(`INSERT INTO orch_sessions
		(id, thread, opencode_session_id, created_at, last_active_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(thread) DO UPDATE SET
			opencode_session_id = excluded.opencode_session_id,
			last_active_at = excluded.last_active_at`,
		id, thread, opencodeSessionID, at, at,
	)
	if err != nil {
		return Session{}, fmt.Errorf("orch: upsert session %q: %w", thread, err)
	}

	session, ok, err := s.GetSessionByThread(thread)
	if err != nil {
		return Session{}, err
	}
	if !ok {
		return Session{}, ErrSessionNotFound
	}
	return session, nil
}

// UpsertCronSessionIfPending maps thread to opencodeSessionID only while the
// cron job's pending marker still equals generation. It reports whether the
// mapping was written, so stale recovery cannot overwrite a newer run's session.
func (s *Store) UpsertCronSessionIfPending(jobID, generation, thread, opencodeSessionID string, at time.Time) (bool, error) {
	jobID = strings.TrimSpace(jobID)
	generation = strings.TrimSpace(generation)
	thread = strings.TrimSpace(thread)
	opencodeSessionID = strings.TrimSpace(opencodeSessionID)
	if jobID == "" {
		return false, fmt.Errorf("orch: cron job id is required")
	}
	if generation == "" {
		return false, fmt.Errorf("orch: cron pending generation is required")
	}
	if thread == "" {
		return false, fmt.Errorf("orch: session thread is required")
	}
	if opencodeSessionID == "" {
		return false, fmt.Errorf("orch: opencode session id is required")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}

	id := newID()
	result, err := s.db.Exec(`INSERT INTO orch_sessions
		(id, thread, opencode_session_id, created_at, last_active_at)
		SELECT ?, ?, ?, ?, ?
		WHERE EXISTS (
			SELECT 1 FROM orch_cron_jobs WHERE id = ? AND pending_marker_id = ?
		)
		ON CONFLICT(thread) DO UPDATE SET
			opencode_session_id = excluded.opencode_session_id,
			last_active_at = excluded.last_active_at`,
		id, thread, opencodeSessionID, at, at, jobID, generation,
	)
	if err != nil {
		return false, fmt.Errorf("orch: conditional session upsert %q: %w", thread, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("orch: conditional session upsert %q: %w", thread, err)
	}
	return affected > 0, nil
}

// DeleteSession removes the thread mapping. It reports whether a mapping existed.
func (s *Store) DeleteSession(thread string) (bool, error) {
	thread = strings.TrimSpace(thread)
	if thread == "" {
		return false, fmt.Errorf("orch: session thread is required")
	}
	result, err := s.db.Exec(`DELETE FROM orch_sessions WHERE thread = ?`, thread)
	if err != nil {
		return false, fmt.Errorf("orch: delete session %q: %w", thread, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("orch: delete session %q: %w", thread, err)
	}
	return affected > 0, nil
}

// TouchSession updates last_active_at for an existing thread.
func (s *Store) TouchSession(thread string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	result, err := s.db.Exec(`UPDATE orch_sessions SET last_active_at = ? WHERE thread = ?`, at, strings.TrimSpace(thread))
	if err != nil {
		return fmt.Errorf("orch: touch session %q: %w", thread, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("orch: touch session %q: %w", thread, err)
	}
	if affected == 0 {
		return ErrSessionNotFound
	}
	return nil
}
