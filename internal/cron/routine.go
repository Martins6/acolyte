package cron

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/martins6/acolyte/internal/lock"
	"github.com/martins6/acolyte/internal/opencode"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/routine"
	"github.com/martins6/acolyte/internal/store"
	"github.com/martins6/acolyte/internal/store/orch"
)

// routineRunLockID is the cross-process lock a live routine holds from
// reservation until completion. Recovery checks it before settling a
// non-collectable routine-run state so another daemon cannot reclaim a live
// reservation.
func routineRunLockID(jobID string) string {
	return "cron-routine:" + jobID
}

// routineRunActive reports whether another process holds the routine run lock.
func routineRunActive(ctx context.Context, jobID string) bool {
	lockCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	held, err := lock.AcquireSession(lockCtx, routineRunLockID(jobID))
	if err != nil {
		// Any failure (lock held, path error, OS error) is unknown ownership;
		// defer settlement rather than risk discarding an active run's state.
		return true
	}
	_ = held.Release()
	return false
}

func (s *Service) runRoutine(ctx context.Context, agent registry.Agent, st *store.Store, job orch.CronJob) (string, string, bool, bool, string, error) {
	if s.routines == nil {
		return "", "", false, false, "", fmt.Errorf("cron: routine registry is not configured")
	}
	routineValue, ok := s.routines.Get(job.Routine)
	if !ok {
		return "", "", false, false, "", fmt.Errorf("cron: routine %q is not registered", job.Routine)
	}

	args, err := routine.DecodeArgs(job.RoutineArgs)
	if err != nil {
		return "", "", false, false, "", fmt.Errorf("cron: parse routine args for %s: %w", job.Title, err)
	}
	normalized, err := routine.ValidateArgs(routineValue.Args(), args)
	if err != nil {
		return "", "", false, false, "", err
	}

	// Routines are headless and own their session. A stored session id is a
	// legacy or misconfigured value; never route a routine turn into a user
	// session, even if one was persisted on the row.
	thread := cronThread(job)
	if stored := strings.TrimSpace(job.SessionID); stored != "" {
		log.Printf("cron: routine %s ignores stored session %q; using %s", job.Title, stored, thread)
	}
	sessionID := ""
	session, ok, err := st.Orch().GetSessionByThread(thread)
	if err != nil {
		return "", "", false, false, "", err
	}
	if ok {
		sessionID = session.OpenCodeSessionID
	}

	// Hold the cross-process routine lock for the whole run so recovery in
	// another daemon cannot settle this live run's reservation.
	held, err := lock.AcquireSession(ctx, routineRunLockID(job.ID))
	if err != nil {
		return "", "", false, false, "", fmt.Errorf("cron: lock routine %s: %w", job.Routine, err)
	}
	defer func() { _ = held.Release() }()

	jobMeta := map[string]any{}
	if strings.TrimSpace(job.Meta) != "" {
		_ = json.Unmarshal([]byte(job.Meta), &jobMeta)
	}

	// A previous run that is still pending recovery owns its turn output.
	// Defer this fire until recovery settles it instead of overwriting the
	// marker at admission, which would lose that run's recoverable output.
	if previous, ok, err := st.Orch().CronJobPending(job.ID); err != nil {
		return "", "", false, false, "", err
	} else if ok {
		s.logJob(st, job, "info", fmt.Sprintf("deferring routine run: previous pending generation %s has not been recovered", previous.MarkerID))
		return "", sessionID, false, false, "", nil
	}

	// Reserve a generation before the routine creates or maps a fresh session,
	// so every mapping write made by this run is fenced on a generation it owns.
	// The compare-and-set also keeps two schedulers from reserving at once.
	reservation := cronPendingToken()
	reserved, err := st.Orch().SetCronJobPendingIf(job.ID, "", "", reservation, "routine-run", s.now())
	if err != nil {
		return "", "", false, false, "", err
	}
	if !reserved {
		s.logJob(st, job, "info", "deferring routine run: pending state was reserved concurrently")
		return "", sessionID, false, false, "", nil
	}

	// ownedGeneration is the pending marker this run currently owns. Each
	// transition advances it only if the database still holds the old value.
	ownedGeneration := reservation
	admitted := false
	pendingGeneration := ""
	env := routine.Env{
		Agent:     agent,
		Workspace: agent.Workspace,
		Thread:    thread,
		SessionID: sessionID,
		Meta:      jobMeta,
		Now:       s.now,
		Store:     st,
		PersistSession: func(sessionID string) error {
			updated, err := st.Orch().UpsertCronSessionIfPending(job.ID, ownedGeneration, thread, sessionID, s.now())
			if err != nil {
				return err
			}
			if !updated {
				return fmt.Errorf("cron: routine %s lost pending generation before mapping session", job.Title)
			}
			return nil
		},
		OnAdmitted: func(admittedTurn opencode.Admitted) error {
			// The callback means OpenCode accepted the input even if the
			// marker writes below fail, so the run is never misclassified as
			// pre-admission and its reservation is never cleared.
			admitted = true
			updated, err := persistAdmittedPendingIf(st, job.ID, ownedGeneration, admittedTurn.SessionID, admittedTurn.InputID, "routine", s.now())
			if err != nil {
				// A transient write failure may leave an indeterminate state,
				// but only if this run still owns the generation.
				token := cronPendingToken()
				marked, markErr := setCronPendingIf(st, job.ID, ownedGeneration, "", token, "indeterminate", s.now())
				if markErr == nil && marked {
					ownedGeneration = token
				}
				return err
			}
			if !updated {
				// Another run or recovery took ownership; abort without
				// overwriting its pending state.
				return fmt.Errorf("cron: routine %s lost pending generation before admission", job.Title)
			}
			ownedGeneration = admittedTurn.InputID
			pendingGeneration = admittedTurn.InputID
			// Re-assert the fresh session under our admitted generation so a
			// recovery pass that won the pre-admission window cannot leave the
			// mapping on the older session.
			mapped, err := st.Orch().UpsertCronSessionIfPending(job.ID, admittedTurn.InputID, thread, admittedTurn.SessionID, s.now())
			if err != nil {
				return err
			}
			if !mapped {
				return fmt.Errorf("cron: routine %s lost admitted generation before persisting session mapping", job.Title)
			}
			return nil
		},
		OnCollected: func(*opencode.TurnResult) error {
			// Consume the turn marker while the session lock is held, but keep
			// a run-level pending state: the routine body still has post-turn
			// work (audit, writer turn, delivery) and must be settled by
			// recovery if the process stops before it finishes.
			token := cronPendingToken()
			updated, err := st.Orch().SetCronJobPendingIf(job.ID, ownedGeneration, "", token, "routine-run", s.now())
			if err != nil {
				return err
			}
			if !updated {
				return fmt.Errorf("cron: routine %s lost pending generation before collection", job.Title)
			}
			ownedGeneration = token
			pendingGeneration = token
			return nil
		},
		NotifyUser: func(ctx context.Context, text string) error {
			return s.sink.NotifyUser(ctx, agent, text)
		},
		Inbox: func(ctx context.Context, text string, meta map[string]any) (string, string, error) {
			reply, inboxSession, sinkErr := s.sink.Inbox(ctx, agent, sessionID, text, meta)
			if inboxSession != "" {
				sessionID = inboxSession
				if _, err := st.Orch().UpsertSession(thread, inboxSession, s.now()); err != nil && sinkErr == nil {
					sinkErr = err
				}
			}
			return reply, inboxSession, sinkErr
		},
		InboxSession: func(ctx context.Context, targetSessionID, text string, meta map[string]any) (string, string, error) {
			return s.sink.Inbox(ctx, agent, targetSessionID, text, meta)
		},
		Log: func(level, message string, meta map[string]any) {
			raw, _ := json.Marshal(meta)
			_ = st.Orch().AppendLog(level, "routine:"+routineValue.Name(), message, string(raw), s.now())
		},
	}
	if client, ok := s.turn.(*opencode.Client); ok {
		env.OpenCode = client
	}

	out, err := routineValue.Run(ctx, env, normalized)
	if err == nil && pendingGeneration != "" {
		cleared, clearErr := st.Orch().ClearCronJobPendingIf(job.ID, pendingGeneration)
		if clearErr != nil {
			s.logJob(st, job, "warn", "routine completed but pending state could not be cleared: "+clearErr.Error())
		} else if !cleared {
			s.logJob(st, job, "warn", "routine completed but a newer run owns the pending state")
		}
	} else if !admitted && pendingGeneration == "" && reservation != "" {
		// The run ended before admission; release only our own reservation.
		if _, clearErr := st.Orch().ClearCronJobPendingIf(job.ID, reservation); clearErr != nil {
			s.logJob(st, job, "warn", "routine reservation could not be cleared: "+clearErr.Error())
		}
	}
	return out, sessionID, admitted, false, "", err
}
