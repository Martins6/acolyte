// Package sessionreg classifies Acolyte-owned OpenCode sessions. It is the
// single place that decides whether a thread is sidecar-owned headless work or
// a user-owned interactive conversation, and enforces the admission guard.
package sessionreg

import (
	"errors"
	"fmt"
	"strings"
)

// Class is the ownership class of an OpenCode session.
type Class string

const (
	// ClassHeadless sessions are sidecar-owned: telegram:<chat>, cron:<job>,
	// persona:<job>, handoff:<id>, inbox:<agent>, promote:<agent>, board:<id>,
	// and cli:<agent> (acolyte run is headless).
	// Headless turns may use the interaction settler and per-turn settings.
	ClassHeadless Class = "headless"
	// ClassInteractive sessions are user-owned: tui-chat:<agent> and any
	// unknown thread. Headless machinery must never touch them.
	ClassInteractive Class = "interactive"
)

var (
	// ErrNotHeadless is returned when headless work targets a non-headless session.
	ErrNotHeadless = errors.New("sessionreg: refusing headless work on a non-headless session")
	// ErrUserInputPresent is returned when headless work targets a headless
	// session whose latest input has user origin.
	ErrUserInputPresent = errors.New("sessionreg: refusing headless work after user-origin input")
	// ErrNotInteractive is returned when an interactive turn targets a headless session.
	ErrNotInteractive = errors.New("sessionreg: refusing an interactive turn on a headless session")
)

// Thread keys constructed by Acolyte.
func TelegramThread(chatID string) string { return "telegram:" + chatID }
func CronThread(jobID string) string      { return "cron:" + jobID }
func PersonaThread(jobID string) string   { return "persona:" + jobID }
func HandoffThread(id string) string      { return "handoff:" + id }
func InboxThread(agent string) string     { return "inbox:" + agent }
func PromoteThread(agent string) string   { return "promote:" + agent }
func TUIChatThread(agent string) string   { return "tui-chat:" + agent }
func CLIThread(agent string) string       { return "cli:" + agent }
func BoardThread(postID string) string    { return "board:" + postID }

// ClassifyThread maps a thread key to its ownership class. Unknown threads are
// interactive: only explicitly recognized sidecar prefixes are headless, so a
// human conversation can never be settled by headless machinery by accident.
func ClassifyThread(thread string) Class {
	thread = strings.TrimSpace(thread)
	for _, prefix := range []string{
		"telegram:", "cron:", "persona:", "handoff:", "inbox:", "promote:", "board:", "cli:",
	} {
		if strings.HasPrefix(thread, prefix) {
			return ClassHeadless
		}
	}
	return ClassInteractive
}

// Kind returns the thread prefix without the payload (e.g. "telegram").
func Kind(thread string) string {
	thread = strings.TrimSpace(thread)
	if i := strings.IndexByte(thread, ':'); i > 0 {
		return thread[:i]
	}
	return thread
}

// IsHeadless reports whether thread maps to headless sidecar work.
func IsHeadless(thread string) bool { return ClassifyThread(thread) == ClassHeadless }

// IsInteractive reports whether thread maps to user-owned interaction.
func IsInteractive(thread string) bool { return ClassifyThread(thread) == ClassInteractive }

// Admission describes the state checked before admitting headless work.
type Admission struct {
	Thread          string
	Class           Class
	HasInput        bool
	LastInputIsUser bool
}

// GuardHeadless enforces the headless ownership invariant: the session must be
// explicitly headless and its latest input must not be user-origin.
func GuardHeadless(a Admission) error {
	class := a.Class
	if class == "" {
		class = ClassifyThread(a.Thread)
	}
	if class != ClassHeadless {
		return fmt.Errorf("%w: thread %q class %q", ErrNotHeadless, a.Thread, class)
	}
	if a.HasInput && a.LastInputIsUser {
		return fmt.Errorf("%w: thread %q", ErrUserInputPresent, a.Thread)
	}
	return nil
}

// GuardInteractive enforces that interactive turns only target interactive
// (user-owned) sessions.
func GuardInteractive(thread string, class Class) error {
	if class == "" {
		class = ClassifyThread(thread)
	}
	if class != ClassInteractive {
		return fmt.Errorf("%w: thread %q class %q", ErrNotInteractive, thread, class)
	}
	return nil
}
