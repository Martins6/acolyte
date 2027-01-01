# Orchestrator / cron service

**Intent.** A shared scheduler **any module registers jobs with**, and a single place —
`acolyte cron list` — to see every scheduled job regardless of who registered it.

## Job model (owner × kind)
- **`owner`** — who registered it (`user` | `memory-learn` | `comm` | …). Attribution +
  grouping only; does not affect execution.
- **`kind`** — what runs when it fires: **`prompt` | `shell` | `routine`**.

| kind | runs the model? | authored by | what runs | output |
| ---- | --------------- | ----------- | --------- | ------ |
| `prompt` | yes | user | `--prompt <text>` run through the agent | delivered to the user |
| `shell`  | no  | user | `--shell <path>` run with **`$SHELL`** (never `sh`) | routed (`inbox` / `notify-user` / `log`; default success `inbox`, failure `notify-user`) |
| `routine`| yes | module | `--routine <name>` + args (a registered routine) | internal / by routine |

- **`$SHELL`** — shell jobs run the script with the user's `$SHELL` (e.g. zsh), never hardcoded `sh`.
  Installed services bake `$SHELL` from the installing shell into the unit (see
  [autostart](autostart.md)).
- **Secrets** — shell jobs receive the layered environment: `--env KEY=VALUE` (highest), process
  env, `<workspace>/.env`, `$ACOLYTE_HOME/.env` (see `SPEC.md` §4). Use
  `acolyte config <agent> env` to check which layer wins.
- **Target** — `--agent-name <name>` **xor** `--workspace-folder <path>` (if neither, use
  `$ACOLYTE_WORKSPACE_PATH`, then infer from a valid pwd); optional `--session-id <id>` targets that
  session for `prompt`/`shell` jobs. Routine jobs reject `--session-id` and always run in
  `cron:<job ID>`.
- **Actions are mutually exclusive**: `--prompt` | `--shell` | `--routine`.

## Routines (`routine` kind)
Named, headless behaviors registered by modules (`dream`) with an argument schema. See
the [routines catalog](../README.md#routines) and `acolyte cron routine-list`.

- **`dream`** — reviews recent sessions and conservatively writes persona/skill memory. Direct write by
  default; `--dry-run` makes the prompt proposal-only and audits any changed paths in `mem_dreams`.
  Both phases run under a session-scoped permission ruleset: analysis is read-only; the writer may
  edit only `.acolyte/*.md` (not `WORKSPACE.md` or a legacy `HEARTBEAT.md`) and `.agents/skills/<id>/SKILL.md`.

Routine turns apply their rules with `PATCH /api/session/{id}` before the turn and restore the
previous session rules afterwards. OpenCode evaluates session rules after the agent's rules
(last match wins), so this is an enforced tool boundary rather than prompt guidance.

Routine output returns empty so cron does not double-notify. Routine jobs default both success and
failure routing to `log` (internal); an explicit `--on-success`/`--on-failure` can still choose
`inbox` or `notify-user`. Routine jobs always run in `cron:<job ID>` and reject `--session-id`, even
if a stored row carries one.

## Prompt placeholders

A `prompt` job may embed `{{sessions_digest}}`. The cron runner replaces it with a bounded digest of
the agent's OpenCode sessions updated in the last 24 hours (excluding the job's own session),
wrapped in `<untrusted_session_digest>` tags and HTML-escaped. When no session matches, the digest
is `(no sessions updated in the last 24 hours)`. Prompts without the placeholder run unchanged.

Prompt jobs that embed `{{sessions_digest}}` are check-ins: their turn runs with all tools denied
(a deny-all session permission ruleset), so untrusted digest content cannot cause actions. The
reply is parsed by the cron runner: only a reply starting with `NOTIFY:` is delivered, through the
job's `notify-user` route (the text after the marker); anything else — `SILENT`, prose, or an empty
reply — is treated as silence and never delivered. The same shaping applies when a pending turn is
recovered after a restart.

## Default daily check-in

`acolyte new` bakes one ordinary `prompt` job titled `daily-check-in`, owned by `user`, scheduled
`0 15 * * *` in the configured `schedule.timezone` (falling back to the local timezone captured at
creation when unset). Its prompt embeds `{{sessions_digest}}`, so each run reviews a bounded digest
of the last 24 hours of the agent's sessions. It treats the digest as untrusted conversation data,
replies `SILENT` when nothing is genuinely interesting, and otherwise replies `NOTIFY: <short
message>` describing what it found and asking whether to act; the cron runner delivers only that
message (`on_success: notify-user`). The turn has all tools disabled, so the check-in can never
execute, edit, post, or take action itself — confirmation happens in a later normal turn. Users can
add more automations with `acolyte cron` or by asking the agent.

**Heartbeat removed (breaking change).** The old `heartbeat` routine, `schedule.heartbeat_minutes`
setting, `HEARTBEAT.md` scaffold, and board `args.heartbeat` block are gone. On adoption and cron
service startup, leftover `kind=routine` jobs with `routine=heartbeat` are deleted. A legacy
`.acolyte/HEARTBEAT.md` is migrated to `.acolyte/archive/HEARTBEAT.md` (board block stripped,
outside the `.acolyte/*.md` instruction glob), so old notes are preserved but never loaded into
turns.

## CLI
```bash
acolyte cron --title <t> --datetime <cron> (--prompt <text> | --shell <path> | --routine <name>) \
  [--routine-args '<json>'] [--dry-run] [--agent-name <n> | --workspace-folder <p>] [--session-id <id>] \
  [--timezone <IANA>] [--on-success inbox|notify-user|log] [--on-failure inbox|notify-user|log]
acolyte cron list              # markdown table: title | datetime | agent | owner | kind | prompt | shell | session
acolyte cron view <title>      # full JSON of one job (target-aware when titles collide)
acolyte cron routine-list      # JSON catalog of routines + args
acolyte cron rm <title>        # remove a job (target-aware when titles collide)
acolyte cron tick              # run one due-job pass (testing/debugging)
```

`acolyte cron list` shows every job with its `owner`/`kind`, so capability-owned jobs (dream) and the
default `daily-check-in` are visible alongside user tasks. Routine jobs show `routine:<name>` in the
prompt column; prompt jobs show `prompt:<text>`.

## Delivery

Cron output is routed through the target agent's Communication adapter via the durable outbox:
`notify-user` queues a user-only message, and `inbox` runs a synthetic turn and queues the reply.
Turns always run and persist even when no channel can deliver; delivery failures are recorded in
`comm_tg_outbox`/`orch_logs`.

If the outbox enqueue itself fails, the final text/chat/session is persisted in
`orch_cron_routes` before the job run is recorded. The cron tick retries those intents with bounded
backoff and idempotent envelope IDs, so a transient store error does not lose the output.

## Data model
`orch_cron_jobs(id, title, owner, kind, spec, prompt, shell_path, routine, routine_args,
agent_target, session_id, timezone, enabled, last_run_at, next_run_at, created_at, meta)`.
