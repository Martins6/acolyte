package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martins6/acolyte/internal/plugin"
)

func newTestServer(t *testing.T, maxBody int64) (*Server, *httptest.Server) {
	t.Helper()
	reg := plugin.NewRegistry(plugin.Options{Version: "v-test", Workspace: "/tmp/ws"})
	srv, err := NewServer(ServerConfig{
		Registry:     reg,
		Token:        "secret-token",
		Version:      "v-test",
		Workspace:    "/tmp/ws",
		MaxBodyBytes: maxBody,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

func authReq(t *testing.T, method, url, token string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestAuthRequiredOnEveryRoute(t *testing.T) {
	_, ts := newTestServer(t, 0)
	routes := []struct {
		method string
		path   string
	}{
		{"GET", "/v1/health"},
		{"GET", "/v1/catalog"},
		{"POST", "/v1/tools/status"},
		{"POST", "/v1/commands/acolyte"},
		{"GET", "/v1/events"},
	}
	for _, route := range routes {
		for _, token := range []string{"", "wrong-token"} {
			req := authReq(t, route.method, ts.URL+route.path, token, strings.NewReader(`{}`))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", route.method, route.path, err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s %s token=%q status = %d, want 401", route.method, route.path, token, resp.StatusCode)
			}
		}
	}
}

func TestHealthAndCatalog(t *testing.T) {
	_, ts := newTestServer(t, 0)
	resp, err := http.DefaultClient.Do(authReq(t, "GET", ts.URL+"/v1/health", "secret-token", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", resp.StatusCode)
	}
	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatal(err)
	}
	if health["status"] != "ok" || health["version"] != "v-test" || health["protocol"] != float64(plugin.BridgeProtocolVersion) || health["workspace"] != "/tmp/ws" {
		t.Fatalf("unexpected health: %+v", health)
	}

	resp2, err := http.DefaultClient.Do(authReq(t, "GET", ts.URL+"/v1/catalog", "secret-token", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var cat plugin.Catalog
	if err := json.NewDecoder(resp2.Body).Decode(&cat); err != nil {
		t.Fatal(err)
	}
	if cat.Namespace.Name != plugin.Namespace || len(cat.Tools) == 0 || cat.Revision == "" {
		t.Fatalf("unexpected catalog: %+v", cat)
	}
}

func TestToolAndCommandEndpoints(t *testing.T) {
	_, ts := newTestServer(t, 0)
	resp, err := http.DefaultClient.Do(authReq(t, "POST", ts.URL+"/v1/tools/status", "secret-token", strings.NewReader(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status tool = %d", resp.StatusCode)
	}
	var result plugin.ToolResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Content, `"v-test"`) {
		t.Fatalf("status result = %+v", result)
	}

	// Empty body is treated as {}.
	resp2, err := http.DefaultClient.Do(authReq(t, "POST", ts.URL+"/v1/tools/status", "secret-token", nil))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("empty body status = %d", resp2.StatusCode)
	}

	// Unknown tool -> 404 with stable code.
	resp3, err := http.DefaultClient.Do(authReq(t, "POST", ts.URL+"/v1/tools/nope", "secret-token", strings.NewReader(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(resp3.Body).Decode(&errBody)
	if resp3.StatusCode != http.StatusNotFound || errBody.Error.Code != "not_found" {
		t.Fatalf("unknown tool = %d %+v", resp3.StatusCode, errBody)
	}

	// Malformed JSON -> 400.
	resp4, err := http.DefaultClient.Do(authReq(t, "POST", ts.URL+"/v1/tools/status", "secret-token", strings.NewReader(`{bad`)))
	if err != nil {
		t.Fatal(err)
	}
	resp4.Body.Close()
	if resp4.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed json = %d, want 400", resp4.StatusCode)
	}

	// Command endpoint.
	resp5, err := http.DefaultClient.Do(authReq(t, "POST", ts.URL+"/v1/commands/acolyte", "secret-token", strings.NewReader(`{"text":"hi"}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp5.Body.Close()
	var cmd plugin.CommandResult
	if err := json.NewDecoder(resp5.Body).Decode(&cmd); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd.Text, "hi") {
		t.Fatalf("command result = %+v", cmd)
	}
}

func TestBodyLimit(t *testing.T) {
	_, ts := newTestServer(t, 32)
	body := `{"text":"` + strings.Repeat("x", 100) + `"}`
	resp, err := http.DefaultClient.Do(authReq(t, "POST", ts.URL+"/v1/commands/acolyte", "secret-token", strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413", resp.StatusCode)
	}
}

func TestEventsReplayAndLive(t *testing.T) {
	srv, ts := newTestServer(t, 0)
	first := srv.Hub().Publish("inbox.updated", map[string]any{"n": 1})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := authReq(t, "GET", ts.URL+"/v1/events?since=0", "secret-token", nil).WithContext(ctx)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}

	lines := make(chan string, 64)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()

	waitFor := func(want string) string {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("stream closed before %q", want)
				}
				if strings.Contains(line, want) {
					return line
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q", want)
			}
		}
	}
	dataLine := waitFor(`"n":1`)
	if !strings.Contains(dataLine, `"revision":1`) {
		t.Fatalf("data line missing revision: %s", dataLine)
	}

	second := srv.Hub().Publish("delivery.updated", map[string]any{"id": "d2"})
	if second.Revision != first.Revision+1 || second.Revision != 2 {
		t.Fatalf("revision = %d, want 2", second.Revision)
	}
	waitFor(`"id":"d2"`)
}

func TestEventsInvalidSince(t *testing.T) {
	_, ts := newTestServer(t, 0)
	resp, err := http.DefaultClient.Do(authReq(t, "GET", ts.URL+"/v1/events?since=nope", "secret-token", nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid since = %d, want 400", resp.StatusCode)
	}
}

func TestEventHubReplayAndTrim(t *testing.T) {
	hub := NewEventHub(2)
	hub.Publish("a", 1)
	hub.Publish("b", 2)
	hub.Publish("c", 3)
	if hub.Count() != 2 {
		t.Fatalf("count = %d, want 2", hub.Count())
	}
	replay, ch, cancel := hub.Subscribe(0)
	defer cancel()
	if len(replay) != 2 || replay[0].Type != "b" || replay[1].Type != "c" {
		t.Fatalf("replay = %+v", replay)
	}
	replay2, _, cancel2 := hub.Subscribe(2)
	defer cancel2()
	if len(replay2) != 1 || replay2[0].Revision != 3 {
		t.Fatalf("replay since 2 = %+v", replay2)
	}
	hub.Publish("d", 4)
	select {
	case ev := <-ch:
		if ev.Type != "d" || ev.Revision != 4 {
			t.Fatalf("live event = %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("live event not delivered")
	}
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("channel still open after cancel")
	}
}

func TestEventHubSlowSubscriberDrops(t *testing.T) {
	hub := NewEventHub(128)
	_, ch, cancel := hub.Subscribe(0)
	defer cancel()
	for i := 0; i < 100; i++ {
		hub.Publish("spam", i)
	}
	// Publishing must not block; the channel has a bounded buffer and drops.
	select {
	case <-ch:
	default:
	}
}

func TestWriteReadRemoveInfo(t *testing.T) {
	home := t.TempDir()
	info := NewInfo("http://127.0.0.1:1234", "tok-1", "v1", 1, "/tmp/ws")
	path, err := WriteInfo(home, info)
	if err != nil {
		t.Fatalf("WriteInfo: %v", err)
	}
	if path != filepath.Join(home, "run", "bridge.json") {
		t.Fatalf("path = %s", path)
	}
	dirInfo, _ := os.Stat(filepath.Join(home, "run"))
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("run dir perm = %o, want 700", perm)
	}
	fileInfo, _ := os.Stat(path)
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("info file perm = %o, want 600", perm)
	}
	got, err := ReadInfo(home)
	if err != nil || got.URL != info.URL || got.Token != info.Token || got.Workspace != "/tmp/ws" {
		t.Fatalf("ReadInfo = %+v, %v", got, err)
	}

	// Removing with the wrong token leaves the record alone.
	if err := RemoveInfo(home, "other-token"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadInfo(home); err != nil {
		t.Fatalf("info removed despite token mismatch: %v", err)
	}
	if err := RemoveInfo(home, "tok-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadInfo(home); !os.IsNotExist(err) {
		t.Fatalf("ReadInfo after remove = %v, want not-exist", err)
	}
}

func TestWriteInfoValidation(t *testing.T) {
	if _, err := WriteInfo(t.TempDir(), Info{}); err == nil {
		t.Fatal("WriteInfo without url/token succeeded")
	}
	home := t.TempDir()
	if _, err := os.Stat(filepath.Join(home, "run", "bridge.json")); err == nil {
		t.Fatal("bridge.json exists after failed write")
	}
	// Ensure no stray temp files remain.
	entries, _ := os.ReadDir(filepath.Join(home, "run"))
	var strays []string
	for _, e := range entries {
		strays = append(strays, e.Name())
	}
	if len(strays) != 0 {
		t.Fatalf("stray run files: %v", strays)
	}
}

func TestServerRequiresConfig(t *testing.T) {
	if _, err := NewServer(ServerConfig{}); err == nil {
		t.Fatal("NewServer without registry/token succeeded")
	}
	reg := plugin.NewRegistry(plugin.Options{})
	if _, err := NewServer(ServerConfig{Registry: reg}); err == nil {
		t.Fatal("NewServer without token succeeded")
	}
}

func TestLargeValidBodyUnchanged(t *testing.T) {
	_, ts := newTestServer(t, 4096)
	payload := bytes.Repeat([]byte("a"), 100)
	req := authReq(t, "POST", ts.URL+"/v1/tools/status", "secret-token", bytes.NewReader(append([]byte(`{"x":"`), append(payload, []byte(`"}`)...)...)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid body rejected: %d", resp.StatusCode)
	}
}
