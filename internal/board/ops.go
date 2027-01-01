package board

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/martins6/acolyte/internal/envelope"
)

// CreatePost creates a board conversation and its opening post atomically.
func (s *Store) CreatePost(ctx context.Context, actor Actor, in CreatePostInput) (Post, Entry, error) {
	if err := actor.Validate(); err != nil {
		return Post{}, Entry{}, err
	}
	text := strings.TrimSpace(in.Text)
	if err := validateEntryPayload(text, in.Files); err != nil {
		return Post{}, Entry{}, err
	}
	tags, err := normalizeTags(in.Tags)
	if err != nil {
		return Post{}, Entry{}, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = deriveTitle(text)
	} else if len([]rune(title)) > MaxExplicitTitleRunes {
		return Post{}, Entry{}, fmt.Errorf("%w: title is longer than %d characters", ErrInvalid, MaxExplicitTitleRunes)
	}

	participants := make([]Actor, 0, len(in.With)+2)
	seen := make(map[string]struct{}, len(in.With)+2)
	add := func(actor Actor) {
		if _, ok := seen[actor.String()]; ok {
			return
		}
		seen[actor.String()] = struct{}{}
		participants = append(participants, actor)
	}
	add(actor)
	add(UserActor())
	for _, raw := range in.With {
		name := strings.TrimSpace(raw)
		if name == "" || name == UserActorID {
			continue
		}
		add(AgentActor(name))
	}

	now := s.now()
	post := Post{
		ID:           newID(PostIDPrefix),
		Title:        title,
		CreatedBy:    actor,
		CreatedAt:    now,
		UpdatedAt:    now,
		Tags:         tags,
		Participants: participants,
	}
	entry := Entry{
		ID:         newID(EntryIDPrefix),
		EnvelopeID: envelope.NewID(),
		PostID:     post.ID,
		Seq:        0,
		Kind:       EntryPost,
		Author:     actor,
		Text:       text,
		CreatedAt:  now,
		Files:      in.Files,
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Post{}, Entry{}, fmt.Errorf("board: begin create post: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO brd_posts (id, title, created_by_kind, created_by_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		post.ID, post.Title, string(actor.Kind), actor.ID, post.CreatedAt, post.UpdatedAt,
	); err != nil {
		return Post{}, Entry{}, fmt.Errorf("board: insert post: %w", err)
	}
	if err := insertEntry(ctx, tx, entry); err != nil {
		return Post{}, Entry{}, err
	}
	for _, participant := range participants {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO brd_participants
			 (post_id, kind, id, added_at, added_by_kind, added_by_id)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			post.ID, string(participant.Kind), participant.ID, now, string(actor.Kind), actor.ID,
		); err != nil {
			return Post{}, Entry{}, fmt.Errorf("board: insert participant: %w", err)
		}
	}
	for _, tag := range tags {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO brd_tags (post_id, tag) VALUES (?, ?)`, post.ID, tag,
		); err != nil {
			return Post{}, Entry{}, fmt.Errorf("board: insert tag: %w", err)
		}
	}
	if actor.IsAgent() {
		if in.NoInbox {
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO brd_mutes (agent_id, post_id, created_at) VALUES (?, ?, ?)`,
				actor.ID, post.ID, now,
			); err != nil {
				return Post{}, Entry{}, fmt.Errorf("board: mute creator: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO brd_subscriptions (agent_id, post_id, aware, created_at)
				 VALUES (?, ?, 1, ?)
				 ON CONFLICT(agent_id, post_id) DO UPDATE SET aware = 1`,
				actor.ID, post.ID, now,
			); err != nil {
				return Post{}, Entry{}, fmt.Errorf("board: subscribe creator: %w", err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return Post{}, Entry{}, fmt.Errorf("board: commit create post: %w", err)
	}
	return post, entry, nil
}

// AppendMessage adds an ordered message to a post.
func (s *Store) AppendMessage(ctx context.Context, actor Actor, postRef string, in AppendMessageInput) (Entry, error) {
	if err := actor.Validate(); err != nil {
		return Entry{}, err
	}
	text := strings.TrimSpace(in.Text)
	if err := validateEntryPayload(text, in.Files); err != nil {
		return Entry{}, err
	}
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return Entry{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, fmt.Errorf("board: begin append message: %w", err)
	}
	defer tx.Rollback()

	if err := s.requireParticipant(ctx, tx, post.ID, actor); err != nil {
		return Entry{}, err
	}

	replyTo := strings.TrimSpace(in.ReplyToID)
	if replyTo != "" {
		target, err := resolveEntryTx(ctx, tx, post.ID, replyTo)
		if err != nil {
			return Entry{}, err
		}
		replyTo = target.ID
	}

	var maxSeq int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM brd_entries WHERE post_id = ?`, post.ID,
	).Scan(&maxSeq); err != nil {
		return Entry{}, fmt.Errorf("board: read message seq: %w", err)
	}

	now := s.now()
	entry := Entry{
		ID:         newID(EntryIDPrefix),
		EnvelopeID: envelope.NewID(),
		PostID:     post.ID,
		Seq:        maxSeq + 1,
		Kind:       EntryMessage,
		Author:     actor,
		Text:       text,
		ReplyToID:  replyTo,
		CreatedAt:  now,
		Files:      in.Files,
	}
	if err := insertEntry(ctx, tx, entry); err != nil {
		return Entry{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE brd_posts SET updated_at = ? WHERE id = ?`, now, post.ID,
	); err != nil {
		return Entry{}, fmt.Errorf("board: touch post: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Entry{}, fmt.Errorf("board: commit append message: %w", err)
	}
	return entry, nil
}

func insertEntry(ctx context.Context, q queryer, entry Entry) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO brd_entries
		 (id, envelope_id, post_id, seq, kind, author_kind, author_id, text, reply_to_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ID, entry.EnvelopeID, entry.PostID, entry.Seq, string(entry.Kind),
		string(entry.Author.Kind), entry.Author.ID, entry.Text, entry.ReplyToID, entry.CreatedAt,
	); err != nil {
		return fmt.Errorf("board: insert entry: %w", err)
	}
	for i, file := range entry.Files {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO brd_files
			 (entry_id, seq, name, path, mode, source_path, size, sha256)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			entry.ID, i, file.Name, file.Path, string(file.Mode), file.SourcePath, file.Size, file.SHA256,
		); err != nil {
			return fmt.Errorf("board: insert file: %w", err)
		}
	}
	return nil
}

func resolveEntryTx(ctx context.Context, q queryer, postID, ref string) (Entry, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Entry{}, fmt.Errorf("%w: empty entry reference", ErrInvalid)
	}
	if strings.HasPrefix(ref, "#") {
		seq, err := strconv.Atoi(strings.TrimPrefix(ref, "#"))
		if err != nil || seq < 0 {
			return Entry{}, fmt.Errorf("%w: invalid entry reference %q", ErrInvalid, ref)
		}
		return getEntryBySeqTx(ctx, q, postID, seq)
	}
	entry, err := getEntryTx(ctx, q, postID, ref)
	if err == nil {
		return entry, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Entry{}, err
	}
	rows, err := q.QueryContext(ctx,
		`SELECT id FROM brd_entries WHERE post_id = ? AND id LIKE ? ESCAPE '\' ORDER BY id LIMIT 5`,
		postID, escapeLike(ref)+"%")
	if err != nil {
		return Entry{}, fmt.Errorf("board: resolve entry %q: %w", ref, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return Entry{}, fmt.Errorf("board: resolve entry %q: %w", ref, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return Entry{}, err
	}
	switch len(ids) {
	case 0:
		return Entry{}, fmt.Errorf("%w: entry %q", ErrNotFound, ref)
	case 1:
		return getEntryTx(ctx, q, postID, ids[0])
	default:
		return Entry{}, fmt.Errorf("%w: entry prefix %q matches %d entries", ErrAmbiguous, ref, len(ids))
	}
}

func getEntryTx(ctx context.Context, q queryer, postID, id string) (Entry, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, envelope_id, post_id, seq, kind, author_kind, author_id, text, reply_to_id, created_at
		 FROM brd_entries WHERE post_id = ? AND id = ?`, postID, id)
	entry, err := scanEntry(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, fmt.Errorf("%w: entry %q", ErrNotFound, id)
	}
	if err != nil {
		return Entry{}, fmt.Errorf("board: load entry %q: %w", id, err)
	}
	return entry, nil
}

func getEntryBySeqTx(ctx context.Context, q queryer, postID string, seq int) (Entry, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, envelope_id, post_id, seq, kind, author_kind, author_id, text, reply_to_id, created_at
		 FROM brd_entries WHERE post_id = ? AND seq = ?`, postID, seq)
	entry, err := scanEntry(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, fmt.Errorf("%w: entry #%d", ErrNotFound, seq)
	}
	if err != nil {
		return Entry{}, fmt.Errorf("board: load entry #%d: %w", seq, err)
	}
	return entry, nil
}

// Show returns a post, its entries, and the actor's state.
func (s *Store) Show(ctx context.Context, actor Actor, ref string) (PostView, error) {
	post, err := s.ResolvePost(ctx, ref)
	if err != nil {
		return PostView{}, err
	}
	if err := s.requireParticipant(ctx, s.db, post.ID, actor); err != nil {
		return PostView{}, err
	}
	entries, err := s.loadEntries(ctx, s.db, post.ID)
	if err != nil {
		return PostView{}, err
	}
	unread, err := s.unreadCount(ctx, s.db, post.ID, actor)
	if err != nil {
		return PostView{}, err
	}
	view := PostView{Post: post, Entries: entries, Unread: unread}
	if actor.IsAgent() {
		sub, ok, err := s.subscriptionFor(ctx, s.db, actor.ID, post.ID)
		if err != nil {
			return PostView{}, err
		}
		muted, err := s.muted(ctx, s.db, actor.ID, post.ID)
		if err != nil {
			return PostView{}, err
		}
		view.Subscribed = ok && !muted
		view.Aware = view.Subscribed && sub.Aware
	}
	return view, nil
}

// Invite adds agents to a post and returns the newly added names.
func (s *Store) Invite(ctx context.Context, actor Actor, postRef string, agents []string) ([]string, error) {
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("board: begin invite: %w", err)
	}
	defer tx.Rollback()
	if err := s.requireParticipant(ctx, tx, post.ID, actor); err != nil {
		return nil, err
	}

	now := s.now()
	var added []string
	for _, raw := range agents {
		name := strings.TrimSpace(raw)
		if name == "" || name == UserActorID {
			continue
		}
		result, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO brd_participants
			 (post_id, kind, id, added_at, added_by_kind, added_by_id)
			 VALUES (?, 'agent', ?, ?, ?, ?)`,
			post.ID, name, now, string(actor.Kind), actor.ID,
		)
		if err != nil {
			return nil, fmt.Errorf("board: invite %q: %w", name, err)
		}
		if count, err := result.RowsAffected(); err == nil && count > 0 {
			added = append(added, name)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("board: commit invite: %w", err)
	}
	return added, nil
}

// Leave removes an agent from a post. The user cannot leave.
func (s *Store) Leave(ctx context.Context, actor Actor, postRef string) error {
	if actor.IsUser() {
		return fmt.Errorf("%w: the user is always a participant", ErrInvalid)
	}
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("board: begin leave: %w", err)
	}
	defer tx.Rollback()
	if err := s.requireParticipant(ctx, tx, post.ID, actor); err != nil {
		return err
	}
	for _, statement := range []string{
		`DELETE FROM brd_inbox WHERE agent_id = ? AND post_id = ?`,
		`DELETE FROM brd_subscriptions WHERE agent_id = ? AND post_id = ?`,
		`DELETE FROM brd_mutes WHERE agent_id = ? AND post_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, actor.ID, post.ID); err != nil {
			return fmt.Errorf("board: clear participant state: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM brd_reads WHERE post_id = ? AND kind = 'agent' AND id = ?`,
		post.ID, actor.ID,
	); err != nil {
		return fmt.Errorf("board: clear read state: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM brd_participants WHERE post_id = ? AND kind = 'agent' AND id = ?`,
		post.ID, actor.ID,
	); err != nil {
		return fmt.Errorf("board: leave post: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("board: commit leave: %w", err)
	}
	return nil
}

// AddTags adds tags to a post and returns the full tag list.
func (s *Store) AddTags(ctx context.Context, actor Actor, postRef string, tags []string) ([]string, error) {
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return nil, err
	}
	add, err := normalizeTags(tags)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("board: begin add tags: %w", err)
	}
	defer tx.Rollback()
	if err := s.requireParticipant(ctx, tx, post.ID, actor); err != nil {
		return nil, err
	}
	current, err := s.loadTags(ctx, tx, post.ID)
	if err != nil {
		return nil, err
	}
	merged := append([]string{}, current...)
	seen := make(map[string]struct{}, len(merged))
	for _, tag := range merged {
		seen[tag] = struct{}{}
	}
	for _, tag := range add {
		if _, ok := seen[tag]; ok {
			continue
		}
		merged = append(merged, tag)
		seen[tag] = struct{}{}
	}
	if len(merged) > MaxTagsPerPost {
		return nil, fmt.Errorf("%w: at most %d tags per post", ErrInvalid, MaxTagsPerPost)
	}
	for _, tag := range add {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO brd_tags (post_id, tag) VALUES (?, ?)`, post.ID, tag,
		); err != nil {
			return nil, fmt.Errorf("board: add tag: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("board: commit add tags: %w", err)
	}
	return merged, nil
}

// RemoveTags removes tags from a post and returns the remaining tags.
func (s *Store) RemoveTags(ctx context.Context, actor Actor, postRef string, tags []string) ([]string, error) {
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return nil, err
	}
	remove, err := normalizeTags(tags)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("board: begin remove tags: %w", err)
	}
	defer tx.Rollback()
	if err := s.requireParticipant(ctx, tx, post.ID, actor); err != nil {
		return nil, err
	}
	for _, tag := range remove {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM brd_tags WHERE post_id = ? AND tag = ?`, post.ID, tag,
		); err != nil {
			return nil, fmt.Errorf("board: remove tag: %w", err)
		}
	}
	remaining, err := s.loadTags(ctx, tx, post.ID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("board: commit remove tags: %w", err)
	}
	return remaining, nil
}

// MarkRead records the highest entry seq the actor has seen.
func (s *Store) MarkRead(ctx context.Context, actor Actor, postRef string, seq int) error {
	if seq < 0 {
		return fmt.Errorf("%w: seq must be >= 0", ErrInvalid)
	}
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return err
	}
	if err := s.requireParticipant(ctx, s.db, post.ID, actor); err != nil {
		return err
	}
	var maxSeq int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM brd_entries WHERE post_id = ?`, post.ID,
	).Scan(&maxSeq); err != nil {
		return fmt.Errorf("board: read max seq: %w", err)
	}
	if seq > maxSeq {
		seq = maxSeq
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO brd_reads (post_id, kind, id, last_read_seq)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(post_id, kind, id)
		 DO UPDATE SET last_read_seq = MAX(last_read_seq, excluded.last_read_seq)`,
		post.ID, string(actor.Kind), actor.ID, seq,
	); err != nil {
		return fmt.Errorf("board: mark read: %w", err)
	}
	return nil
}

// Subscribe opts an agent into a post's board inbox.
func (s *Store) Subscribe(ctx context.Context, actor Actor, postRef string, aware bool) error {
	if !actor.IsAgent() {
		return fmt.Errorf("%w: only agents subscribe", ErrInvalid)
	}
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return err
	}
	if err := s.requireParticipant(ctx, s.db, post.ID, actor); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("board: begin subscribe: %w", err)
	}
	defer tx.Rollback()
	if err := upsertSubscription(ctx, tx, actor.ID, post.ID, aware, s.now()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM brd_mutes WHERE agent_id = ? AND post_id = ?`, actor.ID, post.ID,
	); err != nil {
		return fmt.Errorf("board: clear mute: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("board: commit subscribe: %w", err)
	}
	return nil
}

// SubscribeAll opts an agent into every post it is invited to.
func (s *Store) SubscribeAll(ctx context.Context, actor Actor, aware bool) error {
	if !actor.IsAgent() {
		return fmt.Errorf("%w: only agents subscribe", ErrInvalid)
	}
	if err := upsertSubscription(ctx, s.db, actor.ID, "", aware, s.now()); err != nil {
		return err
	}
	return nil
}

// Unsubscribe removes a post subscription and mutes the post.
func (s *Store) Unsubscribe(ctx context.Context, actor Actor, postRef string) error {
	if !actor.IsAgent() {
		return fmt.Errorf("%w: only agents subscribe", ErrInvalid)
	}
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return err
	}
	if err := s.requireParticipant(ctx, s.db, post.ID, actor); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("board: begin unsubscribe: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM brd_subscriptions WHERE agent_id = ? AND post_id = ?`, actor.ID, post.ID,
	); err != nil {
		return fmt.Errorf("board: delete subscription: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO brd_mutes (agent_id, post_id, created_at) VALUES (?, ?, ?)`,
		actor.ID, post.ID, s.now(),
	); err != nil {
		return fmt.Errorf("board: mute post: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("board: commit unsubscribe: %w", err)
	}
	return nil
}

// UnsubscribeAll removes every subscription for an agent. Mutes are kept.
func (s *Store) UnsubscribeAll(ctx context.Context, actor Actor) error {
	if !actor.IsAgent() {
		return fmt.Errorf("%w: only agents subscribe", ErrInvalid)
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM brd_subscriptions WHERE agent_id = ?`, actor.ID,
	); err != nil {
		return fmt.Errorf("board: drop subscriptions: %w", err)
	}
	return nil
}

// Mute turns off board pings for one post.
func (s *Store) Mute(ctx context.Context, actor Actor, postRef string) error {
	if !actor.IsAgent() {
		return fmt.Errorf("%w: only agents can mute a post", ErrInvalid)
	}
	post, err := s.ResolvePost(ctx, postRef)
	if err != nil {
		return err
	}
	if err := s.requireParticipant(ctx, s.db, post.ID, actor); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("board: begin mute: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM brd_subscriptions WHERE agent_id = ? AND post_id = ?`, actor.ID, post.ID,
	); err != nil {
		return fmt.Errorf("board: delete subscription: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO brd_mutes (agent_id, post_id, created_at) VALUES (?, ?, ?)`,
		actor.ID, post.ID, s.now(),
	); err != nil {
		return fmt.Errorf("board: mute post: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("board: commit mute: %w", err)
	}
	return nil
}

// BindSession confines a session's board tools to one post until ttl elapses.
// Promotion uses it so board text cannot direct the main session to another
// post while the promoted turn runs.
func (s *Store) BindSession(ctx context.Context, agentID, sessionID, postID string, ttl time.Duration) error {
	agentID = strings.TrimSpace(agentID)
	sessionID = strings.TrimSpace(sessionID)
	postID = strings.TrimSpace(postID)
	if agentID == "" || sessionID == "" || postID == "" {
		return fmt.Errorf("%w: agent, session, and post are required", ErrInvalid)
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return s.bindSessionAt(ctx, agentID, sessionID, postID, s.now(), ttl)
}

func (s *Store) bindSessionAt(ctx context.Context, agentID, sessionID, postID string, now time.Time, ttl time.Duration) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO brd_session_bindings (session_id, agent_id, post_id, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET agent_id = excluded.agent_id,
		   post_id = excluded.post_id, created_at = excluded.created_at, expires_at = excluded.expires_at`,
		sessionID, agentID, postID, now, now.Add(ttl),
	); err != nil {
		return fmt.Errorf("board: bind session: %w", err)
	}
	return nil
}

// SessionBinding returns the post a session is currently confined to.
func (s *Store) SessionBinding(ctx context.Context, agentID, sessionID string) (string, bool, error) {
	agentID = strings.TrimSpace(agentID)
	sessionID = strings.TrimSpace(sessionID)
	if agentID == "" || sessionID == "" {
		return "", false, nil
	}
	var postID string
	err := s.db.QueryRowContext(ctx,
		`SELECT post_id FROM brd_session_bindings
		 WHERE session_id = ? AND agent_id = ? AND expires_at > ?`,
		sessionID, agentID, s.now(),
	).Scan(&postID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("board: session binding: %w", err)
	}
	return postID, true, nil
}

// ClearSessionBinding removes a session binding once its turn is over.
func (s *Store) ClearSessionBinding(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM brd_session_bindings WHERE session_id = ?`, sessionID,
	); err != nil {
		return fmt.Errorf("board: clear session binding: %w", err)
	}
	return nil
}

// Enqueue inserts one board inbox row per subscribed participant and returns them.
func (s *Store) Enqueue(ctx context.Context, entry Entry) ([]Delivery, error) {
	if strings.TrimSpace(entry.PostID) == "" || strings.TrimSpace(entry.ID) == "" {
		return nil, fmt.Errorf("%w: post and entry ids are required", ErrInvalid)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT p.id,
		        (SELECT s.aware FROM brd_subscriptions s WHERE s.agent_id = p.id AND s.post_id = ?),
		        (SELECT s.aware FROM brd_subscriptions s WHERE s.agent_id = p.id AND s.post_id = '')
		 FROM brd_participants p
		 WHERE p.post_id = ?
		   AND p.kind = 'agent'
		   AND (? <> 'agent' OR p.id <> ?)
		   AND NOT EXISTS (SELECT 1 FROM brd_mutes m WHERE m.agent_id = p.id AND m.post_id = ?)
		 ORDER BY p.id`,
		entry.PostID, entry.PostID, string(entry.Author.Kind), entry.Author.ID, entry.PostID)
	if err != nil {
		return nil, fmt.Errorf("board: resolve recipients: %w", err)
	}
	defer rows.Close()

	var deliveries []Delivery
	for rows.Next() {
		var agentID string
		var postAware, allAware sql.NullInt64
		if err := rows.Scan(&agentID, &postAware, &allAware); err != nil {
			return nil, fmt.Errorf("board: resolve recipients: %w", err)
		}
		aware := int64(0)
		subscribed := false
		if postAware.Valid {
			aware, subscribed = postAware.Int64, true
		} else if allAware.Valid {
			aware, subscribed = allAware.Int64, true
		}
		if !subscribed {
			continue
		}
		deliveries = append(deliveries, Delivery{
			AgentID: agentID,
			Aware:   aware != 0,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("board: begin enqueue: %w", err)
	}
	defer tx.Rollback()
	now := s.now()
	for _, delivery := range deliveries {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO brd_inbox
			 (agent_id, entry_id, post_id, created_at, mode, aware)
			 VALUES (?, ?, ?, ?, 'manual', ?)`,
			delivery.AgentID, entry.ID, entry.PostID, now, boolInt(delivery.Aware),
		); err != nil {
			return nil, fmt.Errorf("board: enqueue inbox: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("board: commit enqueue: %w", err)
	}
	return deliveries, nil
}

// StalePromotion returns the oldest stale promotion claim for an agent+post.
func (s *Store) StalePromotion(ctx context.Context, agentID, postID string, staleAfter time.Duration) (entryIDs []string, staleToken, sessionID, marker string, err error) {
	if staleAfter <= 0 {
		staleAfter = 10 * time.Minute
	}
	cutoff := s.now().Add(-staleAfter)
	err = s.db.QueryRowContext(ctx,
		`SELECT promotion_token FROM brd_inbox
		 WHERE agent_id = ? AND post_id = ? AND read_at IS NULL
		   AND promotion_claimed_at IS NOT NULL AND promotion_claimed_at < ?
		   AND promotion_token <> ''
		 ORDER BY promotion_claimed_at LIMIT 1`,
		agentID, postID, cutoff,
	).Scan(&staleToken)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", "", "", nil
	}
	if err != nil {
		return nil, "", "", "", fmt.Errorf("board: stale promotion: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT entry_id, promotion_session_id, promotion_marker FROM brd_inbox
		 WHERE agent_id = ? AND post_id = ? AND promotion_token = ? AND read_at IS NULL
		 ORDER BY created_at, entry_id`,
		agentID, postID, staleToken)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("board: stale promotion: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var entryID, rowSession, rowMarker string
		if err := rows.Scan(&entryID, &rowSession, &rowMarker); err != nil {
			return nil, "", "", "", fmt.Errorf("board: stale promotion: %w", err)
		}
		entryIDs = append(entryIDs, entryID)
		if sessionID == "" {
			sessionID = rowSession
		}
		if marker == "" {
			marker = rowMarker
		}
	}
	return entryIDs, staleToken, sessionID, marker, rows.Err()
}

// ReclaimPromotion releases a promotion claim only if the rows still carry the
// stale token, so a concurrent newer claim cannot be cleared.
func (s *Store) ReclaimPromotion(ctx context.Context, agentID string, entryIDs []string, token string) error {
	token = strings.TrimSpace(token)
	if len(entryIDs) == 0 || token == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("board: begin promotion reclaim: %w", err)
	}
	defer tx.Rollback()
	for _, entryID := range entryIDs {
		if _, err := tx.ExecContext(ctx,
			`UPDATE brd_inbox
			 SET promotion_claimed_at = NULL, promotion_token = '', promotion_marker = '',
			     promotion_session_id = ''
			 WHERE agent_id = ? AND entry_id = ? AND promotion_token = ? AND read_at IS NULL`,
			agentID, entryID, token,
		); err != nil {
			return fmt.Errorf("board: reclaim promotion: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("board: commit promotion reclaim: %w", err)
	}
	return nil
}

// ClaimPromotion atomically claims the unread pings for a post.
func (s *Store) ClaimPromotion(ctx context.Context, agentID, postID, token, marker string) ([]string, error) {
	token = strings.TrimSpace(token)
	marker = strings.TrimSpace(marker)
	if token == "" || marker == "" {
		return nil, fmt.Errorf("%w: promotion token and marker are required", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("board: begin promotion claim: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx,
		`SELECT i.entry_id FROM brd_inbox i
		 WHERE i.agent_id = ? AND i.post_id = ? AND i.read_at IS NULL
		   AND i.promotion_claimed_at IS NULL
		   AND EXISTS (SELECT 1 FROM brd_participants p
		               WHERE p.post_id = i.post_id AND p.kind = 'agent' AND p.id = i.agent_id)
		 ORDER BY i.created_at, i.entry_id`,
		agentID, postID)
	if err != nil {
		return nil, fmt.Errorf("board: claim promotion: %w", err)
	}
	var candidates []string
	for rows.Next() {
		var entryID string
		if err := rows.Scan(&entryID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("board: claim promotion: %w", err)
		}
		candidates = append(candidates, entryID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	now := s.now()
	var claimed []string
	for _, entryID := range candidates {
		result, err := tx.ExecContext(ctx,
			`UPDATE brd_inbox
			 SET promotion_claimed_at = ?, promotion_token = ?, promotion_marker = '',
			     promotion_session_id = ''
			 WHERE agent_id = ? AND entry_id = ? AND read_at IS NULL
			   AND promotion_claimed_at IS NULL`,
			now, token, agentID, entryID,
		)
		if err != nil {
			return nil, fmt.Errorf("board: claim promotion: %w", err)
		}
		if rows, err := result.RowsAffected(); err == nil && rows > 0 {
			claimed = append(claimed, entryID)
		}
	}
	if len(claimed) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE brd_inbox SET promotion_marker = ?
		 WHERE agent_id = ? AND promotion_token = ? AND read_at IS NULL`,
		marker, agentID, token,
	); err != nil {
		return nil, fmt.Errorf("board: set promotion marker: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("board: commit promotion claim: %w", err)
	}
	return claimed, nil
}

// MarkPromotionSession records the target session before the promoted turn is
// admitted.
func (s *Store) MarkPromotionSession(ctx context.Context, agentID, token, sessionID string) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE brd_inbox SET promotion_session_id = ?, promotion_claimed_at = ?
		 WHERE agent_id = ? AND promotion_token = ? AND read_at IS NULL`,
		sessionID, s.now(), agentID, token,
	)
	if err != nil {
		return fmt.Errorf("board: mark promotion session: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("board: mark promotion session: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("%w: promotion claim %s was reclaimed", ErrClaimLost, token)
	}
	return nil
}

// MarkInboxPromoted marks exactly the promoted entries read and records their
// session; pings queued after the snapshot stay unread.
func (s *Store) MarkInboxPromoted(ctx context.Context, agentID string, entryIDs []string, sessionID string) error {
	if len(entryIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("board: begin promotion complete: %w", err)
	}
	defer tx.Rollback()
	now := s.now()
	for _, entryID := range entryIDs {
		if _, err := tx.ExecContext(ctx,
			`UPDATE brd_inbox
			 SET read_at = ?, promotion_session_id = ?, promotion_claimed_at = NULL,
			     promotion_token = ''
			 WHERE agent_id = ? AND entry_id = ? AND read_at IS NULL`,
			now, sessionID, agentID, entryID,
		); err != nil {
			return fmt.Errorf("board: mark promotion complete: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("board: commit promotion complete: %w", err)
	}
	return nil
}

// MarkInboxRead marks every ping for an agent+post as read.
func (s *Store) MarkInboxRead(ctx context.Context, agentID, postID string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE brd_inbox SET read_at = ?
		 WHERE agent_id = ? AND post_id = ? AND read_at IS NULL`,
		s.now(), strings.TrimSpace(agentID), strings.TrimSpace(postID),
	); err != nil {
		return fmt.Errorf("board: mark inbox read: %w", err)
	}
	return nil
}

func upsertSubscription(ctx context.Context, q queryer, agentID, postID string, aware bool, now time.Time) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO brd_subscriptions (agent_id, post_id, aware, created_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(agent_id, post_id) DO UPDATE SET aware = excluded.aware`,
		agentID, postID, boolInt(aware), now,
	); err != nil {
		return fmt.Errorf("board: upsert subscription: %w", err)
	}
	return nil
}
