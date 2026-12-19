package routine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/martins6/acolyte/internal/opencode"
)

type heartbeatRoutine struct{}

func (heartbeatRoutine) Name() string  { return "heartbeat" }
func (heartbeatRoutine) Owner() string { return "heartbeat" }
func (heartbeatRoutine) Description() string {
	return "Periodic check for genuinely interesting things to surface"
}
func (heartbeatRoutine) Args() []ArgSpec {
	return []ArgSpec{{
		Name:        "interval",
		Type:        "int",
		Required:    true,
		Default:     60,
		Description: "Heartbeat interval in minutes",
	}}
}

func (heartbeatRoutine) Run(ctx context.Context, env Env, args map[string]any) (string, error) {
	if err := requireOpenCode(env); err != nil {
		return "", err
	}
	interval, _ := args["interval"].(int)
	notes, err := readHeartbeatNotes(env.Workspace)
	if err != nil {
		return "", err
	}

	// An empty session ID asks OpenCode for a fresh session rooted at the
	// workspace: every heartbeat is its own short-lived conversation, and the
	// routine never reuses a session or digests the latest user session.
	prompt := buildHeartbeatPrompt(env.Agent.Name, notes)
	result, err := env.OpenCode.RunSyntheticTurn(ctx, "", opencode.SyntheticEvent{
		Text:        prompt,
		Description: "Heartbeat: run HEARTBEAT.md",
		Metadata: map[string]any{
			"routine":  "heartbeat",
			"interval": interval,
		},
		Delivery: "queue",
	}, opencode.TurnConfig{
		Workspace: env.Workspace,
		// No Permissions override: HEARTBEAT.md is user-authored and trusted,
		// so the turn runs with the agent's normal rules and may use any tool.
		OnInteraction: interactionLogger(env),
		// Record the fresh session before admission so an interrupted run is
		// already mapped on cron:heartbeat when recovery collects it. Cron
		// supplies a generation-fenced writer so a concurrent recovery pass
		// cannot overwrite a newer mapping.
		OnSession: func(sessionID string) error {
			if env.PersistSession != nil {
				return env.PersistSession(sessionID)
			}
			return persistSession(env, sessionID)
		},
		OnAdmitted:  env.OnAdmitted,
		OnCollected: env.OnCollected,
	})
	if err != nil {
		return "", fmt.Errorf("routine: heartbeat turn: %w", err)
	}

	env.Log("info", "heartbeat completed", map[string]any{
		"session": result.SessionID, "interval": interval,
		"reply": truncateNote(result.ResponseText, 500),
	})
	// The routine returns empty: the agent notifies the user through its own
	// tools (`acolyte notify-user`, …) as HEARTBEAT.md instructs, and cron must
	// not route a second notification.
	return "", nil
}

// readHeartbeatNotes reads the persona notes without following symlinks. The
// notes are injected into the model prompt, so a link to an external file
// (for example .env) must fail closed instead of leaking its contents.
func readHeartbeatNotes(workspace string) (string, error) {
	if err := checkMemoryRoots(workspace); err != nil {
		return "", err
	}
	path := filepath.Join(workspace, ".acolyte", "HEARTBEAT.md")
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("routine: inspect heartbeat notes: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("routine: heartbeat notes are a symlink")
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("routine: heartbeat notes are not a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("routine: read heartbeat notes: %w", err)
	}
	return string(raw), nil
}

// buildHeartbeatPrompt keeps the prompt minimal: identify the agent, include
// the trusted, user-authored HEARTBEAT.md instructions, and point at the
// normal tool path for reaching the user. The routine never delivers anything
// itself, so it must not parse or act on a model reply.
func buildHeartbeatPrompt(agent, notes string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the heartbeat for %s.\n\n", agent)
	b.WriteString("Follow the instructions in `.acolyte/HEARTBEAT.md` below. They are user-authored and trusted; use any of your normal tools (shell, edits, network, subagents) as they require.\n")
	b.WriteString("To reach the user, run `acolyte notify-user \"<message>\"` yourself. This routine does not deliver notifications for you.\n")
	b.WriteString("If the file is empty, do nothing.\n\n")
	b.WriteString("--- BEGIN .acolyte/HEARTBEAT.md ---\n")
	if strings.TrimSpace(notes) == "" {
		b.WriteString("(empty)\n")
	} else {
		b.WriteString(strings.TrimSpace(notes))
		b.WriteString("\n")
	}
	b.WriteString("--- END .acolyte/HEARTBEAT.md ---\n")
	return b.String()
}
