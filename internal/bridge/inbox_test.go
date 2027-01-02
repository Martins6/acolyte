package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/martins6/acolyte/internal/delivery"
	"github.com/martins6/acolyte/internal/plugin"
	"github.com/martins6/acolyte/internal/presence"
)

type testReplyService struct {
	sent []delivery.ReplyRequest
}

func (s *testReplyService) PrepareReply(ctx context.Context, deliveryID string) (map[string]any, error) {
	if deliveryID == "missing" {
		return nil, delivery.ErrNotFound
	}
	return map[string]any{"deliveryId": deliveryID, "sessionId": "ses_chat", "thread": "tui-chat:sunny"}, nil
}

func (s *testReplyService) SendReply(ctx context.Context, req delivery.ReplyRequest) (map[string]any, error) {
	if req.Text == "" {
		return nil, delivery.ErrInvalidReply
	}
	s.sent = append(s.sent, req)
	return map[string]any{"ok": true, "sessionId": "ses_chat"}, nil
}

func newInboxTestServer(t *testing.T) (*Server, *httptest.Server, time.Time) {
	t.Helper()
	dir := t.TempDir()
	ds, err := delivery.Open(dir + "/deliveries.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ds.Close() })
	ps, err := presence.Open(dir+"/presence.db", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ps.Close() })
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	reg := plugin.NewRegistry(plugin.Options{Version: "v-test", Workspace: "/tmp/ws"})
	srv, err := NewServer(ServerConfig{
		Registry:   reg,
		Token:      "secret-token",
		Version:    "v-test",
		Workspace:  "/tmp/ws",
		Deliveries: ds,
		Presence:   ps,
		Reply:      &testReplyService{},
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, now
}

func doJSON(t *testing.T, method, url, token, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestDeliveryEndpoints(t *testing.T) {
	srv, ts, _ := newInboxTestServer(t)
	resp, out := doJSON(t, "POST", ts.URL+"/v1/deliveries", "secret-token", `{"agent":"sunny","workspace":"/ws","source":"cron","body":"hello","dedupeKey":"k1"}`)
	if resp.StatusCode != 200 || out["created"] != true {
		t.Fatalf("add delivery = %d %+v", resp.StatusCode, out)
	}
	deliveryObj := out["delivery"].(map[string]any)
	id := deliveryObj["id"].(string)
	if deliveryObj["revision"].(float64) != 1 {
		t.Fatalf("revision = %+v", deliveryObj)
	}
	if srv.Hub().Revision() != 1 {
		t.Fatalf("hub revision = %d, want 1", srv.Hub().Revision())
	}

	// Duplicate dedupe key returns same delivery without a new event.
	resp, out = doJSON(t, "POST", ts.URL+"/v1/deliveries", "secret-token", `{"agent":"sunny","workspace":"/ws","body":"dup","dedupeKey":"k1"}`)
	if resp.StatusCode != 200 || out["created"] != false {
		t.Fatalf("dedupe = %d %+v", resp.StatusCode, out)
	}
	if srv.Hub().Revision() != 1 {
		t.Fatal("duplicate delivery published an event")
	}

	resp, out = doJSON(t, "POST", ts.URL+"/v1/deliveries/list", "secret-token", `{"workspace":"/ws"}`)
	if resp.StatusCode != 200 || out["revision"].(float64) != 1 || len(out["deliveries"].([]any)) != 1 {
		t.Fatalf("list = %d %+v", resp.StatusCode, out)
	}

	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/mark-read", "secret-token", `{"id":"`+id+`","clientId":"c1"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("mark-read = %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/mark-read", "secret-token", `{"id":"missing"}`)
	if resp.StatusCode != 404 {
		t.Fatalf("mark-read missing = %d, want 404", resp.StatusCode)
	}
	stored, err := srv.cfg.Deliveries.Get(id)
	if err != nil || stored.ReadAt == nil {
		t.Fatalf("stored delivery = %+v, %v", stored, err)
	}
}

func TestPresenceEndpoints(t *testing.T) {
	srv, ts, _ := newInboxTestServer(t)
	resp, out := doJSON(t, "POST", ts.URL+"/v1/presence/register", "secret-token",
		`{"clientId":"inst/inc","installId":"inst","incarnationId":"inc","surface":"tui","server":"s1","location":"/ws","focused":true}`)
	if resp.StatusCode != 200 || out["ok"] != true {
		t.Fatalf("register = %d %+v", resp.StatusCode, out)
	}
	resp, out = doJSON(t, "POST", ts.URL+"/v1/presence/list", "secret-token", `{}`)
	if resp.StatusCode != 200 {
		t.Fatalf("list = %d", resp.StatusCode)
	}
	clients := out["clients"].([]any)
	if len(clients) != 1 || clients[0].(map[string]any)["focused"] != true {
		t.Fatalf("clients = %+v", clients)
	}

	resp, out = doJSON(t, "POST", ts.URL+"/v1/presence/heartbeat", "secret-token",
		`{"clientId":"inst/inc","focused":false,"activeSessionId":"ses_1","location":"/ws"}`)
	if resp.StatusCode != 200 || out["present"] != true {
		t.Fatalf("heartbeat = %d %+v", resp.StatusCode, out)
	}
	live, _ := srv.cfg.Presence.List(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	if len(live) != 1 || live[0].Focused || live[0].ActiveSessionID != "ses_1" {
		t.Fatalf("updated presence = %+v", live)
	}
	if live[0].Surface != "tui" || live[0].Server != "s1" || live[0].Location != "/ws" || live[0].InstallID != "inst" {
		t.Fatalf("heartbeat overwrote omitted fields: %+v", live[0])
	}
	resp, out = doJSON(t, "POST", ts.URL+"/v1/presence/heartbeat", "secret-token", `{"clientId":"inst/inc","visible":false}`)
	if resp.StatusCode != 200 || out["present"] != true {
		t.Fatalf("heartbeat visible = %d %+v", resp.StatusCode, out)
	}
	live, _ = srv.cfg.Presence.List(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	if len(live) != 1 || !live[0].Hidden || live[0].Surface != "tui" {
		t.Fatalf("visible=false presence = %+v", live)
	}

	resp, _ = doJSON(t, "POST", ts.URL+"/v1/presence/unregister", "secret-token", `{"clientId":"inst/inc"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("unregister = %d", resp.StatusCode)
	}
	live, _ = srv.cfg.Presence.List(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	if len(live) != 0 {
		t.Fatalf("clients after unregister = %+v", live)
	}
}

func TestNotifyClaimEndpoints(t *testing.T) {
	_, ts, _ := newInboxTestServer(t)
	_, out := doJSON(t, "POST", ts.URL+"/v1/deliveries", "secret-token", `{"agent":"sunny","workspace":"/ws","body":"ping"}`)
	id := out["delivery"].(map[string]any)["id"].(string)

	resp, _ := doJSON(t, "POST", ts.URL+"/v1/notify/claim", "secret-token", `{"id":"`+id+`","clientId":"c1"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("claim = %d", resp.StatusCode)
	}
	resp, out = doJSON(t, "POST", ts.URL+"/v1/notify/claim", "secret-token", `{"id":"`+id+`","clientId":"c2"}`)
	if resp.StatusCode != 409 {
		t.Fatalf("second claim = %d %+v, want 409", resp.StatusCode, out)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/notify/result", "secret-token", `{"id":"`+id+`","clientId":"c1","result":"dispatched"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("result = %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/notify/claim", "secret-token", `{"id":"`+id+`","clientId":"c2"}`)
	if resp.StatusCode != 409 {
		t.Fatalf("claim after dispatched = %d, want 409", resp.StatusCode)
	}
}

func TestInboxEndpointsRequireConfiguredStores(t *testing.T) {
	_, ts := newTestServer(t, 0)
	for _, path := range []string{"/v1/deliveries/list", "/v1/presence/list", "/v1/notify/claim"} {
		resp, out := doJSON(t, "POST", ts.URL+path, "secret-token", `{}`)
		if resp.StatusCode != 503 {
			t.Fatalf("%s = %d %+v, want 503", path, resp.StatusCode, out)
		}
	}
	// Auth still comes first.
	resp, _ := doJSON(t, "POST", ts.URL+"/v1/presence/list", "", `{}`)
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated presence list = %d, want 401", resp.StatusCode)
	}
}

func TestReplyEndpoints(t *testing.T) {
	_, ts, _ := newInboxTestServer(t)
	resp, out := doJSON(t, "POST", ts.URL+"/v1/deliveries/prepare-reply", "secret-token", `{"id":"dlv_1"}`)
	if resp.StatusCode != 200 || out["sessionId"] != "ses_chat" {
		t.Fatalf("prepare = %d %+v", resp.StatusCode, out)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/prepare-reply", "secret-token", `{"id":"missing"}`)
	if resp.StatusCode != 404 {
		t.Fatalf("prepare missing = %d, want 404", resp.StatusCode)
	}
	resp, out = doJSON(t, "POST", ts.URL+"/v1/deliveries/reply", "secret-token",
		`{"id":"dlv_1","text":"sounds good","includeContext":true,"delivery":"queue"}`)
	if resp.StatusCode != 200 || out["ok"] != true {
		t.Fatalf("reply = %d %+v", resp.StatusCode, out)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/reply", "secret-token", `{"id":"dlv_1","text":""}`)
	if resp.StatusCode != 400 {
		t.Fatalf("empty reply = %d, want 400", resp.StatusCode)
	}
	resp, _ = doJSON(t, "POST", ts.URL+"/v1/deliveries/prepare-reply", "", `{"id":"dlv_1"}`)
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated prepare = %d, want 401", resp.StatusCode)
	}
}
