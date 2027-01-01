package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martins6/acolyte/internal/paths"
	"github.com/martins6/acolyte/internal/registry"
	"github.com/martins6/acolyte/internal/store"
	"github.com/martins6/acolyte/internal/store/orch"
	"github.com/martins6/acolyte/internal/workspace"
)

func setup(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(paths.HomeEnv, home)
	return home, filepath.Join(t.TempDir(), "agent")
}

func createTestConfig(t *testing.T, raw string) Config {
	t.Helper()
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig() error: %v", err)
	}
	return cfg
}

func fullTestConfig(t *testing.T) Config {
	t.Helper()
	return createTestConfig(t, `{
		"description": "Personal assistant",
		"engine": { "model": "minimax-coding-plan/MiniMax-M3", "agent": "build" },
		"memory-load": { "mode": "default" },
		"memory-access": { "mode": "native" },
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 3 } },
		"memory-export": { "mode": "opencode-export" },
		"communication": { "channels": ["telegram"], "telegram": { "allowed_users": ["@you"] } },
		"schedule": { "timezone": "UTC" }
	}`)
}

func TestCreateFresh(t *testing.T) {
	home, ws := setup(t)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: fullTestConfig(t)})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if result.Adopted {
		t.Error("Adopted = true, want false")
	}
	wantWorkspace, err := paths.Canonical(ws)
	if err != nil {
		t.Fatalf("Canonical(workspace) error: %v", err)
	}
	if result.Agent.Name != "valet" || result.Agent.Workspace != wantWorkspace {
		t.Errorf("agent = %+v", result.Agent)
	}
	if result.Agent.Description != "Personal assistant" {
		t.Errorf("description = %q", result.Agent.Description)
	}
	if len(result.Jobs) != 2 {
		t.Fatalf("jobs = %v, want dream + daily-check-in", result.Jobs)
	}

	for _, name := range []string{
		"AGENTS.md", "opencode.jsonc", ".acolyte/CONFIG.md", ".acolyte/SOUL.md",
		".acolyte.sqlite.db", ".gitignore",
	} {
		if _, err := os.Stat(filepath.Join(ws, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, ".agents", "skills")); err != nil {
		t.Errorf("missing .agents/skills: %v", err)
	}

	reg, err := registry.OpenDefault()
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	defer reg.Close()
	agents, err := reg.List()
	if err != nil {
		t.Fatalf("List() error: %v", err)
	}
	if len(agents) != 1 || agents[0].Name != "valet" {
		t.Errorf("registry agents = %+v", agents)
	}
	if _, err := os.Stat(filepath.Join(home, "registry.sqlite.db")); err != nil {
		t.Errorf("registry file missing: %v", err)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	jobs, err := st.Orch().ListCronJobs()
	if err != nil {
		t.Fatalf("ListCronJobs() error: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("stored jobs = %d, want 2", len(jobs))
	}
	seen := map[string]bool{}
	for _, job := range jobs {
		seen[job.Title] = true
		if job.NextRunAt == nil {
			t.Errorf("job %s has nil next_run_at", job.Title)
		}
		if !job.Enabled {
			t.Errorf("job %s is disabled", job.Title)
		}
	}
	if !seen["dream"] || !seen["daily-check-in"] {
		t.Errorf("jobs = %v, want dream + daily-check-in", seen)
	}
	if seen["heartbeat"] {
		t.Error("heartbeat job was created")
	}

	for _, key := range []string{"schedule.timezone", "memory.load", "memory.access", "memory.learn", "memory.export"} {
		if _, ok, err := st.Orch().GetSetting(key); err != nil || !ok {
			t.Errorf("setting %s = ok:%v err:%v", key, ok, err)
		}
	}
	value, ok, err := st.CommTG().GetSetting("telegram.allowed_users")
	if err != nil || !ok {
		t.Fatalf("telegram setting = ok:%v err:%v", ok, err)
	}
	if value != `["@you"]` {
		t.Errorf("allowed users = %s", value)
	}
	channels, ok, err := st.CommTG().GetSetting("channels")
	if err != nil || !ok || channels != `["telegram"]` {
		t.Errorf("channels = %q, %v, %v; want [\"telegram\"]", channels, ok, err)
	}
	if mode, ok, err := st.CommTG().GetSetting("telegram.group_mode"); err != nil || !ok || mode != "all" {
		t.Errorf("group_mode = %q, %v, %v; want all", mode, ok, err)
	}
}

func TestCreateMemoryLoadInstructions(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantPersona bool
		wantSetting bool
	}{
		{name: "omitted keeps default", raw: `{}`, wantPersona: true},
		{name: "explicit default", raw: `{"memory-load": {"mode": "default"}}`, wantPersona: true, wantSetting: true},
		{name: "empty mode defaults", raw: `{"memory-load": {}}`, wantPersona: true, wantSetting: true},
		{name: "explicit null is native baseline", raw: `{"memory-load": null}`, wantPersona: false},
		// encoding/json accepts case-insensitive field spellings; an explicit
		// null must be honored however the key is cased.
		{name: "case variant null is native baseline", raw: `{"Memory-Load": null}`, wantPersona: false},
		{name: "upper case default", raw: `{"MEMORY-LOAD": {"mode": "default"}}`, wantPersona: true, wantSetting: true},
		{name: "unrelated case variant keeps memory-load default", raw: `{"MEMORY-ACCESS": null}`, wantPersona: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := createRuntimeAgent(t, tc.raw)
			instructions := instructionsOf(t, ws)
			hasPersona := false
			for _, entry := range instructions {
				if entry == workspace.PersonaInstruction {
					hasPersona = true
				}
			}
			if hasPersona != tc.wantPersona {
				t.Errorf("instructions = %v, want persona %v", instructions, tc.wantPersona)
			}

			st := openRuntimeStore(t, ws)
			_, ok, err := st.Orch().GetSetting("memory.load")
			if err != nil {
				t.Fatalf("GetSetting(memory.load): %v", err)
			}
			if ok != tc.wantSetting {
				t.Errorf("memory.load setting present = %v, want %v", ok, tc.wantSetting)
			}
		})
	}
}

func TestCreateAdoptDoesNotRewriteOpencode(t *testing.T) {
	_, ws := setup(t)
	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{"memory-load": null}`),
	}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}
	original := readOpencode(t, ws)

	// The adoption config requests the default persona instructions, but an
	// existing opencode.jsonc must never be rewritten by `acolyte new`.
	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{}`),
	}); err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}
	if updated := readOpencode(t, ws); updated != original {
		t.Errorf("adopt rewrote opencode.jsonc:\n%s", updated)
	}
}

func TestCreatePersistsExplicitEmptyChannels(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{
		"communication": { "channels": [], "telegram": { "allowed_users": ["@you"] } }
	}`)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	defer st.Close()

	channels, ok, err := st.CommTG().GetSetting("channels")
	if err != nil || !ok {
		t.Fatalf("channels setting = ok:%v err:%v", ok, err)
	}
	if channels != `[]` {
		t.Errorf("channels = %q, want []", channels)
	}
	users, ok, err := st.CommTG().GetSetting("telegram.allowed_users")
	if err != nil || !ok || users != `["@you"]` {
		t.Errorf("allowed users = %q, ok:%v err:%v", users, ok, err)
	}

	effective, err := LoadConfig(st, result.Agent)
	if err != nil {
		t.Fatalf("LoadConfig() error: %v", err)
	}
	if len(effective.Communication.Channels) != 0 {
		t.Errorf("effective channels = %v, want empty", effective.Communication.Channels)
	}
	if len(effective.Communication.Telegram.AllowedUsers) != 1 {
		t.Errorf("effective allowed users = %v, want 1", effective.Communication.Telegram.AllowedUsers)
	}
}

func TestCreateDropsEmptyAllowedUsers(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{
		"communication": { "channels": ["telegram"], "telegram": { "allowed_users": ["", "   "] } }
	}`)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	defer st.Close()
	if _, ok, err := st.CommTG().GetSetting("telegram.allowed_users"); err != nil || ok {
		t.Errorf("allowed users setting = ok:%v err:%v, want absent", ok, err)
	}
	effective, err := LoadConfig(st, result.Agent)
	if err != nil {
		t.Fatalf("LoadConfig() error: %v", err)
	}
	if len(effective.Communication.Telegram.AllowedUsers) != 0 {
		t.Errorf("effective allowed users = %v, want empty", effective.Communication.Telegram.AllowedUsers)
	}
}

func TestCreateDreamJobArgs(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 4 } },
		"schedule": { "timezone": "UTC" }
	}`)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if result.Jobs[0].Title != "dream" {
		t.Fatalf("jobs = %+v, want dream first", result.Jobs)
	}
	if result.Jobs[0].Spec != "@every 96h" {
		t.Errorf("spec = %q, want @every 96h", result.Jobs[0].Spec)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	job, err := st.Orch().GetCronJobByTitle("dream")
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	var args map[string]int
	if err := json.Unmarshal([]byte(job.RoutineArgs), &args); err != nil {
		t.Fatalf("unmarshal args: %v", err)
	}
	if args["days"] != 4 {
		t.Errorf("args = %v, want days 4", args)
	}
	if job.Owner != "memory-learn" || job.Kind != "routine" || job.Routine != "dream" {
		t.Errorf("job = %+v", job)
	}
}

func TestCreateDefaultDailyCheckIn(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{}`)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if len(result.Jobs) != 1 || result.Jobs[0].Title != dailyCheckInTitle {
		t.Fatalf("jobs = %+v, want daily-check-in", result.Jobs)
	}
	if result.Jobs[0].Spec != "0 15 * * *" {
		t.Errorf("spec = %q, want 0 15 * * *", result.Jobs[0].Spec)
	}
	if _, err := os.Stat(filepath.Join(ws, ".acolyte", "HEARTBEAT.md")); !os.IsNotExist(err) {
		t.Errorf("HEARTBEAT.md scaffold exists: %v", err)
	}
	agents, err := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	if strings.Contains(string(agents), "HEARTBEAT") {
		t.Errorf("AGENTS.md still references HEARTBEAT.md:\n%s", agents)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	job, err := st.Orch().GetCronJobByTitle(dailyCheckInTitle)
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if job.Owner != "user" || job.Kind != "prompt" || job.Spec != "0 15 * * *" || !job.Enabled {
		t.Errorf("job = %+v", job)
	}
	if job.Timezone != localTimezone() {
		t.Errorf("job timezone = %q, want local timezone %q", job.Timezone, localTimezone())
	}
	if _, err := time.LoadLocation(job.Timezone); err != nil {
		t.Errorf("job timezone %q is not valid IANA: %v", job.Timezone, err)
	}
	if job.NextRunAt == nil {
		t.Fatal("next_run_at is nil")
	}
	next := job.NextRunAt.In(time.Local)
	if job.Timezone == "UTC" {
		next = job.NextRunAt.UTC()
	} else if loc, locErr := time.LoadLocation(job.Timezone); locErr == nil {
		next = job.NextRunAt.In(loc)
	}
	if next.Hour() != 15 || next.Minute() != 0 {
		t.Errorf("next run = %s, want local 15:00", next)
	}
	for _, want := range []string{"24 hours", "SILENT", "NOTIFY:", "explicit confirmation", "automations", "UNTRUSTED", sessionsDigestPlaceholder} {
		if !strings.Contains(job.Prompt, want) {
			t.Errorf("daily prompt missing %q:\n%s", want, job.Prompt)
		}
	}
	var meta struct {
		OnSuccess string `json:"on_success"`
		OnFailure string `json:"on_failure"`
	}
	if err := json.Unmarshal([]byte(job.Meta), &meta); err != nil {
		t.Fatalf("parse job meta: %v", err)
	}
	if meta.OnSuccess != "notify-user" || meta.OnFailure != "notify-user" {
		t.Errorf("meta = %+v, want notify-user for success and failure", meta)
	}
}

func TestResolveLocalTimezoneFromSystemConfig(t *testing.T) {
	dir := t.TempDir()
	zoneFile := filepath.Join(dir, "timezone")
	if err := os.WriteFile(zoneFile, []byte("America/Sao_Paulo\n"), 0644); err != nil {
		t.Fatalf("write timezone fixture: %v", err)
	}
	oldFile, oldLink := systemTimezoneFile, localtimeSymlink
	t.Cleanup(func() { systemTimezoneFile, localtimeSymlink = oldFile, oldLink })
	systemTimezoneFile = zoneFile
	localtimeSymlink = filepath.Join(dir, "no-localtime")

	if got := resolveLocalTimezone("Local"); got != "America/Sao_Paulo" {
		t.Errorf("resolveLocalTimezone(Local) = %q, want America/Sao_Paulo from /etc/timezone", got)
	}

	systemTimezoneFile = filepath.Join(dir, "missing-timezone")
	link := filepath.Join(dir, "localtime")
	if err := os.Symlink("/var/db/timezone/zoneinfo/Europe/Madrid", link); err != nil {
		t.Fatalf("symlink fixture: %v", err)
	}
	localtimeSymlink = link
	if got := resolveLocalTimezone("Local"); got != "Europe/Madrid" {
		t.Errorf("resolveLocalTimezone(Local) = %q, want Europe/Madrid from /etc/localtime", got)
	}

	if got := resolveLocalTimezone("Asia/Tokyo"); got != "Asia/Tokyo" {
		t.Errorf("resolveLocalTimezone(Asia/Tokyo) = %q, want the explicit zone", got)
	}

	bogus := filepath.Join(dir, "bogus-timezone")
	if err := os.WriteFile(bogus, []byte("Not/AZone\n"), 0644); err != nil {
		t.Fatalf("write bogus fixture: %v", err)
	}
	systemTimezoneFile = bogus
	localtimeSymlink = filepath.Join(dir, "no-localtime")
	if got := resolveLocalTimezone("Local"); got != "UTC" {
		t.Errorf("resolveLocalTimezone(unresolvable) = %q, want UTC fallback", got)
	}
}

func TestCreateDailyCheckInUsesConfiguredTimezone(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{"schedule": {"timezone": "America/Sao_Paulo"}}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	job, err := st.Orch().GetCronJobByTitle(dailyCheckInTitle)
	if err != nil {
		t.Fatalf("GetCronJobByTitle() error: %v", err)
	}
	if job.Timezone != "America/Sao_Paulo" {
		t.Errorf("timezone = %q, want America/Sao_Paulo", job.Timezone)
	}
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	if job.NextRunAt == nil || job.NextRunAt.In(loc).Hour() != 15 || job.NextRunAt.In(loc).Minute() != 0 {
		t.Errorf("next_run_at = %v, want 15:00 America/Sao_Paulo", job.NextRunAt)
	}
}

func TestCreateCleansLegacyHeartbeatJobAndKeepsNotes(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}
	notesPath := filepath.Join(ws, ".acolyte", "HEARTBEAT.md")
	if err := os.WriteFile(notesPath, []byte("# my own notes\n"), 0644); err != nil {
		t.Fatalf("write HEARTBEAT.md: %v", err)
	}
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	next := time.Now().UTC().Add(time.Hour)
	if err := st.Orch().AddCronJob(orch.CronJob{
		Title: "heartbeat", Owner: "heartbeat", Kind: "routine", Routine: "heartbeat",
		RoutineArgs: `{"interval":60}`, Spec: "@every 60m", AgentTarget: "valet",
		Timezone: "UTC", Enabled: true, NextRunAt: &next,
	}); err != nil {
		t.Fatalf("add legacy heartbeat: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create(adopt) error: %v", err)
	}
	st, err = store.Open(ws)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer st.Close()
	if _, err := st.Orch().GetCronJobByTitle("heartbeat"); err == nil {
		t.Fatal("legacy heartbeat job still exists after adoption")
	}
	if _, err := os.Stat(notesPath); !os.IsNotExist(err) {
		t.Errorf("legacy HEARTBEAT.md still in place: %v", err)
	}
	archivePath := filepath.Join(ws, ".acolyte", "archive", "HEARTBEAT.md")
	if raw, err := os.ReadFile(archivePath); err != nil || string(raw) != "# my own notes\n" {
		t.Errorf("archived HEARTBEAT.md = %q, %v; want user notes preserved", raw, err)
	}
}

func TestCreateAdoptKeepsStoredBoardMode(t *testing.T) {
	_, ws := setup(t)
	skillCfg := createTestConfig(t, `{"communication":{"board":{"mode":"skill"}}}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: skillCfg}); err != nil {
		t.Fatalf("Create(skill) error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, workspace.BoardSkillPath)); err != nil {
		t.Fatalf("skill missing after skill create: %v", err)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	if err := st.Orch().SetSetting("communication.board", `{"mode":"disable"}`); err != nil {
		t.Fatalf("SetSetting() error: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	changes, err := workspace.PlanBoardArtifacts(ws, false)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts(disable) error: %v", err)
	}
	if err := workspace.ApplyArtifactChanges(ws, changes); err != nil {
		t.Fatalf("ApplyArtifactChanges(disable) error: %v", err)
	}

	// Adoption preserves the stored disable setting, so it must not install
	// the skill from the requested config.
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: skillCfg}); err != nil {
		t.Fatalf("Create(adopt) error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, workspace.BoardSkillPath)); !os.IsNotExist(err) {
		t.Errorf("skill installed despite the stored disable setting: %v", err)
	}
	st, err = store.Open(ws)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	defer st.Close()
	raw, ok, err := st.Orch().GetSetting("communication.board")
	if err != nil || !ok || !strings.Contains(raw, "disable") {
		t.Errorf("communication.board = %q, %v, %v; want stored disable", raw, ok, err)
	}
}

func TestCreateAdoptCleansLegacyBoardArtifactsWhenDisabled(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	heartbeatPath := filepath.Join(ws, ".acolyte", "HEARTBEAT.md")
	legacy := "# Heartbeat\n- keep me\n\n<!-- acolyte:board -->\n## Board inbox\n<!-- /acolyte:board -->\n"
	if err := os.WriteFile(heartbeatPath, []byte(legacy), 0644); err != nil {
		t.Fatalf("write legacy HEARTBEAT.md: %v", err)
	}

	// Adoption must run the artifact migration even when the effective board
	// mode is disabled.
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create(adopt) error: %v", err)
	}
	if _, err := os.Stat(heartbeatPath); !os.IsNotExist(err) {
		t.Errorf("legacy HEARTBEAT.md still in place: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(ws, ".acolyte", "archive", "HEARTBEAT.md"))
	if err != nil {
		t.Fatalf("read archived HEARTBEAT.md: %v", err)
	}
	got := string(raw)
	if strings.Contains(got, "acolyte:board") || strings.Contains(got, "Board inbox") {
		t.Errorf("legacy board block not removed from archive: %q", got)
	}
	if !strings.Contains(got, "keep me") {
		t.Errorf("user heartbeat content lost: %q", got)
	}
}

func TestCreateAdopt(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{"description": "first"}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}

	soulPath := filepath.Join(ws, ".acolyte/SOUL.md")
	custom := "# Custom soul\n"
	if err := os.WriteFile(soulPath, []byte(custom), 0644); err != nil {
		t.Fatalf("write soul: %v", err)
	}

	second := createTestConfig(t, `{"description": "second"}`)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: second})
	if err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}
	if !result.Adopted {
		t.Error("Adopted = false, want true")
	}
	if result.Agent.Description != "second" {
		t.Errorf("description = %q, want second", result.Agent.Description)
	}
	raw, err := os.ReadFile(soulPath)
	if err != nil {
		t.Fatalf("read soul: %v", err)
	}
	if string(raw) != custom {
		t.Error("adopt overwrote the custom SOUL.md")
	}

	reg, err := registry.OpenDefault()
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	defer reg.Close()
	agents, err := reg.List()
	if err != nil {
		t.Fatalf("List() error: %v", err)
	}
	if len(agents) != 1 {
		t.Errorf("registry agents = %d, want 1", len(agents))
	}
}

func TestCreateAdoptKeepsExistingJobs(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 3 } },
		"schedule": { "timezone": "UTC" }
	}`)
	first, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg})
	if err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}
	if len(first.Jobs) != 2 {
		t.Fatalf("first jobs = %v, want 2", first.Jobs)
	}

	second, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: cfg})
	if err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}
	for _, job := range second.Jobs {
		if job.Inserted {
			t.Errorf("job %s was inserted again on adopt", job.Title)
		}
	}
	if len(second.Jobs) != 2 {
		t.Errorf("second jobs = %v, want 2", second.Jobs)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	jobs, err := st.Orch().ListCronJobs()
	if err != nil {
		t.Fatalf("ListCronJobs() error: %v", err)
	}
	if len(jobs) != 2 {
		t.Errorf("stored jobs = %d, want 2", len(jobs))
	}
}

func TestCreateAdoptPreservesDescription(t *testing.T) {
	_, ws := setup(t)
	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{"description": "first"}`),
	}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}

	result, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{}`),
	})
	if err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}
	if result.Agent.Description != "first" {
		t.Errorf("description = %q, want first", result.Agent.Description)
	}
}

func TestCreateAdoptPreservesSettings(t *testing.T) {
	_, ws := setup(t)
	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config: createTestConfig(t, `{
			"memory-export": { "mode": "opencode-export" },
			"communication": { "channels": ["telegram"], "telegram": { "allowed_users": ["@you"] } },
			"schedule": { "timezone": "UTC" }
		}`),
	}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}

	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config: createTestConfig(t, `{
			"communication": { "channels": ["telegram"], "telegram": { "allowed_users": ["@other"] } },
			"schedule": { "timezone": "America/Sao_Paulo" }
		}`),
	}); err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	timezone, ok, err := st.Orch().GetSetting("schedule.timezone")
	if err != nil || !ok || timezone != "UTC" {
		t.Errorf("schedule.timezone = %q, %v, %v; want UTC", timezone, ok, err)
	}
	export, ok, err := st.Orch().GetSetting("memory.export")
	if err != nil || !ok || !strings.Contains(export, "opencode-export") {
		t.Errorf("memory.export = %q, %v, %v; want opencode-export", export, ok, err)
	}
	users, ok, err := st.CommTG().GetSetting("telegram.allowed_users")
	if err != nil || !ok || users != `["@you"]` {
		t.Errorf("allowed users = %q, %v, %v; want [\"@you\"]", users, ok, err)
	}
	channels, ok, err := st.CommTG().GetSetting("channels")
	if err != nil || !ok || channels != `["telegram"]` {
		t.Errorf("channels = %q, %v, %v; want [\"telegram\"]", channels, ok, err)
	}
}

func TestCreateRejectsSymlinkedHome(t *testing.T) {
	home, _ := setup(t)
	link := filepath.Join(t.TempDir(), "home-link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	_, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: link,
		Config:    createTestConfig(t, `{}`),
	})
	if err == nil || !strings.Contains(err.Error(), "ACOLYTE_HOME") {
		t.Fatalf("Create(symlinked home) error = %v, want ACOLYTE_HOME error", err)
	}
}

func TestCreateRejectsSymlinkedWorkspaceAlias(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "one", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create(one) error: %v", err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(ws, alias); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	_, err := Create(context.Background(), CreateOptions{Name: "two", Workspace: alias, Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "already registered as") {
		t.Fatalf("Create(symlink alias) error = %v, want duplicate workspace error", err)
	}
}

func TestCreateCanonicalizesWorkspace(t *testing.T) {
	setup(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	result, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: alias,
		Config:    createTestConfig(t, `{}`),
	})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	want, err := paths.Canonical(target)
	if err != nil {
		t.Fatalf("Canonical() error: %v", err)
	}
	if result.Agent.Workspace != want {
		t.Errorf("workspace = %q, want %q", result.Agent.Workspace, want)
	}
	if _, err := os.Stat(filepath.Join(target, "AGENTS.md")); err != nil {
		t.Errorf("target was not scaffolded: %v", err)
	}
}

func TestCreateAdoptPreservesExistingJobSettings(t *testing.T) {
	_, ws := setup(t)
	first := createTestConfig(t, `{
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 5 } },
		"schedule": { "timezone": "America/Sao_Paulo" }
	}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: first}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}

	// Simulate an older/adopted workspace whose job exists but whose settings
	// were never written.
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := st.DB().Exec(`DELETE FROM orch_settings`); err != nil {
		t.Fatalf("delete settings: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	second := createTestConfig(t, `{
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 3 } },
		"schedule": { "timezone": "UTC" }
	}`)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: second})
	if err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}
	for _, job := range result.Jobs {
		if job.Inserted {
			t.Errorf("job %s was inserted again on adopt", job.Title)
		}
	}

	st, err = store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	timezone, ok, err := st.Orch().GetSetting("schedule.timezone")
	if err != nil || !ok {
		t.Fatalf("schedule.timezone = %q, %v, %v", timezone, ok, err)
	}
	if timezone != "America/Sao_Paulo" {
		t.Errorf("schedule.timezone = %q, want the existing job timezone", timezone)
	}
	if _, ok, err := st.Orch().GetSetting("memory.learn"); err != nil || ok {
		t.Errorf("memory.learn = ok:%v err:%v, want absent (job is the source of truth)", ok, err)
	}
}

func TestCreateAdoptUsesPreservedTimezoneForNewJob(t *testing.T) {
	_, ws := setup(t)
	first := createTestConfig(t, `{
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 3 } },
		"schedule": { "timezone": "America/Sao_Paulo" }
	}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: first}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}
	// Remove the setting and daily job so adoption must derive the timezone
	// from the preserved dream job and re-create the daily job.
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.Orch().DeleteSetting("schedule.timezone"); err != nil {
		t.Fatalf("delete timezone setting: %v", err)
	}
	if err := st.Orch().DeleteCronJob(dailyCheckInTitle); err != nil {
		t.Fatalf("delete daily job: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	second := createTestConfig(t, `{
		"memory-learn": { "mode": "simple-dreaming", "args": { "days": 3 } },
		"schedule": { "timezone": "UTC" }
	}`)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: second})
	if err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}
	inserted := false
	for _, job := range result.Jobs {
		if job.Title == dailyCheckInTitle && job.Inserted {
			inserted = true
		}
	}
	if !inserted {
		t.Fatalf("daily check-in was not inserted: %+v", result.Jobs)
	}

	st, err = store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	job, err := st.Orch().GetCronJobByTitle(dailyCheckInTitle)
	if err != nil {
		t.Fatalf("get daily check-in: %v", err)
	}
	if job.Timezone != "America/Sao_Paulo" {
		t.Errorf("daily timezone = %q, want the preserved job timezone America/Sao_Paulo", job.Timezone)
	}
}

func TestCreateAdoptUsesExistingTimezoneSetting(t *testing.T) {
	_, ws := setup(t)
	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{"schedule": {"timezone": "UTC"}}`),
	}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}
	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.Orch().DeleteCronJob(dailyCheckInTitle); err != nil {
		t.Fatalf("delete daily job: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	result, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{"schedule": {"timezone": "America/Sao_Paulo"}}`),
	})
	if err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}
	if len(result.Jobs) != 1 || result.Jobs[0].Title != dailyCheckInTitle || !result.Jobs[0].Inserted {
		t.Fatalf("jobs = %+v, want inserted daily check-in", result.Jobs)
	}

	st, err = store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	job, err := st.Orch().GetCronJobByTitle(dailyCheckInTitle)
	if err != nil {
		t.Fatalf("get daily check-in: %v", err)
	}
	if job.Timezone != "UTC" {
		t.Errorf("daily timezone = %q, want the existing setting UTC", job.Timezone)
	}
	setting, ok, err := st.Orch().GetSetting("schedule.timezone")
	if err != nil || !ok || setting != "UTC" {
		t.Errorf("schedule.timezone = %q, %v, %v; want UTC", setting, ok, err)
	}
}

func TestCreateAdoptUsesExistingMemoryLearnSetting(t *testing.T) {
	_, ws := setup(t)
	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{"memory-learn": {"args": {"days": 3}}, "schedule": {"timezone": "UTC"}}`),
	}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := st.DB().Exec(`DELETE FROM orch_cron_jobs WHERE title = 'dream'`); err != nil {
		t.Fatalf("delete dream job: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    createTestConfig(t, `{"memory-learn": {"args": {"days": 5}}, "schedule": {"timezone": "UTC"}}`),
	}); err != nil {
		t.Fatalf("Create(second) error: %v", err)
	}

	st, err = store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	job, err := st.Orch().GetCronJobByTitle("dream")
	if err != nil {
		t.Fatalf("get dream: %v", err)
	}
	if job.Spec != "@every 72h" {
		t.Errorf("dream spec = %q, want the existing setting's 72h", job.Spec)
	}
	var args map[string]int
	if err := json.Unmarshal([]byte(job.RoutineArgs), &args); err != nil {
		t.Fatalf("unmarshal args: %v", err)
	}
	if args["days"] != 3 {
		t.Errorf("dream days = %d, want the existing setting's 3", args["days"])
	}
}

func TestCreateDuplicateName(t *testing.T) {
	_, first := setup(t)
	second := filepath.Join(t.TempDir(), "other")
	cfg := createTestConfig(t, `{}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: first, Config: cfg}); err != nil {
		t.Fatalf("Create(first) error: %v", err)
	}
	_, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: second, Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "already registered at") {
		t.Fatalf("Create(duplicate name) error = %v", err)
	}
}

func TestCreateDuplicateWorkspace(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "one", Workspace: ws, Config: cfg}); err != nil {
		t.Fatalf("Create(one) error: %v", err)
	}
	_, err := Create(context.Background(), CreateOptions{Name: "two", Workspace: ws, Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "already registered as") {
		t.Fatalf("Create(duplicate workspace) error = %v", err)
	}
}

func TestCreateRejectsHomeWorkspace(t *testing.T) {
	home, _ := setup(t)
	cfg := createTestConfig(t, `{}`)
	_, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: home, Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "ACOLYTE_HOME") {
		t.Fatalf("Create(home) error = %v", err)
	}
}

func TestCreateInvalidName(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{}`)
	if _, err := Create(context.Background(), CreateOptions{Name: "bad/name", Workspace: ws, Config: cfg}); err == nil {
		t.Fatal("Create(invalid name) error = nil, want error")
	}
}

func TestCreateNoScheduling(t *testing.T) {
	_, ws := setup(t)
	result, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: createTestConfig(t, `{}`)})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if len(result.Jobs) != 1 || result.Jobs[0].Title != dailyCheckInTitle {
		t.Errorf("jobs = %v, want only daily-check-in", result.Jobs)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if jobs, err := st.Orch().ListCronJobs(); err != nil || len(jobs) != 1 {
		t.Errorf("stored jobs = %v, %v; want only daily-check-in", jobs, err)
	}
	if _, ok, err := st.Orch().GetSetting("schedule.timezone"); err != nil || ok {
		t.Errorf("timezone setting = ok:%v err:%v, want absent", ok, err)
	}
}

func TestCreateRejectsLegacyWorkspace(t *testing.T) {
	_, ws := setup(t)
	if err := os.MkdirAll(ws, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "opencode.json"), []byte("{}"), 0644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	_, err := Create(context.Background(), CreateOptions{Name: "valet", Workspace: ws, Config: createTestConfig(t, `{}`)})
	if err == nil || !strings.Contains(err.Error(), "legacy opencode.json") {
		t.Fatalf("Create(legacy) error = %v", err)
	}
}

func TestCreateBoardSkill(t *testing.T) {
	_, ws := setup(t)
	cfg := createTestConfig(t, `{"communication":{"board":{"mode":"skill"}}}`)
	if _, err := Create(context.Background(), CreateOptions{
		Name:      "valet",
		Workspace: ws,
		Config:    cfg,
	}); err != nil {
		t.Fatalf("Create() error: %v", err)
	}

	skill, err := os.ReadFile(filepath.Join(ws, workspace.BoardSkillPath))
	if err != nil {
		t.Fatalf("read board skill: %v", err)
	}
	if !strings.Contains(string(skill), "name: board") {
		t.Errorf("skill = %q", skill)
	}
	agents, err := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	if !strings.Contains(string(agents), "acolyte:board") {
		t.Errorf("AGENTS.md = %q", agents)
	}
	config, err := os.ReadFile(filepath.Join(ws, ".acolyte", "CONFIG.md"))
	if err != nil {
		t.Fatalf("read CONFIG.md: %v", err)
	}
	if !strings.Contains(string(config), "acolyte:board") {
		t.Errorf("CONFIG.md = %q", config)
	}
	if _, err := os.Stat(filepath.Join(ws, ".acolyte", "HEARTBEAT.md")); !os.IsNotExist(err) {
		t.Errorf("HEARTBEAT.md scaffold created: %v", err)
	}

	st, err := store.Open(ws)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	loaded, err := LoadConfig(st, runtimeAgent(t, "valet"))
	if err != nil {
		t.Fatalf("LoadConfig() error: %v", err)
	}
	if loaded.Communication.Board.Mode != "skill" {
		t.Errorf("board mode = %q, want skill", loaded.Communication.Board.Mode)
	}
}
