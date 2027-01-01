# Agent workspace

`acolyte new` creates the SPEC v0 layout and uses it exclusively:

```text
<workspace>/
├── AGENTS.md                 # OpenCode hub: persistent guidance + persona index
├── opencode.jsonc            # OpenCode V2 config = capability wiring
├── .acolyte.sqlite.db        # per-agent store (orch_*, comm_tg_*, mem_*)
├── .acolyte/                 # persona
│   ├── CONFIG.md             #   what Acolyte is + how to inspect capabilities
│   ├── SOUL.md               #   core behaviour
│   ├── TOOLS.md              #   tool behaviour + workflows
│   ├── USER.md               #   user profile memory
│   └── WORKSPACE.md          #   where files go
├── projects/                 # agent-created work (one folder per unit of work)
├── .agents/skills/           # learned OpenCode skills
├── .opencode/agents/         # optional OpenCode agent overrides
├── media/                    # inbound/ and outbound/ media
├── downloads/                # legacy media + memory-trace artifacts
└── .logs/                    # daily log files
```

## Notes

- `.acolyte/USER.md` carries the user profile plus the delivery rule: only the final assistant
  message is sent, so the complete answer belongs in the last message.
- `projects/` is the only home for files the agent creates: one `HH-MM-DD-MM-YYYY-<title>/` folder
  per unit of work, scratch work in `projects/temp/`. The workspace root stays config-only;
  `.acolyte/WORKSPACE.md` carries the rules.
- The registry lives outside the workspace, in `$ACOLYTE_HOME/registry.sqlite.db` (`~/.acolyte` by
  default). `$ACOLYTE_HOME` also holds the global `.env` and, under launchd, `logs/`.
- The internal board lives in `$ACOLYTE_HOME/board.sqlite.db`; `--copy` attachments
  are stored under `$ACOLYTE_HOME/board/files/<sha256>/`. See
  [`communication/board.md`](communication/board.md).
- When `communication.board.mode` is `skill`, the workspace also gets
  `.agents/skills/board/SKILL.md` and marker blocks in `AGENTS.md` and
  `.acolyte/CONFIG.md`.
- A legacy `.acolyte/HEARTBEAT.md` is migrated by board artifact planning to
  `.acolyte/archive/HEARTBEAT.md` (with any legacy board block stripped). The archive sits outside
  the `.acolyte/*.md` OpenCode instruction glob, so old heartbeat notes stay preserved but never
  load into turns. An existing archive with different content is never overwritten.
- Board artifact planning also migrates older workspaces: prior Acolyte-generated
  board skills are updated (or deleted on `disable`), and an exact copy of the legacy
  `.opencode/tools/board_reply.ts` is deleted. Locally modified files are left
  untouched or refused.
- Every workspace also gets `.opencode/tools/board_read.ts` (the safe board
  read tool used by explicit manual promotion). It calls `acolyte board`
  through `execFile`, never a shell.
- `workspace/.env` and `$ACOLYTE_HOME/.env` are optional, gitignored, and never scaffolded by
  `acolyte new`; see [Secrets](README.md#secrets).
- Inbound Telegram media is written under `media/inbound/<type>/`, outbound images under
  `media/outbound/images/`. Legacy files under `downloads/<type>/` remain readable, but new writes go
  to `media/`. See [`communication/telegram.md`](communication/telegram.md).
- Memory-trace imports land in `downloads/memory-traces/<trace-id>/` and are indexed in
  `.acolyte/MEMORY-TRACES.md`; see
  [`memory/memory-export/opencode-export.md`](memory/memory-export/opencode-export.md).
- The old single-workspace `~/.acolyte/` layout (`MAIN-PROMPTS/`, `opencode.json`, `data.db`,
  `conversations/`) is no longer used. `acolyte new` still rejects a legacy `opencode.json` when
  adopting an existing folder.
