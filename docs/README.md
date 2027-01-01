# Acolyte — Module Docs & `acolyte new` Config Reference

Acolyte is *powered by OpenCode*. It layers high-level modules on top of the engine. This file is
both the **module documentation index** and the **complete `acolyte new` config reference** — every
flag and every `--config` key in the system.

## Start here

| If you want to… | Read |
| --------------- | ---- |
| Install Acolyte | [`installation.md`](installation.md) |
| Set up the first agent | [`../README.md`](../README.md) (quick setup) |
| Look up a command or flag | [`cli.md`](cli.md) |
| Understand the workspace folder | [`workspace.md`](workspace.md) |
| Find logs | [`logging.md`](logging.md) |
| Update the binary | [`updating.md`](updating.md) |
| Build, test, or land a change | [`development.md`](development.md) |

---

## Creating an agent

```bash
acolyte new --name <name> --workspace-folder <path> --config '<json>'
```

| Flag | Type | Required | Meaning |
| ---- | ---- | -------- | ------- |
| `--name` | string | yes | Unique agent handle (registry-enforced). Decoupled from the OpenCode agent id. |
| `--workspace-folder` | path | yes | The agent's true ID (absolute folder). Scaffolded if missing, validated + adopted if present. |
| `--config` | JSON object | no | Capability/config selection. Omitted keys take defaults. |

`acolyte new` **bakes** the chosen capabilities as concrete artifacts (OpenCode config + cron jobs +
skills + persona). The same keys can later be changed in place with
`acolyte config <agent> set <key> <value>` — see [Runtime config](#runtime-config).

---

## `--config` reference (every key)

Every top-level key is optional. A sub-module value is `null` (native/built-in baseline) or
`{"mode": <mode>, "args": {…}}`. **`null` = native baseline** — e.g. `memory-access: null` already
means *both* instructions-in-context + the `skill` tool.

### Identity
| Key | Type | Default | Meaning |
| --- | ---- | ------- | ------- |
| `description` | string | `""` | Human description of the agent (stored in the registry). |

### Engine → `opencode.jsonc`
| Key | Type | Default | Meaning |
| --- | ---- | ------- | ------- |
| `engine.model` | string `provider/model` | seeded default | Default model. |
| `engine.agent` | string | `build` | OpenCode agent id used as primary. |

### Memory — [`memory/README.md`](memory/README.md)
| Key | Type | Modes | Args | Doc |
| --- | ---- | ----- | ---- | --- |
| `memory-load` | `{mode,args}` \| null | `default` | — | [`memory-load/default.md`](memory/memory-load/default.md) |
| `memory-access` | `{mode,args}` \| null | `native` (= null) | — | [`memory-access/native.md`](memory/memory-access/native.md) |
| `memory-learn` | `{mode,args}` \| null | `simple-dreaming` | `days:int` | [`memory-learn/simple-dreaming.md`](memory/memory-learn/simple-dreaming.md) |
| `memory-export` | `{mode,args}` \| null | `opencode-export` | — | [`memory-export/opencode-export.md`](memory/memory-export/opencode-export.md) |

`memory-load` is the only memory key wired into `opencode.jsonc`: omitting it (or setting
`{"mode":"default"}`) adds `.acolyte/*.md` to the `instructions` array at `acolyte new`; an
explicit `null` selects the native OpenCode baseline and creates no such instruction. The other
memory keys only affect `orch_settings` and (for `memory-learn`) the `dream` job.

The `opencode-export` mode is run with `acolyte memory export --out <zip>`; it writes a
portable Markdown + JSON trace bundle. `acolyte memory import <zip>` moves a bundle into
another agent (extract + index, and/or replay its sessions).

### Communication — [`communication/README.md`](communication/README.md)
| Key | Type | Channels | Meaning | Doc |
| --- | ---- | -------- | ------- | --- |
| `communication.channels` | string[] | `telegram` | Enabled channels. | [`telegram.md`](communication/telegram.md) |
| `communication.telegram.allowed_users` | string[] | — | Allowed Telegram users (non-secret). | [`telegram.md`](communication/telegram.md) |
| `communication.telegram.group_mode` | string | — | Group admission policy: `all` (default) or `mentions` (only messages addressed to the bot). | [`telegram.md`](communication/telegram.md) |
| `communication.board` | `{mode,args}` \| null | — | Internal board awareness: `{"mode":"skill"\|"disable","args":{"heartbeat":bool}}`. Default `disable`. | [`board.md`](communication/board.md) |

### Schedule / heartbeat — [`orchestrator/README.md`](orchestrator/README.md)
| Key | Type | Default | Meaning | Doc |
| --- | ---- | ------- | ------- | --- |
| `schedule.timezone` | string (IANA) | — | Timezone for cron + heartbeat. | [`cron.md`](orchestrator/cron.md) |
| `schedule.heartbeat_minutes` | int | `0` (disabled) | Heartbeat interval in minutes; `0` disables. | [`heartbeat.md`](orchestrator/heartbeat.md) |

### Example

```bash
acolyte new --name valet --workspace-folder ~/agents/valet --config '{
  "description": "Personal assistant",
  "engine": { "model": "minimax-coding-plan/MiniMax-M3" },
  "memory-learn":  { "mode": "simple-dreaming", "args": { "days": 3 } },
  "memory-export": { "mode": "opencode-export", "args": {} },
  "communication": { "channels": ["telegram"], "telegram": { "allowed_users": ["@you"] }, "board": { "mode": "skill" } },
  "schedule": { "timezone": "America/Sao_Paulo", "heartbeat_minutes": 60 }
}'
```

> Capabilities are baked at creation, then mutable in place: `acolyte config <agent> set <key>
> <value>` updates the listed keys (engine, channels, allowed users, schedule, memory) with full
> validation and a `--dry-run` preview. See [Runtime config](#runtime-config).

---

## Runtime config

```bash
acolyte config <agent> get|set|edit|env
```

`<agent>` is an agent name or a workspace path. `get` prints the effective config as JSON in the
exact `--config` shape above (engine from `opencode.jsonc`, identity from the registry, comm
settings from `comm_tg_settings`, schedule/memory from `orch_settings` + the dream/heartbeat
jobs). `edit` opens `<workspace>/opencode.jsonc` in `$EDITOR` (fallback `vi`) and re-validates it
as JSONC with sane `model`/`default_agent` values — an invalid edit is rolled back. `env [KEY]`
reports secret provenance (`CONFIG-<KEY>:<source>`, masked values) from the same layering the
daemon uses.

`set <key> <value>` supports every `--config` key except nested engine/mode overrides that v0
does not own:

| Key | Value | Effect |
| --- | ----- | ------ |
| `description` | string | registry description |
| `engine.model` | `provider/model` | `opencode.jsonc` `"model"` (targeted edit) |
| `engine.agent` | `build`, `plan`, or a defined agent id | `opencode.jsonc` `"default_agent"` (no prompts are invented) |
| `communication.channels` | JSON array (v0: `telegram` only; `[]` disables) | `comm_tg_settings.channels` |
| `communication.telegram.allowed_users` | JSON array or comma-separated | normalized to a deduped JSON array |
| `communication.telegram.group_mode` | `all` or `mentions` | `comm_tg_settings.telegram.group_mode`; default `all` |
| `communication.board` | `{"mode":"skill"\|"disable","args":{"heartbeat":bool}}` or `null` | `orch_settings` + board skill/AGENTS/CONFIG/HEARTBEAT artifacts |
| `schedule.timezone` | IANA name | `orch_settings` + re-times the dream/heartbeat jobs and their `next_run_at` |
| `schedule.heartbeat_minutes` | int | `0` removes the `heartbeat` job; `>0` upserts `@every <n>m` with `{"interval":n}` |
| `memory-learn` | `{"mode":"simple-dreaming","args":{"days":N}}` or `null` | `null` removes the `dream` job + `memory.learn`; otherwise upserts `@every <N*24>h` with `{"days":N}` |
| `memory-load` | `{"mode":"default"}` or `null` | `{"mode":"default"}` ensures `.acolyte/*.md` is present in `opencode.jsonc` `instructions` and stores `memory.load`; `null` removes only that instruction entry and deletes the setting (native baseline) |
| `memory-access`, `memory-export` | JSON object or `null` | `orch_settings` only (`null` clears the setting) |

Rules:

- Everything is validated **before** any write; `--dry-run` prints a unified diff for
  `opencode.jsonc` and the before/after values for store/cron changes, writing nothing.
- `--json` makes `get` (one line) and `set` (result object) machine-readable.
- `opencode.jsonc` writes refuse symlinks and go through temp + rename; comments and unrelated
  keys are preserved.
- A timezone is required while heartbeat or dream run (same rule as `acolyte new --config`).

See [`orchestrator/config.md`](orchestrator/config.md) for the full walkthrough.

---

## Secrets

Acolyte resolves secrets in layers, highest priority first:

1. `--env KEY=VALUE` or `--env-file <path>` on the invocation (repeatable; never written to
   disk; `--env-file -` reads stdin).
2. The process environment.
3. `<workspace>/.env` — per-agent secrets.
4. `$ACOLYTE_HOME/.env` — global secrets (bot tokens, shared keys).

`acolyte config <agent> env [KEY]` prints each key's winning layer as
`CONFIG-<KEY>:<source>` (`.env-global`, `.env-workspace`, `process`, or `cli`) with a
masked value; `--json` returns `{agent, workspace, env: [{key, source, label, value}]}`.
The daemon and cron shell jobs use the same resolver, so the CLI view is the runtime view.

Both files are gitignored and are never scaffolded by `acolyte new`; secrets belong there,
never in `opencode.jsonc` or any tracked file. Model-provider credentials are managed by
OpenCode, not these files: run `opencode auth login` to store them in OpenCode's auth store.

---

## Routines

**Routines** are named, headless behaviors the scheduler can run (`kind: routine`). Modules register
them with an argument schema; `acolyte cron routine-list` dumps the catalog as JSON. Schedule one with
`acolyte cron --title <t> --datetime <cron> --routine <name> [--routine-args '<json>'] …`. Every
routine turn is headless by construction: its pending forms/permissions are pre-swept and polled by
the OpenCode client, and an interaction that cannot be settled fails the run instead of blocking.

> Dream and heartbeat are implemented as prompt-guided routines. Dream writes conservatively by
> default and supports `acolyte cron --dry-run`; heartbeat runs `.acolyte/HEARTBEAT.md` in a fresh
> session with the agent's normal permissions, so the file decides whether to notify the user.

| Routine | Owner | Args | What it does | Doc |
| ------- | ----- | ---- | ------------ | --- |
| `dream` | `memory-learn` | `days:int` | Every `days` days, review the last `days` days and conservatively distill persona/skills (direct write; `--dry-run` for proposals). Both phases use a session-scoped permission ruleset: analysis is read-only, writer limited to memory paths. | [`memory-learn/simple-dreaming.md`](memory/memory-learn/simple-dreaming.md) |
| `heartbeat` | `heartbeat` | `interval:int` | Every `interval` minutes, create a fresh session that runs `.acolyte/HEARTBEAT.md` with the agent's normal tools and permissions. | [`heartbeat.md`](orchestrator/heartbeat.md) |

`acolyte cron routine-list` output shape (per routine):

```json
{
  "name": "dream",
  "owner": "memory-learn",
  "description": "Periodic memory distillation over recent sessions",
  "args": [
    { "name": "days", "type": "int", "required": true, "description": "Run interval + lookback window (days)" }
  ]
}
```

Routines are added by modules; see `docs/<module>/` for each routine's behavior.

---

## Module docs layout

```
docs/
├── README.md                       ← this file (index + `acolyte new` config reference)
├── installation.md                 ← prerequisites, Homebrew, install script, dev install
├── cli.md                          ← every command + flags, grouped by task
├── workspace.md                    ← the `<workspace>/` layout `acolyte new` creates
├── logging.md                      ← daemon logs + per-agent audit events
├── updating.md                     ← `acolyte update` and release verification
├── development.md                  ← structure, dependencies, tests, CI workflows
├── memory/
│   ├── README.md                   ← Memory intent + sub-components + value semantics
│   ├── memory-load/<mode>.md
│   ├── memory-access/<mode>.md
│   ├── memory-learn/<mode>.md
│   └── memory-export/<mode>.md
├── communication/
│   ├── README.md
│   ├── telegram.md                 ← Telegram adapter
│   └── board.md                    ← internal board: posts, messages, inbox, automation
├── opencode/
│   └── v2-contract.md              ← pinned V2 API version + update procedure
├── ci/
│   └── review.md                   ← PR #85 review-check failure investigation
└── orchestrator/
    ├── README.md
    ├── daemon.md                   ← per-agent adapters, routing, inspect/attach
    ├── cron.md                     ← shared cron service (shell + headless agent jobs)
    ├── config.md                   ← `acolyte config` runtime capability updates
    ├── heartbeat.md                ← the cron routine that runs HEARTBEAT.md
    ├── autostart.md                ← running always-on (macOS/Linux)
    └── merge-policy.md             ← merge-red policy + stop-on-red trigger
```

**A module `README.md`** covers intent, sub-components/args, and how it plugs into OpenCode. **A mode
file** covers intent, arguments, how it works, and the OpenCode/cron artifacts it produces.

CI notes live under [`ci/`](ci/): [`ci/review.md`](ci/review.md) records the PR #85 review-check
failure (an installer network flake) and the re-run remedy.

## Modules
| Module | Doc | What it does |
| ------ | --- | ------------ |
| **Memory** | [`memory/`](memory/README.md) | Load / Access / Learn / Export memory. Contract-free. |
| **Communication** | [`communication/`](communication/README.md) | Channel adapters in/out (Telegram now). |
| **Orchestrator** | [`orchestrator/`](orchestrator/README.md) | `acolyte` daemon: turn loop, envelope bus, cron, store, registry. |

The **Engine** (OpenCode) is the platform, not a module — see the
[OpenCode V2 docs](https://opencode.ai/v2/docs/), the pinned
[V2 contract](opencode/v2-contract.md), and `SPEC.md` §5.
