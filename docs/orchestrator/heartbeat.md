# Orchestrator / heartbeat

**Intent.** A recurring, self-directed check that decides whether anything is worth surfacing to the
user — and, most of the time, decides *not* to. It is the **`heartbeat` routine** (a `routine`-kind
cron job) that runs every `schedule.heartbeat_minutes` minutes.

## How it works
1. The `heartbeat` routine (owner `heartbeat`, `kind: routine`) fires every X minutes.
2. Each fire spawns a **fresh OpenCode session** in the agent's workspace. Sessions are not reused
   and the routine no longer reads or digests the latest user session.
3. It reads **`.acolyte/HEARTBEAT.md`** (a regular file; symlinks are rejected) and builds a minimal
   prompt: identify the agent, include the file's contents, and instruct the agent to execute them.
4. The turn runs with the agent's **normal permissions**. `HEARTBEAT.md` is user-authored and
   trusted, so it may use shell, edits, network, and subagents exactly like the agent itself.
5. The routine does **not** parse a reply and does **not** deliver anything. The agent reaches the
   user with its normal tools (`acolyte notify-user`, `acolyte inbox`, …) when its instructions say
   to. The routine returns empty so cron does not send a second notification.

## Err on silence
The heartbeat **always errs on the side of not sending anything**: "didn't find anything particularly
interesting… not sending anything to the user." A quiet, attentive presence — not a chatty one. The
default `HEARTBEAT.md` scaffold says this explicitly, and an empty file means do nothing.

## `HEARTBEAT.md`
The persona file holding standing instructions/notes — "what to look for and do." The heartbeat runs
it each fire. It is **trusted, user-authored content**: treat it like a shell script, review changes
to it, and do not paste untrusted third-party text into it.

## Message primitives (manual)
There is **no `acolyte heartbeat` command** — the routine runs on schedule. To move a message by hand:
- `acolyte inbox "<text>"` — deliver an external event to the agent on a session (agent reacts).
- `acolyte notify-user "<text>"` — notify the user only (never agent, never session).

To notify from `HEARTBEAT.md`, instruct the agent to run:

```bash
acolyte notify-user "..."
```

## Config
- `schedule.heartbeat_minutes` — interval; `0` removes the job, `> 0` upserts it.
- `schedule.timezone` — schedule timezone.

## Breaking change (NOTIFY)

Releases before this redesign parsed a `NOTIFY: <message>` reply and delivered
it to the latest user session. That reply format is **no longer recognised**
and nothing is delivered by the routine. Rewrite `HEARTBEAT.md` instructions to
run `acolyte notify-user "<message>"` (or `acolyte inbox`) instead.

## Artifacts
- A `routine`-kind cron job (`owner=heartbeat`), visible in `acolyte cron list`.
- One fresh OpenCode session per fire; the newest session is recorded on the
  `cron:heartbeat` thread for status/recovery.
- The routine's own output is empty; notifications are agent-driven.
