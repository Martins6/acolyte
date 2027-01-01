package telegram

import (
	"context"
	"testing"

	"github.com/go-telegram/bot/models"
	"github.com/martins6/acolyte/internal/envelope"
)

func TestMentionsUsername(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		username string
		want     bool
	}{
		{name: "plain mention", text: "hey @acolyte_bot ping", username: "acolyte_bot", want: true},
		{name: "case insensitive", text: "@Acolyte_Bot!", username: "acolyte_bot", want: true},
		{name: "mention alone", text: "@acolyte_bot", username: "acolyte_bot", want: true},
		{name: "second mention", text: "@other @acolyte_bot", username: "acolyte_bot", want: true},
		{name: "username with @ prefix", text: "hi @acolyte_bot", username: "@acolyte_bot", want: true},
		{name: "lookalike with suffix", text: "@acolyte_bot_extra hi", username: "acolyte_bot", want: false},
		{name: "lookalike with prefix", text: "someone@acolyte_bot", username: "acolyte_bot", want: false},
		{name: "space breaks the mention", text: "@acolyte bot", username: "acolyte_bot", want: false},
		{name: "no mention", text: "just chatting", username: "acolyte_bot", want: false},
		{name: "empty username", text: "@acolyte_bot hi", username: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mentionsUsername(tt.text, tt.username); got != tt.want {
				t.Errorf("mentionsUsername(%q, %q) = %v, want %v", tt.text, tt.username, got, tt.want)
			}
		})
	}
}

func TestAddressedToBot(t *testing.T) {
	adapter, _, _, _ := newTestAdapter(t, "42")
	adapter.username = "acolyte_bot"
	adapter.botID = 12345

	tests := []struct {
		name string
		msg  *models.Message
		want bool
	}{
		{name: "plain chatter", msg: &models.Message{Text: "just chatting"}, want: false},
		{name: "username mention", msg: &models.Message{Text: "hey @acolyte_bot ping"}, want: true},
		{name: "mention at the end", msg: &models.Message{Text: "please look @acolyte_bot"}, want: true},
		{name: "lookalike username", msg: &models.Message{Text: "@acolyte_bot_extra hi"}, want: false},
		{name: "bare command", msg: &models.Message{Text: "/new"}, want: true},
		{name: "command naming the bot", msg: &models.Message{Text: "/new@acolyte_bot"}, want: true},
		{name: "command naming another bot", msg: &models.Message{Text: "/new@other_bot"}, want: false},
		{name: "caption mention", msg: &models.Message{Caption: "@acolyte_bot look"}, want: true},
		{name: "caption without mention", msg: &models.Message{Caption: "look"}, want: false},
		{
			name: "reply to the bot by id",
			msg: &models.Message{Text: "yes", ReplyToMessage: &models.Message{
				From: &models.User{ID: 12345, Username: "acolyte_bot"},
			}},
			want: true,
		},
		{
			name: "reply to the bot by username",
			msg: &models.Message{Text: "yes", ReplyToMessage: &models.Message{
				From: &models.User{ID: 999, Username: "Acolyte_Bot"},
			}},
			want: true,
		},
		{
			name: "reply to a person",
			msg: &models.Message{Text: "yes", ReplyToMessage: &models.Message{
				From: &models.User{ID: 42, Username: "alice"},
			}},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := adapter.addressedToBot(tt.msg); got != tt.want {
				t.Errorf("addressedToBot(%+v) = %v, want %v", tt.msg, got, tt.want)
			}
		})
	}
}

func TestAddressedToBotWithoutUsername(t *testing.T) {
	adapter, _, _, _ := newTestAdapter(t, "42")
	adapter.botID = 12345

	mentioned := &models.Message{Text: "@acolyte_bot hi"}
	if adapter.addressedToBot(mentioned) {
		t.Error("a mention cannot be recognized without the bot username")
	}
	reply := &models.Message{Text: "yes", ReplyToMessage: &models.Message{From: &models.User{ID: 12345}}}
	if !adapter.addressedToBot(reply) {
		t.Error("a reply to the bot id should still be addressed")
	}
}

func TestGroupModeSetting(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "42")
	if got := adapter.groupMode(); got != groupModeAll {
		t.Errorf("default groupMode() = %q, want %q", got, groupModeAll)
	}
	for raw, want := range map[string]string{
		"mentions":   groupModeMentions,
		" MENTIONS ": groupModeMentions,
		"all":        groupModeAll,
		"anything":   groupModeAll,
	} {
		if err := st.CommTG().SetSetting(groupModeSetting, raw); err != nil {
			t.Fatalf("SetSetting(%q) error: %v", raw, err)
		}
		if got := adapter.groupMode(); got != want {
			t.Errorf("groupMode() with setting %q = %q, want %q", raw, got, want)
		}
	}
}

func TestHandleUpdateGroupMentionsModeDropsUnaddressed(t *testing.T) {
	adapter, api, st, _ := newTestAdapter(t, "@alice")
	adapter.username = "acolyte_bot"
	adapter.botID = 12345
	if err := st.CommTG().SetSetting(groupModeSetting, groupModeMentions); err != nil {
		t.Fatalf("SetSetting() error: %v", err)
	}
	var captured []envelope.Envelope
	adapter.sink = func(_ context.Context, env envelope.Envelope) error {
		captured = append(captured, env)
		return nil
	}

	unaddressed := &models.Update{ID: 200, Message: &models.Message{
		ID:   20,
		From: &models.User{ID: 42, Username: "alice"},
		Chat: models.Chat{ID: -100123, Type: models.ChatTypeSupergroup},
		Text: "just chatting",
	}}
	adapter.handleUpdate(context.Background(), nil, unaddressed)

	if len(captured) != 0 {
		t.Fatalf("unaddressed group message was admitted: %+v", captured)
	}
	if inboxes, err := st.CommTG().ListAllInbox(); err != nil || len(inboxes) != 0 {
		t.Errorf("inbox = %+v, %v; want no row for an ignored message", inboxes, err)
	}
	if chats, err := st.CommTG().ListChats(); err != nil || len(chats) != 0 {
		t.Errorf("chats = %+v, %v; want no chat row for an ignored message", chats, err)
	}
	api.mu.Lock()
	reactions := len(api.sentReactions)
	api.mu.Unlock()
	if reactions != 0 {
		t.Errorf("reactions = %d, want none for an ignored message", reactions)
	}

	addressed := &models.Update{ID: 201, Message: &models.Message{
		ID:   21,
		From: &models.User{ID: 42, Username: "alice"},
		Chat: models.Chat{ID: -100123, Type: models.ChatTypeSupergroup},
		Text: "@acolyte_bot hello",
	}}
	adapter.handleUpdate(context.Background(), nil, addressed)

	if len(captured) != 1 {
		t.Fatalf("captured = %d, want 1 addressed group message", len(captured))
	}
	if captured[0].Thread != envelope.TelegramThread(-100123) {
		t.Errorf("thread = %q", captured[0].Thread)
	}
	if captured[0].Meta["telegram_chat_type"] != string(models.ChatTypeSupergroup) {
		t.Errorf("chat type = %v, want supergroup", captured[0].Meta["telegram_chat_type"])
	}
}

func TestHandleUpdateGroupReplyToBotAdmittedInMentionsMode(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "@alice")
	adapter.username = "acolyte_bot"
	adapter.botID = 12345
	if err := st.CommTG().SetSetting(groupModeSetting, groupModeMentions); err != nil {
		t.Fatalf("SetSetting() error: %v", err)
	}
	captured := 0
	adapter.sink = func(context.Context, envelope.Envelope) error { captured++; return nil }

	update := &models.Update{ID: 202, Message: &models.Message{
		ID:   22,
		From: &models.User{ID: 42, Username: "alice"},
		Chat: models.Chat{ID: -100123, Type: models.ChatTypeSupergroup},
		Text: "yes, go ahead",
		ReplyToMessage: &models.Message{
			From: &models.User{ID: 12345, Username: "acolyte_bot"},
		},
	}}
	adapter.handleUpdate(context.Background(), nil, update)

	if captured != 1 {
		t.Errorf("captured = %d, want 1 reply addressed to the bot", captured)
	}
}

func TestHandleUpdateMentionsModeWithoutIdentityFailsOpen(t *testing.T) {
	adapter, _, st, _ := newTestAdapter(t, "@alice")
	// The bot identity is unresolved (no username, no bot id).
	if err := st.CommTG().SetSetting(groupModeSetting, groupModeMentions); err != nil {
		t.Fatalf("SetSetting() error: %v", err)
	}
	captured := 0
	adapter.sink = func(context.Context, envelope.Envelope) error { captured++; return nil }

	update := &models.Update{ID: 204, Message: &models.Message{
		ID:   24,
		From: &models.User{ID: 42, Username: "alice"},
		Chat: models.Chat{ID: -100123, Type: models.ChatTypeSupergroup},
		Text: "just chatting",
	}}
	adapter.handleUpdate(context.Background(), nil, update)

	if captured != 1 {
		t.Errorf("captured = %d, want 1: an unresolved bot identity must not drop group messages", captured)
	}
}

func TestHandleUpdateGroupIgnoresUnknownUser(t *testing.T) {
	adapter, api, st, _ := newTestAdapter(t, "@alice")
	called := false
	adapter.sink = func(context.Context, envelope.Envelope) error { called = true; return nil }
	update := &models.Update{ID: 203, Message: &models.Message{
		ID:   23,
		From: &models.User{ID: 43, Username: "bob"},
		Chat: models.Chat{ID: -100123, Type: models.ChatTypeGroup},
		Text: "let me in",
	}}
	adapter.handleUpdate(context.Background(), nil, update)

	if called {
		t.Error("sink was called for an unauthorized group message")
	}
	if messages := api.messages(); len(messages) != 0 {
		t.Errorf("refusal must not be broadcast in a group, sent: %+v", messages)
	}
	if chats, err := st.CommTG().ListChats(); err != nil || len(chats) != 0 {
		t.Errorf("chats = %+v, %v", chats, err)
	}
}
