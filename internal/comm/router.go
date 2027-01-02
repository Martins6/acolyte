package comm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/martins6/acolyte/internal/envelope"
	"github.com/martins6/acolyte/internal/lock"
	"github.com/martins6/acolyte/internal/opencode"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/store"
	"github.com/martins6/acolyte/internal/store/commtg"
)

// StoreProvider opens a per-agent store with a release function.
type StoreProvider interface {
	Acquire(workspace string) (*store.Store, func(), error)
}

// TurnRunner drives one real user turn.
type TurnRunner interface {
	RunUserTurn(ctx context.Context, sessionID, text string, cfg opencode.TurnConfig) (*opencode.TurnResult, error)
}

// TurnProber is the optional recovery half of a turn runner. A runner that
// implements it can re-collect a turn that was admitted before a restart
// without waiting and without admitting it again.
type TurnProber interface {
	GetSession(ctx context.Context, sessionID string) (*opencode.SessionInfo, error)
	NextInputID(ctx context.Context, sessionID, markerID string) (string, bool, error)
	CollectDelivered(ctx context.Context, sessionID, markerID string) (*opencode.TurnResult, bool, error)
	InboxPending(ctx context.Context, sessionID, itemID string) (bool, error)
	Interrupt(ctx context.Context, sessionID string) error
}

// resumeGraceWindow is how long a stranded turn may sit before recovery abandons
// it. It is a variable so tests can shorten it.
var resumeGraceWindow = 5 * time.Minute

// sessionLockWait bounds how long recovery waits for a live turn's session lock
// before leaving the row for the next pass. A live turn holds this lock for its
// whole duration, so waiting without a bound would stall replay.
var sessionLockWait = 10 * time.Second

// maxResumeAttempts bounds how many times recovery re-admits one message before
// settling it with an explicit notice.
const maxResumeAttempts = 2

// ReconcileOutcome reports what recovery found for an admitted inbound.
type ReconcileOutcome int

const (
	// ReconcileStillPending means the turn is queued or running and should be
	// left alone; a later pass will look again.
	ReconcileStillPending ReconcileOutcome = iota
	// ReconcileRecovered means the turn's reply was collected and queued.
	ReconcileRecovered
	// ReconcileStranded means the input was admitted but never executed, so
	// recovery may re-admit it.
	ReconcileStranded
	// ReconcileUnrecoverable means the marker cannot produce a reply and the
	// inbound must be settled explicitly instead of retried forever.
	ReconcileUnrecoverable
	// ReconcileReAdmitted means recovery abandoned the stranded turn and reset
	// the row for a fresh admission on the next pass.
	ReconcileReAdmitted
)

// String renders the outcome for logs.
func (o ReconcileOutcome) String() string {
	switch o {
	case ReconcileRecovered:
		return "recovered"
	case ReconcileStranded:
		return "stranded"
	case ReconcileUnrecoverable:
		return "unrecoverable"
	case ReconcileReAdmitted:
		return "re-admitted"
	default:
		return "still-pending"
	}
}

// Outbound routes an outbound envelope to the agent's Communication adapter.
type Outbound func(ctx context.Context, agent registry.Agent, env envelope.Envelope) error

// EventRecorder builds the per-turn event handler for an agent. A nil factory
// leaves TurnConfig.OnEvent unset.
type EventRecorder func(agent registry.Agent, st *store.Store) opencode.EventHandler

// RouterOptions configures the inbound turn router.
type RouterOptions struct {
	Stores         StoreProvider
	Turn           TurnRunner
	Outbound       Outbound
	EventRecorder  EventRecorder
	Now            func() time.Time
	MaxConcurrency int
}

// Router admits inbound envelopes into sessions and sends replies through the
// agent's Communication adapter. Turns always run and persist even when the
// outbound channel is unavailable.
type Router struct {
	stores   StoreProvider
	turn     TurnRunner
	outbound Outbound
	events   EventRecorder
	now      func() time.Time
	sem      chan struct{}

	lockMu sync.Mutex
	locks  map[string]*threadLock
}

type threadLock struct {
	mu   sync.Mutex
	refs int
}

// NewRouter validates and builds a router.
func NewRouter(opts RouterOptions) (*Router, error) {
	if opts.Stores == nil {
		return nil, fmt.Errorf("comm: store provider is required")
	}
	if opts.Turn == nil {
		return nil, fmt.Errorf("comm: turn runner is required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxConcurrency <= 0 {
		opts.MaxConcurrency = 4
	}
	return &Router{
		stores:   opts.Stores,
		turn:     opts.Turn,
		outbound: opts.Outbound,
		events:   opts.EventRecorder,
		now:      opts.Now,
		sem:      make(chan struct{}, opts.MaxConcurrency),
		locks:    map[string]*threadLock{},
	}, nil
}

// HandleInbound runs one inbound envelope as a user turn and routes the reply.
func (r *Router) HandleInbound(ctx context.Context, agent registry.Agent, env envelope.Envelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	if env.Direction != envelope.DirectionIn {
		return fmt.Errorf("comm: inbound envelope has direction %q", env.Direction)
	}
	if strings.TrimSpace(agent.Workspace) == "" {
		return fmt.Errorf("comm: agent workspace is required")
	}

	unlock := r.lockThread(env.Thread)
	defer unlock()

	text := turnPrompt(env)
	if text == "" {
		return fmt.Errorf("comm: inbound envelope has no text or media")
	}

	st, release, err := r.stores.Acquire(agent.Workspace)
	if err != nil {
		return fmt.Errorf("comm: open agent store: %w", err)
	}
	defer release()

	if name, mention, ok := ParseCommand(env.Content.Text); ok && name == CommandNew && commandAddressedToBot(mention, env.Meta) {
		if _, err := st.Orch().DeleteSession(env.Thread); err != nil {
			return fmt.Errorf("comm: reset session for thread %q: %w", env.Thread, err)
		}
		if err := r.sendReply(ctx, st, agent, env, nil, NewSessionReply); err != nil {
			return err
		}
		return nil
	}

	sessionID := ""
	if session, ok, err := st.Orch().GetSessionByThread(env.Thread); err != nil {
		return err
	} else if ok {
		sessionID = session.OpenCodeSessionID
	}

	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.sem }()

	// Record admission intent before the prompt. If every later marker write
	// fails, this durable timestamp stops replay from re-admitting a message
	// that OpenCode may already be executing.
	if err := st.CommTG().MarkInboundAdmissionStarted(env.ID, r.now()); err != nil &&
		!errors.Is(err, commtg.ErrInboundNotFound) {
		return fmt.Errorf("comm: record admission intent: %w", err)
	}

	// Turns are not bounded by wall-clock time. A long tool run is legitimate
	// work, and the recovery marker plus the channel's slow-turn notice cover
	// the "still running" case without killing it.
	cfg := opencode.TurnConfig{Workspace: agent.Workspace, Thread: env.Thread}
	cfg.OnInteraction = InteractionRecorder(agent, st)
	if r.events != nil {
		cfg.OnEvent = r.events(agent, st)
	}
	// Persist the marker the moment the input is admitted. Recovery re-collects
	// by this pair instead of admitting the message a second time. The same
	// hook arms the Telegram slow-turn notice; the notice is outbox-only, so
	// the agent never sees it.
	admitted := false
	var noticeDone atomic.Bool
	var noticeTimer atomic.Pointer[time.Timer]
	var noticeMu sync.Mutex
	var stopNoticeOnce sync.Once
	stopNotice := func() {
		stopNoticeOnce.Do(func() {
			noticeDone.Store(true)
			if timer := noticeTimer.Load(); timer != nil {
				timer.Stop()
			}
			// Wait for a notice that already started. The callback checks
			// noticeDone under noticeMu, so once this returns no notice can
			// be enqueued after the final reply.
			noticeMu.Lock()
			noticeMu.Unlock()
		})
	}
	defer stopNotice()
	cfg.OnAdmitted = func(admittedTurn opencode.Admitted) error {
		// The callback only runs after OpenCode accepted the input, so the turn
		// exists even if persisting the marker below fails.
		admitted = true
		if err := st.CommTG().MarkInboundAdmitted(env.ID, admittedTurn.SessionID, admittedTurn.InputID, r.now()); err != nil {
			if !errors.Is(err, commtg.ErrInboundNotFound) {
				return err
			}
		}
		delay := r.stillProcessingAfter(st)
		if env.Channel != telegramChannel || delay <= 0 {
			return nil
		}
		noticeTimer.Store(time.AfterFunc(delay, func() {
			noticeMu.Lock()
			defer noticeMu.Unlock()
			if noticeDone.Load() {
				return
			}
			if err := r.sendStillProcessing(context.WithoutCancel(ctx), agent, env); err != nil {
				// The marker is already durable, so a status message must never
				// fail the turn.
				log.Printf("comm: enqueue still-processing notice for %s: %v", env.ID, err)
			}
		}))
		return nil
	}
	result, turnErr := r.turn.RunUserTurn(ctx, sessionID, text, cfg)
	// Stop the slow-turn notice before routing the reply: a notice that
	// started concurrently must be enqueued before the final reply, never
	// after it.
	stopNotice()
	if result != nil && result.SessionID != "" {
		if _, err := st.Orch().UpsertSession(env.Thread, result.SessionID, r.now()); err != nil && turnErr == nil {
			turnErr = err
		}
	}

	if turnErr != nil {
		if admitted {
			// The callback means OpenCode accepted the input, so recovery owns
			// the reply even if the marker write failed. Try the idempotent
			// write once more from the returned marker.
			markerErr := errors.New("admitted marker was not returned")
			if result != nil && strings.TrimSpace(result.SessionID) != "" && strings.TrimSpace(result.InputID) != "" {
				markerErr = st.CommTG().MarkInboundAdmitted(env.ID, result.SessionID, result.InputID, r.now())
				if errors.Is(markerErr, commtg.ErrInboundNotFound) {
					markerErr = nil
				}
			}
			if markerErr != nil {
				// The marker cannot be persisted, but the turn may be running.
				// Record a durable indeterminate state so replay never
				// re-admits it and duplicates the work, then settle honestly.
				sessionID := ""
				if result != nil {
					sessionID = result.SessionID
				}
				if indErr := st.CommTG().MarkInboundAdmissionIndeterminate(env.ID, sessionID, r.now()); indErr != nil {
					return fmt.Errorf("%v: persist admitted marker: %v (indeterminate state: %w)", turnErr, markerErr, indErr)
				}
				notice := SystemNotice(indeterminateNotice)
				if settleErr := r.settleNotice(ctx, st, agent, env, notice); settleErr != nil {
					return fmt.Errorf("%v: %w", turnErr, settleErr)
				}
			}
			return turnErr
		}
		var promptErr *opencode.PromptError
		if errors.As(turnErr, &promptErr) && promptErr.Ambiguous {
			// The prompt may have been accepted even though its response was
			// lost. Keep the admission intent so replay settles the row as
			// indeterminate instead of submitting it a second time.
			return turnErr
		}
		// No callback means OpenCode never accepted the input. Clear the intent
		// so replay may admit it; if clearing fails, leave the row for recovery
		// rather than risk a second execution.
		if clearErr := st.CommTG().ClearInboundAdmission(env.ID); clearErr != nil &&
			!errors.Is(clearErr, commtg.ErrInboundNotFound) {
			log.Printf("comm: clear admission intent for %s: %v", env.ID, clearErr)
			return fmt.Errorf("%v: clear admission intent: %w", turnErr, clearErr)
		}
		if sendErr := r.sendReply(ctx, st, agent, env, result, fmt.Sprintf("Error: %v", turnErr)); sendErr != nil {
			return fmt.Errorf("%v: %w", turnErr, sendErr)
		}
		if err := r.linkInbound(st, env, result); err != nil {
			return err
		}
		_ = st.CommTG().ClearInboundReply(env.ID)
		return turnErr
	}
	sent := false
	if result != nil && strings.TrimSpace(result.ResponseText) != "" {
		if err := r.sendReply(ctx, st, agent, env, result, result.ResponseText); err != nil {
			return err
		}
		sent = true
	}
	if err := r.linkInbound(st, env, result); err != nil {
		return err
	}
	if sent {
		_ = st.CommTG().ClearInboundReply(env.ID)
	}
	return nil
}

// Reconcile settles an inbound whose turn was admitted earlier. It is the
// recovery counterpart to HandleInbound: it never admits a new turn, it only
// looks at the marker already recorded on the inbound row.
//
// Callers must hold the inbound claim. The router's thread lock also serializes
// the probe with new admissions, so a busy-session decision cannot race a turn
// that is starting on the same thread.
func (r *Router) Reconcile(ctx context.Context, agent registry.Agent, env envelope.Envelope) (ReconcileOutcome, error) {
	unlock := r.lockThread(env.Thread)
	defer unlock()
	return r.reconcile(ctx, agent, env)
}

func (r *Router) reconcile(ctx context.Context, agent registry.Agent, env envelope.Envelope) (ReconcileOutcome, error) {
	prober, ok := r.turn.(TurnProber)
	if !ok {
		return ReconcileUnrecoverable, fmt.Errorf("comm: turn runner does not support recovery")
	}

	st, release, err := r.stores.Acquire(agent.Workspace)
	if err != nil {
		return ReconcileStillPending, fmt.Errorf("comm: open agent store: %w", err)
	}
	defer release()

	item, found, err := st.CommTG().GetInboxByEnvelope(env.ID)
	if err != nil {
		return ReconcileStillPending, err
	}
	if !found {
		return ReconcileUnrecoverable, fmt.Errorf("comm: inbound %q not found", env.ID)
	}
	marker := strings.TrimSpace(item.OpenCodeMessageID)
	sessionID := strings.TrimSpace(item.OpenCodeSessionID)

	if marker == "" || sessionID == "" {
		if item.AdmittedAt != nil {
			// OpenCode accepted this input but its marker was never saved.
			// Re-admitting could run the same request twice, so settle with an
			// honest notice instead.
			notice := SystemNotice(indeterminateNotice)
			if err := r.settleNotice(ctx, st, agent, env, notice); err != nil {
				return ReconcileUnrecoverable, err
			}
			return ReconcileUnrecoverable, nil
		}
		// Nothing was admitted, so there is nothing to collect. The caller
		// falls back to normal admission.
		return ReconcileStillPending, nil
	}

	info, err := prober.GetSession(ctx, sessionID)
	if err != nil {
		if opencode.IsPermanentError(err) {
			return r.settleProbeFailure(ctx, st, agent, env)
		}
		// A transient service error must not settle the message; look again.
		return ReconcileStillPending, err
	}
	if info.Time.InFlight() {
		active, queued, unknown, err := r.sessionTurnState(ctx, prober, sessionID, marker)
		if err != nil {
			if opencode.IsPermanentError(err) {
				return r.settleProbeFailure(ctx, st, agent, env)
			}
			return ReconcileStillPending, err
		}
		if queued || unknown || active {
			if (queued || active) && env.Channel == telegramChannel {
				if delay := r.stillProcessingAfter(st); delay > 0 && turnElapsed(item, r.now()) >= delay {
					if err := r.sendStillProcessing(ctx, agent, env); err != nil {
						log.Printf("comm: enqueue still-processing notice for %s: %v", env.ID, err)
					}
				}
			}
			// This input has not executed yet, or it owns a session that is
			// still running. Turns have no wall-clock deadline: recovery waits
			// for the turn to finish instead of interrupting it.
			return ReconcileStillPending, nil
		}
		// A later turn owns the session, so this marker's turn is already
		// finished. Fall through and collect its output.
	}

	result, delivered, err := prober.CollectDelivered(ctx, sessionID, marker)
	if err != nil {
		if errors.Is(err, opencode.ErrTurnTruncated) {
			// The marker is older than the collection window and its output
			// cannot be bounded. Retrying will never change that, so settle
			// with an explicit notice instead of looping forever.
			notice := SystemNotice("your message was processed, but its output exceeded the collection window and could not be recovered. Send it again to retry.")
			if settleErr := r.settleNotice(ctx, st, agent, env, notice); settleErr != nil {
				return ReconcileUnrecoverable, settleErr
			}
			return ReconcileUnrecoverable, nil
		}
		if opencode.IsPermanentError(err) {
			return r.settleProbeFailure(ctx, st, agent, env)
		}
		return ReconcileStillPending, err
	}
	if delivered {
		if result == nil || strings.TrimSpace(result.ResponseText) == "" {
			// A finished turn with no text cannot be delivered as a reply.
			// Settle it with a notice instead of marking it processed silently.
			notice := SystemNotice("your message was processed, but the turn finished without a reply. Send it again to retry.")
			if err := r.settleNotice(ctx, st, agent, env, notice); err != nil {
				return ReconcileUnrecoverable, err
			}
			return ReconcileUnrecoverable, nil
		}
		if err := r.sendReply(ctx, st, agent, env, result, result.ResponseText); err != nil {
			return ReconcileRecovered, err
		}
		_ = st.CommTG().ClearInboundReply(env.ID)
		return ReconcileRecovered, nil
	}

	// Idle with no reply. Either the input is still queued (it never executed)
	// or it was consumed and produced nothing.
	pending, err := prober.InboxPending(ctx, sessionID, marker)
	if err != nil {
		if opencode.IsPermanentError(err) {
			return r.settleProbeFailure(ctx, st, agent, env)
		}
		return ReconcileStillPending, err
	}
	if pending {
		return ReconcileStranded, nil
	}
	// Consumed with nothing to collect: terminal. Settle it with an explicit
	// notice so replay cannot retry it forever.
	notice := SystemNotice("your message was processed, but no reply could be recovered. Send it again to retry.")
	if err := r.settleNotice(ctx, st, agent, env, notice); err != nil {
		return ReconcileUnrecoverable, err
	}
	return ReconcileUnrecoverable, nil
}

// lockForRecovery takes the per-session turn lock shared by every producer
// (router turns, cron, OutboxSink). It releases the returned function.
func (r *Router) lockForRecovery(ctx context.Context, sessionID string) (func(), error) {
	lockCtx, cancel := context.WithTimeout(ctx, sessionLockWait)
	defer cancel()
	held, err := lock.AcquireSession(lockCtx, sessionID)
	if err != nil {
		return nil, err
	}
	return func() { _ = held.Release() }, nil
}

// sessionTurnState reports whether this marker's turn owns a busy session.
// active is true when the marker is the head turn; queued is true when the
// input has not been delivered yet; unknown is true when the bounded timeline
// cannot prove either way. Callers must never interrupt on unknown ownership.
func (r *Router) sessionTurnState(ctx context.Context, prober TurnProber, sessionID, marker string) (active, queued, unknown bool, err error) {
	pending, err := prober.InboxPending(ctx, sessionID, marker)
	if err != nil {
		return false, false, false, err
	}
	if pending {
		return false, true, false, nil
	}
	next, found, err := prober.NextInputID(ctx, sessionID, marker)
	if err != nil {
		return false, false, false, err
	}
	if !found {
		return false, false, true, nil
	}
	if next == "" {
		return true, false, false, nil
	}
	// If the next input is still queued, the marker's turn is the head turn.
	// If it was delivered, a later turn owns the session and the marker is done.
	nextPending, err := prober.InboxPending(ctx, sessionID, next)
	if err != nil {
		return false, false, false, err
	}
	return nextPending, false, false, nil
}

// Recover applies the escalation policy on top of Reconcile. A stranded turn is
// left alone until the grace window passes; then it is abandoned, and the
// message is re-admitted into a fresh session. When the attempt budget runs out
// the message is settled with an explicit notice instead of retrying forever.
func (r *Router) Recover(ctx context.Context, agent registry.Agent, env envelope.Envelope) (ReconcileOutcome, error) {
	unlock := r.lockThread(env.Thread)
	defer unlock()
	outcome, err := r.reconcile(ctx, agent, env)
	if err != nil || outcome != ReconcileStranded {
		return outcome, err
	}

	st, release, err := r.stores.Acquire(agent.Workspace)
	if err != nil {
		return ReconcileStillPending, fmt.Errorf("comm: open agent store: %w", err)
	}
	defer release()

	item, found, err := st.CommTG().GetInboxByEnvelope(env.ID)
	if err != nil {
		return ReconcileStillPending, err
	}
	if !found {
		return ReconcileStillPending, nil
	}
	if !resumeGraceElapsed(item, r.now()) {
		return ReconcileStillPending, nil
	}
	if strings.TrimSpace(item.PendingEnvelope) == "" || item.ResumeAttempts >= maxResumeAttempts {
		// Either the payload needed to re-admit is gone, or the budget is spent.
		// Retrying is pointless, so settle the message honestly instead of
		// dropping it silently.
		if err := r.settleUnrecoverable(ctx, st, agent, env, item); err != nil {
			return ReconcileUnrecoverable, err
		}
		return ReconcileUnrecoverable, nil
	}

	prober, ok := r.turn.(TurnProber)
	if !ok {
		return ReconcileUnrecoverable, fmt.Errorf("comm: turn runner does not support recovery")
	}
	// Hold the session turn lock across the recheck and the interrupt. A cron
	// or OutboxSink turn can otherwise start between the idle probe and the
	// interrupt, and recovery would stop newer work.
	releaseLock, lockErr := r.lockForRecovery(ctx, item.OpenCodeSessionID)
	if lockErr != nil {
		log.Printf("comm: wait for session lock %s before abandoning turn: %v", item.OpenCodeSessionID, lockErr)
		return ReconcileStillPending, nil
	}
	defer releaseLock()

	// A live admission may have settled or replaced the row while we waited.
	current, found, err := st.CommTG().GetInboxByEnvelope(env.ID)
	if err != nil {
		return ReconcileStillPending, err
	}
	if !found || current.ProcessedAt != nil || current.OpenCodeMessageID != item.OpenCodeMessageID {
		return ReconcileStillPending, nil
	}
	item = current
	info, err := prober.GetSession(ctx, item.OpenCodeSessionID)
	if err != nil {
		if opencode.IsPermanentError(err) {
			return r.settleProbeFailure(ctx, st, agent, env)
		}
		return ReconcileStillPending, err
	}
	if info != nil && info.Time.InFlight() {
		return ReconcileStillPending, nil
	}
	queued, err := prober.InboxPending(ctx, item.OpenCodeSessionID, item.OpenCodeMessageID)
	if err != nil {
		return ReconcileStillPending, err
	}
	if !queued {
		// The input executed while we waited; hand it back for a fresh
		// reconcile instead of interrupting whatever now owns the session.
		return ReconcileStillPending, nil
	}

	// Abandon the stranded turn: settle the wedged session, forget the thread's
	// session mapping, and clear the marker so the next pass admits the message
	// into a fresh session exactly like a new one. Nothing ran, so nothing that
	// follows is duplicated.
	if err := prober.Interrupt(ctx, item.OpenCodeSessionID); err != nil {
		return ReconcileStillPending, err
	}
	if _, err := st.Orch().DeleteSession(env.Thread); err != nil {
		return ReconcileStillPending, err
	}
	if err := st.CommTG().RecordResumeAttempt(env.ID, "abandoned a turn that never executed"); err != nil {
		return ReconcileStillPending, err
	}
	return ReconcileReAdmitted, nil
}

// resumeGraceElapsed reports whether a stranded turn has waited long enough to
// be considered dead rather than slow.
func resumeGraceElapsed(item commtg.InboxItem, now time.Time) bool {
	return turnElapsed(item, now) >= resumeGraceWindow
}

// turnElapsed measures from admission, falling back to receipt when admission
// never completed.
func turnElapsed(item commtg.InboxItem, now time.Time) time.Duration {
	start := item.ReceivedAt
	if item.AdmittedAt != nil {
		start = *item.AdmittedAt
	}
	return now.Sub(start)
}

// settleProbeFailure turns a permanent probe failure into a terminal notice.
// The session or marker is gone, so retrying can never produce a reply.
func (r *Router) settleProbeFailure(ctx context.Context, st *store.Store, agent registry.Agent, env envelope.Envelope) (ReconcileOutcome, error) {
	notice := SystemNotice("your message could not be recovered because its session can no longer be read. Send it again to retry.")
	if err := r.settleNotice(ctx, st, agent, env, notice); err != nil {
		return ReconcileUnrecoverable, err
	}
	return ReconcileUnrecoverable, nil
}

// settleNotice sends a terminal operator notice and marks the inbound
// processed, so replay cannot retry a turn that can never produce a reply. The
// notice identity (sys_<inbound>) is stable, so a failed mark can safely be
// retried without duplicating the message.
func (r *Router) settleNotice(ctx context.Context, st *store.Store, agent registry.Agent, env envelope.Envelope, notice string) error {
	if err := r.sendSystemNotice(ctx, st, agent, env, notice); err != nil {
		return err
	}
	return st.CommTG().MarkInboundProcessedUnconditional(env.ID, r.now())
}

// settleUnrecoverable stops a message from looping forever and tells the user
// the truth: the request was not completed and nothing was delivered for it.
func (r *Router) settleUnrecoverable(ctx context.Context, st *store.Store, agent registry.Agent, env envelope.Envelope, item commtg.InboxItem) error {
	notice := SystemNotice(fmt.Sprintf(
		"your message from %s could not be completed after %d recovery attempts, and no reply was delivered. Send it again to retry.",
		item.ReceivedAt.UTC().Format("15:04 UTC"), item.ResumeAttempts))
	return r.settleNotice(ctx, st, agent, env, notice)
}

const (
	// telegramChannel scopes the slow-turn notice to the Telegram module.
	telegramChannel = "telegram"
	// stillProcessingSetting is the per-agent Telegram notice delay.
	stillProcessingSetting = "telegram.still_processing_after"
	// defaultStillProcessingAfter is used when the setting is absent.
	defaultStillProcessingAfter = 15 * time.Minute
	// stillProcessingText is fixed: the notice is generated by the application,
	// never by the agent, and is delivered outbox-only.
	stillProcessingText = "still processing your message."
)

// indeterminateNotice is used when admission was confirmed but no marker can be
// persisted. It must not promise a safe retry while the original turn may run.
const indeterminateNotice = "your message could not be tracked reliably, so it was not retried automatically to avoid running it twice. Check whether it is still running before sending it again."

// stillProcessingAfter reads the Telegram slow-turn notice delay. A missing or
// invalid setting falls back to the default; "off" disables the notice.
func (r *Router) stillProcessingAfter(st *store.Store) time.Duration {
	raw, ok, err := st.CommTG().GetSetting(stillProcessingSetting)
	if err != nil || !ok {
		return defaultStillProcessingAfter
	}
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "off" {
		return 0
	}
	delay, err := time.ParseDuration(value)
	if err != nil || delay <= 0 {
		return defaultStillProcessingAfter
	}
	return delay
}

// sendStillProcessing enqueues the Telegram slow-turn notice for an admitted
// inbound. The ID is stable (`notice_<inbound>`) and the outbox is unique on it,
// so the live timer and recovery collapse to one row. The identity is distinct
// from the legacy `ack_<inbound>` row, so an upgrade cannot collide with an
// already-sent admission acknowledgement. It never writes the inbound reply
// slot, so the agent's session never sees the notice and the final reply keeps
// its own identity.
func (r *Router) sendStillProcessing(ctx context.Context, agent registry.Agent, in envelope.Envelope) error {
	if r.outbound == nil {
		return nil
	}
	out := envelope.New(envelope.DirectionOut, in.Channel, in.Thread, in.To, in.From,
		envelope.Content{Type: envelope.ContentText, Text: SystemNotice(stillProcessingText)})
	if id := stillProcessingEnvelopeID(in.ID); id != "" {
		out.ID = id
	}
	out.Meta = map[string]any{
		"agent":              agent.Name,
		"source_envelope_id": in.ID,
		"kind":               "still-processing",
	}
	if in.Meta != nil {
		if value, ok := in.Meta["telegram_message_id"]; ok {
			out.Meta["reply_to_message_id"] = value
		}
	}
	return r.outbound(ctx, agent, out)
}

// sendSystemNotice queues an operator notice on its own outbound identity. It
// never reuses the reply identity, so a notice can never be mistaken for, or
// collide with, recovered agent text.
func (r *Router) sendSystemNotice(ctx context.Context, st *store.Store, agent registry.Agent, in envelope.Envelope, text string) error {
	if r.outbound == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	out := envelope.New(envelope.DirectionOut, in.Channel, in.Thread, in.To, in.From,
		envelope.Content{Type: envelope.ContentText, Text: text})
	out.ID = "sys_" + in.ID
	out.Meta = map[string]any{
		"agent":              agent.Name,
		"source_envelope_id": in.ID,
		"kind":               "system-notice",
	}
	if in.Meta != nil {
		if value, ok := in.Meta["telegram_message_id"]; ok {
			out.Meta["reply_to_message_id"] = value
		}
	}
	pending := PendingReply{
		ID:      out.ID,
		Text:    text,
		ReplyTo: routerMetaInt64(out.Meta["reply_to_message_id"]),
	}
	raw, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	if err := st.CommTG().SetInboundReply(in.ID, string(raw)); err != nil &&
		!errors.Is(err, commtg.ErrInboundNotFound) {
		return err
	}
	return r.outbound(ctx, agent, out)
}

const (
	mediaPathLinePrefix = "File located at: "
	// telegramChatTypeMeta carries the Telegram chat type ("private", "group",
	// "supergroup", "channel") on inbound envelopes.
	telegramChatTypeMeta = "telegram_chat_type"
)

// turnPrompt renders the text admitted into the OpenCode session for one
// inbound envelope: the content plus media path markers, labelled with the
// sender when the chat is shared. A private chat has a single participant and
// stays unlabelled; a group session mixes several speakers, so the agent is
// told who said what.
func turnPrompt(env envelope.Envelope) string {
	text := buildInboundPrompt(env.Content.Text, env.Content.Media)
	if text == "" || !sharedChat(env.Meta) {
		return text
	}
	label := senderLabel(env.From)
	if label == "" {
		return text
	}
	return label + ": " + text
}

// sharedChat reports whether the inbound came from a multi-participant chat.
// The Telegram adapter records the chat type on every inbound envelope; only
// group and supergroup chats are shared. A missing or private chat type keeps
// the unlabelled prompt.
func sharedChat(meta map[string]any) bool {
	chatType, _ := meta[telegramChatTypeMeta].(string)
	return chatType == "group" || chatType == "supergroup"
}

// senderLabel names the participant behind a shared-chat inbound: @username
// when the channel knows one, otherwise user <id>.
func senderLabel(from envelope.Party) string {
	name := strings.TrimSpace(from.Name)
	if name != "" {
		if strings.HasPrefix(name, "@") {
			return name
		}
		return "@" + name
	}
	if id := strings.TrimSpace(from.ID); id != "" {
		return "user " + id
	}
	return ""
}

// buildInboundPrompt combines envelope text with resolved media paths. A path
// already present as an exact marker line (for example the richer prompt built
// by the Telegram adapter) is not repeated.
func buildInboundPrompt(text string, media []string) string {
	text = strings.TrimSpace(text)
	for _, path := range media {
		if path == "" || hasMediaPathLine(text, path) {
			continue
		}
		if text != "" {
			text += "\n"
		}
		text += mediaPathLinePrefix + path
	}
	return text
}

// hasMediaPathLine reports whether text contains an exact
// "File located at: <path>" line for path.
func hasMediaPathLine(text, path string) bool {
	if path == "" {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), mediaPathLinePrefix); ok && rest == path {
			return true
		}
	}
	return false
}

func (r *Router) linkInbound(st *store.Store, env envelope.Envelope, result *opencode.TurnResult) error {
	if result == nil || result.InputID == "" {
		return nil
	}
	if err := st.CommTG().LinkInbound(env.ID, result.SessionID, result.InputID); err != nil &&
		!errors.Is(err, commtg.ErrInboundNotFound) {
		return err
	}
	return nil
}

func (r *Router) sendReply(ctx context.Context, st *store.Store, agent registry.Agent, in envelope.Envelope, result *opencode.TurnResult, text string) error {
	if r.outbound == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	out := envelope.New(envelope.DirectionOut, in.Channel, in.Thread, in.To, in.From,
		envelope.Content{Type: envelope.ContentText, Text: text})
	// Derive a stable ID from the inbound envelope. The outbox is unique on
	// envelope_id, so repeating or racing a reply for one inbound collapses to
	// a single row instead of double-sending.
	if id := replyEnvelopeID(in.ID); id != "" {
		out.ID = id
	}
	out.Meta = map[string]any{"agent": agent.Name, "source_envelope_id": in.ID}
	if result != nil {
		if result.SessionID != "" {
			out.Meta["opencode_session_id"] = result.SessionID
		}
		if len(result.MessageIDs) > 0 {
			out.Meta["source_message_id"] = result.MessageIDs[len(result.MessageIDs)-1]
		}
	}
	if in.Meta != nil {
		if value, ok := in.Meta["telegram_message_id"]; ok {
			out.Meta["reply_to_message_id"] = value
		}
	}

	pending := PendingReply{
		ID:                out.ID,
		Text:              text,
		ReplyTo:           routerMetaInt64(out.Meta["reply_to_message_id"]),
		OpenCodeSessionID: routerMetaString(out.Meta["opencode_session_id"]),
		InputID:           routerResultInputID(result),
		SourceMessageID:   routerMetaString(out.Meta["source_message_id"]),
	}
	raw, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	if err := st.CommTG().SetInboundReply(in.ID, string(raw)); err != nil &&
		!errors.Is(err, commtg.ErrInboundNotFound) {
		return err
	}
	return r.outbound(ctx, agent, out)
}

// replyEnvelopeID returns the stable outbox identity for the reply to an
// inbound envelope. An empty inbound ID yields no override so a malformed
// inbound cannot make unrelated replies collide.
func replyEnvelopeID(inboundID string) string {
	inboundID = strings.TrimSpace(inboundID)
	if inboundID == "" {
		return ""
	}
	return "out_" + inboundID
}

// stillProcessingEnvelopeID returns the stable outbox identity for the
// Telegram slow-turn notice. It is deliberately distinct from both the reply
// identity and the legacy ack_<inbound> identity, so the notice can never
// suppress the reply or collide with an acknowledgement persisted by an older
// version.
func stillProcessingEnvelopeID(inboundID string) string {
	inboundID = strings.TrimSpace(inboundID)
	if inboundID == "" {
		return ""
	}
	return "notice_" + inboundID
}

func routerResultInputID(result *opencode.TurnResult) string {
	if result == nil {
		return ""
	}
	return result.InputID
}

func routerMetaInt64(value any) *int64 {
	switch typed := value.(type) {
	case int:
		out := int64(typed)
		return &out
	case int64:
		out := typed
		return &out
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed != math.Trunc(typed) {
			return nil
		}
		out := int64(typed)
		return &out
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return nil
		}
		return &parsed
	default:
		return nil
	}
}

func routerMetaString(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

func (r *Router) lockThread(thread string) func() {
	r.lockMu.Lock()
	entry := r.locks[thread]
	if entry == nil {
		entry = &threadLock{}
		r.locks[thread] = entry
	}
	entry.refs++
	r.lockMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		r.lockMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(r.locks, thread)
		}
		r.lockMu.Unlock()
	}
}
