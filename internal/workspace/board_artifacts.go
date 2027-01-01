package workspace

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	BoardSkillPath = ".agents/skills/board/SKILL.md"

	BoardReadToolPath = ".opencode/tools/board_read.ts"

	boardMarkerStart = "<!-- acolyte:board -->"
	boardMarkerEnd   = "<!-- /acolyte:board -->"

	boardSkillMarker = "<!-- acolyte:managed:board-skill -->"

	legacyBoardReplyToolPath = ".opencode/tools/board_reply.ts"

	legacyHeartbeatPath        = ".acolyte/HEARTBEAT.md"
	legacyHeartbeatArchivePath = ".acolyte/archive/HEARTBEAT.md"
)

// legacyBoardReplyToolContent is the exact board_reply tool earlier releases
// scaffolded. Board automation is gone, so an exact match is planned for
// deletion; any locally modified file is left untouched.
const legacyBoardReplyToolContent = `import { tool } from "@opencode-ai/plugin"
import { execFile } from "node:child_process"
import { promisify } from "node:util"

const execFileAsync = promisify(execFile)

// A reply echoes the stored entry and any quoted text; keep the same bound as
// board_read.
const maxBuffer = 32 * 1024 * 1024

export default tool({
  description: "Reply to one internal board post.",
  args: {
    post: tool.schema.string().describe("Board post id"),
    text: tool.schema.string().describe("Message text"),
    reply_to: tool.schema
      .string()
      .optional()
      .describe("Optional entry id, prefix, or #seq to quote"),
  },
  async execute({ post, text, reply_to }, context) {
    const workspace = context.directory || process.env.ACOLYTE_WORKSPACE_PATH || process.cwd()
    const binary = process.env.ACOLYTE_BIN || "acolyte"
    const args = ["board", "message", "--workspace-folder", workspace]
    if (context.sessionID) {
      args.push("--session-id", context.sessionID)
    }
    if (reply_to) {
      args.push("--reply-to", reply_to)
    }
    // Stop flag parsing before the model-controlled post and text; otherwise
    // text like "--file=/etc/passwd" would be parsed as an option.
    args.push("--json", "--", post, text)
    try {
      const { stdout } = await execFileAsync(binary, args, { maxBuffer })
      return { content: (stdout || "{}").trim(), metadata: { post, workspace } }
    } catch (error) {
      const detail =
        error && typeof error === "object" && "stderr" in error
          ? String(error.stderr || "").trim()
          : ""
      throw new Error(detail || "acolyte board_reply failed")
    }
  },
})
`

var boardAgentsBlock = strings.Join([]string{
	boardMarkerStart,
	"- **Internal board** — a post plus ordered messages. Use `acolyte board` (see `.agents/skills/board/SKILL.md`).",
	boardMarkerEnd,
}, "\n")

var boardConfigBlock = strings.Join([]string{
	boardMarkerStart,
	"- **Internal board** — `acolyte board`: post + ordered messages; pings land in `acolyte board inbox`.",
	boardMarkerEnd,
}, "\n")

// BoardSkillContent is the opt-in agent skill copied by
// `communication.board: {"mode":"skill"}`.
var BoardSkillContent = strings.Join([]string{
	"---",
	"name: board",
	"description: Coordinate with other agents and the user through the internal board.",
	"metadata:",
	"  opencode/autoinvoke: true",
	"---",
	"",
	boardSkillMarker,
	"",
	"# Internal board",
	"",
	"A board post is one conversation: an opening post followed by an ordered list of",
	"messages. Posts are participants-only; the user is always implicit.",
	"",
	"## Commands",
	"",
	"```bash",
	"acolyte board list --unread --json",
	"acolyte board show <post> --json",
	"acolyte board post \"topic\" --with <agent> --tag <tag> --json",
	"acolyte board message <post> \"reply\" --json",
	"acolyte board read <post>",
	"acolyte board inbox --json",
	"acolyte board inbox read <post>",
	"acolyte board inbox promote <post>",
	"acolyte board subscribe <post> --aware   # or --silent",
	"acolyte board subscribe --all --aware",
	"acolyte board status --json",
	"```",
	"",
	"## Rules",
	"",
	"- The board is communication only: it never runs turns automatically.",
	"- The board inbox is personal. Never assume another agent was pinged.",
	"- `notify-user` is for the human; it does not put anything in a board post.",
	"- Reply in the board with `acolyte board message`; pick up unread pings",
	"  explicitly with `acolyte board inbox promote <post>`.",
	"- `--aware` marks pings aware in status and inbox; `--silent` queues them as silent.",
	"- Attach files with `--file`; add `--copy` when the file must survive its source",
	"  workspace. Regex/photo attachments are read by absolute path.",
	"- Use `--json` for machine-readable output and `--as user` to act as the human.",
	"",
}, "\n")

// legacyBoardSkillContents holds prior Acolyte-generated board skill bodies
// that workspaces may still carry from earlier releases. They remain
// Acolyte-managed (so enabling updates them and disabling deletes them) while
// any other marker-bearing body is treated as a local edit and refused.
var legacyBoardSkillContents = []string{
	strings.Join([]string{
		"---",
		"name: board",
		"description: Coordinate with other agents and the user through the internal board.",
		"metadata:",
		"  opencode/autoinvoke: true",
		"---",
		"",
		boardSkillMarker,
		"",
		"# Internal board",
		"",
		"A board post is one conversation: an opening post followed by an ordered list of",
		"messages. Posts are participants-only; the user is always implicit.",
		"",
		"## Commands",
		"",
		"```bash",
		"acolyte board list --unread --json",
		"acolyte board show <post> --json",
		"acolyte board post \"topic\" --with <agent> --tag <tag> --json",
		"acolyte board message <post> \"reply\" --json",
		"acolyte board read <post>",
		"acolyte board inbox --json",
		"acolyte board inbox read <post>",
		"acolyte board subscribe <post> --aware   # or --silent",
		"acolyte board subscribe --all --aware",
		"acolyte board automate <post>",
		"acolyte board status --json",
		"```",
		"",
		"## Rules",
		"",
		"- The board inbox is personal. Never assume another agent was pinged.",
		"- `notify-user` is for the human; it does not put anything in a board post.",
		"- Reply in the board with `acolyte board message`; the final text of an automated",
		"  board turn is not delivered to the user.",
		"- `--aware` includes pings in the heartbeat summary; `--silent` keeps them in the",
		"  queue only.",
		"- `--automate` enables a dedicated background session for that agent+post.",
		"  Stay silent when you cannot contribute, and be succinct.",
		"- Attach files with `--file`; add `--copy` when the file must survive its source",
		"  workspace. Regex/photo attachments are read by absolute path.",
		"- Use `--json` for machine-readable output and `--as user` to act as the human.",
		"",
	}, "\n"),
}

func isKnownBoardSkill(content string) bool {
	if content == BoardSkillContent {
		return true
	}
	for _, legacy := range legacyBoardSkillContents {
		if content == legacy {
			return true
		}
	}
	return false
}

// ArtifactChange is one planned file write or delete under an agent workspace.
type ArtifactChange struct {
	Path   string `json:"path"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Delete bool   `json:"delete,omitempty"`
	Action string `json:"action"` // create | update | delete
	// VerifyPath and VerifyContent, when set on a delete, require that file to
	// still match the planned content before the deletion runs.
	VerifyPath    string `json:"-"`
	VerifyContent string `json:"-"`
}

// PlanBoardArtifacts plans the opt-in board files. It returns only real
// changes; a missing marker or skill file is skipped.
func PlanBoardArtifacts(workspace string, enabled bool) ([]ArtifactChange, error) {
	var changes []ArtifactChange

	skill, err := planSkill(workspace, enabled)
	if err != nil {
		return nil, err
	}
	if skill.Path != "" {
		changes = append(changes, skill)
	}

	legacyTool, err := planLegacyBoardReplyTool(workspace)
	if err != nil {
		return nil, err
	}
	if legacyTool.Path != "" {
		changes = append(changes, legacyTool)
	}

	for _, item := range []struct {
		path  string
		block string
		on    bool
	}{
		{"AGENTS.md", boardAgentsBlock, enabled},
		{".acolyte/CONFIG.md", boardConfigBlock, enabled},
	} {
		change, err := planMarker(workspace, item.path, item.block, item.on)
		if err != nil {
			return nil, err
		}
		if change.Path != "" {
			changes = append(changes, change)
		}
	}

	heartbeat, err := planLegacyHeartbeat(workspace)
	if err != nil {
		return nil, err
	}
	changes = append(changes, heartbeat...)
	return changes, nil
}

// planLegacyHeartbeat moves a legacy .acolyte/HEARTBEAT.md into
// .acolyte/archive/HEARTBEAT.md on every plan. The legacy board block is
// stripped from the preserved copy, and moving the file out of .acolyte/
// keeps it out of the `.acolyte/*.md` OpenCode instruction glob so old
// heartbeat notes never load into ordinary turns. An existing archive with
// different content is never overwritten.
func planLegacyHeartbeat(workspace string) ([]ArtifactChange, error) {
	before, exists, err := readArtifact(workspace, legacyHeartbeatPath)
	if err != nil || !exists {
		return nil, err
	}
	content := before
	if strings.Contains(before, boardMarkerStart) || strings.Contains(before, boardMarkerEnd) {
		content, err = removeMarkerBlock(before)
		if err != nil {
			return nil, fmt.Errorf("workspace: %s: %w", legacyHeartbeatPath, err)
		}
	}
	var changes []ArtifactChange
	preserve := strings.TrimSpace(content) != ""
	if preserve {
		archived, archiveExists, err := readArtifact(workspace, legacyHeartbeatArchivePath)
		if err != nil {
			return nil, err
		}
		switch {
		case !archiveExists:
			changes = append(changes, ArtifactChange{
				Path: legacyHeartbeatArchivePath, After: content, Action: "create",
			})
		case archived != content:
			return nil, fmt.Errorf("workspace: %s already exists; refusing to overwrite it with %s", legacyHeartbeatArchivePath, legacyHeartbeatPath)
		}
	}
	del := ArtifactChange{
		Path: legacyHeartbeatPath, Before: before, Delete: true, Action: "delete",
	}
	if preserve {
		// The legacy file may only be dropped when the archive still holds the
		// planned notes; an archive edited after planning blocks the delete.
		del.VerifyPath = legacyHeartbeatArchivePath
		del.VerifyContent = content
	}
	changes = append(changes, del)
	return changes, nil
}

func planSkill(workspace string, enabled bool) (ArtifactChange, error) {
	before, exists, err := readArtifact(workspace, BoardSkillPath)
	if err != nil {
		return ArtifactChange{}, err
	}
	if !exists {
		if !enabled {
			return ArtifactChange{}, nil
		}
		return ArtifactChange{Path: BoardSkillPath, After: BoardSkillContent, Action: "create"}, nil
	}
	if !strings.Contains(before, boardSkillMarker) {
		if enabled {
			return ArtifactChange{}, fmt.Errorf("workspace: %s exists and is not Acolyte-managed; refusing to overwrite", BoardSkillPath)
		}
		return ArtifactChange{}, fmt.Errorf("workspace: %s is not Acolyte-managed; refusing to delete", BoardSkillPath)
	}
	if !isKnownBoardSkill(before) {
		if enabled {
			return ArtifactChange{}, fmt.Errorf("workspace: %s has local changes; refusing to overwrite (restore it or remove it first)", BoardSkillPath)
		}
		return ArtifactChange{}, fmt.Errorf("workspace: %s has local changes; refusing to delete (remove it manually if intended)", BoardSkillPath)
	}
	if !enabled {
		return ArtifactChange{Path: BoardSkillPath, Before: before, Delete: true, Action: "delete"}, nil
	}
	if before == BoardSkillContent {
		return ArtifactChange{}, nil
	}
	return ArtifactChange{Path: BoardSkillPath, Before: before, After: BoardSkillContent, Action: "update"}, nil
}

// ValidateBoardReadTool verifies the workspace's board_read tool is the
// Acolyte-generated implementation. Promotion runs under deny-by-default
// permissions that allow only this tool, so a missing or modified file must
// refuse the promotion instead of allowing arbitrary code.
func ValidateBoardReadTool(workspace string) error {
	content, exists, err := readArtifact(workspace, BoardReadToolPath)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("workspace: %s is missing; refusing promotion (restore it or re-run `acolyte new`)", BoardReadToolPath)
	}
	if content != agentBoardReadTool {
		return fmt.Errorf("workspace: %s is not the Acolyte board_read tool; refusing promotion", BoardReadToolPath)
	}
	return nil
}

// planLegacyBoardReplyTool removes the exact board_reply tool earlier releases
// scaffolded. Locally modified copies are left untouched.
func planLegacyBoardReplyTool(workspace string) (ArtifactChange, error) {
	before, exists, err := readArtifact(workspace, legacyBoardReplyToolPath)
	if err != nil || !exists {
		return ArtifactChange{}, err
	}
	if before != legacyBoardReplyToolContent {
		return ArtifactChange{}, nil
	}
	return ArtifactChange{Path: legacyBoardReplyToolPath, Before: before, Delete: true, Action: "delete"}, nil
}

func planMarker(workspace, relative, block string, enabled bool) (ArtifactChange, error) {
	before, exists, err := readArtifact(workspace, relative)
	if err != nil {
		return ArtifactChange{}, err
	}
	after := before
	if enabled {
		after, err = insertMarkerBlock(before, block)
	} else if exists {
		after, err = removeMarkerBlock(before)
	}
	if err != nil {
		return ArtifactChange{}, fmt.Errorf("workspace: %s: %w", relative, err)
	}
	if after == before {
		return ArtifactChange{}, nil
	}
	action := "update"
	if !exists {
		action = "create"
	}
	return ArtifactChange{Path: relative, Before: before, After: after, Action: action}, nil
}

func readArtifact(workspace, relative string) (string, bool, error) {
	path, err := artifactPath(workspace, relative)
	if err != nil {
		return "", false, err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("workspace: inspect %s: %w", relative, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("workspace: %s is a symlink", relative)
	}
	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("workspace: %s is not a regular file", relative)
	}
	if err := checkArtifactParent(workspace, path, relative); err != nil {
		return "", false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, fmt.Errorf("workspace: read %s: %w", relative, err)
	}
	return string(raw), true, nil
}

func insertMarkerBlock(content, block string) (string, error) {
	start := strings.Index(content, boardMarkerStart)
	end := strings.Index(content, boardMarkerEnd)
	if start >= 0 || end >= 0 {
		if start < 0 || end < 0 || end < start {
			return "", fmt.Errorf("malformed acolyte board markers")
		}
		after := content[end+len(boardMarkerEnd):]
		return content[:start] + block + after, nil
	}
	content = strings.TrimRight(content, "\n")
	if content == "" {
		return block + "\n", nil
	}
	return content + "\n\n" + block + "\n", nil
}

func removeMarkerBlock(content string) (string, error) {
	start := strings.Index(content, boardMarkerStart)
	end := strings.Index(content, boardMarkerEnd)
	if start < 0 && end < 0 {
		return content, nil
	}
	if start < 0 || end < 0 || end < start {
		return "", fmt.Errorf("malformed acolyte board markers")
	}
	before := strings.TrimRight(content[:start], "\n")
	after := strings.TrimLeft(content[end+len(boardMarkerEnd):], "\n")
	switch {
	case before == "" && after == "":
		return "", nil
	case before == "":
		return after, nil
	case after == "":
		return before + "\n", nil
	default:
		return before + "\n\n" + after, nil
	}
}

func artifactPath(workspace, relative string) (string, error) {
	clean := filepath.Clean(relative)
	if clean == "." || filepath.IsAbs(clean) || clean == ".." ||
		strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("workspace: invalid artifact path %q", relative)
	}
	return filepath.Join(workspace, clean), nil
}

func checkArtifactParent(workspace, path, relative string) error {
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return fmt.Errorf("workspace: resolve %s: %w", workspace, err)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("workspace: resolve directory for %s: %w", relative, err)
	}
	if parent != canonicalWorkspace &&
		!strings.HasPrefix(parent, canonicalWorkspace+string(filepath.Separator)) {
		return fmt.Errorf("workspace: %s escapes the workspace", relative)
	}
	return nil
}

// ApplyArtifactChanges writes or deletes the planned files atomically. Parent
// directories are created with openat/mkdirat and O_NOFOLLOW so a symlinked
// artifact directory cannot redirect writes outside the workspace. If a later
// change fails, earlier changes are reverted.
func ApplyArtifactChanges(workspacePath string, changes []ArtifactChange) error {
	applied := make([]ArtifactChange, 0, len(changes))
	for _, change := range changes {
		if err := applyArtifactChange(workspacePath, change); err != nil {
			if revertErr := RevertArtifactChanges(workspacePath, applied); revertErr != nil {
				return errors.Join(err, fmt.Errorf("workspace: rollback artifacts: %w", revertErr))
			}
			return err
		}
		applied = append(applied, change)
	}
	return nil
}

func applyArtifactChange(workspacePath string, change ArtifactChange) error {
	if change.Delete {
		if change.VerifyPath != "" {
			current, exists, err := readArtifact(workspacePath, change.VerifyPath)
			if err != nil {
				return err
			}
			if !exists || current != change.VerifyContent {
				return fmt.Errorf("workspace: %s changed since planning; refusing to delete %s", change.VerifyPath, change.Path)
			}
		}
		return deleteArtifactNoFollow(workspacePath, change.Path, change.Before)
	}
	if change.Action == "create" {
		// A create must never replace a file that appeared after planning.
		return writeArtifactNoFollow(workspacePath, change.Path, change.After, false)
	}
	return writeArtifactNoFollow(workspacePath, change.Path, change.After, true)
}

// RevertArtifactChanges restores the previous state of already-applied
// artifact changes in reverse order.
func RevertArtifactChanges(workspacePath string, changes []ArtifactChange) error {
	var errs []error
	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		if change.Delete {
			if err := writeArtifactNoFollow(workspacePath, change.Path, change.Before, true); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if change.Action == "create" && change.Before == "" {
			if err := deleteArtifactNoFollow(workspacePath, change.Path, change.After); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if err := writeArtifactNoFollow(workspacePath, change.Path, change.Before, true); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// writeArtifactNoFollow writes content atomically through a temp file in the
// destination directory. With replace set it renames over an existing file;
// without it (create) the temp file is hard-linked into place so an existing
// destination fails with EEXIST instead of being overwritten.
func writeArtifactNoFollow(workspace, relative, content string, replace bool) error {
	rel := filepath.Clean(relative)
	if rel == "." || filepath.IsAbs(rel) || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("workspace: invalid artifact path %q", relative)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	dirfd, err := unix.Open(workspace, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("workspace: open %s: %w", workspace, err)
	}
	defer unix.Close(dirfd)
	for _, part := range parts[:len(parts)-1] {
		if err := unix.Mkdirat(dirfd, part, 0755); err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("workspace: create directory %s: %w", part, err)
		}
		next, err := unix.Openat(dirfd, part, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("workspace: open directory %s: %w", part, err)
		}
		unix.Close(dirfd)
		dirfd = next
	}
	base := parts[len(parts)-1]
	tmp := fmt.Sprintf(".acolyte-tmp-%d-%d", os.Getpid(), time.Now().UnixNano())
	fd, err := unix.Openat(dirfd, tmp,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0644)
	if err != nil {
		return fmt.Errorf("workspace: create %s: %w", relative, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Unlinkat(dirfd, tmp, 0)
		}
	}()

	data := []byte(content)
	for len(data) > 0 {
		written, err := unix.Write(fd, data)
		if err != nil {
			unix.Close(fd)
			return fmt.Errorf("workspace: write %s: %w", relative, err)
		}
		data = data[written:]
	}
	if err := unix.Fsync(fd); err != nil {
		unix.Close(fd)
		return fmt.Errorf("workspace: sync %s: %w", relative, err)
	}
	if err := unix.Close(fd); err != nil {
		return fmt.Errorf("workspace: close %s: %w", relative, err)
	}
	if !replace {
		if err := unix.Linkat(dirfd, tmp, dirfd, base, 0); err != nil {
			if errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("workspace: create %s: destination already exists; refusing to overwrite", relative)
			}
			return fmt.Errorf("workspace: create %s: %w", relative, err)
		}
		cleanup = false
		if err := unix.Unlinkat(dirfd, tmp, 0); err != nil {
			return fmt.Errorf("workspace: remove temp for %s: %w", relative, err)
		}
		return nil
	}
	if err := unix.Renameat(dirfd, tmp, dirfd, base); err != nil {
		return fmt.Errorf("workspace: replace %s: %w", relative, err)
	}
	cleanup = false
	return nil
}

// deleteArtifactNoFollow removes relative only when its current content still
// matches expected (the content recorded in the planned change, including the
// empty string), so a file edited between planning and apply is never deleted.
func deleteArtifactNoFollow(workspace, relative, expected string) error {
	rel := filepath.Clean(relative)
	if rel == "." || filepath.IsAbs(rel) || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("workspace: invalid artifact path %q", relative)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	dirfd, err := unix.Open(workspace, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("workspace: open %s: %w", workspace, err)
	}
	defer unix.Close(dirfd)
	for _, part := range parts[:len(parts)-1] {
		next, err := unix.Openat(dirfd, part, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("workspace: open directory %s: %w", part, err)
		}
		unix.Close(dirfd)
		dirfd = next
	}
	base := parts[len(parts)-1]
	// Move the entry aside atomically first so the content check and the
	// removal act on the same inode; anything created at the original path
	// afterwards is never touched.
	tmp := fmt.Sprintf(".acolyte-del-%d-%d", os.Getpid(), time.Now().UnixNano())
	if err := unix.Renameat(dirfd, base, dirfd, tmp); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return fmt.Errorf("workspace: stage %s for delete: %w", relative, err)
	}
	restore := func() error {
		// Restore without replacing: if something new now occupies the
		// original path, keep the staged copy and report the conflict.
		if err := unix.Linkat(dirfd, tmp, dirfd, base, 0); err != nil {
			if errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("workspace: restore %s after refused delete: destination exists; staged copy left at %s", relative, tmp)
			}
			return fmt.Errorf("workspace: restore %s after refused delete: %w", relative, err)
		}
		if err := unix.Unlinkat(dirfd, tmp, 0); err != nil {
			return fmt.Errorf("workspace: restore %s: remove staged copy %s: %w", relative, tmp, err)
		}
		return nil
	}
	fd, err := unix.Openat(dirfd, tmp, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.Join(fmt.Errorf("workspace: inspect %s before delete: %w", relative, err), restore())
	}
	var info unix.Stat_t
	if statErr := unix.Fstat(fd, &info); statErr != nil || info.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return errors.Join(fmt.Errorf("workspace: %s is not a regular file; refusing to delete", relative), restore())
	}
	file := os.NewFile(uintptr(fd), relative)
	raw, readErr := io.ReadAll(file)
	closeErr := file.Close()
	if readErr != nil {
		return errors.Join(fmt.Errorf("workspace: read %s before delete: %w", relative, readErr), restore())
	}
	if closeErr != nil {
		return errors.Join(fmt.Errorf("workspace: close %s before delete: %w", relative, closeErr), restore())
	}
	if string(raw) != expected {
		return errors.Join(fmt.Errorf("workspace: %s changed since planning; refusing to delete", relative), restore())
	}
	if err := unix.Unlinkat(dirfd, tmp, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return errors.Join(fmt.Errorf("workspace: delete %s: %w", relative, err), restore())
	}
	return nil
}
