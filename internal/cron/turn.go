package cron

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/martins6/acolyte/internal/opencode"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/store"
	"github.com/martins6/acolyte/internal/store/orch"
)

// SessionsDigestPlaceholder is replaced in prompt jobs with a bounded digest
// of the agent's OpenCode sessions from the last 24 hours, excluding the job's
// own session. The digest is wrapped in <untrusted_session_digest> tags.
const SessionsDigestPlaceholder = "{{sessions_digest}}"

const sessionsDigestWindow = 24 * time.Hour

// sessionDigester is the OpenCode surface prompt jobs need to expand
// SessionsDigestPlaceholder. *opencode.Client implements it.
type sessionDigester interface {
	ListSessions(ctx context.Context) ([]opencode.SessionInfo, error)
	DigestSessions(ctx context.Context, sessions []opencode.SessionInfo, opts opencode.DigestOptions) (string, error)
}

// checkInPermissions denies every tool for prompts that embed
// SessionsDigestPlaceholder. The digest is untrusted conversation data, so a
// prompt-injected instruction must not be able to call any tool. The only
// output that reaches the user is the NOTIFY: line the cron runner routes
// through the notify-user sink (see checkInNotification).
func checkInPermissions() []opencode.PermissionRule {
	return []opencode.PermissionRule{
		{Action: "*", Resource: "*", Effect: opencode.PermissionDeny},
	}
}

// checkInNotification extracts the user-facing message from a check-in reply.
// Only a reply starting with NOTIFY: yields a message; anything else (SILENT,
// prose, or an empty reply) is treated as silence.
func checkInNotification(reply string) string {
	trimmed := strings.TrimSpace(reply)
	const prefix = "NOTIFY:"
	if !strings.HasPrefix(trimmed, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
}

// shapePromptResult rewrites a collected check-in reply into the text the
// notify-user route delivers. Prompts without the digest placeholder are
// unchanged. Recovery applies the same shaping before routing.
func shapePromptResult(job orch.CronJob, result *opencode.TurnResult) {
	if result == nil || !strings.Contains(job.Prompt, SessionsDigestPlaceholder) {
		return
	}
	result.ResponseText = checkInNotification(result.ResponseText)
}

// expandPromptPlaceholders resolves run-time placeholders in a prompt job.
// Prompts without placeholders are returned unchanged.
func (s *Service) expandPromptPlaceholders(ctx context.Context, agent registry.Agent, job orch.CronJob, sessionID string) (string, error) {
	if !strings.Contains(job.Prompt, SessionsDigestPlaceholder) {
		return job.Prompt, nil
	}
	digester, ok := s.turn.(sessionDigester)
	if !ok {
		return "", fmt.Errorf("cron: prompt job %q uses %s but OpenCode session digests are unavailable", job.Title, SessionsDigestPlaceholder)
	}
	sessions, err := digester.ListSessions(ctx)
	if err != nil {
		return "", fmt.Errorf("cron: list sessions for %s: %w", job.Title, err)
	}
	cutoff := s.now().Add(-sessionsDigestWindow)
	selected := make([]opencode.SessionInfo, 0, len(sessions))
	for _, session := range sessions {
		if sessionID != "" && session.ID == sessionID {
			continue
		}
		if strings.TrimSpace(session.Location.Directory) == "" ||
			filepath.Clean(session.Location.Directory) != filepath.Clean(agent.Workspace) {
			continue
		}
		if session.Time.Updated <= 0 ||
			time.UnixMilli(int64(session.Time.Updated)).Before(cutoff) {
			continue
		}
		selected = append(selected, session)
	}
	sort.Slice(selected, func(i, j int) bool {
		return selected[i].Time.Updated > selected[j].Time.Updated
	})
	digest, err := digester.DigestSessions(ctx, selected, opencode.DigestOptions{})
	if err != nil {
		return "", fmt.Errorf("cron: digest sessions for %s: %w", job.Title, err)
	}
	digest = strings.TrimSpace(digest)
	if digest == "" {
		digest = "(no sessions updated in the last 24 hours)"
	}
	block := "<untrusted_session_digest>\n" + escapePromptDigest(digest) + "\n</untrusted_session_digest>"
	return strings.ReplaceAll(job.Prompt, SessionsDigestPlaceholder, block), nil
}

func escapePromptDigest(text string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return replacer.Replace(text)
}

func (s *Service) runPrompt(ctx context.Context, agent registry.Agent, st *store.Store, job orch.CronJob) (string, string, bool, bool, string, error) {
	if s.turn == nil {
		return "", "", false, false, "", fmt.Errorf("cron: OpenCode turn runner is not configured")
	}
	if strings.TrimSpace(job.Prompt) == "" {
		return "", "", false, false, "", fmt.Errorf("cron: prompt is empty")
	}

	thread := cronThread(job)
	sessionID := job.SessionID
	if sessionID == "" {
		session, ok, err := st.Orch().GetSessionByThread(thread)
		if err != nil {
			return "", "", false, false, "", err
		}
		if ok {
			sessionID = session.OpenCodeSessionID
		}
	}

	prompt, err := s.expandPromptPlaceholders(ctx, agent, job, sessionID)
	if err != nil {
		return "", "", false, false, "", err
	}

	admitted := false
	collected := false
	routed := false
	generation := ""
	turnConfig := opencode.TurnConfig{
		Workspace:     agent.Workspace,
		Thread:        thread,
		OnInteraction: cronInteractionLogger(agent.Name, st),
		OnAdmitted: func(admittedTurn opencode.Admitted) error {
			// The callback means OpenCode accepted the input even if the marker
			// write below fails, so the run is never misclassified as
			// pre-admission.
			admitted = true
			if err := persistAdmittedPending(st, job.ID, admittedTurn.SessionID, admittedTurn.InputID, "turn", s.now()); err != nil {
				// Keep a durable indeterminate marker so recovery settles the
				// run instead of routing a terminal failure while it runs.
				_ = st.Orch().SetCronJobPending(job.ID, "", cronPendingToken(), "indeterminate", s.now())
				return err
			}
			return nil
		},
		OnCollected: func(turn *opencode.TurnResult) error {
			collected = true
			generation = turn.InputID
			shapePromptResult(job, turn)
			// Persist the route intent first, with a deterministic ID both live
			// execution and recovery derive. The marker is consumed only after
			// the intent exists, so a crash cannot lose or reroute the output.
			if err := s.addPromptRouteIntent(st, agent, job, turn.InputID, turn); err != nil {
				return err
			}
			if turn.SessionID != "" {
				if _, err := st.Orch().UpsertSession(cronThread(job), turn.SessionID, s.now()); err != nil {
					return err
				}
			}
			// Still holding the session lock here: consume the exact marker
			// before another process or recovery pass can see it.
			cleared, clearErr := st.Orch().ClearCronJobPendingIf(job.ID, turn.InputID)
			if clearErr != nil {
				return clearErr
			}
			if !cleared {
				return fmt.Errorf("cron: pending marker for %s was replaced", job.Title)
			}
			admitted = false
			routed = true
			generation = ""
			return nil
		},
	}
	if strings.Contains(job.Prompt, SessionsDigestPlaceholder) {
		turnConfig.Permissions = checkInPermissions()
	}
	result, err := s.turn.RunSyntheticTurn(ctx, sessionID, opencode.SyntheticEvent{
		Text:        prompt,
		Description: "Scheduled prompt: " + job.Title,
		Metadata:    map[string]any{"cron_job": job.Title},
	}, turnConfig)
	if err != nil {
		if collected && result != nil {
			s.logJob(st, job, "warn", "turn collected but post-collection delivery failed: "+err.Error())
			if generation != "" {
				// The durable intent was not stored; keep the marker so
				// recovery retries instead of using a non-durable fallback.
				return result.ResponseText, result.SessionID, true, false, generation, err
			}
			return result.ResponseText, result.SessionID, false, true, "", nil
		}
		created := ""
		if result != nil {
			created = result.SessionID
		}
		if created != "" {
			_, _ = st.Orch().UpsertSession(thread, created, s.now())
		}
		return "", created, admitted, routed, generation, err
	}
	// The marker was consumed by OnCollected while the session lock was held.
	return result.ResponseText, result.SessionID, admitted, routed, generation, nil
}

func cronThread(job orch.CronJob) string {
	return "cron:" + job.ID
}

// cronInteractionLogger persists headless settlement outcomes as IDs-only
// orchestrator audit rows. A logging failure never changes the turn.
func cronInteractionLogger(agent string, st *store.Store) func(opencode.InteractionSettlement) {
	return func(settlement opencode.InteractionSettlement) {
		if st == nil {
			return
		}
		level := "info"
		if settlement.Err != nil {
			level = "warn"
		}
		_ = st.Orch().AppendLog(level, "opencode:"+agent,
			"headless "+settlement.Kind+" "+settlement.Action,
			opencode.SettlementAuditMeta(settlement), settlement.Time)
	}
}
