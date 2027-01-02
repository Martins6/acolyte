package presence

import (
	"testing"
	"time"
)

func TestRegisterListUpdateUnregister(t *testing.T) {
	st, err := Open(t.TempDir()+"/presence.db", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.Register(Client{
		ClientID: "inst1/inc1", InstallID: "inst1", IncarnationID: "inc1", Surface: "tui",
		Server: "srv1", Location: "/ws", Workspace: "/ws", Focused: true,
		Capabilities: map[string]any{"attention": true},
	}, now); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := st.Register(Client{
		ClientID: "inst1/inc2", InstallID: "inst1", IncarnationID: "inc2", Surface: "tui",
		Server: "srv1", Location: "/ws", Minimized: true,
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(Client{
		ClientID: "desktop/inc3", InstallID: "desktop", IncarnationID: "inc3", Surface: "desktop",
		Server: "srv2", Location: "/ws", Hidden: false,
	}, now); err != nil {
		t.Fatal(err)
	}
	list, err := st.List(now)
	if err != nil || len(list) != 3 {
		t.Fatalf("List = %+v err=%v", list, err)
	}
	var first Client
	for _, c := range list {
		if c.ClientID == "inst1/inc1" {
			first = c
		}
	}
	if !first.Focused || first.Capabilities["attention"] != true || first.LastSeen.IsZero() {
		t.Fatalf("registered client = %+v", first)
	}
	future := now.Add(24 * time.Hour)
	if err := st.Register(Client{ClientID: "future", Surface: "tui"}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(Client{ClientID: "future", Surface: "tui", LastSeen: future}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.Get("future")
	if err != nil || !ok {
		t.Fatalf("Get future = %+v %v %v", got, ok, err)
	}
	if got.LastSeen.After(now.Add(2 * time.Second)) {
		t.Fatalf("client-supplied LastSeen was trusted: %v", got.LastSeen)
	}
	if err := st.Unregister("future"); err != nil {
		t.Fatal(err)
	}

	if ok, err := st.UpdateFields(Client{ClientID: "inst1/inc1", Surface: "tui", Focused: false, ActiveSessionID: "ses_1"}, now.Add(time.Second)); err != nil || !ok {
		t.Fatalf("UpdateFields = %v, %v", ok, err)
	}
	if ok, err := st.UpdateFields(Client{ClientID: "missing"}, now); err != nil || ok {
		t.Fatalf("UpdateFields missing = %v, %v", ok, err)
	}
	list, _ = st.List(now.Add(time.Second))
	for _, c := range list {
		if c.ClientID == "inst1/inc1" && (c.Focused || c.ActiveSessionID != "ses_1") {
			t.Fatalf("updated client = %+v", c)
		}
	}

	if ok, err := st.Heartbeat("inst1/inc1", now.Add(2*time.Second)); err != nil || !ok {
		t.Fatalf("Heartbeat = %v, %v", ok, err)
	}
	if ok, err := st.Heartbeat("missing", now); err != nil || ok {
		t.Fatalf("Heartbeat missing = %v, %v", ok, err)
	}
	// Same client id on another server/location is a distinct presence row.
	if err := st.Register(Client{
		ClientID: "inst1/inc1", InstallID: "inst1", IncarnationID: "inc1", Surface: "tui",
		Server: "srv2", Location: "/other", Workspace: "/other", Focused: false,
	}, now); err != nil {
		t.Fatal(err)
	}
	live, _ := st.List(now)
	count := 0
	for _, c := range live {
		if c.ClientID == "inst1/inc1" {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("same client across locations rows = %d, want 2", count)
	}
	if err := st.Unregister("inst1/inc1"); err != nil {
		t.Fatal(err)
	}
	if err := st.Unregister("inst1/inc2"); err != nil {
		t.Fatal(err)
	}
	list, _ = st.List(now.Add(2 * time.Second))
	if len(list) != 1 || list[0].ClientID != "desktop/inc3" {
		t.Fatalf("List after unregister = %+v, want desktop only", list)
	}
}

func TestTTLExpiresStaleClients(t *testing.T) {
	st, err := Open(t.TempDir()+"/presence.db", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	if err := st.Register(Client{ClientID: "old", Surface: "tui"}, now.Add(-30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(Client{ClientID: "fresh", Surface: "tui"}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(Client{ClientID: "edge", Surface: "tui"}, now.Add(-5*time.Second)); err != nil {
		t.Fatal(err)
	}
	list, err := st.List(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("live clients = %+v, want 2", list)
	}
	for _, c := range list {
		if c.ClientID == "old" {
			t.Fatal("stale client returned")
		}
	}
	// Stale rows stay gone and the edge client expires after its TTL.
	list, _ = st.List(now.Add(6 * time.Second))
	if len(list) != 1 || list[0].ClientID != "fresh" {
		t.Fatalf("after prune = %+v, want fresh only", list)
	}
}
