// Package telegram implements the Telegram Communication adapter.
package telegram

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/martins6/acolyte/internal/comm"
	"github.com/martins6/acolyte/internal/envelope"
	"github.com/martins6/acolyte/internal/media"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/store"
)

const (
	// Channel is the envelope channel name.
	Channel = "telegram"
	// DefaultPollInterval is how often the outbox is drained.
	DefaultPollInterval = 5 * time.Second
	// DefaultMaxAttempts is the retry limit before a row is marked failed.
	DefaultMaxAttempts = 5
	// DefaultMaxMessageChars keeps chunks below Telegram's 4096 UTF-16-unit
	// limit (the constant name is retained for compatibility).
	DefaultMaxMessageChars = 4000
	// ServerURLEnv overrides the Telegram Bot API base URL. It exists for a
	// local Bot API server and for hermetic tests. Tokens are sent to this
	// URL, so a plain http override is only accepted for loopback hosts.
	ServerURLEnv = "ACOLYTE_TELEGRAM_API_URL"
	// AckReaction is the emoji added to an allowed inbound message to
	// acknowledge that the agent picked it up.
	AckReaction = "👀"
	// TypingRefreshInterval keeps the typing chat action alive; Telegram chat
	// actions expire after about five seconds.
	TypingRefreshInterval = 4 * time.Second
)

// botCommands is the slash-command menu registered with Telegram on Start.
var botCommands = []models.BotCommand{
	{Command: "new", Description: "Start a new session"},
}

const (
	// ackTimeout bounds the best-effort acknowledgment reaction.
	ackTimeout = 5 * time.Second
	// typingSendTimeout bounds one sendChatAction call.
	typingSendTimeout = 5 * time.Second
	// typingStopTimeout bounds how long a stopped typing loop may linger.
	typingStopTimeout = 2 * time.Second
	// commandRegistrationTimeout bounds the startup setMyCommands call.
	commandRegistrationTimeout = 10 * time.Second
)

// API is the Telegram surface the adapter uses. *bot.Bot implements it.
type API interface {
	SendMessage(ctx context.Context, params *bot.SendMessageParams) (*models.Message, error)
	SendPhoto(ctx context.Context, params *bot.SendPhotoParams) (*models.Message, error)
	GetFile(ctx context.Context, params *bot.GetFileParams) (*models.File, error)
	SendChatAction(ctx context.Context, params *bot.SendChatActionParams) (bool, error)
	SetMessageReaction(ctx context.Context, params *bot.SetMessageReactionParams) (bool, error)
	SetMyCommands(ctx context.Context, params *bot.SetMyCommandsParams) (bool, error)
	GetMe(ctx context.Context) (*models.User, error)
	Token() string
}

// Options configures one agent's Telegram adapter.
type Options struct {
	Agent           registry.Agent
	Store           *store.Store
	Token           string
	AllowedUsers    []string
	Now             func() time.Time
	PollInterval    time.Duration
	MaxAttempts     int
	MaxMessageChars int
	// ServerURL overrides the Telegram Bot API base URL. Empty falls back to
	// ServerURLEnv, then the public API.
	ServerURL string
}

// Adapter is the Communication implementation for one Telegram bot.
type Adapter struct {
	agent           registry.Agent
	store           *store.Store
	token           string
	allowed         []string
	now             func() time.Time
	pollInterval    time.Duration
	maxAttempts     int
	maxMessageChars int
	serverURL       string
	// username is this bot's own @username without the prefix, resolved on
	// Start. It is used to tell `/command@bot` mentions aimed at this bot from
	// mentions of another bot in the same chat.
	username string
	// botID is this bot's own user id, resolved on Start with username. A
	// reply to one of its messages counts as addressing it in a group chat.
	botID int64

	api  API
	bot  *bot.Bot
	sink comm.InboundSink
	// reconcile settles inbounds whose turn was admitted before a restart. It
	// is optional: without it, replay keeps its historical behavior.
	reconcile comm.Reconciler

	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	done   chan struct{}

	deliverMu sync.Mutex
	inflight  sync.Map
}

// New validates options and builds an adapter. Start performs the network
// polling; Send works without Start (useful for one-shot CLI sinks).
func New(opts Options) (*Adapter, error) {
	if strings.TrimSpace(opts.Agent.Workspace) == "" {
		return nil, fmt.Errorf("telegram: agent workspace is required")
	}
	if opts.Store == nil {
		return nil, fmt.Errorf("telegram: store is required")
	}
	if strings.TrimSpace(opts.Token) == "" {
		return nil, fmt.Errorf("telegram: token is required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultPollInterval
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = DefaultMaxAttempts
	}
	if opts.MaxMessageChars <= 0 {
		opts.MaxMessageChars = DefaultMaxMessageChars
	}
	serverURL, err := resolveServerURL(opts.ServerURL)
	if err != nil {
		return nil, err
	}
	return &Adapter{
		agent:           opts.Agent,
		store:           opts.Store,
		token:           strings.TrimSpace(opts.Token),
		allowed:         append([]string(nil), opts.AllowedUsers...),
		now:             opts.Now,
		pollInterval:    opts.PollInterval,
		maxAttempts:     opts.MaxAttempts,
		maxMessageChars: opts.MaxMessageChars,
		serverURL:       serverURL,
	}, nil
}

// resolveServerURL validates an explicit override or ServerURLEnv. An empty
// result means the public Telegram API.
func resolveServerURL(explicit string) (string, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(ServerURLEnv))
	}
	if raw == "" {
		return "", nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("telegram: invalid API server URL %q", raw)
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
		return "", fmt.Errorf("telegram: API server URL %q must use https or loopback http", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// normalizeUsername lowercases a Telegram @username and drops the prefix.
func normalizeUsername(name string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), "@"))
}

// Name returns the channel name.
func (a *Adapter) Name() string { return Channel }

// SetReconciler installs the recovery hook used for inbound rows that already
// carry an OpenCode marker. It is safe to call before or after Start.
func (a *Adapter) SetReconciler(reconcile comm.Reconciler) {
	a.mu.Lock()
	a.reconcile = reconcile
	a.mu.Unlock()
}

// Start begins Telegram polling and the outbox retry loop.
func (a *Adapter) Start(ctx context.Context, sink comm.InboundSink) error {
	a.mu.Lock()
	if a.ctx != nil {
		a.mu.Unlock()
		return fmt.Errorf("telegram: adapter already started")
	}
	a.sink = sink
	a.mu.Unlock()

	b, err := bot.New(a.token, a.botOptions()...)
	if err != nil {
		return fmt.Errorf("telegram: create bot: %w", err)
	}
	a.api = b
	a.bot = b
	// The bot's own username scopes `/command@bot` mentions. A failed lookup
	// is not fatal by itself: addressed commands are then treated as ordinary
	// text. It is fatal in mentions group mode, where the identity is the only
	// way to tell an addressed group message from chatter (see below).
	var identityErr error
	identityCtx, identityCancel := context.WithTimeout(ctx, commandRegistrationTimeout)
	if me, err := a.api.GetMe(identityCtx); err != nil {
		identityErr = err
		log.Printf("telegram: resolve bot username for %s: %v", a.agent.Name, media.RedactToken(err, a.token))
	} else if me != nil {
		a.username = normalizeUsername(me.Username)
		a.botID = me.ID
	}
	identityCancel()
	// Mentions admission recognizes messages only by this bot's own username.
	// Starting without it would silently drop every addressed group message, so
	// refuse instead; the daemon's refresh retries the adapter.
	if a.username == "" && a.groupMode() == groupModeMentions {
		if identityErr != nil {
			return fmt.Errorf("telegram: resolve bot identity for mentions group mode: %w", media.RedactToken(identityErr, a.token))
		}
		return fmt.Errorf("telegram: bot identity is unresolved for mentions group mode")
	}
	// The command menu is a convenience for users; a registration failure
	// must never stop the adapter.
	commandsCtx, commandsCancel := context.WithTimeout(ctx, commandRegistrationTimeout)
	if err := a.registerCommands(commandsCtx); err != nil {
		log.Printf("telegram: register commands for %s: %v", a.agent.Name, media.RedactToken(err, a.token))
	}
	commandsCancel()

	a.mu.Lock()
	a.ctx, a.cancel = context.WithCancel(ctx)
	a.done = make(chan struct{})
	a.wg.Add(3)
	a.mu.Unlock()

	go func() {
		defer a.wg.Done()
		b.Start(a.ctx)
	}()
	go func() {
		defer a.wg.Done()
		a.outboxLoop()
	}()
	go func() {
		defer a.wg.Done()
		a.replayLoop()
	}()
	go func() {
		a.wg.Wait()
		close(a.done)
	}()
	return nil
}

func (a *Adapter) botOptions() []bot.Option {
	options := []bot.Option{bot.WithDefaultHandler(a.handleUpdate)}
	if a.serverURL != "" {
		options = append(options, bot.WithServerURL(a.serverURL))
	}
	return options
}

// Stop terminates polling and the outbox loop.
func (a *Adapter) Stop() error {
	a.mu.Lock()
	cancel := a.cancel
	done := a.done
	a.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	if done == nil {
		return nil
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		log.Printf("telegram: shutdown timed out for agent %s", a.agent.Name)
	}
	return nil
}

func (a *Adapter) outboxLoop() {
	ticker := time.NewTicker(a.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			if err := a.deliverDue(a.ctx); err != nil {
				log.Printf("telegram: deliver outbox for %s: %v", a.agent.Name, err)
			}
		}
	}
}

// Send enqueues an outbound envelope and attempts one delivery immediately.
// Enqueue success is sufficient; transient delivery failures are retried.
func (a *Adapter) Send(env envelope.Envelope) error {
	if env.Direction != envelope.DirectionOut {
		return fmt.Errorf("telegram: outbound envelope has direction %q", env.Direction)
	}
	chatID, err := chatIDFor(env)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(env.Content.Text)
	if len(env.Content.Media) > 1 {
		return fmt.Errorf("telegram: one outbound image per envelope is supported")
	}
	mediaPath := ""
	if len(env.Content.Media) == 1 {
		mediaPath = strings.TrimSpace(env.Content.Media[0])
	}
	if text == "" && mediaPath == "" {
		return fmt.Errorf("telegram: outbound text or media is required")
	}

	// Hold the delivery lock across enqueue and the inline attempt so the
	// retry loop cannot deliver the new row between those steps.
	a.deliverMu.Lock()
	defer a.deliverMu.Unlock()

	item := commItem(env, chatID, text, a.now())
	item.MediaPath = mediaPath
	item, err = a.store.CommTG().EnqueueOutbound(item)
	if err != nil {
		return err
	}
	if item.Delivery != "pending" {
		return nil
	}
	if err := a.deliverItem(context.Background(), item); err != nil {
		log.Printf("telegram: immediate delivery for %s: %v", a.agent.Name, media.RedactToken(err, a.token))
	}
	return nil
}
