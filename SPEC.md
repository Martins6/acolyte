# Acolyte — Agent Runtime Spec (v0)

> Living draft for discussion. Reflects the decisions in §15. Headline: **Acolyte is _powered by
> OpenCode_** — the engine is OpenCode and there is **no engine abstraction** (§5). **Memory is
> contract-free** and plugs straight into OpenCode features (§6). The one real code/data contract
> is **Communication ⇄ Orchestrator** (§8), backed by a per-module-namespaced store that holds only
> what OpenCode sessions don't (§9). There is **no `.acolyte.jsonc`** — capabilities live in
> `opencode.jsonc` + the `acolyte` CLI (§4). Deferred ideas live in
> [#113](https://github.com/Martins6/acolyte/issues/113).

---

## 1. Vision

Acolyte is a **runtime for a folder of agents.** One agent = one self-contained workspace folder:
identity, personality, learned skills, state, and logs all inside it. Pick up the folder and you
have the whole agent.

Each agent folder **is an OpenCode project** with an Acolyte overlay. OpenCode runs the model +
tools; Acolyte layers high-level modules on top and wires them together. **One `acolyte` daemon
serves all registered agents**; per-agent isolation hardening is deferred
([#113](https://github.com/Martins6/acolyte/issues/113)).

| Module            | Responsibility                                                                                               | Pluggable?                             |
| ----------------- | ------------------------------------------------------------------------------------------------------------ | -------------------------------------- |
| **Engine**        | OpenCode — model + tools. Contract = OpenCode V2 (§5).                                                       | **Fixed** (no abstraction)             |
| **Memory**        | `memory-load` / `memory-access` / `memory-learn` / `memory-export`. Contract-free; plugs into OpenCode (§6). | **Yes** (per sub-module, incl. `null`) |
| **Communication** | Channel adapters in/out (Telegram now) (§8).                                                                 | **Yes**                                |
| **Orchestrator**  | `acolyte` daemon/CLI — turn loop, envelope bus, **cron service**, DB, registry.                              | **Fixed**                              |

**Capabilities are baked at `acolyte new`** (§10). Runtime capability-switching is deferred
([#113](https://github.com/Martins6/acolyte/issues/113)). Agent-to-agent messaging is deferred
([#113](https://github.com/Martins6/acolyte/issues/113)).

---

## 2. Core concepts

- **Agent** — a workspace folder + registered identity. The unit of everything.
- **Workspace** — the absolute folder path. **The agent's true ID.**
- **Name** — a unique human handle, held in the registry. Decoupled from the OpenCode agent ID.
- **Capability / mode** — a documented way to wire a sub-module (e.g. `memory-learn: simple-dreaming`).
  Documented in `docs/`, applied at `acolyte new` as concrete OpenCode + cron artifacts.
- **Envelope** — the universal message type between Communication and Orchestrator (§7).
- **Turn** — one inbound envelope in → zero-or-more outbound envelopes out.
- **Persona** — the `.acolyte/{CONFIG,SOUL,TOOLS,USER,WORKSPACE}.md` bundle (who the agent is).
- **Skill** — a learned capability under `.agents/skills/` (an OpenCode skill).
- **Cron service** — an Orchestrator service any module registers jobs with; all visible via
  `acolyte cron list` (§10).
- **Registry** — global name ↔ workspace directory (`$ACOLYTE_HOME/registry.sqlite.db`).

---

## 3. The Workspace Contract (C1 — layout)

The folder _is_ the contract. It is an **OpenCode project** (left) + an **Acolyte overlay**
(`.acolyte*`). Paths are fixed by convention.

```
<workspace>/                          # the agent's true ID (absolute path)
├── AGENTS.md                         # OPENCODE hub: persistent guidance + persona index
├── opencode.jsonc                    # OPENCODE V2 config = capability wiring (§4)
├── .acolyte.sqlite.db                # ACOLYTE store: non-session state, per-module schemas (§9)
│
├── .acolyte/                         # PERSONA (memory-load/access; OpenClaw-style)
│   ├── CONFIG.md                     #   meta: "you are an Acolyte agent on OpenCode" + docs link
│   ├── SOUL.md                       #   core behaviour / unbreakable traits
│   ├── TOOLS.md                      #   tool behaviour + workflows (skills add more)
│   ├── USER.md                       #   user profile memory
│   └── WORKSPACE.md                  #   where files go (projects/, temp, root rules)
│
├── projects/                         # ACOLYTE work products: one folder per unit of work
├── .agents/skills/                   # OPENCODE-native skill source (learned skills)
│   └── <skill-id>/SKILL.md           #   one dir per skill (+ scripts/references)
│
├── .opencode/agents/                 # OPENCODE agent definitions (optional overrides)
├── .opencode/tools/                  # OPENCODE custom tools (send_image)
├── media/
│   ├── inbound/<type>/               # media received from users
│   └── outbound/images/              # images sent to users
└── downloads/ …                      # legacy media + memory-trace artifacts
```

**Required for validity** (checked by `acolyte new`, §10): `AGENTS.md`, `opencode.jsonc`,
`.acolyte/` with `CONFIG.md` + `SOUL.md`, `.agents/skills/` (may be empty), `.acolyte.sqlite.db`.

> **No `.acolyte.jsonc`.** Identity lives in the registry; capability wiring lives in
> `opencode.jsonc` + cron; persona lives in `.acolyte/`. See §4.

---

## 4. Config & capabilities — where everything lives (no `.acolyte.jsonc`)

There is **no Acolyte config file.** All necessary info is visible to the agent via **`opencode.jsonc`**
and the **`acolyte` CLI** (plus `CONFIG.md` for orientation).

| Info                                                                   | Lives in                                                       | Agent sees it via                                                                |
| ---------------------------------------------------------------------- | -------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| Engine + capability wiring (instructions, skills, tools, model, agent) | `opencode.jsonc`                                               | reads `opencode.jsonc`                                                           |
| Scheduled capabilities (daily check-in, dream/learn runs, tasks)        | cron jobs                                                      | `acolyte cron list`                                                              |
| Identity (name, description), comms settings (channels, allowed users, board) | registry / agent DB                                    | `acolyte status` (identity/activity), `acolyte config <agent> get` (full config) |
| Persona / self-description                                             | `.acolyte/*.md`                                                | loaded into context (memory-load)                                                |
| Secrets (bot token, API keys)                                          | `$ACOLYTE_HOME/.env` (global) + `<workspace>/.env` (per-agent) + `--env`/`--env-file` overrides | never in-repo; `acolyte config <agent> env [KEY]` reports the winning layer              |

**Secrets precedence [DECISION]:** `--env KEY=VALUE` / `--env-file` on the invocation > existing
process env > `<workspace>/.env` > `$ACOLYTE_HOME/.env`. `--env-file <path>` (or `--env-file -` for
stdin) keeps a long-lived command's secret out of `argv`; both flag forms share the `cli` layer, and
an explicit `--env` wins over an `--env-file` entry for the same key. The CLI and the runtime
(daemon adapters, cron shell jobs) resolve through the same `internal/secrets` code, and every
value carries its source:
`acolyte config <agent> env [KEY]` prints `CONFIG-<KEY>:<source>` labels
(`.env-global`, `.env-workspace`, `process`, `cli`) with masked values. Both files are gitignored
and never scaffolded by `acolyte new`. Workspace values are scoped to that agent (returned as a
per-agent map, not applied with a process-global `os.Setenv`), so one daemon can serve many agents
without leaking secrets between them. Provider credentials may still live in OpenCode's own auth
store.

**`opencode.jsonc` is shared + live-editable** (§5): Acolyte seeds it at `acolyte new`; any module may
extend it (add tools/skills); **the agent may edit it on the fly** (OpenCode reloads on save). Rule:
targeted edits that preserve unrelated keys.

**Capabilities are baked, then runtime-editable.** `acolyte new` takes a `--config` capability
selector (see `docs/README.md`) and realizes
them as concrete artifacts (opencode.jsonc entries, skills, cron jobs, persona). The listed keys
can afterwards be changed in place with **`acolyte config <agent> get|set|edit`** (§10.5): each
`set` is validated before anything is written, supports `--dry-run` diffs, and mutates the same
artifacts `acolyte new` wrote (targeted `opencode.jsonc` edits, registry, store settings, and the
dream job). Keys outside that surface (new memory modes, new channel adapters) still
require re-running a capability step — see [#113](https://github.com/Martins6/acolyte/issues/113).

**Identity note / tradeoff:** because there's no per-folder config, `name`/`description` live in the
**registry**, not the folder. Moving a folder to a new machine = re-register (`acolyte new` on the
existing folder adopts it). This keeps the folder lean but means identity isn't fully portable with
the folder alone. (Closed — see §15 #13.)

---

## 5. The Engine = OpenCode (the V2 contract)

No engine interface/adapter. Acolyte builds directly on OpenCode V2 primitives
(source: `opencode.ai/v2/docs`).

| Primitive        | OpenCode contract                                                                                                                                                                                                                    | Acolyte use                                                                   |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------- |
| **Project**      | `opencode.json(c)` in the workspace (or `.opencode/`); discovered up the tree.                                                                                                                                                       | The workspace is an OpenCode project.                                         |
| **Config**       | JSONC; `model`, `default_agent`, `agents`, `instructions`, `skills`, `permissions`, `providers`, `mcp`, `plugins`. **Reloaded on save.**                                                                                             | `opencode.jsonc` = capability wiring (§4).                                    |
| **Agents**       | `.opencode/agents/<name>.md` or `agents{}`. `default_agent` selects primary.                                                                                                                                                         | The acolyte agent maps to an OpenCode agent.                                  |
| **Skills**       | `.agents/skills/` (project source); dir with `SKILL.md` (frontmatter `name`, `description`, `metadata.opencode/autoinvoke`) or flat `.md`. ID = path-derived. Loaded on demand via the `skill` tool. Extra sources via `skills: []`. | Learned skills in `.agents/skills/` (memory-access).                          |
| **Instructions** | `AGENTS.md` (global + workspace-up) plus `instructions: [files, globs, URLs]`. Combined. Live-edited.                                                                                                                                | Persona (`.acolyte/*.md`) surfaced here (memory-load).                        |
| **Sessions**     | Client–server service owns sessions; driven via API / `@opencode/client` / SDK / `opencode run`. **Sessions keep the full conversation + tool activity.**                                                                            | Orchestrator maps threads → OpenCode session IDs (§9).                        |
| **Tools**        | Built-in + `skill` + `subagent` + MCP + plugin tools.                                                                                                                                                                                | Acolyte adds CLI tools (`notify-user`, `inbox`, `cron`, `inspect`, `attach`). |
| **Plugins**      | Hooks/transforms/tools via `plugins` + JS/Effect.                                                                                                                                                                                    | Candidate host for `memory-learn` / `memory-export`.                          |

**How a turn runs:** the Orchestrator drives one turn through the **OpenCode V2 API**, supplying an
inbound prompt and reading output + tool activity. Acolyte does not reimplement the reasoning/tool
loop. **Every acolyte turn is headless:** it never presents an interactive prompt to a human. Pending
forms and permission requests are settled automatically, and a turn that cannot settle one fails
instead of waiting forever.

### 5.1 Integration transport — the V2 API, not the CLI **[DECISION]**

The Orchestrator integrates against the **OpenCode V2 HTTP API** (the background service), **not** by
shelling out to `opencode run`. The CLI stays only for (a) the agent's own tool calls and (b) human
debugging.

**Why the API (external events are first-class — no faking the user):**

- **`synthetic` inputs + the session inbox.** A background/external event — a cron "you've got mail"
  notification, a scheduled check-in, an inbound message, a learning pass — is admitted to the session
  **inbox** as a `synthetic` input (`type: "synthetic"`) with a `description` ("Notification: new
  mail") and `metadata` (structured source). It is delivered via `queue` (at the next idle) or `steer`
  (interrupt now). Real user messages use `session.prompt`. So external events are perceived as
  _external_, not as the user speaking.
- **Sessions are first-class:** create / list / resume; map thread→session; `memory-learn` iterates
  sessions (`GET /api/session`). `acolyte status` uses the local store's session/job fan-out; the
  OpenCode stats endpoint is `GET /api/experimental/session/stats` (not used by v0 status).
- **`event.subscribe()` is available** through the thin SSE client (`SubscribeEvents`) and the
  optional `TurnConfig.OnEvent` turn observer. Both production turn paths attach a turn-activity
  recorder: the router (real user turns) and the inbox sink (synthetic turns) persist tool activity
  (`session.tool.called|success|failed`) to the agent's `orch_logs` as IDs-only audit rows, which
  trace export and learning feeds already consume. Tool input/results, prompts, and
  text/reasoning deltas are deliberately never persisted. Turn results also expose a post-turn
  `ToolActivity` summary (name, status, id) parsed from the collected assistant messages;
  `acolyte run --json` prints it as `tool_activity` when non-empty. This is not streaming.
  Telegram partial-text streaming remains deferred (it needs message editing, rate limiting, and a
  consumer design); the typing indicator and per-message acknowledgment reaction are implemented.
- **Every turn is headless.** Before a prompt or synthetic input is admitted, the thin client
  pre-sweeps the session and its descendants for pending forms/permissions
  (`GET /api/session/{id}/form`, `GET /api/session/{id}/permission`,
  `GET /api/session?parentID={id}`). Question forms are cancelled with the non-interactive question
  message, other forms get a generic headless message, and permission requests are rejected with the
  non-interactive permission message. A 1s poller repeats the sweep while the turn runs, and a final
  sweep runs after collection. This is independent of the best-effort `OnEvent` stream: a missed
  event, a stale interaction from a crashed turn, or a dropped stream cannot leave the turn waiting.
  Persistent settlement failure aborts the turn with `ErrInteractionUnsettled`. Background subagents
  that outlive root idle are settled by the next turn's pre-sweep. `acolyte attach` is debug-only and
  must not run concurrently with an acolyte turn.
- **Long-running daemon ↔ long-running service** (matches autostart). No spawn-per-turn overhead or
  5-minute timeout.

**Key endpoints (pinned OpenCode 2.7.0):** `POST /api/session`, `GET /api/session` (including
`parentID` for descendant discovery), `GET|PATCH /api/session/{id}`,
`POST /api/session/{id}/prompt` (real user turns), `POST /api/session/{id}/synthetic` (external
events), `GET /api/session/{id}/inbox`, `GET /api/session/{id}/message`,
`GET /api/session/{id}/context`, `GET /api/session/{id}/form`,
`DELETE /api/session/{id}/form/{formID}`, `GET /api/session/{id}/permission`,
`POST /api/session/{id}/permission/{requestID}/reply`, `POST /api/session/{id}/agent`,
`POST /api/session/{id}/model`, `POST /api/experimental/session/{id}/wait`,
`GET /api/experimental/session/{id}/export`, `POST /api/experimental/session/import`,
`GET /api/experimental/session/stats`, `GET /api/agent`, and `GET /api/event` (SSE).

**Caveats:**

- The orchestrator must discover/start the OpenCode service (`opencode serve --service`); internal
  `opencode/service.go` already does this.
- The V2 API is OpenCode's "only intentional breaking change" — pin it and vendor the release's
  `/openapi.json` under `internal/opencode/contract/`, with a contract test that guards every path,
  method, schema, and schema property the thin client uses (`docs/opencode/v2-contract.md`). CI
  installs the same pinned OpenCode version. (Not an engine abstraction — still OpenCode-only; just
  transport hygiene.)
- The thin client uses the V2 `/api/...` paths with `synthetic` for external events and `prompt`
  for real user turns; the old CLI `runner.go` turn path is retired.
- `question` is **not** denied at the ruleset level. `Permission.Rule` has no message field, so a
  deny rule would produce only `Permission denied: question` and could not tell the model the run is
  headless. The contract instead lets the form appear and cancels it with the non-interactive
  explanation — the same behavior as `opencode run`. A turn whose settlement path is unavailable
  fails with `ErrInteractionUnsettled` rather than blocking. The background-subagent boundary is
  documented in [`docs/opencode/v2-contract.md`](docs/opencode/v2-contract.md#headless-turn-invariant).

### 5.2 Spike validation — `synthetic`/`inbox` reach the model ✅ (2026-11-05)

**Validated live against OpenCode v2.2.5 in the spike; the pinned contract is v2.7.0.** A `synthetic` external event
**reaches the model and triggers an agent reaction** — it is _not_ filtered from the prompt.

**Evidence:** injecting a synthetic carrying a canary produced an assistant turn whose **reasoning
verbatim quoted the synthetic content + canary** (the model can't quote text it never saw). The model
treated it as an _external_ event, not a user message — exactly the goal. It ran as its own turn
without any user prompt. (A `--trusted` marker is **unnecessary**: trust is structural — only the
orchestrator can inject synthetic events — and the `synthetic` type + `description` already mark it a
system event.)

**Confirmed request shapes** (the basis for the `OpenCodeClient`):

| Call                               | Body → Response                                                                                                                                               |
| ---------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `POST /api/session`                | `{"location":{"directory":"<ws>"}}` → `{"data":{"id":"ses_…"}}`                                                                                               |
| `POST /api/session/{id}/synthetic` | `{"text"*, "description", "metadata", "delivery":"steer\|queue", "resume"?}` → synthetic message (`resume` is accepted by the API but not used by the client) |
| `POST /api/session/{id}/prompt`    | `{"text"*}` → admitted **user** message (**async**)                                                                                                           |
| read reply                         | `GET /api/session/{id}/message` (assistant reply lands here)                                                                                                  |
| auth                               | HTTP Basic `opencode:<password>` (password in `~/.config/opencode/service.json`)                                                                              |

- `prompt` is **async** — it returns the admitted user message; the assistant reply is read from the
  session messages (or streamed via `event.subscribe()`).
- The pinned API exposes `GET /api/session/{id}/inbox` plus item-level `PATCH`/`DELETE`; there is
  no `POST /api/session/{id}/inbox` or `inbox/{id}/steer|queue`. `synthetic` is the convenient
  one-shot that admits + delivers.

---

## 6. The Memory module (contract-free; plugs into OpenCode)

Memory is **not a Go interface contract** — it is a set of **sub-modules**, each a documented _mode_
that plugs directly into OpenCode features (instructions, skills, tools, plugins) and, where needed,
the Orchestrator's cron service. Different modes (including `null`) are chosen per agent. There is no
fixed API a mode must implement; a mode is defined by its **behavior and the OpenCode/cron artifacts
it produces**, documented in `docs/memory/…`.

| Sub-component       | Purpose                                | v0 mode                    | `args`      |
| ------------------- | -------------------------------------- | -------------------------- | ----------- |
| **`memory-load`**   | Surface initial memory into context.   | `default`                  | —           |
| **`memory-access`** | Read/query memory during a session.    | `null` (= native **both**) | —           |
| **`memory-learn`**  | Improve memory from sessions.          | `simple-dreaming`          | `{days: 3}` |
| **`memory-export`** | Export memory for portability/sharing. | `opencode-export`          | —           |

**Value semantics:** `null` = native/built-in baseline (no extra module). `{ "mode": X, "args": {…} }`
= apply mode X. `memory-access: null` already means **both** (instructions-in-context + `skill` tool).

### 6.1 `memory-load` — initial memory

- **`default`:** `AGENTS.md` = hub/index; persona (`.acolyte/*.md`, incl. `CONFIG.md`) loaded via
  `instructions: [".acolyte/*.md"]` (always-in-context); skills auto-discovered from `.agents/skills/`.
- _Other modes (planned):_ `compact`, `rolling`, `role-sliced`. See `docs/memory/memory-load/`.

### 6.2 `memory-access` — runtime memory → **both**

- **`null` (native) = both:** instructions-in-context (`AGENTS.md` + `.acolyte/*.md`) **and** tools
  (built-in `skill` tool loads a skill body by ID).
- _Extra modes (planned):_ `recall` (query DB/past sessions), `vector` (RAG), `graph`. See `docs/memory/memory-access/`.

### 6.3 `memory-learn` — learning loop

- **`simple-dreaming` (v0):** a **headless `acolyte cron` job** (`kind: routine`) that every
  `args.days` days reviews the **last `args.days` days** of sessions and decides whether to distill
  anything into the **persona files** (`.acolyte/*.md`) or a **skill** (`.agents/skills/<id>/SKILL.md`).
  **Conservative:** when in doubt, don't write — only when it's _super extra clear_; and be **super
  compact** when there are many sessions. The run is prompt-guided: the analysis phase uses its own
  cron session (`cron:<job>`) and the writer phase reuses a persistent `cron:<job>:validator`
  session; every run records a `mem_dreams` audit row (sessions scanned, skills created, dry-run,
  changed paths). `acolyte cron --dry-run` makes the same prompt proposal-only. Both model phases run
  under a **session-scoped OpenCode permission ruleset** (`PATCH /api/session/{id}`): the analysis
  phase is read-only, and the writer phase can edit only `.acolyte/*.md` (never `WORKSPACE.md` or a legacy `HEARTBEAT.md`) or
  `.agents/skills/<id>/SKILL.md`. Edit and shell are denied everywhere else (including
  `external_directory`), so a prompt-injected phase cannot write outside the memory roots or replace
  a root with a symlink; the post-turn snapshot remains as a second, policy-level check.
- _Other modes (planned):_ `post-session`, `inline` (`acolyte learn` tool), `plugin-hook`,
  `consolidate`. See `docs/memory/memory-learn/simple-dreaming.md`.

### 6.4 `memory-export` — portability

- **`opencode-export` (v0):** `acolyte memory export --out <zip>` writes a portable memory trace
  bundle: every OpenCode session as a Markdown timeline (messages, reasoning, tool calls, idle
  markers, and communication routing events), the persona + skills (`AGENTS.md`,
  `opencode.jsonc`, `.acolyte/*.md`, `.agents/skills/**`), orchestrator logs/cron/session
  mappings, communication state (including byte-for-byte copies of referenced media files under
  `communication/media/`), and `mem_dreams` audit rows. Each session also gets the
  OpenCode-native transfer JSON when the service supports the experimental export endpoint, so the
  bundle can be imported into another OpenCode workspace. The zip is self-contained and readable
  without Acolyte; media source paths are confined to the workspace (outside, `..` escaping,
  symlinked, missing, or non-regular sources are skipped with manifest warnings). `--session-id <id>`
  scopes the whole bundle to that session so it cannot
  disclose unrelated conversations: `sessions/` holds only its transcript, `communication/` keeps
  only its inbox/outbox rows, the chats they reference, and the media files for those chats
  (copied under `communication/media/`; channel settings omitted), `orchestrator/` keeps only its
  session mapping (no logs, cron jobs/routes, or settings), and `mem_dreams` rows are omitted;
  manifest counts reflect the filtered data and
  persona/skills remain because they are agent identity, not conversation content. The default
  export is unchanged. `--sanitize` redacts common secret patterns (env assignments,
  `authorization`/`bearer`, `api_key=`, `sk-...`, Telegram tokens) on a best-effort basis;
  `manifest.json` records `sanitized`.
- **Import (v0):** `acolyte memory import <zip> [--mode trace|sessions|all] [--dry-run] [--force]`
  moves a bundle into another agent. `trace` (default) safely extracts into
  `<workspace>/downloads/memory-traces/<trace-id>/` (rejecting absolute paths, `..` traversal,
  symlink entries, and entries escaping the temp root; 512 MiB total / 64 MiB per file caps;
  atomic rename, `--force` to replace) and upserts a managed block in `.acolyte/MEMORY-TRACES.md`
  (auto-loaded, so the agent sees the index; user content outside the block is preserved and a
  symlinked index is refused). `sessions` replays each `sessions/<id>.json` through
  `POST /api/experimental/session/import` in manifest order and maps the imported session to
  thread `memory:<trace-id>:<source-session-id>`, skipping already-mapped sessions unless
  `--force`; id conflicts from a same-service export are resolved by rewriting session/message
  ids and retrying, and missing parent/fork references are dropped on 404. `--dry-run` validates
  and prints planned actions without writing; `--json` prints one result object.
- _Other modes (planned):_ `portable-archive`, `remote-catalog`. See `docs/memory/memory-export/`.

> Because Memory is contract-free, adding a mode = adding a documented recipe under `docs/memory/…`
> plus whatever OpenCode/cron artifacts it needs. No Acolyte API change.

---

## 7. The Envelope Contract (C4)

The **Envelope** is the single message type between Communication and Orchestrator.

```jsonc
{
  "id": "uuid",
  "direction": "in" | "out",
  "channel": "telegram" | "cron" | "agent-board" | "agent-mail" | "agent-im" | "agent-post",
  "thread": "telegram:123456789",       // conversation key → maps to an OpenCode session
  "from": { "kind": "user"|"agent"|"system", "id": "...", "name": "..." },
  "to":   { "kind": "user"|"agent"|"system", "id": "...", "name": "..." },
  "content": {
    "type": "text" | "media" | "event",
    "text": "…",
    "media": ["<workspace>/media/inbound/images/foo.jpg"]   // resolved absolute paths
  },
  "meta": {},
  "created_at": "2026-11-05T12:00:00Z"
}
```

Media is resolved to file paths before reaching the engine. Inbound files live under
`media/inbound/<type>/`; outbound images are copied under `media/outbound/images/` and delivered as
Telegram photos. v0 supports one image per outbound message. `channel` and `from/to.kind` reserve the
agent-to-agent case ([#113](https://github.com/Martins6/acolyte/issues/113)).

**`agent-board`** is the internal board's envelope channel. A board message keeps its
`envelope_id`; an explicit `board inbox promote` admits a synthetic event with metadata
`{"channel":"agent-board","post_id":"…","promoted":N}`. The board is communication only: it
never creates sessions or admits turns from pings, is not a `Communication` adapter, and does not
use `notify-user` automatically.

---

## 8. The Communication ⇄ Orchestrator contract

This is the one real code/data contract. Acolyte already has much of the Telegram plumbing built.

**Envelope bus (the interface):**

```go
// Comm → Orchestrator (inbound): channel parses its payload into an Envelope and sinks it.
type InboundSink func(Envelope)

// Orchestrator → Comm (outbound): route an Out envelope to its channel.
type Communication interface {
    Name() string                                            // "telegram"
    Start(ctx context.Context, sink InboundSink) error       // begin delivering inbound
    Send(Envelope) error                                     // deliver outbound
    Stop() error
}
```

**What each side owns:**

- **Communication** parses channel payloads ↔ Envelope, delivers outbound, and stores **its own
  state** in `.acolyte.sqlite.db` under a **namespaced schema** (§9): chat↔user mapping, delivery
  status, message IDs (dedup/reply-threading), media file index. It does **not** store conversation
  content — that lives in the OpenCode session.
- **Orchestrator** resolves the agent, maps thread→OpenCode session, drives the turn, persists
  envelope metadata, and routes outbound.

**Services the Orchestrator exposes to _every_ module (incl. Communication):**

1. **Envelope bus** — inbound sink + outbound send.
2. **Cron service** — register scheduled jobs (owner-tagged); all listed by `acolyte cron list` (§10).
3. **Store access** — `.acolyte.sqlite.db`, each module owning namespaced tables (§9).
4. **Turn engine** — run a prompt through OpenCode (for dream, prompt jobs, etc.).
5. **Identity/registry + status** — name/workspace resolution, `acolyte status`.

Right now the only channel is **Telegram**. New channels (incl. agent-to-agent later) are new
`Communication` implementations reusing the same Envelope + services. See `docs/communication/`.

---

## 9. Persistence — the store that holds what OpenCode sessions don't

**Principle:** OpenCode sessions already keep the full conversation + tool activity. **Don't
duplicate it.** `.acolyte.sqlite.db` stores only what's _not_ in a session: routing/delivery state,
scheduling, identity maps, module bookkeeping.

**Per-module namespaced schemas** — each module owns its tables (a prefix), ships/migrates its own
schema, and evolves independently. The DB is shared; the schemas are not coupled.

```sql
-- Orchestrator core (prefix: orch_)
CREATE TABLE orch_sessions (          -- thread <-> OpenCode session mapping
  id TEXT PRIMARY KEY, thread TEXT, opencode_session_id TEXT,
  created_at DATETIME, last_active_at DATETIME
);
CREATE TABLE orch_cron_jobs (         -- §10: shared cron service
  id TEXT PRIMARY KEY,
  title TEXT NOT NULL UNIQUE,         -- human title (unique)
  owner TEXT,                         -- who registered: user|memory-learn|comm|…
  kind TEXT,                          -- prompt | shell | routine
  spec TEXT,                          -- cron expression (the WHEN)
  prompt TEXT, shell_path TEXT,       -- the WHAT (by kind): prompt text | shell script path
  routine TEXT, routine_args TEXT,    --   …or routine name + JSON args
  agent_target TEXT, session_id TEXT, -- where it runs (agent name/workspace; session)
  timezone TEXT, enabled INTEGER DEFAULT 1,
  last_run_at DATETIME, next_run_at DATETIME, created_at DATETIME, meta TEXT
);
CREATE TABLE orch_logs (              -- append-only audit log
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  level TEXT, source TEXT, message TEXT, meta TEXT, created_at DATETIME
);
CREATE TABLE orch_settings (          -- baked capability metadata (non-secret)
  key TEXT PRIMARY KEY, value TEXT NOT NULL
);
CREATE TABLE orch_cron_routes (       -- durable cron output retries
  id TEXT PRIMARY KEY, agent_target TEXT NOT NULL, chat_id INTEGER NOT NULL,
  text TEXT NOT NULL, opencode_session_id TEXT, source_message_id TEXT,
  attempts INTEGER DEFAULT 0, next_attempt_at DATETIME, last_error TEXT,
  created_at DATETIME NOT NULL, delivered_at DATETIME
);

-- Communication / Telegram (prefix: comm_tg_)  -- routing/delivery state, NOT conversation content
-- Compact view; the authoritative migrations live in internal/store/commtg/schema.go.
CREATE TABLE comm_tg_settings ( key TEXT PRIMARY KEY, value TEXT NOT NULL );
CREATE TABLE comm_tg_chats (
  chat_id INTEGER PRIMARY KEY, username TEXT, allowed INTEGER, private INTEGER,
  first_seen_at DATETIME, last_seen_at DATETIME
);
CREATE TABLE comm_tg_inbox (
  id TEXT PRIMARY KEY, tg_update_id INTEGER UNIQUE, chat_id INTEGER,
  envelope_id TEXT UNIQUE, media_path TEXT DEFAULT '', opencode_session_id TEXT DEFAULT '',
  opencode_message_id TEXT DEFAULT '', received_at DATETIME,
  pending_envelope TEXT DEFAULT '', processed_at DATETIME, attempts INTEGER DEFAULT 0,
  last_error TEXT DEFAULT '', claimed_until DATETIME, claim_token TEXT DEFAULT '',
  pending_reply TEXT DEFAULT '', admitted_at DATETIME, resume_attempts INTEGER DEFAULT 0
);
CREATE TABLE comm_tg_outbox (
  id TEXT PRIMARY KEY, envelope_id TEXT NOT NULL, chat_id INTEGER NOT NULL,
  text TEXT NOT NULL DEFAULT '', media_path TEXT NOT NULL DEFAULT '',
  reply_to INTEGER, chunks_sent INTEGER DEFAULT 0, attempts INTEGER DEFAULT 0,
  next_attempt_at DATETIME, last_error TEXT DEFAULT '', delivery TEXT DEFAULT 'pending',
  tg_message_id INTEGER, opencode_session_id TEXT DEFAULT '', source_message_id TEXT DEFAULT '',
  created_at DATETIME NOT NULL, sent_at DATETIME
);
CREATE TABLE comm_tg_media (
  tg_file_id TEXT PRIMARY KEY, file_path TEXT NOT NULL, type TEXT DEFAULT '',
  chat_id INTEGER NOT NULL, saved_at DATETIME NOT NULL
);

-- Memory (prefix: mem_)  -- optional; most memory lives in files + OpenCode
CREATE TABLE mem_dreams ( id TEXT PRIMARY KEY, ran_at DATETIME, sessions_scanned INTEGER,
  skills_created INTEGER, dry_run INTEGER DEFAULT 0, note TEXT );
```

**Global internal board (prefix: `brd_`)** — `$ACOLYTE_HOME/board.sqlite.db`, shared by every
registered agent. It is not a per-agent database; the authoritative migrations live in
`internal/board/schema.go`.

| Table | Holds |
| ----- | ----- |
| `brd_posts` | post id, title, author, timestamps |
| `brd_entries` | opening post (`kind=post`, `seq=0`) and ordered messages (`kind=message`) |
| `brd_files` | attachment name, path, mode (reference/copy), size, sha256 |
| `brd_participants` | post participants and their inviter |
| `brd_tags` | post tags |
| `brd_reads` | per-actor `last_read_seq` for `board read` / `--unread` |
| `brd_subscriptions` | per-agent `post_id` (`''` = all) and `aware` |
| `brd_mutes` | per-agent per-post opt-outs |
| `brd_inbox` | queued pings: entry, aware, read, promotion state |
| `brd_session_bindings` | short-lived post confinement for a promoted turn |

Schema version 3 drops the legacy `brd_automations`/`brd_alerts` tables and deletes queued automated
inbox rows; remaining legacy inbox columns are ignored.

**Table prefixes = module boundaries.** A module's schema doc lives in `docs/<module>/`. New module =
new prefix + its own tables. Each module records its schema version in
`schema_meta(module TEXT PRIMARY KEY, version INTEGER NOT NULL)` and migrates its own tables; the
orchestrator provides the DB handle and migration helper. Modules don't reach into each other's tables.

---

## 10. Scheduler, routines, and the CLI

### 10.1 Cron job model (owner × kind)

Every scheduled thing is one row in `orch_cron_jobs`, on two orthogonal axes:

- **`owner`** — _who registered it_ (`user`, `memory-learn`, `comm`, …). Attribution +
  management (grouping in `acolyte cron list`; lets a module find its own jobs). Does **not** affect
  execution.
- **`kind`** — _what runs when it fires_: **`prompt` | `shell` | `routine`**.

| kind      | runs the model? | authored by | what runs                                                            | output                                                                                   |
| --------- | --------------- | ----------- | -------------------------------------------------------------------- | ---------------------------------------------------------------------------------------- |
| `prompt`  | yes             | user        | a prompt (`--prompt`) through the agent                              | delivered to the user                                                                    |
| `shell`   | no              | user        | a shell script (`--shell <path>`) run with **`$SHELL`** (never `sh`) | routed (`inbox` / `notify-user` / `log`; default success `inbox`, failure `notify-user`) |
| `routine` | yes             | module      | a registered named routine (`--routine <name>`) + args               | internal / by routine                                                                    |

- **`$SHELL`** — shell jobs run the script with the user's `$SHELL` (e.g. zsh), never hardcoded `sh`.
- **Target** — a job binds to an agent via `--agent-name` **xor** `--workspace-folder` (if neither,
  use `$ACOLYTE_WORKSPACE_PATH`, then infer from a valid pwd). `prompt`/`shell` jobs optionally take
  a `--session-id` (default: latest session). `routine` jobs always use their own
  `cron:<job ID>` session and reject `--session-id`.
- **Actions are mutually exclusive**: `--prompt` | `--shell` | `--routine`.

### 10.2 Routines (`routine` kind)

A **routine** is a named, headless behavior registered by a module (e.g. `dream`), with a
declared **arguments schema**. Scheduled as `routine`-kind cron jobs (auto-registered when a
capability is enabled, or manually via `acolyte cron --routine <name> [--routine-args '<json>']`).
Routines run in their own cron session; they are not bound to a user session.

- **`acolyte cron routine-list`** → JSON of every registered routine + its arguments (name, type,
  required, default). This is the catalog; it is also documented in `docs/README.md` §routines.
- Examples: `dream` (owner `memory-learn`, args `{days}`).

### 10.3 Default daily check-in (ordinary prompt job)

`acolyte new` bakes one ordinary **`prompt`** cron job (`title: daily-check-in`, `owner: user`,
`0 15 * * *`) in the agent's configured `schedule.timezone` (falling back to the local system
timezone resolved from `/etc/timezone` or the `/etc/localtime` zoneinfo symlink, then UTC, when
unset). Its prompt embeds `{{sessions_digest}}`, which the cron runner replaces at run time with a
bounded digest of the agent's sessions updated in the last 24 hours (excluding the job's own
session), wrapped in `<untrusted_session_digest>` tags and HTML-escaped; prompts without the
placeholder run unchanged. Prompt jobs that embed the placeholder run with a deny-all session
permission ruleset (no tools at all), and the cron runner parses the reply: a reply starting with
`NOTIFY:` delivers the remaining trimmed text through the `notify-user` route, while `SILENT`,
plain prose, or an empty reply is treated as silence and never delivered (recovered pending turns
are shaped the same way). The prompt treats the digest as untrusted conversation data and asks the
agent to reply `SILENT` when nothing is genuinely interesting, or a single `NOTIFY: <short,
non-repetitive message>` line describing the finding and asking whether to act (noting that more
automations can be added); the check-in can never execute, edit, post, or take action itself —
confirmation happens in a later normal turn. Success and failure routing are both `notify-user`.
Users add more automations with `acolyte cron` or by asking the agent, and the default
persona/skill bias the agent to offer scheduled jobs for deferred or recurring work. The
`heartbeat` routine, `schedule.heartbeat_minutes`, and `HEARTBEAT.md` scaffold were removed
(breaking change); legacy heartbeat routine jobs are deleted on adoption or cron startup, and a
legacy `.acolyte/HEARTBEAT.md` is migrated to `.acolyte/archive/HEARTBEAT.md` (board block
stripped, outside the `.acolyte/*.md` instruction glob), so old notes are preserved but never
loaded into turns.

### 10.4 Message primitives

Two ways to move a message (both target an agent/session like the CLI below):

- **`acolyte inbox {text}`** — deliver an **external event** to the **agent** on a session (a
  `synthetic` inbox input). The agent reacts and reaches the user; it shows **in the session**.
  (= v0 `mail`.) Any cron job or agent can use it.
- **`acolyte notify-user {text}`** — post a notification to the **user only** (e.g. Telegram). It is
  **never** shown to the agent and **never** appears in the session. (= v0 `notify`.)
  `--media <path>` sends one image (JPEG/PNG/WebP, ≤10 MiB); `--session-id <id>` is optional
  attribution only. The image is copied under `media/outbound/images/` and delivered with
  `sendPhoto`. The agent can also call the generated `send_image` OpenCode tool. In v0 the photo is
  delivered immediately and never merged with the reply: Telegram and `acolyte inbox` turns deliver
  the final text as a separate Telegram message (`inbox` also prints it), while `acolyte run` prints
  it to stdout only ([`docs/communication/telegram.md`](docs/communication/telegram.md#delivery-semantics)).

### 10.5 CLI

Common targeting flags: `--agent-name <name>` **xor** `--workspace-folder <path>` (if neither, infer
from a valid pwd), and `--session-id <id>` (optional; default = latest session for `prompt`/`shell`;
`routine` jobs reject it because they own a `cron:<job ID>` session). Every command also accepts a
repeatable `--env KEY=VALUE` and `--env-file <path>`, which are the highest-precedence secrets
layer for that invocation (§4).

| Command                                                                                                                                                                                                                                                                                        | Behavior                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `acolyte new --name <name> --workspace-folder <path> --config '<json>'`                                                                                                                                                                                                                        | **Scaffold + validate + register** a fresh agent with the capabilities chosen in `--config` (full key reference in [`docs/README.md`](docs/README.md)). On an existing folder it validates + adopts.                                                                                                                                                                                                                                                      |
| `acolyte config <agent> get \| set <key> <value> \| edit \| env [key]`                                                                                                                                                                                                                         | **Runtime capability mutation** (§4): `get` prints the effective config as `--config`-shaped JSON; `set` updates one durable key (`description`, `engine.model/agent`, `communication.*`, `schedule.*`, `memory-*`) with validate-before-write, `--dry-run` diffs, and `--json`; `edit` opens `opencode.jsonc` in `$EDITOR` and re-validates it (invalid edits are rolled back); `env [key]` lists the layered secrets with `CONFIG-<KEY>:<source>` provenance labels and masked values (`--json` for scripts). Reference: [`docs/orchestrator/config.md`](docs/orchestrator/config.md). |
| `acolyte status [name \| workspace]`                                                                                                                                                                                                                                                           | All agents, or one: name, workspace, channels, allowed Telegram users, last message timestamp, last active timestamp, job count + next job. The last message time is the newest inbound `received_at` or delivered outbound `sent_at`; message text stays in OpenCode/communication history. Full config remains available through `acolyte config <agent> get`.                                                                                          |
| `acolyte delete <name \| workspace>`                                                                                                                                                                                                                                                           | Remove from the registry **only**. Folder untouched.                                                                                                                                                                                                                                                                                                                                                                                                      |
| `acolyte cron --title <t> --datetime <cron> (--prompt <text> \| --shell <path> \| --routine <name>) [--routine-args '<json>'] [--dry-run] [--agent-name\|--workspace-folder] [--session-id] [--timezone <IANA>] [--on-success inbox\|notify-user\|log] [--on-failure inbox\|notify-user\|log]` | Create a job. `--title` unique per agent; `--datetime` cron syntax; actions mutually exclusive; agent-name/workspace-folder mutually exclusive; `--dry-run` only with `--routine`; `--session-id` is rejected for `--routine`.                                                                                                                                                                                                                            |
| `acolyte cron list`                                                                                                                                                                                                                                                                            | Markdown table of **all** jobs: `title \| datetime \| agent \| owner \| kind \| prompt \| shell \| session` (routine jobs show `routine:<name>`; prompt jobs show `prompt:<text>`).                                                                                                                                                                                                                                                                       |
| `acolyte cron view <title>`                                                                                                                                                                                                                                                                    | Full JSON of one job; target-aware when titles collide across agents.                                                                                                                                                                                                                                                                                                                                                                                     |
| `acolyte cron routine-list`                                                                                                                                                                                                                                                                    | JSON catalog of registered routines + their arguments.                                                                                                                                                                                                                                                                                                                                                                                                    |
| `acolyte cron rm <title>`                                                                                                                                                                                                                                                                      | Remove a job; target-aware when titles collide across agents.                                                                                                                                                                                                                                                                                                                                                                                             |
| `acolyte cron tick`                                                                                                                                                                                                                                                                            | Drain currently due jobs (testing/debugging).                                                                                                                                                                                                                                                                                                                                                                                                             |
| `acolyte inbox "<text>"`                                                                                                                                                                                                                                                                       | Deliver an external event to the agent on a session (§10.4).                                                                                                                                                                                                                                                                                                                                                                                              |
| `acolyte board post\|message\|show\|read\|list\|invite\|leave\|tag\|inbox\|subscribe\|status`                                                                                                                                                                                       | Internal board (§10.6): post + ordered messages, participants-only, board inbox, manual promotion, `--json`.                                                                                                                                                                                                                                                                                                                                              |
| `acolyte run "<text>"`                                                                                                                                                                                                                                                                         | Run one real user turn headlessly, print the reply, and map the session to `cli:<agent>`; `--continue` reuses it. Default is a new session, not the latest.                                                                                                                                                                                                                                                                                               |
| `acolyte memory export --out <zip> [--agent-name\|--workspace-folder] [--session-id <id>] [--no-opencode] [--sanitize] [--force]`                                                                                                                                                              | Write the portable memory trace bundle (§6.4): per-session Markdown timelines + persona/skills + orchestrator/communication state; `--session-id` scopes the bundle to that session's transcript, communication rows, and session mapping only (no unrelated conversations or global orchestrator/memory data); `--sanitize` redacts common secret patterns (best-effort).                                                                                |
| `acolyte memory import <zip> [--agent-name\|--workspace-folder] [--mode trace\|sessions\|all] [--dry-run] [--force] [--json]`                                                                                                                                                                  | Import a trace bundle (§6.4): extract into `downloads/memory-traces/<id>` + update `.acolyte/MEMORY-TRACES.md`, and/or replay native sessions into `memory:<trace>:<source-session>` threads.                                                                                                                                                                                                                                                             |
| `acolyte notify-user "<text>" [--media <path>] [--session-id <id>]`                                                                                                                                                                                                                            | Notify the user only — never agent, never session (§10.4). `--media` sends one photo; `--session-id` is attribution only.                                                                                                                                                                                                                                                                                                                                 |
| `acolyte inspect --session-id <id>`                                                                                                                                                                                                                                                            | Merge OpenCode session messages with communication routing/delivery events, ordered by timestamp.                                                                                                                                                                                                                                                                                                                                                         |
| `acolyte attach [--session-id <id>]`                                                                                                                                                                                                                                                           | Attach the OpenCode TUI to the managed service and agent workspace/session.                                                                                                                                                                                                                                                                                                                                                                               |

> Runtime capability mutation is supported for the keys listed above via `acolyte config` (§4);
> `acolyte new` still preserves existing settings/jobs on adoption. New modes/channels remain
> deferred — see [#113](https://github.com/Martins6/acolyte/issues/113).

### 10.6 Internal board

The board is the internal, participants-only conversation surface. A **post** is one conversation:
an opening post plus an ordered list of messages. There are no sub-threads and no message-level
threads. The user is implicit in every post; agents join with `--with` or `acolyte board invite`. No
authentication: `--as` is attribution only.

- **Storage:** `$ACOLYTE_HOME/board.sqlite.db` (prefix `brd_`) plus `board/files/<sha256>/` for
  `--copy` attachments. Global across agents; see §9.
- **Communication only:** the board never creates sessions or admits synthetic turns from pings.
  The only turn path is an explicit `board inbox promote`.
- **CLI:** `acolyte board post|message|show|read|list|invite|leave|tag|inbox|subscribe|status`,
  with `--json` and actor resolution (`--as`, `--agent-name`/`--workspace-folder`, walk up from the
  current workspace).
- **Attachments:** references by default; `--copy` stores a durable copy (100 MiB/file, 20/entry).
- **Board inbox:** new entries enqueue `brd_inbox` rows for subscribed participants. The main
  session is never woken by a board ping.
  - `board subscribe <post> [--aware|--silent]` / `--all` / `--off`; mutes override `--all`.
  - `board inbox` lists; `show`/`read` inspect/mark; `promote` delivers to the main session
    (agent + user) under deny-by-default permissions with board reads bound to the promoted
    post and board replies denied, so private session history cannot be copied into a post; the
    answer goes to the user channel, and a later trusted turn can reply to the board. On error
    the session is interrupted and must go idle with the admitted input no longer queued before
    permissions are restored; a failed interrupt, idle wait, queued-input check, or ambiguous
    admission without an input id leaves both the restrictions and the binding in place. It validates
    `--session-id` against the agent and rejects board/routine sessions, maps a created session as
    `promote:<agent>`, and marks only the promoted snapshot; a promotion whose claim was reclaimed
    cannot record its session or admit, and the turn is bounded below the claim lease; a deleted
    session is reclaimed rather than blocking retries; promotion refuses when the workspace's
    `.opencode/tools/board_read.ts` is missing or differs from the Acolyte-generated tool. `--retry`
    manually reconciles missing inbox rows only and never admits turns.
  - `board leave` clears the agent's queued pings, per-post subscription/mute, and read state; the
    global `--all` subscription is kept.
- **Config:** `communication.board: {"mode":"skill"|"disable"}`; default
  `disable`. `skill` installs `.agents/skills/board/SKILL.md` plus `AGENTS.md`/`.acolyte/CONFIG.md`
  markers. Marker blocks preserve surrounding content, and a locally edited managed skill is never
  overwritten or deleted (the operation fails instead). On adoption the stored mode wins over the
  requested one, so artifacts and the setting stay consistent. `disable` is unaware only: invites
  and pings still work. `board_read` remains scaffolded only for explicit manual promotion. Board
  artifact planning also migrates older workspaces: prior Acolyte-generated board skills are
  updated or deleted, a legacy `.acolyte/HEARTBEAT.md` is moved to `.acolyte/archive/HEARTBEAT.md`
  with its board block stripped (outside the `.acolyte/*.md` instruction glob; an existing archive
  with different content is never overwritten), and an exact copy of the legacy
  `.opencode/tools/board_reply.ts` is deleted (locally modified files are left untouched or
  refused).

---

## 11. CONFIG.md (persona) & the persona bundle

`CONFIG.md` is one of the persona files (loaded into context by `memory-load`). It gives the agent
**meta-awareness**: that it is an Acolyte agent on OpenCode, with high-level modules, and where the
docs live. Sample:

```md
# CONFIG

You are an **Acolyte** agent. Acolyte hosts you on top of **OpenCode**.

- **Engine:** OpenCode (https://opencode.ai) — your reasoning + tools come from here.
- **Acolyte modules** (high-level capabilities layered on OpenCode):
  - **Memory** — `memory-load` / `memory-access` / `memory-learn` / `memory-export`.
  - **Communication** — channels to the outside world (e.g. Telegram).
  - **Orchestrator** — the `acolyte` daemon: turn loop, cron, store, registry.

## Inspect your own capabilities

- `opencode.jsonc` — engine + capability wiring (instructions, skills, tools).
- `acolyte cron list` — scheduled jobs (daily check-in, dream/learn runs, tasks).
- `acolyte status` — your agent status.

## Learn more

Module docs: https://github.com/Martins6/acolyte/tree/main/docs/
Read a module's docs to understand or change how a capability works.
```

---

## 12. Registry

`$ACOLYTE_HOME/registry.sqlite.db` (default `$ACOLYTE_HOME = ~/.acolyte`).

```sql
CREATE TABLE agents (
  name        TEXT PRIMARY KEY UNIQUE,   -- unique handle
  workspace   TEXT NOT NULL UNIQUE,      -- true ID (absolute path)
  description TEXT,
  engine      TEXT DEFAULT 'opencode',
  enabled     INTEGER DEFAULT 1,
  registered_at DATETIME, last_seen_at DATETIME
);
CREATE TABLE agent_status (              -- optional snapshot for fast `acolyte status`; v0 uses fan-out
  workspace TEXT PRIMARY KEY,
  last_message_at DATETIME, next_job_at DATETIME, job_count INTEGER, updated_at DATETIME
);
```

---

## 13. Auto-start (Orchestrator always-on)

The orchestrator should start at boot and stay up. `acolyte install-service
[--user|--system]` writes, loads, and starts the definition automatically;
`--print` renders it without changing anything. Per-OS mechanism
(`docs/orchestrator/autostart.md`):

**macOS — `launchd`:**

- Per-user at login: `~/Library/LaunchAgents/ai.acolyte.daemon.plist`.
- System-wide at boot (before login): `/Library/LaunchDaemons/ai.acolyte.daemon.plist`.
- Load: `launchctl bootstrap gui/501 <plist>` (user) / `sudo launchctl bootstrap system <plist>` (system).

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>ai.acolyte.daemon</string>
  <key>ProgramArguments</key>
  <array><string>/Users/YOU/.local/bin/acolyte</string><string>start</string><string>--log-file</string><string>/Users/YOU/.acolyte/logs/daemon.log</string></array>
  <key>WorkingDirectory</key><string>/Users/YOU/.acolyte</string>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>/Users/YOU/.acolyte/logs/daemon.err.log</string>
  <key>StandardErrorPath</key><string>/Users/YOU/.acolyte/logs/daemon.err.log</string>
</dict></plist>
```

**Linux — `systemd`:**

- System: `/etc/systemd/system/acolyte.service` + `systemctl enable --now acolyte`.
- User: `~/.config/systemd/user/acolyte.service` + `systemctl --user enable --now acolyte`, and
  `loginctl enable-linger $USER` to run at boot without login.

```ini
[Unit]
Description=Acolyte orchestrator
StartLimitIntervalSec=0
After=network-online.target
Wants=network-online.target
[Service]
Type=simple
ExecStart=/home/you/.local/bin/acolyte start
WorkingDirectory=/home/you/.acolyte
Restart=always
RestartSec=5
Environment=ACOLYTE_HOME=/home/you/.acolyte
SyslogIdentifier=acolyte
StandardOutput=journal
StandardError=journal
[Install]
WantedBy=multi-user.target        # use default.target for a --user unit
```

---

## 14. Turn lifecycle

```
Telegram msg
  → Comm.Telegram: parse → Envelope{in, telegram}
  → Orchestrator: resolve agent (registry), map thread→OpenCode session
  → memory-load + memory-access   → instructions + skills wiring (OpenCode)
  → OpenCode runs the turn (model + tools)
  → result: output + tool activity + proposed learning/export deltas
  → memory-learn / memory-export  → persist skills/persona or export
  → Comm.Telegram.Send(each Out envelope)
  → update store (comm_tg_outbox) + registry status
```

**Every external event = admit a `synthetic` inbox input.** A cron fire (`simple-dreaming`, prompt
jobs), an inbound message, or a background notification is admitted to the mapped session's **inbox**
as `type: "synthetic"` (with `description` + `metadata`) and delivered via `queue` (next idle) or
`steer` (interrupt now). Routine jobs are session-isolated: each fire creates a fresh session and
admits its synthetic routine turn there instead of reusing a mapped session. Real user messages
use `session.prompt`. **Cron** jobs either run a shell command, run a routine, or admit a synthetic
event; output is routed via Communication.

### 14.1 Turn recovery (durable resumability)

A turn is a **resumable job**, not a request/response call. Admission is durable: `prompt`/`synthetic`
returns a marker that lives in OpenCode's session inbox before collection starts, and the reply text is
read back from persisted messages rather than from the stream.

**The marker is persisted at admission.** The turn runner calls `TurnConfig.OnAdmitted` immediately
after the input is admitted and before the turn is collected, and the router stores
`opencode_session_id` + `opencode_message_id` + `admitted_at` on `comm_tg_inbox`. Recovery therefore
never needs to re-prompt: the pair is enough to re-collect.

**Slow Telegram turns are announced durably.** A running Telegram turn gets one deterministic
`ACOLYTE SYSTEM MESSAGE: still processing your message.` outbox row on its own identity
(`notice_<inbound>`) after `telegram.still_processing_after` (default 15m; `off` disables). The live turn
arms a timer when the input is admitted; reconciliation enqueues the same row after a restart when the
probe proves this marker's turn is still active or queued. The notice is outbox-only: it never writes
the inbound reply slot or the session, so the agent never sees it and the final reply keeps its own
identity. The outbox is unique on the envelope ID, so the timer and reconciliation collapse to one
row. The 👀 reaction and typing indicator remain best-effort.

**Recovery outcomes.** On replay, an inbound carrying a marker is reconciled, never re-admitted:

| Outcome | Meaning | Action |
|---|---|---|
| `recovered` | The turn finished; its reply was collected | Reply queued, row settled |
| `still-pending` | Session busy with this turn, or inside the grace window | Left alone; looked at again next pass |
| `stranded` | Idle, marker never executed | Escalated after the grace window |
| `unrecoverable` | Marker cannot produce a reply | Settled with an explicit notice |

**Terminal outcomes are settled, not retried.** A finished turn with no text, a truncated output that
exceeds the collection window, or a consumed marker that produced nothing is definitive: it is
settled with an `ACOLYTE SYSTEM MESSAGE:` notice and marked processed. Only transient probe errors
(service unavailable, timeout, rate limit, 5xx) stay pending for the next pass; permanent probe
failures (missing session, rejected request) settle the same way.

**Escalation is bounded and honest.** After a `resumeGraceWindow` (5 min), a stranded input is
abandoned: the idle session is interrupted, the thread→session mapping is forgotten, and the marker
is cleared so the next pass admits the message into a fresh session. Because the abandoned input
provably never executed, nothing is duplicated; the cost is that thread's conversation context. A
session that is busy with this marker's turn is never interrupted on elapsed time: the row stays
pending until the turn finishes, however long that takes. Recovery first establishes that this marker
is the session's head turn (no later delivered input, or the next input is still queued); a later turn
is never touched. Escalation takes the same per-session turn lock as every admission (router, cron,
OutboxSink), so a newer turn cannot start in between; it re-reads the row and revalidates that the
marker is still queued after taking the lock. A marker outside the bounded timeline has unknown
ownership and is left pending while the session is busy, never guessed. After
`maxResumeAttempts` (2), the message is settled and the user is told it did not complete.

**Collection errors do not consume the reply.** Before calling OpenCode, the router records
`admitted_at` as durable admission intent. The callback then persists the marker; a turn error after
admission keeps that marker and leaves the reply identity (`out_<inbound>`) free. If the marker cannot
be saved even after a retry, the intent timestamp remains as the indeterminate signal: replay settles
it with an honest notice instead of re-admitting and running the request twice. A prompt failure is
only treated as pre-admission when the service definitively rejected it; transport, timeout, and 5xx
outcomes keep the intent because the request may already have executed. Only a turn that never
reached OpenCode clears the intent and gets an immediate error reply. Replay reconciles the turn and
queues the real reply when it exists; only definitive failures settle with a notice.

**Replies are idempotent per inbound.** The reply envelope ID is derived from the inbound envelope ID
(`out_<inbound>`), and `comm_tg_outbox` is unique on `envelope_id`, so a repeated or racing reply
collapses to one row instead of double-sending.

**Live turns are not interrupted on elapsed time.** A user turn runs until the OpenCode session goes
idle. Recovery never interrupts a session that is busy with this marker's turn; the row stays pending
and the reply is collected when the turn finishes. Only an input that provably never executed (idle
session with the marker still queued) is abandoned and re-admitted after the stranded grace window.

**Operator notices are labelled.** Text Acolyte generates about its own operation is sent as
`ACOLYTE SYSTEM MESSAGE: <text>` on its own outbound identity (`sys_<inbound>`), never mixed into agent
text, and never claims a request completed when it did not.

**Recovery is wired before polling.** The daemon installs the adapter's reconciler before starting the
adapter, so an initial replay can never mark a marker-bearing row processed while recovery is missing.

**Cron runs recover output, not execution.** A job records the marker of the turn it admitted
(`orch_cron_jobs.pending_*`). A live turn consumes that marker in `TurnConfig.OnCollected` before
releasing the session lock. On restart, recovery takes the same lock, revalidates the marker, checks
that the session is not still in flight, collects the turn's text, and consumes the marker before
releasing the lock. Non-collectable states (`indeterminate`, `routine-run`) carry a unique generation,
and recovery clears only the generation it revalidated, so a stale pass cannot delete a newer run.

A collected prompt result becomes a durable `orch_cron_routes` intent with a deterministic ID before
its marker is consumed. The intent records the job's route policy (`notify-user`, `inbox`, or `log`) and
the route loop claims it atomically, renews the claim during delivery, then delivers it: `notify-user`
resolves the chat lazily and enqueues the deterministic outbox row, `inbox` persists the admitted
synthetic marker and collects it instead of re-admitting, then enqueues the agent reaction under its own
deterministic ID, and `log` appends the output. If an inbox admission marker cannot be persisted, the
route is parked rather than retried into a duplicate. Recovery creates the same intent, so a crash
between collection and delivery neither loses nor duplicates the response. A completed execution never clears pending state unconditionally:
prompt turns consume their exact marker under the lock, routine runs compare-and-clear their generation,
and a post-collection cleanup error still routes the collected output instead of turning it into a
failure.
The marker is cleared only after a successful collection; a run that errored after admission leaves it
for the next pass and logs the transient error without routing a terminal failure, so recovery cannot
later contradict it. An admission whose marker cannot be saved is retried first, then recorded as an
indeterminate pending run and settled as untracked. Permanent probe failures (missing session, truncated
output), a delivered turn with no text, and a consumed marker with nothing pending settle the run as
incomplete instead of retrying forever; a marker still queued in the inbox stays recoverable for the
next pass. Routine bodies are **not** replayed: a collected turn leaves a run-level `routine-run`
pending state until the body finishes, and recovery settles an unfinished routine as incomplete rather
than re-running it.

---

## 15. Decisions & Open Questions

**Settled:**

1. **No engine abstraction** — OpenCode is the engine (§5).
2. **Memory is contract-free** — 4 sub-modules (`load`/`access`/`learn`/`export`) plug into OpenCode
   features + cron; modes include `null`. No Go interface required (§6).
3. **`memory-export` added** — first mode `opencode-export` (§6.4).
4. **The real contract = Communication ⇄ Orchestrator** (§8) over an Envelope bus + shared services.
5. **Store holds only non-session state**; OpenCode sessions keep the conversation (§9).
6. **Per-module namespaced schemas** in `.acolyte.sqlite.db` (prefixes) (§9).
7. **Shared cron service**; `acolyte cron list` shows all jobs from every module (§10).
8. **No `.acolyte.jsonc`** — capabilities in `opencode.jsonc` + CLI; identity in the registry (§4).
9. **`acolyte new` bakes capabilities at creation**; runtime mutation of the listed keys
   (`description`, `engine.*`, `communication.*`, `schedule.*`, `memory-*`) is supported through
   `acolyte config <agent> get|set|edit` with validate-before-write and `--dry-run` (§4/§10.5).
   New modes/channels stay deferred ([#113](https://github.com/Martins6/acolyte/issues/113)).
10. **`CONFIG.md`** persona file for meta-awareness (§11).
11. **Docs live in `docs/`** per module/mode (§ see `docs/`), linked from `CONFIG.md`.
12. **Deferred ideas live in [#113](https://github.com/Martins6/acolyte/issues/113).**
13. **Identity lives in the persona + registry** — UX identity in `.acolyte/*.md`; name/description
    in the registry. No per-folder identity record needed (closed).
14. **Engine transport = the OpenCode V2 API, not the CLI** (§5.1). External/background events enter
    as **`synthetic` inbox inputs** (not faked user turns); real user turns use `session.prompt`. CLI
    stays for agent tools + debug.
15. **`acolyte new --config {}`** is the capability surface (§10) — `memory-load/access/learn/export`,
    `communication`, `schedule`, `engine`; full key reference in `docs/README.md`.
16. **`simple-dreaming`** = headless cron job, every `days` days over the last `days` days;
    conservative (write only when super extra clear) + super-compact (§6.3).
17. **Default daily check-in** = one ordinary `prompt` cron job (`daily-check-in`, `0 15 * * *`)
    baked by `acolyte new` in the configured/captured-local timezone; reviews the last 24h, errs on
    silence, and only asks the user before acting; success logs, delivery is agent-driven (§10.3).
    The old heartbeat routine/config/scaffold were removed (breaking change).
18. **Cron job model** = `owner` × `kind`; kinds **`prompt` | `shell` | `routine`** (renamed from
    `agent`); shell jobs use **`$SHELL`** (not `sh`) (§10.1).
19. **Routines** = named headless behaviors registered by modules with arg schemas; listed via
    `acolyte cron routine-list` + documented in `docs/README.md` (§10.2).
20. **`acolyte inbox`** = external event to the agent (in-session; v0 `mail`); **`acolyte
notify-user`** = user-only, never agent, never session (v0 `notify`) (§10.4).
21. **`synthetic`/`inbox` validated by spike** (2026-11-05, OpenCode v2.2.5): external events reach
    the model + trigger reactions; confirmed request shapes in §5.2; no `--trusted` marker needed.
22. **Secrets = layered config** (§4): `--env KEY=VALUE` / `--env-file` (highest) > process env >
    `<workspace>/.env` > `$ACOLYTE_HOME/.env`; CLI and runtime share one resolver, and
    `acolyte config <agent> env` reports `CONFIG-<KEY>:<source>` provenance with masked values.
    A secret value never has to appear in `argv`: `--env-file <path>` and `--env-file -` (stdin)
    both land in the `cli` layer.
    Workspace values are scoped, never process-global. Both files are gitignored and never
    scaffolded.
23. **One daemon serves all registered agents** (§1/§14); per-agent isolation and supervision
    hardening is deferred ([#113](https://github.com/Martins6/acolyte/issues/113)).
24. **`acolyte status` uses fan-out reads in v0** (§12); the `agent_status` snapshot cache is deferred.
25. **Dream writes** are prompt-guided and direct/conservative by default; `dry_run` meta +
    `acolyte cron --dry-run` make the run proposal-only. Both model phases use a session-scoped
    OpenCode permission ruleset (analysis read-only; writer limited to the memory allowlist), and
    every run records `mem_dreams` with the changed paths (§6.3).
26. **Heartbeat is removed**: no `heartbeat` routine, `schedule.heartbeat_minutes` setting,
    `HEARTBEAT.md` scaffold, or board `args.heartbeat` block remains. Legacy heartbeat routine jobs
    are deleted on adoption or cron startup; a legacy `.acolyte/HEARTBEAT.md` is migrated to
    `.acolyte/archive/HEARTBEAT.md` (outside the `.acolyte/*.md` instruction glob) (§10.3).
27. **The OpenCode V2 contract is pinned** to `2.7.0`: the release's `/openapi.json` is vendored
    under `internal/opencode/contract/`, guarded by a hash + path/schema contract test, and CI
    installs the same version (§5.1, `docs/opencode/v2-contract.md`).
28. **Media lives under `media/`**: inbound files in `media/inbound/<type>/`, outbound images in
    `media/outbound/images/`. Legacy `downloads/` paths remain readable; memory-trace bundles stay
    under `downloads/memory-traces/`.
29. **Outbound media is one Telegram photo per message in v0.** Triggers are `acolyte notify-user
--media` and the generated `send_image` OpenCode tool. JPEG/PNG/WebP up to 10 MiB; captions up
    to 1024 characters. The file content is sniffed and must fully decode as JPEG/PNG/WebP matching
    its extension; decoding is bounded to 50 million pixels. `--session-id` is outbox attribution
    only, never a session injection.
30. **Routine jobs are session-isolated.** `prompt`/`shell` jobs may bind to the latest session;
    `routine` jobs use `cron:<job ID>` and reject `--session-id` (§10.1/§10.3).
31. **`acolyte status` remains a fan-out read** over local stores (identity/activity/jobs plus
    communication settings and message timestamps). It shows channels, allowed users, and the
    newest inbound `received_at` or delivered outbound `sent_at`; message text stays in
    OpenCode/communication history. Full communication config is exposed by
    `acolyte config <agent> get`; the `agent_status` cache and any OpenCode stats integration
    remain deferred.
32. **Telegram inbound UX mixes durable and best-effort feedback.** A running Telegram turn gets one
    durable `still-processing` notice (`notice_<inbound>`, outbox-backed, retried like any reply) after
    `communication.telegram.still_processing_after` (15m default); the 👀 reaction and `typing` are
    adapter-local and best-effort. The notice is application-generated and never enters the agent
    session. `setMyCommands` registers `/new`, which clears the `telegram:<chat_id>` → session mapping
    under the thread lock and replies without a model turn (an `@mention` must name this bot);
    only the last assistant message with text is delivered per turn.
33. **Group chats are attributed and gated.** A Telegram group or supergroup is its own thread
    (`telegram:<chat_id>`, its own OpenCode session). The adapter records `telegram_chat_type` on
    every inbound envelope and the router labels group prompts with the sender (`@username: …`, or
    `user <id>: …` when no username is known) so a shared session can tell speakers apart; private
    chats stay unlabelled. `communication.telegram.group_mode` selects group admission: `all`
    (default) admits every allowed group message; `mentions` admits only messages addressed to the
    bot (an `@username` mention, a reply to one of its messages, or a command aimed at it). Ignored
    group messages leave no inbound row, 👀 reaction, typing action, or turn. Mentions mode needs
    the bot's own identity (resolved on start): the adapter refuses to start while the identity is
    unresolved, and admits rather than drops if the mode flips at runtime. Unauthorized senders
    are refused only in private chats; group messages from them are ignored.

**[OPEN] forks:**
None.

```

```
