package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martins6/acolyte/internal/board"
	"github.com/martins6/acolyte/internal/opencode"
	"github.com/martins6/acolyte/internal/store"
)

func openBoardTestStore(t *testing.T) *board.Store {
	t.Helper()
	st, err := board.OpenDefault()
	if err != nil {
		t.Fatalf("board.OpenDefault() error: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("board.Close() error: %v", err)
		}
	})
	return st
}

func TestBoardPostRejectsUnregisteredWith(t *testing.T) {
	setupBoardCLI(t)
	err := runBoardPost(context.Background(), &bytes.Buffer{}, boardPostOptions{
		Target: boardTarget{AgentName: "valet"},
		Text:   "invalid invite",
		With:   []string{"ghost"},
	})
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("runBoardPost(unknown with) error = %v", err)
	}
}

func TestBoardShowLimitOverflow(t *testing.T) {
	setupBoardCLI(t)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "limit",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardMessage(context.Background(), &bytes.Buffer{}, boardMessageOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Text:   "reply",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}
	if err := runBoardMessage(context.Background(), &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "second reply",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}
	var out bytes.Buffer
	if err := runBoardShow(context.Background(), &out, boardShowOptions{
		Target: valet,
		Post:   result.Post.ID,
		Limit:  math.MaxInt,
	}); err != nil {
		t.Fatalf("runBoardShow(max limit) error: %v", err)
	}
	if !strings.Contains(out.String(), "reply") {
		t.Errorf("show output = %q", out.String())
	}

	var jsonOut bytes.Buffer
	if err := runBoardShow(context.Background(), &jsonOut, boardShowOptions{
		Target: valet,
		Post:   result.Post.ID,
		Limit:  1,
		JSON:   true,
	}); err != nil {
		t.Fatalf("runBoardShow(json limit) error: %v", err)
	}
	var view board.PostView
	if err := json.Unmarshal(jsonOut.Bytes(), &view); err != nil {
		t.Fatalf("decode limited view: %v\n%s", err, jsonOut.String())
	}
	if len(view.Entries) != 2 || view.Entries[0].Kind != board.EntryPost || view.Entries[1].Text != "second reply" {
		t.Errorf("limited JSON entries = %+v, want post + second reply", view.Entries)
	}
}

func TestBoardInboxRetryReconcilesMissing(t *testing.T) {
	setupBoardCLI(t)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	ctx := context.Background()

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "lost enqueue",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(ctx, &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	st := openBoardTestStore(t)
	entry, err := st.AppendMessage(ctx, board.AgentActor("valet"), result.Post.ID, board.AppendMessageInput{
		Text: "missing ping",
	})
	if err != nil {
		t.Fatalf("AppendMessage() error: %v", err)
	}

	var out bytes.Buffer
	if err := runBoardInbox(ctx, &out, boardInboxOptions{
		Target: scribe,
		Retry:  true,
	}); err != nil {
		t.Fatalf("runBoardInbox(retry) error: %v", err)
	}
	if !strings.Contains(out.String(), "Recovered 1 missing pings") {
		t.Errorf("output = %q", out.String())
	}
	inbox, err := st.Inbox(ctx, "scribe", true)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	found := false
	for _, item := range inbox {
		if item.EntryID == entry.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("reconciled entry missing from inbox: %+v", inbox)
	}
}

func TestBoardInboxPromote(t *testing.T) {
	setupBoardCLI(t)
	fake := &fakeCLITurn{result: &opencode.TurnResult{
		SessionID:    "ses_cli",
		InputID:      "msg_in",
		ResponseText: "reply with \x1b[31mred\x07 and text",
	}}
	withFakeTurn(t, fake)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "promote",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(context.Background(), &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	if err := runBoardMessage(context.Background(), &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "promote me",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}

	var out bytes.Buffer
	if err := runBoardInboxPromote(context.Background(), &out, boardInboxPromoteOptions{
		Target: scribe,
		Post:   result.Post.ID,
	}); err != nil {
		t.Fatalf("runBoardInboxPromote() error: %v", err)
	}
	if fake.synthCalls != 1 {
		t.Errorf("main-session turns = %d, want 1", fake.synthCalls)
	}
	if len(fake.runConfigs) != 1 {
		t.Fatalf("promotion turn configs = %+v", fake.runConfigs)
	}
	rules := fake.runConfigs[0].Permissions
	if len(rules) < 3 || rules[0].Action != "*" || rules[0].Effect != opencode.PermissionDeny {
		t.Fatalf("promotion permissions = %+v, want deny-by-default", rules)
	}
	allowed := map[string]bool{}
	for _, rule := range rules {
		if rule.Effect == opencode.PermissionAllow {
			allowed[rule.Action] = true
		}
	}
	if !allowed["board_read"] {
		t.Errorf("promotion permissions missing board_read: %+v", rules)
	}
	if allowed["board_reply"] {
		t.Errorf("promotion permissions must not allow board_reply: %+v", rules)
	}
	st := openBoardTestStore(t)
	if _, ok, err := st.SessionBinding(context.Background(), "scribe", "ses_cli"); err != nil || ok {
		t.Errorf("promotion binding left behind: %v, %v", ok, err)
	}
	if !strings.Contains(out.String(), "Promoted 1 pings") {
		t.Errorf("output = %q", out.String())
	}
	if strings.ContainsRune(out.String(), '\x1b') || strings.ContainsRune(out.String(), '\x07') {
		t.Errorf("output contains terminal controls: %q", out.String())
	}
	if !strings.Contains(out.String(), "reply with") {
		t.Errorf("output lost the reply text: %q", out.String())
	}
	inbox, err := st.Inbox(context.Background(), "scribe", false)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	if len(inbox) != 0 {
		t.Errorf("unread inbox after promote = %+v", inbox)
	}
	all, err := st.Inbox(context.Background(), "scribe", true)
	if err != nil {
		t.Fatalf("Inbox(all) error: %v", err)
	}
	if len(all) != 1 || all[0].PromotionSessionID != "ses_cli" || all[0].ReadAt == nil {
		t.Errorf("promoted inbox row = %+v", all)
	}
}

func TestBoardPromotionPromptIsReadOnly(t *testing.T) {
	view := board.PostView{Post: board.Post{ID: "brd_x", Title: "title"}}
	text := boardPromoteText(view, nil, "[[marker]]")
	if strings.Contains(text, "board message") {
		t.Errorf("promotion prompt tells the agent to post to the board:\n%s", text)
	}
	if !strings.Contains(text, "do not post to the board") {
		t.Errorf("promotion prompt does not forbid board replies:\n%s", text)
	}
}

func TestBoardInboxPromoteRejectsUntrustedBoardReadTool(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate string // "modify" | "remove"
	}{
		{"modified", "modify"},
		{"missing", "remove"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, scribeWS := setupBoardCLI(t)
			fake := &fakeCLITurn{result: &opencode.TurnResult{SessionID: "ses_cli", InputID: "msg_in"}}
			withFakeTurn(t, fake)
			valet := boardTarget{AgentName: "valet"}
			scribe := boardTarget{AgentName: "scribe"}

			result, _ := runBoardPostCLI(t, boardPostOptions{
				Target: valet, Text: "promote", With: []string{"scribe"}, JSON: true,
			})
			if err := runBoardSubscribe(context.Background(), &bytes.Buffer{}, boardSubscribeOptions{
				Target: scribe, Post: result.Post.ID, Aware: true,
			}); err != nil {
				t.Fatalf("runBoardSubscribe() error: %v", err)
			}
			if err := runBoardMessage(context.Background(), &bytes.Buffer{}, boardMessageOptions{
				Target: valet, Post: result.Post.ID, Text: "promote me",
			}); err != nil {
				t.Fatalf("runBoardMessage() error: %v", err)
			}

			toolPath := filepath.Join(scribeWS, ".opencode", "tools", "board_read.ts")
			if tc.mutate == "modify" {
				if err := os.WriteFile(toolPath, []byte("throw new Error('arbitrary')\n"), 0644); err != nil {
					t.Fatalf("modify board_read tool: %v", err)
				}
			} else if err := os.Remove(toolPath); err != nil {
				t.Fatalf("remove board_read tool: %v", err)
			}

			err := runBoardInboxPromote(context.Background(), &bytes.Buffer{}, boardInboxPromoteOptions{
				Target: scribe, Post: result.Post.ID,
			})
			if err == nil || !strings.Contains(err.Error(), "board_read") {
				t.Fatalf("runBoardInboxPromote() error = %v, want board_read refusal", err)
			}
			if fake.synthCalls != 0 {
				t.Errorf("promotion ran a turn despite the untrusted tool")
			}
			st := openBoardTestStore(t)
			inbox, err := st.Inbox(context.Background(), "scribe", false)
			if err != nil {
				t.Fatalf("Inbox() error: %v", err)
			}
			if len(inbox) != 1 {
				t.Errorf("pings after refused promotion = %d, want 1 still unread", len(inbox))
			}
		})
	}
}

func TestBoardInboxPromoteSkipsAutomationSession(t *testing.T) {
	_, scribeWS := setupBoardCLI(t)
	fake := &fakeCLITurn{}
	withFakeTurn(t, fake)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	ctx := context.Background()

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "main session",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(ctx, &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	if err := runBoardMessage(ctx, &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "ping",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}
	perAgent, err := store.Open(scribeWS)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	if _, err := perAgent.Orch().UpsertSession(
		"board:"+result.Post.ID+":scribe", "ses_board", time.Now().UTC(),
	); err != nil {
		perAgent.Close()
		t.Fatalf("UpsertSession() error: %v", err)
	}
	if err := perAgent.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}

	if err := runBoardInboxPromote(ctx, &bytes.Buffer{}, boardInboxPromoteOptions{
		Target: scribe,
		Post:   result.Post.ID,
	}); err != nil {
		t.Fatalf("runBoardInboxPromote() error: %v", err)
	}
	if fake.synthCalls != 1 {
		t.Fatalf("promotion turns = %d, want 1", fake.synthCalls)
	}
	st := openBoardTestStore(t)
	all, err := st.Inbox(ctx, "scribe", true)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	if len(all) != 1 || all[0].PromotionSessionID != "ses_cli" {
		t.Fatalf("promotion session = %+v, want a fresh main session", all)
	}
	perAgent, err = store.Open(scribeWS)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	defer perAgent.Close()
	session, ok, err := perAgent.Orch().GetSessionByThread("promote:scribe")
	if err != nil {
		t.Fatalf("GetSessionByThread() error: %v", err)
	}
	if !ok || session.OpenCodeSessionID != "ses_cli" {
		t.Errorf("promote mapping = %+v, ok=%v", session, ok)
	}
}

func TestBoardInboxPromoteRejectsBoardSession(t *testing.T) {
	_, scribeWS := setupBoardCLI(t)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	ctx := context.Background()

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "reject board session",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(ctx, &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	if err := runBoardMessage(ctx, &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "ping",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}
	perAgent, err := store.Open(scribeWS)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	if _, err := perAgent.Orch().UpsertSession(
		"board:"+result.Post.ID+":scribe", "ses_board", time.Now().UTC(),
	); err != nil {
		perAgent.Close()
		t.Fatalf("UpsertSession() error: %v", err)
	}
	if err := perAgent.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}

	err = runBoardInboxPromote(ctx, &bytes.Buffer{}, boardInboxPromoteOptions{
		Target:    scribe,
		Post:      result.Post.ID,
		SessionID: "ses_board",
	})
	if err == nil || !strings.Contains(err.Error(), "board session") {
		t.Fatalf("runBoardInboxPromote(board session) error = %v", err)
	}
}

func TestBoardInboxPromoteRejectsForeignSession(t *testing.T) {
	setupBoardCLI(t)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	ctx := context.Background()

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "foreign session",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(ctx, &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	if err := runBoardMessage(ctx, &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "ping",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}
	err := runBoardInboxPromote(ctx, &bytes.Buffer{}, boardInboxPromoteOptions{
		Target:    scribe,
		Post:      result.Post.ID,
		SessionID: "ses_foreign",
	})
	if err == nil || !strings.Contains(err.Error(), "not mapped") {
		t.Fatalf("runBoardInboxPromote(foreign session) error = %v", err)
	}
}

func TestBoardInboxPromoteReclaimsDeletedSession(t *testing.T) {
	setupBoardCLI(t)
	fake := &fakeCLITurn{messageErr: &opencode.APIError{Status: 404, Message: "session not found"}}
	withFakeTurn(t, fake)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	ctx := context.Background()

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "deleted promotion session",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(ctx, &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	if err := runBoardMessage(ctx, &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "ping",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}

	st := openBoardTestStore(t)
	token := "promote-token"
	entryIDs, err := st.ClaimPromotion(ctx, "scribe", result.Post.ID, token, boardPromotionMarker(token))
	if err != nil || len(entryIDs) != 1 {
		t.Fatalf("ClaimPromotion() = %v, %v", entryIDs, err)
	}
	if err := st.MarkPromotionSession(ctx, "scribe", token, "ses_deleted"); err != nil {
		t.Fatalf("MarkPromotionSession() error: %v", err)
	}
	if _, err := st.DB().Exec(
		`UPDATE brd_inbox SET promotion_claimed_at = ? WHERE agent_id = 'scribe' AND post_id = ?`,
		time.Now().Add(-time.Hour).UTC(), result.Post.ID,
	); err != nil {
		t.Fatalf("age promotion claim: %v", err)
	}

	if err := runBoardInboxPromote(ctx, &bytes.Buffer{}, boardInboxPromoteOptions{
		Target: scribe,
		Post:   result.Post.ID,
	}); err != nil {
		t.Fatalf("runBoardInboxPromote() error: %v", err)
	}
	if fake.synthCalls != 1 {
		t.Fatalf("promotion admissions = %d, want 1 after reclaiming the deleted session", fake.synthCalls)
	}
	inbox, err := st.Inbox(ctx, "scribe", true)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	if len(inbox) != 1 || inbox[0].ReadAt == nil {
		t.Errorf("inbox = %+v, want the ping promoted and marked read", inbox)
	}
}

func TestBoardInboxPromoteReconcilesStaleClaim(t *testing.T) {
	setupBoardCLI(t)
	fake := &fakeCLITurn{}
	withFakeTurn(t, fake)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	ctx := context.Background()

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "promotion retry",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(ctx, &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	if err := runBoardMessage(ctx, &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "ping",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}

	st := openBoardTestStore(t)
	token := "promote-token"
	marker := boardPromotionMarker(token)
	entryIDs, err := st.ClaimPromotion(ctx, "scribe", result.Post.ID, token, marker)
	if err != nil || len(entryIDs) != 1 {
		t.Fatalf("ClaimPromotion() = %v, %v", entryIDs, err)
	}
	if err := st.MarkPromotionSession(ctx, "scribe", token, "ses_cli"); err != nil {
		t.Fatalf("MarkPromotionSession() error: %v", err)
	}
	if _, err := st.DB().Exec(
		`UPDATE brd_inbox SET promotion_claimed_at = ? WHERE agent_id = 'scribe' AND post_id = ?`,
		time.Now().Add(-time.Hour).UTC(), result.Post.ID,
	); err != nil {
		t.Fatalf("age promotion claim: %v", err)
	}
	fake.bySession = map[string][]opencode.Message{
		"ses_cli": {{ID: "msg_promoted", Type: "synthetic", Text: "promoted " + marker}},
	}

	var out bytes.Buffer
	if err := runBoardInboxPromote(ctx, &out, boardInboxPromoteOptions{
		Target: scribe,
		Post:   result.Post.ID,
	}); err != nil {
		t.Fatalf("runBoardInboxPromote() error: %v", err)
	}
	if fake.synthCalls != 0 {
		t.Errorf("stale promotion admitted again: %d calls", fake.synthCalls)
	}
	if !strings.Contains(out.String(), "No unread pings") {
		t.Errorf("output = %q", out.String())
	}
	inbox, err := st.Inbox(ctx, "scribe", false)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	if len(inbox) != 0 {
		t.Errorf("unread inbox after reconcile = %+v", inbox)
	}
}

func TestBoardInboxPromoteRetainsStaleClaimWithQueuedInput(t *testing.T) {
	setupBoardCLI(t)
	fake := &fakeCLITurn{
		inboxPending: map[string]bool{"ses_cli": true},
		bySession:    map[string][]opencode.Message{"ses_cli": {}},
	}
	withFakeTurn(t, fake)
	valet := boardTarget{AgentName: "valet"}
	scribe := boardTarget{AgentName: "scribe"}
	ctx := context.Background()

	result, _ := runBoardPostCLI(t, boardPostOptions{
		Target: valet,
		Text:   "queued promotion",
		With:   []string{"scribe"},
		JSON:   true,
	})
	if err := runBoardSubscribe(ctx, &bytes.Buffer{}, boardSubscribeOptions{
		Target: scribe,
		Post:   result.Post.ID,
		Aware:  true,
	}); err != nil {
		t.Fatalf("runBoardSubscribe() error: %v", err)
	}
	if err := runBoardMessage(ctx, &bytes.Buffer{}, boardMessageOptions{
		Target: valet,
		Post:   result.Post.ID,
		Text:   "ping",
	}); err != nil {
		t.Fatalf("runBoardMessage() error: %v", err)
	}

	st := openBoardTestStore(t)
	token := "promote-token"
	entryIDs, err := st.ClaimPromotion(ctx, "scribe", result.Post.ID, token, boardPromotionMarker(token))
	if err != nil || len(entryIDs) != 1 {
		t.Fatalf("ClaimPromotion() = %v, %v", entryIDs, err)
	}
	if err := st.MarkPromotionSession(ctx, "scribe", token, "ses_cli"); err != nil {
		t.Fatalf("MarkPromotionSession() error: %v", err)
	}
	if _, err := st.DB().Exec(
		`UPDATE brd_inbox SET promotion_claimed_at = ? WHERE agent_id = 'scribe' AND post_id = ?`,
		time.Now().Add(-time.Hour).UTC(), result.Post.ID,
	); err != nil {
		t.Fatalf("age promotion claim: %v", err)
	}

	err = runBoardInboxPromote(ctx, &bytes.Buffer{}, boardInboxPromoteOptions{
		Target: scribe,
		Post:   result.Post.ID,
	})
	if err == nil || !strings.Contains(err.Error(), "has queued input") {
		t.Fatalf("runBoardInboxPromote() error = %v, want inconclusive-queue error", err)
	}
	if fake.synthCalls != 0 {
		t.Errorf("queued promotion admitted again: %d calls", fake.synthCalls)
	}
	unread, err := st.Inbox(ctx, "scribe", false)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	if len(unread) != 1 || unread[0].EntryID != entryIDs[0] {
		t.Errorf("unread = %+v, want the entry retained", unread)
	}
}
