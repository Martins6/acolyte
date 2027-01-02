package orch

import (
	"testing"
	"time"
)

func TestGetTelegramSessionByOpenCodeID(t *testing.T) {
	store := migrateTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := store.UpsertSession("telegram:10", "ses_x", now); err != nil {
		t.Fatalf("UpsertSession(telegram) error: %v", err)
	}
	if _, err := store.UpsertSession("cron:job", "ses_x", now.Add(time.Minute)); err != nil {
		t.Fatalf("UpsertSession(cron) error: %v", err)
	}

	newest, ok, err := store.GetSessionByOpenCodeID("ses_x")
	if err != nil || !ok || newest.Thread != "cron:job" {
		t.Fatalf("newest mapping = %+v, %v, %v; want cron:job", newest, ok, err)
	}
	telegram, ok, err := store.GetTelegramSessionByOpenCodeID("ses_x")
	if err != nil || !ok || telegram.Thread != "telegram:10" {
		t.Errorf("telegram mapping = %+v, %v, %v; want telegram:10", telegram, ok, err)
	}
}

func TestSessionClassAssignmentAndBackfill(t *testing.T) {
	store := migrateTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	cases := map[string]string{
		"telegram:42":     "headless",
		"cron:job":        "headless",
		"persona:dream":   "headless",
		"handoff:abc":     "headless",
		"inbox:valet":     "headless",
		"promote:valet":   "headless",
		"board:post":      "headless",
		"cli:valet":       "headless",
		"tui-chat:valet":  "interactive",
		"custom:whatever": "interactive",
	}
	i := 0
	for thread, want := range cases {
		i++
		session, err := store.UpsertSession(thread, "ses_"+thread, now.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatalf("UpsertSession(%q): %v", thread, err)
		}
		if session.Class != want {
			t.Errorf("UpsertSession(%q).Class = %q, want %q", thread, session.Class, want)
		}
	}

	// Simulate a pre-v7 database where every class is empty; migrateV7 must
	// adopt existing mappings idempotently.
	if _, err := store.db.Exec(`UPDATE orch_sessions SET class = ''`); err != nil {
		t.Fatalf("clear classes: %v", err)
	}
	if err := migrateV7(store.db); err != nil {
		t.Fatalf("migrateV7: %v", err)
	}
	if err := migrateV7(store.db); err != nil {
		t.Fatalf("migrateV7 second run: %v", err)
	}
	sessions, err := store.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, s := range sessions {
		seen[s.Thread] = s.Class
	}
	for thread, want := range cases {
		if seen[thread] != want {
			t.Errorf("backfilled class for %q = %q, want %q", thread, seen[thread], want)
		}
	}
}

func TestUpsertCronSessionIfPendingSetsClass(t *testing.T) {
	store := migrateTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := store.db.Exec(`INSERT INTO orch_cron_jobs
		(id, title, kind, spec, prompt, created_at, pending_marker_id)
		VALUES ('j1', 'job', 'prompt', '* * * * *', 'run', ?, 'gen1')`, now); err != nil {
		t.Fatalf("seed cron job: %v", err)
	}
	ok, err := store.UpsertCronSessionIfPending("j1", "gen1", "cron:j1", "ses_cron", now)
	if err != nil || !ok {
		t.Fatalf("UpsertCronSessionIfPending = %v, %v; want true", ok, err)
	}
	session, ok, err := store.GetSessionByThread("cron:j1")
	if err != nil || !ok || session.Class != "headless" {
		t.Fatalf("session after insert = %+v, %v, %v; want class headless", session, ok, err)
	}
	// Simulate a stale empty class and verify the conflict update repairs it.
	if _, err := store.db.Exec(`UPDATE orch_sessions SET class = '' WHERE thread = 'cron:j1'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.UpsertCronSessionIfPending("j1", "gen1", "cron:j1", "ses_cron2", now); err != nil || !ok {
		t.Fatalf("second UpsertCronSessionIfPending = %v, %v", ok, err)
	}
	session, _, _ = store.GetSessionByThread("cron:j1")
	if session.Class != "headless" || session.OpenCodeSessionID != "ses_cron2" {
		t.Fatalf("session after conflict = %+v, want class headless and ses_cron2", session)
	}
}
