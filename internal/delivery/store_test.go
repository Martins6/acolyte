package delivery

import (
	"errors"
	"testing"
	"time"
)

func TestAddListDedupeAndRevision(t *testing.T) {
	st, err := Open(t.TempDir() + "/deliveries.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	d1, created, err := st.Add(Delivery{
		Agent: "sunny", Workspace: "/ws", Source: "cron", Body: "hello", DedupeKey: "cron:1",
		CreatedAt: now,
	})
	if err != nil || !created || d1.Revision != 1 || d1.Level != LevelAware {
		t.Fatalf("Add d1 = %+v created=%v err=%v", d1, created, err)
	}
	again, created, err := st.Add(Delivery{Agent: "sunny", Body: "duplicate", DedupeKey: "cron:1"})
	if err != nil || created || again.ID != d1.ID {
		t.Fatalf("dedupe Add = %+v created=%v err=%v", again, created, err)
	}
	d2, _, err := st.Add(Delivery{Agent: "other", Workspace: "/ws2", Source: "persona", Body: "second", Level: LevelImmediate})
	if err != nil || d2.Revision != 2 {
		t.Fatalf("Add d2 = %+v err=%v", d2, err)
	}
	list, rev, err := st.List(ListFilter{Workspace: "/ws"})
	if err != nil || rev != 2 || len(list) != 1 || list[0].ID != d1.ID {
		t.Fatalf("List = %+v rev=%d err=%v", list, rev, err)
	}
	after, revision, err := st.List(ListFilter{After: 1})
	if err != nil || revision != 2 || len(after) != 1 || after[0].ID != d2.ID {
		t.Fatalf("List after = %+v rev=%d err=%v", after, revision, err)
	}
	if _, _, err := st.Add(Delivery{Body: "bad", Level: "loud"}); err == nil {
		t.Fatal("invalid level accepted")
	}
	if _, _, err := st.Add(Delivery{}); err == nil {
		t.Fatal("empty delivery accepted")
	}
}

func TestReadAndSurfaces(t *testing.T) {
	st, err := Open(t.TempDir() + "/deliveries.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d, _, err := st.Add(Delivery{Agent: "a", Body: "msg"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.MarkRead(d.ID, now); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	got, err := st.Get(d.ID)
	if err != nil || got.ReadAt == nil {
		t.Fatalf("Get after read = %+v err=%v", got, err)
	}
	surfaces, err := st.Surfaces(d.ID)
	if err != nil || len(surfaces) != 1 || surfaces[0].Surface != SurfaceTUI || surfaces[0].Status != StatusRead {
		t.Fatalf("Surfaces = %+v err=%v", surfaces, err)
	}
	if err := st.SetSurface(d.ID, SurfaceTelegram, StatusSkipped, "no_private_chat", true, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSurface(d.ID, SurfaceTelegram, StatusFailed, "429", false, now); err != nil {
		t.Fatal(err)
	}
	surfaces, _ = st.Surfaces(d.ID)
	var tg SurfaceState
	for _, s := range surfaces {
		if s.Surface == SurfaceTelegram {
			tg = s
		}
	}
	if tg.Attempts != 2 || tg.Reason != "429" || tg.Terminal {
		t.Fatalf("telegram surface = %+v", tg)
	}
	if err := st.MarkRead("missing", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("MarkRead missing = %v, want ErrNotFound", err)
	}
	if err := st.RecordAck(d.ID, "clientA", "seen", "", now); err != nil {
		t.Fatal(err)
	}
	acks, _ := st.Acks(d.ID)
	if len(acks) != 1 || acks[0].ClientID != "clientA" || acks[0].Status != "seen" {
		t.Fatalf("Acks = %+v", acks)
	}
}

func TestClaims(t *testing.T) {
	st, err := Open(t.TempDir() + "/deliveries.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d, _, err := st.Add(Delivery{Body: "notify me"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.Claim(d.ID, "tui-1", now.Add(10*time.Second), now); err != nil {
		t.Fatalf("Claim first: %v", err)
	}
	if err := st.Claim(d.ID, "tui-2", now.Add(10*time.Second), now); !errors.Is(err, ErrClaimed) {
		t.Fatalf("second live Claim = %v, want ErrClaimed", err)
	}
	// Expired claim can be taken by another client.
	if err := st.Claim(d.ID, "tui-2", now.Add(20*time.Second), now.Add(11*time.Second)); err != nil {
		t.Fatalf("Claim after expiry: %v", err)
	}
	// Non-dispatched result releases the claim (on a later lease).
	if err := st.ClaimResult(d.ID, "tui-2", "skipped", "attention_disabled", now.Add(12*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.Claim(d.ID, "desktop-1", now.Add(30*time.Second), now.Add(13*time.Second)); err != nil {
		t.Fatalf("Claim after skip: %v", err)
	}
	if err := st.ClaimResult(d.ID, "desktop-1", "dispatched", "", now.Add(14*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.Claim(d.ID, "tui-1", now.Add(40*time.Second), now.Add(15*time.Second)); !errors.Is(err, ErrClaimed) {
		t.Fatalf("Claim after dispatched = %v, want ErrClaimed", err)
	}
	if err := st.Claim(d.ID, "desktop-1", now.Add(40*time.Second), now.Add(15*time.Second)); !errors.Is(err, ErrClaimed) {
		t.Fatalf("same-client Claim after dispatched = %v, want ErrClaimed", err)
	}
	c, ok, err := st.ClaimOf(d.ID)
	if err != nil || !ok || c.State != "dispatched" || c.ClientID != "desktop-1" {
		t.Fatalf("ClaimOf = %+v %v %v", c, ok, err)
	}
	acks, _ := st.Acks(d.ID)
	if len(acks) != 1 || acks[0].ClientID != "tui-2" || acks[0].Status != "skipped" {
		t.Fatalf("Acks = %+v", acks)
	}
}

func TestPruneDeletesDependentsAndKeepsRevisionCounter(t *testing.T) {
	st, err := Open(t.TempDir() + "/deliveries.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	old := time.Now().UTC().Add(-48 * time.Hour)
	d, _, err := st.Add(Delivery{Body: "old", CreatedAt: old})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.SetSurface(d.ID, SurfaceTUI, StatusSent, "", false, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAck(d.ID, "client", "seen", "", now); err != nil {
		t.Fatal(err)
	}
	if err := st.Claim(d.ID, "client", now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneBefore(time.Now().UTC().Add(-24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if surfaces, _ := st.Surfaces(d.ID); len(surfaces) != 0 {
		t.Fatalf("surface rows left after prune: %+v", surfaces)
	}
	if acks, _ := st.Acks(d.ID); len(acks) != 0 {
		t.Fatalf("ack rows left after prune: %+v", acks)
	}
	if claim, ok, _ := st.ClaimOf(d.ID); ok {
		t.Fatalf("claim row left after prune: %+v", claim)
	}
	next, _, err := st.Add(Delivery{Body: "after prune"})
	if err != nil {
		t.Fatal(err)
	}
	if next.Revision <= d.Revision {
		t.Fatalf("revision after prune = %d, want > %d", next.Revision, d.Revision)
	}
	// Pruning everything must not reset the durable counter either.
	if _, err := st.PruneBefore(time.Now().UTC().Add(24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rev, err := st.Revision(); err != nil || rev != next.Revision {
		t.Fatalf("Revision after pruning all = %d, %v; want %d", rev, err, next.Revision)
	}
	afterAll, _, err := st.Add(Delivery{Body: "after empty"})
	if err != nil {
		t.Fatal(err)
	}
	if afterAll.Revision <= next.Revision {
		t.Fatalf("revision after pruning all = %d, want > %d", afterAll.Revision, next.Revision)
	}
}

func TestPruneBefore(t *testing.T) {
	st, err := Open(t.TempDir() + "/deliveries.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	old := time.Now().UTC().Add(-48 * time.Hour)
	_, _, err = st.Add(Delivery{Body: "old", CreatedAt: old})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = st.Add(Delivery{Body: "new"})
	if err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneBefore(time.Now().UTC().Add(-24 * time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("PruneBefore = %d, %v; want 1", n, err)
	}
	list, _, _ := st.List(ListFilter{})
	if len(list) != 1 || list[0].Body != "new" {
		t.Fatalf("remaining = %+v", list)
	}
}
