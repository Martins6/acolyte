package routine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martins6/acolyte/internal/opencode"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/store"
)

func TestHeartbeatRunsNotesInFreshSessionWithNormalPermissions(t *testing.T) {
	ws := t.TempDir()
	writeRoutineFile(t, filepath.Join(ws, ".acolyte", "HEARTBEAT.md"), "Watch for urgent mail. Tell me with acolyte notify-user.")
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	now := time.Now().UTC()
	if _, err := st.Orch().UpsertSession("telegram:1", "ses_user", now); err != nil {
		t.Fatalf("upsert user session: %v", err)
	}
	// A stored heartbeat thread must not be reused: every fire is a fresh session.
	if _, err := st.Orch().UpsertSession("cron:heartbeat", "ses_old", now.Add(time.Minute)); err != nil {
		t.Fatalf("upsert heartbeat session: %v", err)
	}

	var prompt string
	sessionCreates := 0
	var permissions permissionRecorder
	client := routineTestClientWithPermissions(t, &permissions, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			var body struct {
				Location struct {
					Directory string `json:"directory"`
				} `json:"location"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if filepath.Clean(body.Location.Directory) != filepath.Clean(ws) {
				t.Errorf("session location = %q, want %q", body.Location.Directory, ws)
			}
			sessionCreates++
			fmt.Fprint(w, `{"data":{"id":"ses_fresh"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_fresh/synthetic":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prompt, _ = body["text"].(string)
			fmt.Fprint(w, `{"data":{"id":"msg_hb","sessionID":"ses_fresh","type":"synthetic"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/experimental/session/ses_fresh/wait":
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/ses_fresh/message":
			// A NOTIFY-style reply must not be parsed or delivered by the routine.
			fmt.Fprint(w, `{"data":[{"id":"msg_out","type":"assistant","content":[{"type":"text","text":"NOTIFY: urgent mail"}]},{"id":"msg_hb","type":"synthetic","text":"prompt"}],"cursor":{"next":null}}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	delivered := false
	env := Env{
		Agent: registry.Agent{Name: "valet", Workspace: ws}, Workspace: ws,
		Thread: "cron:heartbeat", SessionID: "ses_old", Meta: map[string]any{},
		Now: func() time.Time { return now }, Store: st, OpenCode: client,
		InboxSession: func(context.Context, string, string, map[string]any) (string, string, error) {
			delivered = true
			return "", "", nil
		},
		Log: func(string, string, map[string]any) {},
	}
	out, err := (heartbeatRoutine{}).Run(context.Background(), env, map[string]any{"interval": 60})
	if err != nil {
		t.Fatalf("heartbeat Run() error: %v", err)
	}
	if out != "" {
		t.Errorf("heartbeat output = %q, want empty", out)
	}
	if sessionCreates != 1 {
		t.Errorf("session creates = %d, want 1 fresh session", sessionCreates)
	}
	for _, want := range []string{
		"You are the heartbeat for valet.",
		"Watch for urgent mail. Tell me with acolyte notify-user.",
		"acolyte notify-user",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{"Latest user session", "UNTRUSTED", "NO_ACTION", "NOTIFY:"} {
		if strings.Contains(prompt, unwanted) {
			t.Errorf("prompt still contains %q:\n%s", unwanted, prompt)
		}
	}
	// No Permissions override means the session keeps the agent's normal rules.
	if len(permissions) != 0 {
		t.Errorf("permission updates = %+v, want none", permissions)
	}
	if delivered {
		t.Error("routine delivered the model reply instead of leaving it to the agent's tools")
	}
	session, ok, err := st.Orch().GetSessionByThread("cron:heartbeat")
	if err != nil || !ok || session.OpenCodeSessionID != "ses_fresh" {
		t.Errorf("thread session = %+v, %v, %v; want ses_fresh", session, ok, err)
	}
}

func TestHeartbeatCreatesFreshSessionPerRun(t *testing.T) {
	ws := t.TempDir()
	writeRoutineFile(t, filepath.Join(ws, ".acolyte", "HEARTBEAT.md"), "Check the weather.")
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sessionCreates := 0
	syntheticPrompts := 0
	var permissions permissionRecorder
	markerID := ""
	client := routineTestClientWithPermissions(t, &permissions, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			sessionCreates++
			fmt.Fprintf(w, `{"data":{"id":"ses_fresh_%d"}}`, sessionCreates)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/ses_fresh_") && strings.HasSuffix(r.URL.Path, "/synthetic"):
			syntheticPrompts++
			sessionID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/synthetic")
			markerID = "msg_" + sessionID
			fmt.Fprintf(w, `{"data":{"id":%q,"sessionID":%q,"type":"synthetic"}}`, markerID, sessionID)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/experimental/session/ses_fresh_") && strings.HasSuffix(r.URL.Path, "/wait"):
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/session/ses_fresh_") && strings.HasSuffix(r.URL.Path, "/message"):
			fmt.Fprintf(w, `{"data":[{"id":"msg_out","type":"assistant","content":[{"type":"text","text":"done"}]},{"id":%q,"type":"synthetic","text":"prompt"}],"cursor":{"next":null}}`, markerID)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	env := Env{
		Agent: registry.Agent{Name: "valet", Workspace: ws}, Workspace: ws,
		Thread: "cron:heartbeat", Meta: map[string]any{},
		Now: time.Now, Store: st, OpenCode: client,
		Log: func(string, string, map[string]any) {},
	}
	for i := 0; i < 2; i++ {
		out, err := (heartbeatRoutine{}).Run(context.Background(), env, map[string]any{"interval": 60})
		if err != nil {
			t.Fatalf("heartbeat Run() #%d error: %v", i+1, err)
		}
		if out != "" {
			t.Errorf("heartbeat output #%d = %q, want empty", i+1, out)
		}
	}
	if sessionCreates != 2 || syntheticPrompts != 2 {
		t.Errorf("session creates/prompts = %d/%d, want 2/2", sessionCreates, syntheticPrompts)
	}
	if len(permissions) != 0 {
		t.Errorf("permission updates = %+v, want none", permissions)
	}
	session, ok, err := st.Orch().GetSessionByThread("cron:heartbeat")
	if err != nil || !ok || session.OpenCodeSessionID != "ses_fresh_2" {
		t.Errorf("thread session = %+v, %v, %v; want ses_fresh_2", session, ok, err)
	}
}

func TestHeartbeatPersistsSessionBeforeTurnOutcome(t *testing.T) {
	ws := t.TempDir()
	writeRoutineFile(t, filepath.Join(ws, ".acolyte", "HEARTBEAT.md"), "Check the weather.")
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	now := time.Now().UTC()
	if _, err := st.Orch().UpsertSession("cron:heartbeat", "ses_old", now); err != nil {
		t.Fatalf("upsert old heartbeat session: %v", err)
	}

	var permissions permissionRecorder
	client := routineTestClientWithPermissions(t, &permissions, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			fmt.Fprint(w, `{"data":{"id":"ses_new"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_new/synthetic":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"rejected"}}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	env := Env{
		Agent: registry.Agent{Name: "valet", Workspace: ws}, Workspace: ws,
		Thread: "cron:heartbeat", Meta: map[string]any{},
		Now: func() time.Time { return now }, Store: st, OpenCode: client,
		Log: func(string, string, map[string]any) {},
	}
	if _, err := (heartbeatRoutine{}).Run(context.Background(), env, map[string]any{"interval": 60}); err == nil {
		t.Fatal("heartbeat Run() error = nil, want admission failure")
	}
	session, ok, err := st.Orch().GetSessionByThread("cron:heartbeat")
	if err != nil || !ok || session.OpenCodeSessionID != "ses_new" {
		t.Errorf("thread session = %+v, %v, %v; want ses_new despite failed turn", session, ok, err)
	}
}

func TestHeartbeatRejectsUnsafeNotes(t *testing.T) {
	t.Run("symlinked file", func(t *testing.T) {
		ws := t.TempDir()
		external := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(external, []byte("SECRET-CONTENT"), 0600); err != nil {
			t.Fatalf("write secret: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(ws, ".acolyte"), 0755); err != nil {
			t.Fatalf("create .acolyte: %v", err)
		}
		if err := os.Symlink(external, filepath.Join(ws, ".acolyte", "HEARTBEAT.md")); err != nil {
			t.Fatalf("symlink notes: %v", err)
		}

		env := Env{
			Workspace: ws,
			OpenCode:  opencode.NewClient("http://127.0.0.1:1", ""),
			Log:       func(string, string, map[string]any) {},
		}
		if _, err := (heartbeatRoutine{}).Run(context.Background(), env, map[string]any{"interval": 60}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("heartbeat Run() error = %v, want symlink refusal", err)
		}
	})

	t.Run("symlinked root", func(t *testing.T) {
		ws := t.TempDir()
		externalDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(externalDir, "HEARTBEAT.md"), []byte("SECRET-CONTENT"), 0600); err != nil {
			t.Fatalf("write secret notes: %v", err)
		}
		if err := os.Symlink(externalDir, filepath.Join(ws, ".acolyte")); err != nil {
			t.Fatalf("symlink .acolyte: %v", err)
		}

		env := Env{
			Workspace: ws,
			OpenCode:  opencode.NewClient("http://127.0.0.1:1", ""),
			Log:       func(string, string, map[string]any) {},
		}
		if _, err := (heartbeatRoutine{}).Run(context.Background(), env, map[string]any{"interval": 60}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("heartbeat Run() error = %v, want symlink refusal", err)
		}
	})
}
