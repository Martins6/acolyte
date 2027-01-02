package sessionreg

import (
	"errors"
	"testing"
)

func TestClassifyThread(t *testing.T) {
	headless := []string{
		"telegram:1234",
		"telegram:-100200",
		"cron:job-1",
		"persona:dream-1",
		"handoff:abc",
		"inbox:valet",
		"promote:valet",
		"board:post-9",
		"cli:valet",
	}
	for _, thread := range headless {
		if got := ClassifyThread(thread); got != ClassHeadless {
			t.Errorf("ClassifyThread(%q) = %q, want headless", thread, got)
		}
		if !IsHeadless(thread) || IsInteractive(thread) {
			t.Errorf("helpers mismatch for %q", thread)
		}
	}
	interactive := []string{
		"tui-chat:valet",
		"",
		"unknown:thing",
		"telegram", // no colon payload still classified by prefix? no prefix => interactive
	}
	for _, thread := range interactive {
		if got := ClassifyThread(thread); got != ClassInteractive {
			t.Errorf("ClassifyThread(%q) = %q, want interactive", thread, got)
		}
		if !IsInteractive(thread) || IsHeadless(thread) {
			t.Errorf("helpers mismatch for %q", thread)
		}
	}
}

func TestThreadHelpers(t *testing.T) {
	cases := map[string]string{
		TelegramThread("42"):   "telegram:42",
		CronThread("job"):      "cron:job",
		PersonaThread("p"):     "persona:p",
		HandoffThread("h"):     "handoff:h",
		InboxThread("valet"):   "inbox:valet",
		PromoteThread("valet"): "promote:valet",
		TUIChatThread("valet"): "tui-chat:valet",
		CLIThread("valet"):     "cli:valet",
		BoardThread("post"):    "board:post",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("thread = %q, want %q", got, want)
		}
	}
}

func TestKind(t *testing.T) {
	if got := Kind("telegram:123"); got != "telegram" {
		t.Fatalf("Kind = %q", got)
	}
	if got := Kind("cron:job:validator"); got != "cron" {
		t.Fatalf("Kind = %q", got)
	}
	if got := Kind("plain"); got != "plain" {
		t.Fatalf("Kind = %q", got)
	}
}

func TestGuardHeadless(t *testing.T) {
	if err := GuardHeadless(Admission{Thread: "cron:job", HasInput: true, LastInputIsUser: false}); err != nil {
		t.Fatalf("headless guard rejected clean session: %v", err)
	}
	if err := GuardHeadless(Admission{Thread: "cron:job", HasInput: true, LastInputIsUser: true}); !errors.Is(err, ErrUserInputPresent) {
		t.Fatalf("user-origin input error = %v, want ErrUserInputPresent", err)
	}
	if err := GuardHeadless(Admission{Thread: "tui-chat:valet"}); !errors.Is(err, ErrNotHeadless) {
		t.Fatalf("interactive thread error = %v, want ErrNotHeadless", err)
	}
	if err := GuardHeadless(Admission{Thread: "unknown:thing", Class: ClassHeadless}); err != nil {
		t.Fatalf("explicit headless class rejected: %v", err)
	}
	if err := GuardHeadless(Admission{Thread: "cron:job", Class: ClassInteractive}); !errors.Is(err, ErrNotHeadless) {
		t.Fatalf("interactive class error = %v, want ErrNotHeadless", err)
	}
}

func TestGuardInteractive(t *testing.T) {
	if err := GuardInteractive("tui-chat:valet", ""); err != nil {
		t.Fatalf("interactive guard rejected interactive thread: %v", err)
	}
	if err := GuardInteractive("telegram:1", ""); !errors.Is(err, ErrNotInteractive) {
		t.Fatalf("headless thread error = %v, want ErrNotInteractive", err)
	}
	if err := GuardInteractive("cron:job", ClassInteractive); err != nil {
		t.Fatalf("explicit interactive class rejected: %v", err)
	}
}
