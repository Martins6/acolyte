# OpenCode V2 plugin spike — findings (slice 0)

Date: 2027-01-02. Environment: OpenCode CLI `2.7.0` (background service on `127.0.0.1:49374`),
`@opencode/plugin@2.7.0` (types inspected under `~/opencode-jobs/tui/node_modules/@opencode/plugin`),
OpenCode Desktop `2.5.1` installed in `/Applications/OpenCode.app`.

This file records what was verified statically (OpenAPI + published types) and what still needs a
live probe before the dependent slice lands. No plugin was installed into the user's OpenCode service
during this spike.

## Pin bump (done)

- Vendored `internal/opencode/contract/openapi-v2.7.0.json` captured from the running 2.7.0 service.
- `PinnedOpenCodeVersion = "2.7.0"`, `PinnedOpenAPISHA256` updated in `internal/opencode/contract.go`.
- Contract test embed/read path, CI `OPENCODE_VERSION`, and `docs/opencode/v2-contract.md` updated.
- `go test ./internal/opencode/` passes: every path/schema property the thin client uses still exists
  in 2.7.0. The spec also now carries `/api/rpc/{rpcID}/{method}`, `/api/plugin*`, and
  `/api/experimental/automation*` (not used by the plan; scheduler stays acolyte-owned).

## Verified from V2 types/OpenAPI

### Plugin package and server context

- Plugins are TS/JS packages; exports can include `.` (server), `./tui`, `./rpc`, and
  `./gui-experimental` (`plugin.toml`). `@opencode/plugin` 2.7.0 exports `./tui`, `./rpc`,
  `./effect`, `./gui-experimental/*`.
- Server `Context` (`dist/promise/plugin.d.ts`) exposes: `app`, `location`, `options`, `agent`,
  `aisdk`, `command`, `credential`, `event`, `experimental` (`terminal`, `generate`, `artifact`,
  `automation`, `push`), `integration`, `mcp`, `model`, `permission`, `plugin`, `provider`,
  `reference`, `rpc`, `session`, `shell`, `skill`, `storage`, `tool`, `vcs`, `websearch`, `worktree`.
- `ctx.rpc.register(definition, handlers)` returns a registration with `events.emit`; server-side
  `ctx.rpc(def).method(...)` is location-scoped implicitly (`RpcDomain` disallows client `location`
  options). Client RPC calls can pass `location` (`RpcCallOptions`).
- Transforms/hooks are available for tools, commands, skills, agents, MCP, sessions, shell,
  permissions and experimental push. `ctx.*.reload()` exists for catalog-driven changes.

### TUI part (`@opencode/plugin/tui`)

- `context.attention.notify(options)` returns `{ ok, notification, sound, skipped? }` with skip
  reasons: `attention_disabled | empty_message | blurred | focused | focus_unknown |
  renderer_destroyed`. There is no notification ID parameter and no `activeSessionID` API.
- `context.ui.toast.show({ message, title?, variant?, duration?, sessionID? })`; passing `sessionID`
  offers to open the session when its family is not open.
- `context.ui.router.register/navigate({ type: "plugin" | "session" | "home" })`; `context.ui.tabs`
  lists/opens/focuses session tabs (feature-gated).
- Slots: `app`, `home.footer`, `home.footer.status`, `prompt.footer`, `prompt.footer.status`,
  `prompt.footer.file`, `session.composer.top`, `sidebar.content`, `sidebar.footer`. There is no
  session-list row slot and no session hide/owner API in the TUI.
- `context.location` is optional; `context.storage.store` is durable JSON live-synced across running
  TUI instances; `context.storage.memory` is per-process. There is no per-window ID.
- TUI plugins are loaded as the `./tui` part of a plugin the connected server loads; TUI-only plugins
  live in `cli.json` and stay active against remote servers.

### Desktop GUI part

- `plugin.toml` manifest schema is contract `1.23` (requires `id`, `name`, `version`, `contract`;
  `capabilities`, optional `app` half, stores, etc.).
- The installed Desktop app is `2.5.1`, which still loads legacy CommonJS `./gui-experimental`
  bundles. It cannot load the contract-1.23 `plugin.toml` plugin. Desktop slices are gated on a
  minimum Desktop build that ships contract 1.23; until then TUI/Telegram/CLI are the supported
  surfaces.

### OpenCode HTTP API

- `Session.Info` has `metadata` (durable host annotations, inherited by children/forks unless
  overridden) and `location`. `PATCH /api/session/{sessionID}` accepts `metadata`, `permissions`,
  `title`, `archived`.
- `POST /api/session` request body includes `location` (plus `id` idempotency, `parentID`, `title`,
  `agent`, `model`). `GET /api/session` filters by `directory`, `project`, `subpath`, `parentID`,
  `cursor`.
- `POST /api/session/{sessionID}/prompt` accepts idempotent message `id`, `text`, `files`, `agents`,
  `skills`, delivery metadata. `synthetic` accepts `metadata` (stored, not shown to the model) and
  `description`.
- `/api/rpc/{rpcID}/{method}` exists; RPC calls are location-scoped via call options/query.
- Session metadata + `PATCH` gives us a place to stamp the session class/provenance
  (`acolyte.session_class`, `acolyte.thread`, `acolyte.handoff_root/depth`) without schema changes.

### Service-manager / legacy daemon

- Existing units run `acolyte start` (launchd `RunAtLoad` + `KeepAlive`; systemd `Restart=always`),
  so a detached `start` would thrash. The plan's foreground `acolyte serve` entrypoint is required
  before plugin auto-start; legacy unit/process detection must fail closed on the new lock.

## Still requires a live probe (blocking the slice that needs it)

| Question | Why it matters | Fallback / kill criterion |
| --- | --- | --- |
| Plugin loading scope for inactive locations | 24/7 Telegram/cron and sidecar auto-start | Service-managed sidecar is the default; plugin autoStart opt-in only; kill plugin-only lifecycle if lazy loading |
| Does `editor.add` accept plain JSON Schema for tool input in 2.7.0 (`Tool.ValueSchema` type)? | Go catalog → dynamic tool registration | Fallback: Effect `Schema` objects in TS generated from Go schema, or static TS tool wrappers |
| Same RPC id registration from multiple location plugin instances | TUI/Desktop inbox RPC across workspaces | Fallback: unique RPC id per location + discovery, or one canonical location relay |
| Server plugin location-scoped RPC call behavior (`RpcCallOptions.location`) and relay to sidecar | Cross-workspace/servers | Explicit `location.directory` on every call; typed `rpc.unavailable` |
| Bun ↔ Go transport: loopback HTTP + token vs unix socket vs stdio; `AbortSignal` propagation | Bridge reliability/cancellation | Default loopback HTTP + token; stdio JSON-RPC fallback |
| TUI `focus_unknown` frequency and `attention_disabled` behavior in real terminal | Notification claims/eligibility | Treat `focus_unknown`/`attention_disabled` as non-delivery → re-offer claim; local dedupe by delivery ID |
| `ctx.skill.transform` with in-memory content (no real path) | Static skills from catalog | Fallback: packaged read-only skill file path in plugin directory |
| Session ownership: can a TUI user open/prompt a sidecar session mid-headless-turn; does metadata stamping show up in session list? | Ownership guard correctness | Enforce at admission + own-turn IDs; accept visibility + composer banner; test live |
| Plugin relay operations (server plugin executing session calls from sidecar requests) | Canonical server binding across multiple servers | Use existing `internal/opencode` service-discovery client when no relay/only one server |
| OpenCode Desktop version that supports contract 1.23 | Desktop slice | Currently 2.5.1 unsupported; gate and verify with the release that ships 1.23 |
| Legacy `acolyte start` detection on macOS/Linux (loaded unit + process scan + lock) | Upgrade safety | Fail closed + `autoStart` off by default until migration marker |

## Decisions locked for implementation

- Bridge transport default: loopback `127.0.0.1` HTTP with per-start bearer token in
  `$ACOLYTE_HOME/run/<id>.json` (dir `0700`, token file `0600`); stdio JSON-RPC remains the fallback.
- Sidecar owns OpenCode session metadata stamps and registry; headless vs interactive class is
  stored in both metadata and the sidecar DB.
- Every RPC call from TUI/Desktop passes an explicit workspace `location.directory`.
- Persona learning default off; setup asks explicitly; weekly default when enabled.
- TUI cannot hide sessions: no reliance on hiding; title prefix + `session.composer.top` banner.
- Desktop GUI slice gated on a Desktop build that ships contract 1.23.

## Kill criteria

- If per-location RPC registration collides irreparably and explicit location calls fail, fall back
  to one RPC registration per location id + discovery; if that also fails, defer TUI/Desktop inbox
  until a single global plugin location host is supported.
- If plugin-relay session operations are not viable in 2.7.x, bind sidecar to the existing managed
  OpenCode service and document standalone servers as unsupported for handoff/wake.
