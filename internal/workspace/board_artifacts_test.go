package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeArtifact(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestPlanBoardArtifacts(t *testing.T) {
	ws := t.TempDir()
	writeArtifact(t, filepath.Join(ws, "AGENTS.md"), "# Agent\n\n## Capabilities\n- existing\n")
	writeArtifact(t, filepath.Join(ws, ".acolyte", "CONFIG.md"), "# CONFIG\n- existing\n")
	writeArtifact(t, filepath.Join(ws, ".acolyte", "HEARTBEAT.md"), "# Heartbeat\n- existing\n")

	changes, err := PlanBoardArtifacts(ws, true)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts() error: %v", err)
	}
	if len(changes) != 3 {
		t.Fatalf("changes = %+v, want 3", changes)
	}
	if err := ApplyArtifactChanges(ws, changes); err != nil {
		t.Fatalf("ApplyArtifactChanges() error: %v", err)
	}

	skill, err := os.ReadFile(filepath.Join(ws, BoardSkillPath))
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	if !strings.Contains(string(skill), "name: board") {
		t.Errorf("skill = %q", skill)
	}
	for _, forbidden := range []string{"board automate", "automation", "heartbeat"} {
		if strings.Contains(string(skill), forbidden) {
			t.Errorf("skill still mentions %q:\n%s", forbidden, skill)
		}
	}
	agents, _ := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	if !strings.Contains(string(agents), "acolyte:board") || !strings.Contains(string(agents), "existing") {
		t.Errorf("AGENTS.md = %q", agents)
	}
	config, _ := os.ReadFile(filepath.Join(ws, ".acolyte", "CONFIG.md"))
	if !strings.Contains(string(config), "acolyte:board") || !strings.Contains(string(config), "existing") {
		t.Errorf("CONFIG.md = %q", config)
	}
	heartbeat, _ := os.ReadFile(filepath.Join(ws, ".acolyte", "HEARTBEAT.md"))
	if strings.Contains(string(heartbeat), "acolyte:board") {
		t.Errorf("heartbeat marker added without opt-in: %q", heartbeat)
	}

	changes, err = PlanBoardArtifacts(ws, true)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts() error: %v", err)
	}
	if len(changes) != 0 {
		t.Errorf("second plan changes = %+v, want none", changes)
	}

	changes, err = PlanBoardArtifacts(ws, false)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts(disable) error: %v", err)
	}
	if len(changes) != 3 {
		t.Fatalf("disable changes = %+v, want 3", changes)
	}
	if err := ApplyArtifactChanges(ws, changes); err != nil {
		t.Fatalf("ApplyArtifactChanges(disable) error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, BoardSkillPath)); !os.IsNotExist(err) {
		t.Errorf("skill still exists: %v", err)
	}
	heartbeat, _ = os.ReadFile(filepath.Join(ws, ".acolyte", "HEARTBEAT.md"))
	if strings.Contains(string(heartbeat), "acolyte:board") || !strings.Contains(string(heartbeat), "existing") {
		t.Errorf("HEARTBEAT.md changed: %q", heartbeat)
	}
	for _, relative := range []string{"AGENTS.md", ".acolyte/CONFIG.md"} {
		raw, err := os.ReadFile(filepath.Join(ws, relative))
		if err != nil {
			t.Fatalf("read %s: %v", relative, err)
		}
		if strings.Contains(string(raw), "acolyte:board") {
			t.Errorf("%s still has board marker: %q", relative, raw)
		}
		if !strings.Contains(string(raw), "existing") {
			t.Errorf("%s lost user content: %q", relative, raw)
		}
	}
}

func TestApplyArtifactChangesRejectsSymlinkParent(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, ".acolyte")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	err := ApplyArtifactChanges(ws, []ArtifactChange{{
		Path: ".acolyte/CONFIG.md", After: "external", Action: "create",
	}})
	if err == nil {
		t.Fatal("ApplyArtifactChanges() succeeded through a symlinked parent")
	}
	if _, statErr := os.Stat(filepath.Join(outside, "CONFIG.md")); !os.IsNotExist(statErr) {
		t.Errorf("external file created: %v", statErr)
	}
}

func TestApplyArtifactChangesRollsBack(t *testing.T) {
	ws := t.TempDir()
	writeArtifact(t, filepath.Join(ws, "AGENTS.md"), "old")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, ".acolyte")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	err := ApplyArtifactChanges(ws, []ArtifactChange{
		{Path: "AGENTS.md", Before: "old", After: "new", Action: "update"},
		{Path: ".acolyte/CONFIG.md", After: "x", Action: "create"},
	})
	if err == nil {
		t.Fatal("ApplyArtifactChanges() succeeded through a symlinked parent")
	}
	raw, readErr := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	if readErr != nil {
		t.Fatalf("read AGENTS.md: %v", readErr)
	}
	if string(raw) != "old" {
		t.Errorf("AGENTS.md = %q, want the previous content", raw)
	}
	if _, statErr := os.Stat(filepath.Join(outside, "CONFIG.md")); !os.IsNotExist(statErr) {
		t.Errorf("external file created: %v", statErr)
	}
}

func TestPlanBoardArtifactsRejectsSymlink(t *testing.T) {
	ws := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside.md")
	writeArtifact(t, target, "outside")
	if err := os.Symlink(target, filepath.Join(ws, "AGENTS.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := PlanBoardArtifacts(ws, true); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("PlanBoardArtifacts() error = %v, want symlink error", err)
	}
}

func TestPlanBoardArtifactsRejectsMalformedMarkers(t *testing.T) {
	ws := t.TempDir()
	writeArtifact(t, filepath.Join(ws, "AGENTS.md"), "# Agent\n"+boardMarkerStart+"\n")
	if _, err := PlanBoardArtifacts(ws, false); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("PlanBoardArtifacts() error = %v, want malformed marker error", err)
	}
}

func TestPlanBoardArtifactsRefusesUserSkill(t *testing.T) {
	ws := t.TempDir()
	skillPath := filepath.Join(ws, BoardSkillPath)
	writeArtifact(t, skillPath, "# my own board skill\n")
	if _, err := PlanBoardArtifacts(ws, true); err == nil || !strings.Contains(err.Error(), "not Acolyte-managed") {
		t.Fatalf("PlanBoardArtifacts(enable) error = %v, want managed-file error", err)
	}
	if _, err := PlanBoardArtifacts(ws, false); err == nil || !strings.Contains(err.Error(), "not Acolyte-managed") {
		t.Fatalf("PlanBoardArtifacts(disable) error = %v, want managed-file error", err)
	}
	raw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read user skill: %v", err)
	}
	if string(raw) != "# my own board skill\n" {
		t.Errorf("user skill changed: %q", raw)
	}
}

func TestPlanBoardArtifactsRefusesModifiedManagedSkill(t *testing.T) {
	ws := t.TempDir()
	changes, err := PlanBoardArtifacts(ws, true)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts() error: %v", err)
	}
	if err := ApplyArtifactChanges(ws, changes); err != nil {
		t.Fatalf("ApplyArtifactChanges() error: %v", err)
	}
	path := filepath.Join(ws, BoardSkillPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	modified := string(raw) + "\n## My notes\n"
	if err := os.WriteFile(path, []byte(modified), 0644); err != nil {
		t.Fatalf("modify skill: %v", err)
	}

	if _, err := PlanBoardArtifacts(ws, true); err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("PlanBoardArtifacts(enable) error = %v, want local-changes error", err)
	}
	if _, err := PlanBoardArtifacts(ws, false); err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("PlanBoardArtifacts(disable) error = %v, want local-changes error", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read modified skill: %v", err)
	}
	if string(got) != modified {
		t.Errorf("modified skill changed: %q", got)
	}
}

func TestPlanBoardArtifactsUpdatesLegacyManagedSkill(t *testing.T) {
	if len(legacyBoardSkillContents) == 0 {
		t.Fatal("missing legacy board skill fixture")
	}
	ws := t.TempDir()
	path := filepath.Join(ws, BoardSkillPath)
	writeArtifact(t, path, legacyBoardSkillContents[0])

	changes, err := PlanBoardArtifacts(ws, true)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts() error: %v", err)
	}
	var skill *ArtifactChange
	for i := range changes {
		if changes[i].Path == BoardSkillPath {
			skill = &changes[i]
		}
	}
	if skill == nil || skill.Action != "update" || skill.After != BoardSkillContent {
		t.Fatalf("skill change = %+v, want an update to the current skill", skill)
	}
	if err := ApplyArtifactChanges(ws, changes); err != nil {
		t.Fatalf("ApplyArtifactChanges() error: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	if string(got) != BoardSkillContent {
		t.Errorf("skill was not upgraded to the current content")
	}
	changes, err = PlanBoardArtifacts(ws, true)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts() after upgrade error: %v", err)
	}
	if len(changes) != 0 {
		t.Errorf("changes after upgrade = %+v, want none", changes)
	}
}

func TestPlanBoardArtifactsDisablesLegacyManagedSkill(t *testing.T) {
	if len(legacyBoardSkillContents) == 0 {
		t.Fatal("missing legacy board skill fixture")
	}
	ws := t.TempDir()
	path := filepath.Join(ws, BoardSkillPath)
	writeArtifact(t, path, legacyBoardSkillContents[0])

	changes, err := PlanBoardArtifacts(ws, false)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts(disable) error: %v", err)
	}
	var skill *ArtifactChange
	for i := range changes {
		if changes[i].Path == BoardSkillPath {
			skill = &changes[i]
		}
	}
	if skill == nil || !skill.Delete {
		t.Fatalf("skill change = %+v, want a delete", skill)
	}
	if err := ApplyArtifactChanges(ws, changes); err != nil {
		t.Fatalf("ApplyArtifactChanges() error: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("legacy managed skill still exists: %v", err)
	}
}

func TestPlanBoardArtifactsRemovesLegacyHeartbeatBlock(t *testing.T) {
	legacyBlock := strings.Join([]string{
		boardMarkerStart,
		"## Board inbox",
		"- Check `acolyte board inbox --json` for unread pings.",
		boardMarkerEnd,
	}, "\n")
	for _, enabled := range []bool{true, false} {
		ws := t.TempDir()
		writeArtifact(t, filepath.Join(ws, ".acolyte", "HEARTBEAT.md"),
			"# Heartbeat\n- keep me\n\n"+legacyBlock+"\n\n- trailing\n")

		changes, err := PlanBoardArtifacts(ws, enabled)
		if err != nil {
			t.Fatalf("PlanBoardArtifacts(%v) error: %v", enabled, err)
		}
		var heartbeat *ArtifactChange
		for i := range changes {
			if changes[i].Path == ".acolyte/HEARTBEAT.md" {
				heartbeat = &changes[i]
			}
		}
		if heartbeat == nil || heartbeat.Action != "update" {
			t.Fatalf("PlanBoardArtifacts(%v) heartbeat change = %+v, want an update", enabled, heartbeat)
		}
		if err := ApplyArtifactChanges(ws, changes); err != nil {
			t.Fatalf("ApplyArtifactChanges() error: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(ws, ".acolyte", "HEARTBEAT.md"))
		if err != nil {
			t.Fatalf("read HEARTBEAT.md: %v", err)
		}
		got := string(raw)
		if strings.Contains(got, "acolyte:board") || strings.Contains(got, "Board inbox") {
			t.Errorf("HEARTBEAT.md still contains legacy board block: %q", got)
		}
		for _, keep := range []string{"keep me", "trailing"} {
			if !strings.Contains(got, keep) {
				t.Errorf("HEARTBEAT.md lost user content %q: %q", keep, got)
			}
		}
	}
}

func TestPlanBoardArtifactsRemovesLegacyBoardReplyTool(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, legacyBoardReplyToolPath)
	writeArtifact(t, path, legacyBoardReplyToolContent)

	changes, err := PlanBoardArtifacts(ws, true)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts() error: %v", err)
	}
	var tool *ArtifactChange
	for i := range changes {
		if changes[i].Path == legacyBoardReplyToolPath {
			tool = &changes[i]
		}
	}
	if tool == nil || !tool.Delete {
		t.Fatalf("legacy tool change = %+v, want a delete", tool)
	}
	if err := ApplyArtifactChanges(ws, changes); err != nil {
		t.Fatalf("ApplyArtifactChanges() error: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("legacy board_reply tool still exists: %v", err)
	}
}

func TestPlanBoardArtifactsPreservesModifiedLegacyBoardReplyTool(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, legacyBoardReplyToolPath)
	modified := legacyBoardReplyToolContent + "\n// local edit\n"
	writeArtifact(t, path, modified)

	changes, err := PlanBoardArtifacts(ws, false)
	if err != nil {
		t.Fatalf("PlanBoardArtifacts(disable) error: %v", err)
	}
	for _, change := range changes {
		if change.Path == legacyBoardReplyToolPath {
			t.Fatalf("unexpected change for modified legacy tool: %+v", change)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read legacy tool: %v", err)
	}
	if string(got) != modified {
		t.Errorf("modified legacy tool changed: %q", got)
	}
}

func TestValidateBoardReadTool(t *testing.T) {
	ws := t.TempDir()
	if err := ValidateBoardReadTool(ws); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("ValidateBoardReadTool(missing) error = %v, want missing error", err)
	}
	path := filepath.Join(ws, BoardReadToolPath)
	writeArtifact(t, path, agentBoardReadTool)
	if err := ValidateBoardReadTool(ws); err != nil {
		t.Fatalf("ValidateBoardReadTool(managed) error: %v", err)
	}
	writeArtifact(t, path, agentBoardReadTool+"\n// local edit\n")
	if err := ValidateBoardReadTool(ws); err == nil || !strings.Contains(err.Error(), "not the Acolyte board_read tool") {
		t.Fatalf("ValidateBoardReadTool(modified) error = %v, want modified-tool error", err)
	}
}

func TestBoardReadToolStopsFlagParsing(t *testing.T) {
	if !strings.Contains(agentBoardReadTool, `"--", post`) {
		t.Error("board_read does not terminate flags before the post id")
	}
}
