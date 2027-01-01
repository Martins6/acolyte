package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/martins6/acolyte/internal/comm"
	"github.com/martins6/acolyte/internal/envelope"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/store"
	"github.com/martins6/acolyte/internal/store/commtg"
)

type fakeAPI struct {
	mu            sync.Mutex
	sent          []*bot.SendMessageParams
	sentPhotos    []*bot.SendPhotoParams
	sentPhotoData [][]byte
	sentReactions []*bot.SetMessageReactionParams
	chatActions   []*bot.SendChatActionParams
	myCommands    []*bot.SetMyCommandsParams
	sendErr       error
	getFileErr    error
	getFileCalls  int
	nextID        int
}

func (f *fakeAPI) SendMessage(_ context.Context, params *bot.SendMessageParams) (*models.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, params)
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.nextID++
	return &models.Message{ID: f.nextID}, nil
}

func (f *fakeAPI) SendPhoto(_ context.Context, params *bot.SendPhotoParams) (*models.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentPhotos = append(f.sentPhotos, params)
	if upload, ok := params.Photo.(*models.InputFileUpload); ok {
		data, err := io.ReadAll(upload.Data)
		if err != nil {
			return nil, err
		}
		f.sentPhotoData = append(f.sentPhotoData, data)
	}
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	f.nextID++
	return &models.Message{ID: f.nextID}, nil
}

func (f *fakeAPI) GetFile(_ context.Context, _ *bot.GetFileParams) (*models.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getFileCalls++
	if f.getFileErr != nil {
		return nil, f.getFileErr
	}
	return &models.File{FilePath: "files/x.jpg"}, nil
}

func (f *fakeAPI) SendChatAction(_ context.Context, params *bot.SendChatActionParams) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chatActions = append(f.chatActions, params)
	if f.sendErr != nil {
		return false, f.sendErr
	}
	return true, nil
}

func (f *fakeAPI) SetMessageReaction(_ context.Context, params *bot.SetMessageReactionParams) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentReactions = append(f.sentReactions, params)
	if f.sendErr != nil {
		return false, f.sendErr
	}
	return true, nil
}

func (f *fakeAPI) SetMyCommands(_ context.Context, params *bot.SetMyCommandsParams) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.myCommands = append(f.myCommands, params)
	if f.sendErr != nil {
		return false, f.sendErr
	}
	return true, nil
}

func (f *fakeAPI) GetMe(_ context.Context) (*models.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	return &models.User{ID: 12345, IsBot: true, Username: "acolyte_bot"}, nil
}

func (f *fakeAPI) Token() string { return "token" }

func (f *fakeAPI) messages() []*bot.SendMessageParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*bot.SendMessageParams(nil), f.sent...)
}

func newTestAdapter(t *testing.T, allowed ...string) (*Adapter, *fakeAPI, *store.Store, *time.Time) {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "agent")
	if err := os.MkdirAll(ws, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	api := &fakeAPI{}
	adapter, err := New(Options{
		Agent:        registry.Agent{Name: "valet", Workspace: ws},
		Store:        st,
		Token:        "token",
		AllowedUsers: allowed,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	adapter.api = api
	return adapter, api, st, &now
}

func TestHandleUpdateAdmitsAllowedUserAndDeduplicates(t *testing.T) {
	adapter, api, st, _ := newTestAdapter(t, "@alice", "42")
	var captured []envelope.Envelope
	adapter.sink = func(_ context.Context, env envelope.Envelope) error { captured = append(captured, env); return nil }

	update := &models.Update{ID: 100, Message: &models.Message{
		ID:   7,
		From: &models.User{ID: 42, Username: "alice"},
		Chat: models.Chat{ID: 10, Type: models.ChatTypePrivate},
		Text: "hello",
	}}
	adapter.handleUpdate(context.Background(), nil, update)
	adapter.handleUpdate(context.Background(), nil, update)

	if len(captured) != 1 {
		t.Fatalf("captured = %d, want 1", len(captured))
	}
	env := captured[0]
	if env.Content.Text != "hello" || env.Thread != "telegram:10" || env.Channel != "telegram" {
		t.Errorf("envelope = %+v", env)
	}
	if env.Meta["telegram_message_id"] != int64(7) {
		t.Errorf("meta = %+v", env.Meta)
	}
	chat, ok, err := st.CommTG().GetChat(10)
	if err != nil || !ok || chat.Username != "alice" || !chat.Allowed || !chat.Private {
		t.Errorf("chat = %+v, %v, %v", chat, ok, err)
	}
	inbox, ok, err := st.CommTG().GetInboxByEnvelope(env.ID)
	if err != nil || !ok || inbox.TGUpdateID != 100 {
		t.Errorf("inbox = %+v, %v, %v", inbox, ok, err)
	}
	if len(api.messages()) != 0 {
		t.Errorf("unexpected bot messages: %+v", api.messages())
	}
}

func TestHandleUpdateGroupIsNotNotificationDestination(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "@alice")
	captured := 0
	adapter.sink = func(context.Context, envelope.Envelope) error { captured++; return nil }
	update := &models.Update{ID: 103, Message: &models.Message{
		ID:   10,
		From: &models.User{ID: 42, Username: "alice"},
		Chat: models.Chat{ID: -100123, Type: models.ChatTypeGroup},
		Text: "hello group",
	}}
	adapter.handleUpdate(context.Background(), nil, update)

	if captured != 1 {
		t.Fatalf("captured = %d, want 1 (group turns still run)", captured)
	}
	chat, ok, err := st.CommTG().GetChat(-100123)
	if err != nil || !ok || chat.Private {
		t.Errorf("group chat = %+v, %v, %v; want non-private", chat, ok, err)
	}
	if _, ok, err := st.CommTG().LatestAllowedChat(); err != nil || ok {
		t.Errorf("LatestAllowedChat() = ok:%v err:%v, want none for a group-only chat", ok, err)
	}
}

func TestHandleUpdateDeniesUnknownUser(t *testing.T) {
	adapter, api, st, _ := newTestAdapter(t, "@alice")
	called := false
	adapter.sink = func(context.Context, envelope.Envelope) error { called = true; return nil }
	update := &models.Update{ID: 101, Message: &models.Message{
		ID:   8,
		From: &models.User{ID: 43, Username: "bob"},
		Chat: models.Chat{ID: 11, Type: models.ChatTypePrivate},
		Text: "hello",
	}}
	adapter.handleUpdate(context.Background(), nil, update)

	if called {
		t.Error("sink was called for an unauthorized user")
	}
	messages := api.messages()
	if len(messages) != 1 || !strings.Contains(messages[0].Text, "not authorized") {
		t.Errorf("messages = %+v", messages)
	}
	if chats, err := st.CommTG().ListChats(); err != nil || len(chats) != 0 {
		t.Errorf("chats = %+v, %v", chats, err)
	}
}

func TestHandleUpdateReusesDownloadedMedia(t *testing.T) {
	adapter, api, st, now := newTestAdapter(t, "42")
	if err := st.CommTG().RecordMedia(commtg.MediaItem{
		TGFileID: "file_1", FilePath: "/tmp/photo.jpg", Type: "images", ChatID: 10, SavedAt: *now,
	}); err != nil {
		t.Fatalf("RecordMedia() error: %v", err)
	}
	var captured []envelope.Envelope
	adapter.sink = func(_ context.Context, env envelope.Envelope) error { captured = append(captured, env); return nil }
	update := &models.Update{ID: 102, Message: &models.Message{
		ID:      9,
		From:    &models.User{ID: 42, Username: "alice"},
		Chat:    models.Chat{ID: 10},
		Caption: "look",
		Photo:   []models.PhotoSize{{FileID: "file_1", FileSize: 123}},
	}}
	adapter.handleUpdate(context.Background(), nil, update)

	if len(captured) != 1 {
		t.Fatalf("captured = %d, want 1", len(captured))
	}
	env := captured[0]
	if env.Content.Type != envelope.ContentMedia || len(env.Content.Media) != 1 || env.Content.Media[0] != "/tmp/photo.jpg" {
		t.Errorf("content = %+v", env.Content)
	}
	if !strings.Contains(env.Content.Text, "/tmp/photo.jpg") || !strings.Contains(env.Content.Text, "look") {
		t.Errorf("prompt = %q", env.Content.Text)
	}
	if api.getFileCalls != 0 {
		t.Errorf("GetFile calls = %d, want 0 for reused media", api.getFileCalls)
	}
}

func TestSendEnqueuesAndDelivers(t *testing.T) {
	adapter, api, st, _ := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionOut, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Content{Type: envelope.ContentText, Text: "hello"})
	env.Meta = map[string]any{
		"reply_to_message_id": int64(7),
		"source_message_id":   "msg_out",
	}
	if err := adapter.Send(env); err != nil {
		t.Fatalf("Send() error: %v", err)
	}
	messages := api.messages()
	if len(messages) != 1 || messages[0].Text != "hello" {
		t.Fatalf("messages = %+v", messages)
	}
	if messages[0].ReplyParameters == nil || messages[0].ReplyParameters.MessageID != 7 {
		t.Errorf("reply parameters = %+v", messages[0].ReplyParameters)
	}
	list, err := st.CommTG().ListOutbox(10)
	if err != nil || len(list) != 1 {
		t.Fatalf("outbox = %+v, %v", list, err)
	}
	if list[0].Delivery != "sent" || list[0].Text != "" || list[0].SourceMessageID != "msg_out" {
		t.Errorf("outbox item = %+v", list[0])
	}
	if due, _ := st.CommTG().DueOutbound(time.Now().Add(time.Hour), 10); len(due) != 0 {
		t.Errorf("due after send = %+v", due)
	}
}

func TestSendPhoto(t *testing.T) {
	adapter, api, st, _ := newTestAdapter(t, "42")
	imagePath := filepath.Join(adapter.agent.Workspace, "media", "outbound", "images", "chart.png")
	if err := os.MkdirAll(filepath.Dir(imagePath), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	payload := []byte("not-a-real-png-but-upload-bytes")
	if err := os.WriteFile(imagePath, payload, 0644); err != nil {
		t.Fatalf("write image: %v", err)
	}
	env := envelope.New(envelope.DirectionOut, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Content{Type: envelope.ContentMedia, Text: "chart", Media: []string{imagePath}})
	if err := adapter.Send(env); err != nil {
		t.Fatalf("Send() error: %v", err)
	}
	api.mu.Lock()
	photos := append([]*bot.SendPhotoParams(nil), api.sentPhotos...)
	uploaded := append([][]byte(nil), api.sentPhotoData...)
	api.mu.Unlock()
	if len(photos) != 1 {
		t.Fatalf("photos = %d, want 1", len(photos))
	}
	if photos[0].Caption != "chart" {
		t.Errorf("caption = %q, want chart", photos[0].Caption)
	}
	if len(uploaded) != 1 || string(uploaded[0]) != string(payload) {
		t.Errorf("upload = %q, want %q", uploaded, payload)
	}
	list, err := st.CommTG().ListOutbox(10)
	if err != nil || len(list) != 1 || list[0].Delivery != "sent" || list[0].MediaPath != imagePath {
		t.Errorf("outbox = %+v, %v", list, err)
	}
}

func TestSendChunksLongText(t *testing.T) {
	adapter, api, st, _ := newTestAdapter(t, "42")
	adapter.maxMessageChars = 10
	env := envelope.New(envelope.DirectionOut, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Content{Type: envelope.ContentText, Text: "one two three four"})
	if err := adapter.Send(env); err != nil {
		t.Fatalf("Send() error: %v", err)
	}
	messages := api.messages()
	if len(messages) != 2 || messages[0].Text != "one two" || messages[1].Text != "three four" {
		t.Fatalf("messages = %+v", messages)
	}
	list, _ := st.CommTG().ListOutbox(10)
	if len(list) != 1 || list[0].ChunksSent != 2 || list[0].Delivery != "sent" {
		t.Errorf("outbox = %+v", list)
	}
}

func TestSendRetriesTransientFailure(t *testing.T) {
	adapter, api, st, now := newTestAdapter(t, "42")
	api.sendErr = errors.New("temporary")
	env := envelope.New(envelope.DirectionOut, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Content{Type: envelope.ContentText, Text: "hello"})
	if err := adapter.Send(env); err != nil {
		t.Fatalf("Send() error: %v", err)
	}
	list, _ := st.CommTG().ListOutbox(10)
	if len(list) != 1 || list[0].Delivery != "pending" || list[0].Attempts != 1 || list[0].NextAttemptAt == nil {
		t.Fatalf("outbox after failure = %+v", list)
	}
	api.sendErr = nil
	*now = list[0].NextAttemptAt.Add(time.Second)
	if err := adapter.deliverDue(context.Background()); err != nil {
		t.Fatalf("deliverDue() error: %v", err)
	}
	list, _ = st.CommTG().ListOutbox(10)
	if len(list) != 1 || list[0].Delivery != "sent" {
		t.Errorf("outbox after retry = %+v", list)
	}
}

func TestSendDuplicateEnvelopeDeliversOnce(t *testing.T) {
	adapter, api, _, _ := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionOut, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Content{Type: envelope.ContentText, Text: "hello"})
	if err := adapter.Send(env); err != nil {
		t.Fatalf("Send() error: %v", err)
	}
	if err := adapter.Send(env); err != nil {
		t.Fatalf("Send(duplicate) error: %v", err)
	}
	if messages := api.messages(); len(messages) != 1 {
		t.Errorf("messages = %d, want 1 for a duplicate envelope", len(messages))
	}
}

func TestSendRequiresChat(t *testing.T) {
	adapter, _, _, _ := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionOut, "telegram", "",
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Party{Kind: envelope.PartyUser},
		envelope.Content{Type: envelope.ContentText, Text: "hello"})
	if err := adapter.Send(env); err == nil {
		t.Fatal("Send() error = nil, want no-chat error")
	}
}

func TestReplayPendingAdmitsAndClears(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 200, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	calls := 0
	adapter.sink = func(_ context.Context, _ envelope.Envelope) error { calls++; return nil }
	adapter.replayPending(context.Background())
	if calls != 1 {
		t.Fatalf("sink calls = %d, want 1", calls)
	}
	item, ok, err := st.CommTG().GetInboxByEnvelope(env.ID)
	if err != nil || !ok || item.ProcessedAt == nil || item.PendingEnvelope != "" {
		t.Errorf("inbox = %+v, %v, %v; want processed with cleared payload", item, ok, err)
	}
}

func TestReplayPendingRetriesFailure(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 201, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	adapter.sink = func(_ context.Context, _ envelope.Envelope) error { return errors.New("temporary") }
	adapter.replayPending(context.Background())
	item, _, _ := st.CommTG().GetInboxByEnvelope(env.ID)
	if item.ProcessedAt != nil || item.Attempts != 1 || item.LastError == "" {
		t.Fatalf("inbox after failure = %+v", item)
	}
	adapter.sink = func(_ context.Context, _ envelope.Envelope) error { return nil }
	adapter.replayPending(context.Background())
	item, _, _ = st.CommTG().GetInboxByEnvelope(env.ID)
	if item.ProcessedAt == nil || item.PendingEnvelope != "" {
		t.Errorf("inbox after retry = %+v, want processed", item)
	}
}

func TestReplaySkipsLinkedRow(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 202, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	if err := st.CommTG().LinkInbound(env.ID, "ses_x", "msg_x"); err != nil {
		t.Fatalf("LinkInbound() error: %v", err)
	}
	calls := 0
	adapter.sink = func(_ context.Context, _ envelope.Envelope) error { calls++; return nil }
	adapter.replayPending(context.Background())
	if calls != 0 {
		t.Errorf("sink calls = %d, want 0 for an already-linked row", calls)
	}
	item, _, _ := st.CommTG().GetInboxByEnvelope(env.ID)
	if item.ProcessedAt == nil {
		t.Error("linked row was not marked processed")
	}
}

func TestAdmitLeavesLinkedRowToRecovery(t *testing.T) {
	adapter, _, st, now := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 213, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: *now,
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	if err := st.CommTG().LinkInbound(env.ID, "ses_x", "msg_x"); err != nil {
		t.Fatalf("LinkInbound() error: %v", err)
	}
	adapter.SetReconciler(func(context.Context, envelope.Envelope) (comm.ReconcileOutcome, error) {
		return comm.ReconcileStillPending, nil
	})
	adapter.sink = func(_ context.Context, _ envelope.Envelope) error {
		t.Error("sink ran for a row that recovery owns")
		return nil
	}

	adapter.admit(context.Background(), env)

	item, _, err := st.CommTG().GetInboxByEnvelope(env.ID)
	if err != nil {
		t.Fatalf("GetInboxByEnvelope() error: %v", err)
	}
	if item.ProcessedAt != nil {
		t.Error("row was settled without collecting its reply")
	}
	pending, err := st.CommTG().PendingInbound(now.Add(time.Second), 10)
	if err != nil {
		t.Fatalf("PendingInbound() error: %v", err)
	}
	if len(pending) != 1 {
		t.Errorf("pending = %+v, want the row handed back to recovery", pending)
	}
}

func TestReplayReconcilesLinkedRow(t *testing.T) {
	adapter, _, st, now := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 210, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: *now,
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	if err := st.CommTG().LinkInbound(env.ID, "ses_x", "msg_x"); err != nil {
		t.Fatalf("LinkInbound() error: %v", err)
	}

	var seen []envelope.Envelope
	adapter.SetReconciler(func(_ context.Context, got envelope.Envelope) (comm.ReconcileOutcome, error) {
		seen = append(seen, got)
		return comm.ReconcileRecovered, nil
	})
	adapter.replayPending(context.Background())

	if len(seen) != 1 || seen[0].ID != env.ID {
		t.Fatalf("reconciler calls = %+v, want one call for %q", seen, env.ID)
	}
	item, _, _ := st.CommTG().GetInboxByEnvelope(env.ID)
	if item.ProcessedAt == nil {
		t.Error("recovered row was not marked processed")
	}
}

// TestAdmitCollectionErrorHandsMarkerBack covers the window where the sink
// persisted a marker and then failed to collect: the row must stay pending for
// the reconciler instead of being settled without its reply.
func TestAdmitCollectionErrorHandsMarkerBack(t *testing.T) {
	adapter, _, st, now := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 214, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: *now,
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}

	var reconciled []envelope.Envelope
	adapter.SetReconciler(func(_ context.Context, got envelope.Envelope) (comm.ReconcileOutcome, error) {
		reconciled = append(reconciled, got)
		return comm.ReconcileRecovered, nil
	})
	adapter.sink = func(_ context.Context, got envelope.Envelope) error {
		if err := st.CommTG().MarkInboundAdmitted(got.ID, "ses_x", "msg_x", *now); err != nil {
			return err
		}
		return errors.New("collection failed")
	}

	adapter.admit(context.Background(), env)

	item, _, err := st.CommTG().GetInboxByEnvelope(env.ID)
	if err != nil {
		t.Fatalf("GetInboxByEnvelope() error: %v", err)
	}
	if item.ProcessedAt != nil {
		t.Error("row was settled despite an admitted turn awaiting collection")
	}
	pending, err := st.CommTG().PendingInbound(now.Add(time.Second), 10)
	if err != nil {
		t.Fatalf("PendingInbound() error: %v", err)
	}
	if len(pending) != 1 || pending[0].EnvelopeID != env.ID {
		t.Fatalf("pending = %+v, want the row handed back to recovery", pending)
	}

	adapter.replayPending(context.Background())
	if len(reconciled) != 1 || reconciled[0].ID != env.ID {
		t.Fatalf("reconciler calls = %+v, want one call for %q", reconciled, env.ID)
	}
	item, _, _ = st.CommTG().GetInboxByEnvelope(env.ID)
	if item.ProcessedAt == nil {
		t.Error("recovered row was not marked processed")
	}
}

// TestReplayIndeterminateAdmissionUsesReconciler ensures a row that OpenCode
// accepted without a saved marker is never sent back through normal admission.
func TestReplayIndeterminateAdmissionUsesReconciler(t *testing.T) {
	adapter, _, st, now := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 215, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: *now,
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	if err := st.CommTG().MarkInboundAdmissionIndeterminate(env.ID, "ses_x", *now); err != nil {
		t.Fatalf("MarkInboundAdmissionIndeterminate() error: %v", err)
	}

	reconciled := 0
	adapter.SetReconciler(func(context.Context, envelope.Envelope) (comm.ReconcileOutcome, error) {
		reconciled++
		return comm.ReconcileRecovered, nil
	})
	sinkCalls := 0
	adapter.sink = func(context.Context, envelope.Envelope) error {
		sinkCalls++
		return nil
	}

	adapter.replayPending(context.Background())

	if reconciled != 1 {
		t.Errorf("reconciler calls = %d, want 1", reconciled)
	}
	if sinkCalls != 0 {
		t.Errorf("sink calls = %d, want 0 (never re-admit an indeterminate row)", sinkCalls)
	}
	item, _, _ := st.CommTG().GetInboxByEnvelope(env.ID)
	if item.ProcessedAt == nil {
		t.Error("recovered row was not marked processed")
	}
}

func TestReplayReconcileLeavesPendingRowForNextPass(t *testing.T) {
	outcomes := []struct {
		name    string
		outcome comm.ReconcileOutcome
	}{
		{name: "still pending", outcome: comm.ReconcileStillPending},
		{name: "stranded", outcome: comm.ReconcileStranded},
		{name: "unrecoverable", outcome: comm.ReconcileUnrecoverable},
	}
	for _, tc := range outcomes {
		t.Run(tc.name, func(t *testing.T) {
			adapter, _, st, now := newTestAdapter(t, "42")
			env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
				envelope.Party{Kind: envelope.PartyUser, ID: "42"},
				envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
				envelope.Content{Type: envelope.ContentText, Text: "replay"})
			raw, _ := json.Marshal(env)
			if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
				TGUpdateID: 211, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: *now,
			}); err != nil {
				t.Fatalf("RecordInbound() error: %v", err)
			}
			if err := st.CommTG().LinkInbound(env.ID, "ses_x", "msg_x"); err != nil {
				t.Fatalf("LinkInbound() error: %v", err)
			}

			adapter.SetReconciler(func(context.Context, envelope.Envelope) (comm.ReconcileOutcome, error) {
				return tc.outcome, nil
			})
			adapter.replayPending(context.Background())

			item, _, _ := st.CommTG().GetInboxByEnvelope(env.ID)
			if item.ProcessedAt != nil {
				t.Errorf("row was settled on outcome %v, want it left pending", tc.outcome)
			}
			if item.Attempts != 0 {
				t.Errorf("attempts = %d, want 0 (a look is not a failure)", item.Attempts)
			}
			// The claim must be released so the next pass can look again.
			pending, err := st.CommTG().PendingInbound(now.Add(time.Second), 10)
			if err != nil {
				t.Fatalf("PendingInbound() error: %v", err)
			}
			if len(pending) != 1 || pending[0].EnvelopeID != env.ID {
				t.Errorf("pending = %+v, want the row handed back", pending)
			}
		})
	}
}

func TestReplayReconcileFailureRecordsAttempt(t *testing.T) {
	adapter, _, st, now := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 212, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: *now,
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	if err := st.CommTG().LinkInbound(env.ID, "ses_x", "msg_x"); err != nil {
		t.Fatalf("LinkInbound() error: %v", err)
	}

	adapter.SetReconciler(func(context.Context, envelope.Envelope) (comm.ReconcileOutcome, error) {
		return comm.ReconcileStillPending, errors.New("service unavailable")
	})
	adapter.replayPending(context.Background())

	item, _, _ := st.CommTG().GetInboxByEnvelope(env.ID)
	if item.ProcessedAt != nil {
		t.Error("row was settled despite a reconciler error")
	}
	if item.Attempts != 1 {
		t.Errorf("attempts = %d, want 1", item.Attempts)
	}
	if !strings.Contains(item.LastError, "service unavailable") {
		t.Errorf("last error = %q", item.LastError)
	}
}

func TestReplayPendingReplyEnqueuesOutbox(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	reply := comm.PendingReply{
		ID: "comm_out_fixed", Text: "recovered", OpenCodeSessionID: "ses_x", SourceMessageID: "msg_in",
	}
	rawReply, _ := json.Marshal(reply)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 206, ChatID: 10, EnvelopeID: "env_reply", PendingEnvelope: "{}",
		OpenCodeSessionID: "ses_x", OpenCodeMessageID: "msg_in", PendingReply: string(rawReply),
		ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	calls := 0
	adapter.sink = func(context.Context, envelope.Envelope) error { calls++; return nil }
	adapter.replayPending(context.Background())
	if calls != 0 {
		t.Errorf("sink calls = %d, want 0 for a linked row with a pending reply", calls)
	}
	outbox, err := st.CommTG().ListOutbox(10)
	if err != nil || len(outbox) != 1 || outbox[0].Text != "recovered" {
		t.Fatalf("outbox = %+v, %v; want recovered reply", outbox, err)
	}
	item, _, _ := st.CommTG().GetInboxByEnvelope("env_reply")
	if item.ProcessedAt == nil || item.PendingReply != "" {
		t.Errorf("inbox = %+v, want processed with cleared reply", item)
	}
}

func TestReplayPendingReplyLinksAndEnqueues(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	reply := comm.PendingReply{
		ID: "comm_out_link", Text: "recovered", OpenCodeSessionID: "ses_x",
		InputID: "msg_in", SourceMessageID: "msg_out",
	}
	rawReply, _ := json.Marshal(reply)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 207, ChatID: 10, EnvelopeID: "env_link", PendingEnvelope: "{}",
		PendingReply: string(rawReply), ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	adapter.sink = func(context.Context, envelope.Envelope) error {
		t.Fatal("sink should not run when a pending reply exists")
		return nil
	}
	adapter.replayPending(context.Background())

	item, _, err := st.CommTG().GetInboxByEnvelope("env_link")
	if err != nil {
		t.Fatalf("GetInboxByEnvelope() error: %v", err)
	}
	if item.OpenCodeMessageID != "msg_in" || item.OpenCodeSessionID != "ses_x" {
		t.Errorf("inbox = %+v, want linked input", item)
	}
	if item.ProcessedAt == nil || item.PendingReply != "" {
		t.Errorf("inbox = %+v, want processed with cleared reply", item)
	}
	outbox, err := st.CommTG().ListOutbox(10)
	if err != nil || len(outbox) != 1 || outbox[0].Text != "recovered" {
		t.Errorf("outbox = %+v, %v; want recovered reply", outbox, err)
	}
}

func TestReplaySkipsInFlightAdmission(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	env := envelope.New(envelope.DirectionIn, "telegram", envelope.TelegramThread(10),
		envelope.Party{Kind: envelope.PartyUser, ID: "42"},
		envelope.Party{Kind: envelope.PartyAgent, ID: "valet"},
		envelope.Content{Type: envelope.ContentText, Text: "replay"})
	raw, _ := json.Marshal(env)
	if _, err := st.CommTG().RecordInbound(commtg.InboxItem{
		TGUpdateID: 204, ChatID: 10, EnvelopeID: env.ID, PendingEnvelope: string(raw), ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordInbound() error: %v", err)
	}
	adapter.inflight.Store(env.ID, struct{}{})
	calls := 0
	adapter.sink = func(_ context.Context, _ envelope.Envelope) error { calls++; return nil }
	adapter.replayPending(context.Background())
	if calls != 0 {
		t.Fatalf("replay called sink %d times for an in-flight admission", calls)
	}
	adapter.inflight.Delete(env.ID)
	adapter.replayPending(context.Background())
	if calls != 1 {
		t.Errorf("replay calls after inflight cleared = %d, want 1", calls)
	}
}

func TestHandleUpdateLeavesPendingOnSinkFailure(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	var captured envelope.Envelope
	adapter.sink = func(_ context.Context, env envelope.Envelope) error { captured = env; return errors.New("turn failed") }
	update := &models.Update{ID: 203, Message: &models.Message{
		ID:   11,
		From: &models.User{ID: 42, Username: "alice"},
		Chat: models.Chat{ID: 10, Type: models.ChatTypePrivate},
		Text: "hello",
	}}
	adapter.handleUpdate(context.Background(), nil, update)
	if captured.ID == "" {
		t.Fatal("sink was not called")
	}
	item, ok, err := st.CommTG().GetInboxByEnvelope(captured.ID)
	if err != nil || !ok || item.ProcessedAt != nil || item.Attempts != 1 || item.PendingEnvelope == "" {
		t.Errorf("inbox = %+v, %v, %v; want pending retry state", item, ok, err)
	}
}

func TestHandleUpdateRetainsMediaFailureForReplay(t *testing.T) {
	adapter, api, st, now := newTestAdapter(t, "42")
	calls := 0
	adapter.sink = func(context.Context, envelope.Envelope) error { calls++; return nil }
	api.getFileErr = errors.New("temporary network error")
	update := &models.Update{ID: 205, Message: &models.Message{
		ID:      12,
		From:    &models.User{ID: 42, Username: "alice"},
		Chat:    models.Chat{ID: 10, Type: models.ChatTypePrivate},
		Caption: "look",
		Photo:   []models.PhotoSize{{FileID: "file_retry", FileSize: 123}},
	}}
	adapter.handleUpdate(context.Background(), nil, update)
	if calls != 0 {
		t.Fatalf("sink calls = %d, want 0 while media download fails", calls)
	}
	pending, err := st.CommTG().PendingInbound(*now, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("PendingInbound() = %+v, %v; want one retry row", pending, err)
	}
	if pending[0].Attempts != 1 || pending[0].PendingEnvelope == "" {
		t.Errorf("pending row = %+v, want retry state with payload", pending[0])
	}

	// Reuse a recorded media path so replay does not need the network.
	if err := st.CommTG().RecordMedia(commtg.MediaItem{
		TGFileID: "file_retry", FilePath: "/tmp/photo.jpg", Type: "images", ChatID: 10, SavedAt: *now,
	}); err != nil {
		t.Fatalf("RecordMedia() error: %v", err)
	}
	api.getFileErr = nil
	adapter.replayPending(context.Background())
	if calls != 1 {
		t.Fatalf("sink calls after replay = %d, want 1", calls)
	}
	item, ok, err := st.CommTG().GetInboxByEnvelope(pending[0].EnvelopeID)
	if err != nil || !ok || item.ProcessedAt == nil {
		t.Errorf("replayed inbox = %+v, %v, %v; want processed", item, ok, err)
	}
}

func TestSplitText(t *testing.T) {
	chunks := splitText("one two three four", 10)
	if len(chunks) != 2 || chunks[0] != "one two" || chunks[1] != "three four" {
		t.Errorf("chunks = %v", chunks)
	}
	if chunks := splitText("short", 10); len(chunks) != 1 || chunks[0] != "short" {
		t.Errorf("short chunks = %v", chunks)
	}
}

func TestSplitTextUTF16(t *testing.T) {
	text := strings.Repeat("😀", 3000)
	chunks := splitText(text, 4000)
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d, want 2", len(chunks))
	}
	for _, chunk := range chunks {
		if units := len(utf16.Encode([]rune(chunk))); units > 4000 {
			t.Errorf("chunk units = %d, want <= 4000", units)
		}
	}
}

func TestIsAllowed(t *testing.T) {
	adapter, _, _, _ := newTestAdapter(t, "@Alice", "42")
	if !adapter.isAllowed(42, "anything") {
		t.Error("numeric ID was not allowed")
	}
	if !adapter.isAllowed(99, "alice") {
		t.Error("username was not allowed case-insensitively")
	}
	if adapter.isAllowed(99, "bob") {
		t.Error("unknown user was allowed")
	}
	empty, _, _, _ := newTestAdapter(t)
	if empty.isAllowed(42, "alice") {
		t.Error("empty allowlist admitted a user")
	}
}
