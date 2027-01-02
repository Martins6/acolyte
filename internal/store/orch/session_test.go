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
