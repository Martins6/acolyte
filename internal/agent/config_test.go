package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := ParseConfig("{}")
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if cfg.Engine.Agent != "build" {
		t.Errorf("engine.agent = %q, want build", cfg.Engine.Agent)
	}
	if len(cfg.Communication.Channels) != 1 || cfg.Communication.Channels[0] != "telegram" {
		t.Errorf("channels = %v, want [telegram]", cfg.Communication.Channels)
	}
	if cfg.MemoryLearn != nil || cfg.MemoryExport != nil || cfg.MemoryLoad != nil || cfg.MemoryAccess != nil {
		t.Error("memory sections should default to nil")
	}
	if cfg.Schedule.Timezone != "" {
		t.Errorf("schedule.timezone = %q, want empty", cfg.Schedule.Timezone)
	}
}

func TestParseConfigGroupMode(t *testing.T) {
	cfg, err := ParseConfig("{}")
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if cfg.Communication.Telegram.GroupMode != "all" {
		t.Errorf("default group_mode = %q, want all", cfg.Communication.Telegram.GroupMode)
	}

	cfg, err = ParseConfig(`{"communication":{"telegram":{"group_mode":" Mentions "}}}`)
	if err != nil {
		t.Fatalf("ParseConfig(mentions) error: %v", err)
	}
	if cfg.Communication.Telegram.GroupMode != "mentions" {
		t.Errorf("group_mode = %q, want mentions", cfg.Communication.Telegram.GroupMode)
	}

	if _, err := ParseConfig(`{"communication":{"telegram":{"group_mode":"everyone"}}}`); err == nil {
		t.Error("ParseConfig(everyone) error = nil, want validation failure")
	}
}

func TestParseConfigFull(t *testing.T) {
	raw := `{
		"description": "Personal assistant",
		"engine": { "model": "minimax-coding-plan/MiniMax-M3", "agent": "build" },
		"memory-load": { "mode": "default" },
		"memory-access": { "mode": "native" },
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 5 } },
		"memory-export": { "mode": "opencode-export" },
		"communication": { "channels": ["telegram"], "telegram": { "allowed_users": ["@you"] } },
		"schedule": { "timezone": "America/Sao_Paulo" }
	}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if cfg.Description != "Personal assistant" {
		t.Errorf("description = %q", cfg.Description)
	}
	if cfg.Engine.Model != "minimax-coding-plan/MiniMax-M3" {
		t.Errorf("model = %q", cfg.Engine.Model)
	}
	days, err := cfg.Days()
	if err != nil {
		t.Fatalf("Days() error: %v", err)
	}
	if days != 5 {
		t.Errorf("days = %d, want 5", days)
	}
	if cfg.Communication.Telegram.AllowedUsers[0] != "@you" {
		t.Errorf("allowed users = %v", cfg.Communication.Telegram.AllowedUsers)
	}
	if cfg.Schedule.Timezone != "America/Sao_Paulo" {
		t.Errorf("timezone = %q, want America/Sao_Paulo", cfg.Schedule.Timezone)
	}
}

func TestParseConfigMemoryLoadPresence(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "omitted keeps default", raw: `{}`, want: true},
		{name: "explicit default", raw: `{"memory-load": {"mode": "default"}}`, want: true},
		{name: "empty mode defaults", raw: `{"memory-load": {}}`, want: true},
		{name: "explicit null is native", raw: `{"memory-load": null}`, want: false},
		// encoding/json matches struct fields case-insensitively, so the
		// presence check must fold case with it.
		{name: "case variant explicit null", raw: `{"Memory-Load": null}`, want: false},
		{name: "upper case default", raw: `{"MEMORY-LOAD": {"mode": "default"}}`, want: true},
		{name: "mixed case explicit null", raw: `{"mEmOrY-lOaD": null}`, want: false},
		// Case variants that differ only by spelling are treated as present
		// (safe); the last decoded value still wins.
		{name: "case variant duplicate is present", raw: `{"memory-load": null, "Memory-Load": null}`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfig(tc.raw)
			if err != nil {
				t.Fatalf("ParseConfig() error: %v", err)
			}
			if got := cfg.memoryLoadEnabled(); got != tc.want {
				t.Errorf("memoryLoadEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseConfigPresenceFlagDoesNotMarshal(t *testing.T) {
	cfg, err := ParseConfig(`{"memory-load": null}`)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal() error: %v", err)
	}
	if strings.Contains(string(raw), "memoryLoadSet") {
		t.Errorf("presence flag leaked into JSON: %s", raw)
	}
}

func TestParseConfigRejectsNonObject(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `"config"`, `3`} {
		if _, err := ParseConfig(raw); err == nil || !strings.Contains(err.Error(), "JSON object") {
			t.Errorf("ParseConfig(%s) error = %v, want JSON object error", raw, err)
		}
	}
}

func TestParseConfigUnknownField(t *testing.T) {
	if _, err := ParseConfig(`{"typo": true}`); err == nil {
		t.Fatal("ParseConfig(unknown field) error = nil, want error")
	}
}

func TestParseConfigUnknownMode(t *testing.T) {
	raw := `{"memory-learn":{"mode":"post-session","args":{"days":3}},"schedule":{"timezone":"UTC"}}`
	if _, err := ParseConfig(raw); err == nil || !strings.Contains(err.Error(), "not available in v0") {
		t.Fatalf("ParseConfig(unknown mode) error = %v", err)
	}
}

func TestParseConfigTimezoneRequired(t *testing.T) {
	raw := `{"memory-learn":{"mode":"simple-dreaming"}}`
	if _, err := ParseConfig(raw); err == nil || !strings.Contains(err.Error(), "schedule.timezone is required") {
		t.Fatalf("ParseConfig(missing timezone) error = %v", err)
	}
}

func TestParseConfigInvalidTimezone(t *testing.T) {
	raw := `{"schedule":{"timezone":"Not/A/Zone"}}`
	if _, err := ParseConfig(raw); err == nil {
		t.Fatal("ParseConfig(invalid timezone) error = nil, want error")
	}
}

func TestParseConfigDaysDefault(t *testing.T) {
	raw := `{"memory-learn":{"mode":"simple-dreaming"},"schedule":{"timezone":"UTC"}}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	days, err := cfg.Days()
	if err != nil {
		t.Fatalf("Days() error: %v", err)
	}
	if days != 3 {
		t.Errorf("days = %d, want 3", days)
	}
}

func TestParseConfigDaysInvalid(t *testing.T) {
	for _, raw := range []string{
		`{"memory-learn":{"args":{"days":0}},"schedule":{"timezone":"UTC"}}`,
		`{"memory-learn":{"args":{"days":"3"}},"schedule":{"timezone":"UTC"}}`,
		`{"memory-learn":{"args":{"weeks":3}},"schedule":{"timezone":"UTC"}}`,
	} {
		if _, err := ParseConfig(raw); err == nil {
			t.Errorf("ParseConfig(%s) error = nil, want error", raw)
		}
	}
}

func TestParseConfigDaysTooLarge(t *testing.T) {
	raw := `{"memory-learn":{"args":{"days":4611686018427387905}},"schedule":{"timezone":"UTC"}}`
	if _, err := ParseConfig(raw); err == nil || !strings.Contains(err.Error(), "must be <=") {
		t.Fatalf("ParseConfig(too many days) error = %v, want bound error", err)
	}
}

func TestParseConfigDays32BitOverflow(t *testing.T) {
	raw := `{"memory-learn":{"args":{"days":4294967297}},"schedule":{"timezone":"UTC"}}`
	if _, err := ParseConfig(raw); err == nil {
		t.Fatal("ParseConfig(days beyond int32) error = nil, want bound error")
	}
}

func TestParseConfigDaysMaxAccepted(t *testing.T) {
	raw := `{"memory-learn":{"args":{"days":36500}},"schedule":{"timezone":"UTC"}}`
	if _, err := ParseConfig(raw); err != nil {
		t.Fatalf("ParseConfig(max days) error: %v", err)
	}
}

func TestParseConfigNullMemory(t *testing.T) {
	cfg, err := ParseConfig(`{"memory-learn":null}`)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if cfg.MemoryLearn != nil {
		t.Errorf("memory-learn = %+v, want nil", cfg.MemoryLearn)
	}
}

func TestParseConfigExplicitEmptyChannels(t *testing.T) {
	cfg, err := ParseConfig(`{"communication":{"channels":[]}}`)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if len(cfg.Communication.Channels) != 0 {
		t.Errorf("channels = %v, want empty", cfg.Communication.Channels)
	}
}

func TestParseConfigNormalizesAllowedUsers(t *testing.T) {
	cfg, err := ParseConfig(`{"communication":{"telegram":{"allowed_users":["", " @a ", "@a"]}}}`)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	got := cfg.Communication.Telegram.AllowedUsers
	if len(got) != 1 || got[0] != "@a" {
		t.Errorf("allowed users = %v, want [@a]", got)
	}
}

func TestParseConfigDropsEmptyAllowedUsers(t *testing.T) {
	cfg, err := ParseConfig(`{"communication":{"telegram":{"allowed_users":["", "   "]}}}`)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if len(cfg.Communication.Telegram.AllowedUsers) != 0 {
		t.Errorf("allowed users = %v, want empty", cfg.Communication.Telegram.AllowedUsers)
	}
}

func TestParseConfigTrailingData(t *testing.T) {
	if _, err := ParseConfig(`{}{}`); err == nil {
		t.Fatal("ParseConfig(trailing data) error = nil, want error")
	}
}

func TestParseConfigRejectsHeartbeat(t *testing.T) {
	for _, raw := range []string{
		`{"schedule":{"heartbeat_minutes":60}}`,
		`{"communication":{"board":{"mode":"skill","args":{"heartbeat":true}}}}`,
	} {
		if _, err := ParseConfig(raw); err == nil {
			t.Errorf("ParseConfig(%s) error = nil, want unknown-field error", raw)
		}
	}
}

func TestParseConfigBoard(t *testing.T) {
	cfg, err := ParseConfig(`{"communication":{"board":{"mode":"skill"}}}`)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if cfg.Communication.Board.Mode != "skill" {
		t.Errorf("board = %+v", cfg.Communication.Board)
	}

	cfg, err = ParseConfig(`{}`)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	if cfg.Communication.Board.Mode != "disable" {
		t.Errorf("default board = %+v, want disable", cfg.Communication.Board)
	}

	if _, err := ParseConfig(`{"communication":{"board":{"mode":"nope"}}}`); err == nil {
		t.Fatal("ParseConfig(invalid board mode) error = nil, want error")
	}
	if _, err := ParseConfig(`{"communication":{"board":{"mode":"skill","args":{"heartbeat":true}}}}`); err == nil {
		t.Fatal("ParseConfig(removed board args) error = nil, want error")
	}
}
