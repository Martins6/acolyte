package telegram

import (
	"strings"

	"github.com/go-telegram/bot/models"
	"github.com/martins6/acolyte/internal/comm"
)

const (
	// groupModeSetting is the per-agent group admission policy stored in
	// comm_tg_settings.
	groupModeSetting = "telegram.group_mode"
	// groupModeAll admits every allowed message in a group chat. It is the
	// default, so putting the bot in a group never silently changes what
	// reaches the agent.
	groupModeAll = "all"
	// groupModeMentions admits a group message only when it is addressed to
	// the bot: an @mention, a reply to one of its messages, or a slash command
	// aimed at it.
	groupModeMentions = "mentions"
)

// groupMode returns the group admission policy from the agent's channel
// settings. A missing, unreadable, or invalid value falls back to
// groupModeAll, the behavior groups had before the policy existed.
func (a *Adapter) groupMode() string {
	raw, ok, err := a.store.CommTG().GetSetting(groupModeSetting)
	if err != nil || !ok {
		return groupModeAll
	}
	if strings.ToLower(strings.TrimSpace(raw)) == groupModeMentions {
		return groupModeMentions
	}
	return groupModeAll
}

// admitsGroupMessage reports whether a message in a non-private chat should be
// admitted under the group admission policy.
func (a *Adapter) admitsGroupMessage(msg *models.Message) bool {
	if a.groupMode() != groupModeMentions {
		return true
	}
	if a.username == "" {
		// Start refuses mentions mode without the bot identity, but the setting
		// can flip at runtime. An unknown identity cannot recognize mentions,
		// so admit instead of silently dropping addressed messages.
		return true
	}
	return a.addressedToBot(msg)
}

// addressedToBot reports whether msg is addressed to this bot: a slash command
// aimed at it, an @username mention, or a reply to one of its messages.
func (a *Adapter) addressedToBot(msg *models.Message) bool {
	text := messageText(msg)
	if _, mention, ok := comm.ParseCommand(text); ok {
		// A command belongs to the bot its @mention names; a bare command is
		// addressed to every bot that receives it.
		return mention == "" || (a.username != "" && mention == a.username)
	}
	if mentionsUsername(text, a.username) {
		return true
	}
	return a.repliesToBot(msg)
}

// messageText is the text a message carries: Text for text messages, Caption
// for media messages.
func messageText(msg *models.Message) string {
	if text := strings.TrimSpace(msg.Text); text != "" {
		return text
	}
	return strings.TrimSpace(msg.Caption)
}

// mentionsUsername reports whether text contains an @mention of username.
// Telegram usernames are case-insensitive and use letters, digits, and
// underscores, so a match must sit on username boundaries: "@bot" does not
// match "@bot_extra" or "someone@bot".
func mentionsUsername(text, username string) bool {
	username = strings.ToLower(strings.TrimPrefix(username, "@"))
	if username == "" {
		return false
	}
	lowered := strings.ToLower(text)
	needle := "@" + username
	for offset := 0; offset < len(lowered); {
		index := strings.Index(lowered[offset:], needle)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(needle)
		if (start == 0 || !isUsernameChar(lowered[start-1])) &&
			(end == len(lowered) || !isUsernameChar(lowered[end])) {
			return true
		}
		offset = start + 1
	}
	return false
}

// isUsernameChar matches the ASCII bytes a Telegram username is made of
// (lowercased; any non-ASCII byte ends a username).
func isUsernameChar(c byte) bool {
	return c == '_' || ('a' <= c && c <= 'z') || ('0' <= c && c <= '9')
}

// repliesToBot reports whether msg replies to a message this bot sent.
func (a *Adapter) repliesToBot(msg *models.Message) bool {
	reply := msg.ReplyToMessage
	if reply == nil || reply.From == nil {
		return false
	}
	if a.botID != 0 && reply.From.ID == a.botID {
		return true
	}
	return a.username != "" && normalizeUsername(reply.From.Username) == a.username
}
