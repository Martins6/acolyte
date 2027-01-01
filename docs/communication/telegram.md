# Communication / Telegram

**Module:** communication · **Channel:** `telegram`

## Intent

Telegram adapter: parse Telegram updates into Envelopes (inbound) and deliver Envelopes as
Telegram messages (outbound). One adapter runs per agent, bound to that agent's bot token and
workspace.

## Create the bot

1. Open Telegram and search for [`@BotFather`](https://t.me/BotFather).
2. Send `/newbot`, follow the prompts, and copy the token it returns.
3. Store the token as `TELEGRAM_BOT_TOKEN` in `$ACOLYTE_HOME/.env` or in `<workspace>/.env` (see
   [Config](#config) for precedence).

Each agent needs a distinct token: two agents sharing one cannot poll Telegram at the same time, so
the daemon starts one and warns about the rest.

## Inbound

- Receives Telegram updates (messages, photos, documents, audio, voice, video).
- Checks the sender against `telegram.allowed_users` (numeric ID or `@username`, case-insensitive).
  Unauthorized senders receive a short refusal in a private chat and are ignored in a group chat;
  neither is admitted.
- Records `tg_update_id` for dedup and stores the inbound envelope as a pending replay payload.
- Reacts with 👀 on every accepted inbound message (allowed sender, first delivery of that update)
  through `setMessageReaction`. Best-effort: a failure is logged and never blocks admission.
- Sends the `typing` chat action when processing starts and refreshes it every 4s until the turn's
  reply is enqueued (Telegram clears chat actions after about 5 seconds). Best-effort; it never
  blocks the turn.
- Hands each Envelope to the Orchestrator's inbound sink. Only a successful admission (or an
  already-linked OpenCode message) clears the payload and marks the row processed. Failed/aborted
  admissions stay pending and are replayed on start and every 30s.
- A turn that runs longer than `telegram.still_processing_after` (default 15m; `off` disables) gets
  one durable `ACOLYTE SYSTEM MESSAGE: still processing your message.` outbox row. The application
  generates it; it is never written to the OpenCode session, so the agent is unaware. Restarts heal
  the same row through `notice_<inbound>` when the marker's turn is still active or queued.
- Resolves `chat_id` in `comm_tg_chats` and records the last-seen time.
- **Media:** downloads the file into `<workspace>/media/inbound/<type>/`, reusing the existing path when
  the Telegram `file_id` was seen before. If a download fails, the pending row keeps the raw update
  and media is retried by replay. The Envelope carries the absolute path and a prompt of the form
  `File located at: <path>\n\nUser message: <caption>`.
- Hands each Envelope to the Orchestrator's inbound sink.

## Group chats

A group or supergroup chat is a separate thread (`telegram:<chat_id>`, negative id) with its own
OpenCode session. Every participant must be listed in `telegram.allowed_users`; the check is per
sender, so one allowed member is enough for the chat to reach the agent.

Telegram only delivers **all** group messages to a bot when its privacy mode is disabled
(`@BotFather` → `/setprivacy` → the bot → Disable) or the bot is a group admin. With the default
privacy mode the bot receives only commands, `@username` mentions, and replies to its own
messages — which already amounts to `mentions` admission below.

`telegram.group_mode` selects how group messages are admitted:

- `all` (default) — every allowed group message is admitted.
- `mentions` — only messages addressed to the bot are admitted: an `@username` mention naming the
  bot in the message text or caption, a reply to one of the bot's own messages, or a slash command
  aimed at it (`/cmd` or `/cmd@<botname>`). A command naming another bot is not addressed to this
  one. Ignored messages leave no inbound row, no 👀 reaction, no typing action, and no turn.
  Mentions mode needs the bot's own username, resolved on start: if that lookup fails the adapter
  refuses to start while the mode is `mentions` (the daemon retries on its refresh) instead of
  dropping addressed messages. If the mode is switched to `mentions` while the identity is
  unresolved, group messages are admitted rather than dropped.

In a group or supergroup the router prefixes the prompt with the sender — `@username: <text>` when
the username is known, otherwise `user <id>: <text>` — so the agent can tell participants apart in
a session that has several speakers. The adapter records the chat type on every inbound envelope
(`telegram_chat_type` in the meta); private chats have one participant and stay unlabelled.

## Commands

On start the adapter registers its command menu with `setMyCommands` (default scope). The menu
currently has one entry: `/new` — "Start a new session". Registration failure is logged and does
not fail startup.

`/new` is handled by the communication router inside the per-thread lock, not by the model:

- It deletes the `telegram:<chat_id>` → OpenCode session mapping in `orch_sessions` and replies
  `New session started.` so the next message creates a fresh OpenCode session.
- An `@mention` is accepted only when it names this bot (for example `/new@acolyte_bot`); a
  command aimed at another bot is passed to the agent as normal text. Extra arguments after the
  command are ignored.
- No model turn runs for `/new`.
- Any other slash command is passed to the agent as normal text.

## Outbound

- `Send(Envelope)` resolves the chat from the Envelope thread/`to` and enqueues a row in
  `comm_tg_outbox`.
- The adapter attempts delivery immediately and again from a 5s retry loop.
- Outbound media is one image per message in v0: `notify-user --media <path>` validates and copies
  the file under `media/outbound/images/`, then sends it with `sendPhoto` and an optional caption.
  JPEG, PNG, and WebP are accepted up to 10 MiB; captions are capped at 1024 characters. The file
  content is sniffed and must fully decode as JPEG/PNG/WebP matching its extension; decoding is
  bounded to 50 million pixels.
- Only the last assistant message that carries text is delivered; earlier progress messages from the
  same turn are not sent. Long text is split by UTF-16 units while preserving rune boundaries
  (Telegram's limit is 4096 UTF-16 units).
- Chunk progress is persisted, so a retry resumes after the last delivered chunk.
- Transient failures back off (5s, 15s, 1m, … up to 15m) for at most 5 attempts, then the row is
  marked `failed`. Successful/failed rows clear their text; only routing/delivery metadata remains.
- Bot tokens are redacted from logged/persisted errors.

### Delivery semantics

v0 never merges the photo and the turn's reply into one Telegram message:

- `send_image` / `acolyte notify-user --media` queues the photo immediately when the tool or
  command runs, sending the explicit caption when one is provided.
- Telegram turns (daemon router) and `acolyte inbox` turns (through `OutboxSink.Inbox`) deliver the
  agent's final assistant text as a separate Telegram message. `acolyte inbox` also prints the
  reply to stdout.
- `acolyte run` prints the final reply to stdout only; the photo is still sent immediately.

This is deliberately immediate and deterministic: it works from the CLI runner, routines, and any
harness that does not go through the router's reply path, and it does not depend on the turn
finishing. Merging the two would require suppressing the tool-side send and holding the image until
the turn ends.

To merge later, extend `TurnResult` with images extracted from `send_image` tool calls and send one
photo whose caption is the final reply. See [#113](https://github.com/Martins6/acolyte/issues/113)
→ Communication → *Merged image + final text*.

## State (`.acolyte.sqlite.db`, prefix `comm_tg_`)

| Table | Holds |
| ----- | ----- |
| `comm_tg_chats` | chat_id, username, allowed, first/last seen |
| `comm_tg_inbox` | unique tg_update_id, chat_id, envelope_id, media_path, pending replay payload/reply, processed_at, attempts, OpenCode session/message IDs |
| `comm_tg_outbox` | envelope_id, chat_id, text/caption (pending only), media_path, reply_to, chunk progress, attempts, delivery, tg_message_id, source message |
| `comm_tg_media` | tg_file_id, file_path, type, chat_id, saved_at |
| `comm_tg_settings` | non-secret channel settings (`channels`, `telegram.allowed_users`, `telegram.still_processing_after`, `telegram.group_mode`) |

## Testing

`internal/comm/telegram/telegramtest` is an in-process Telegram Bot API
emulator. It serves `getMe`, `getUpdates`, `sendMessage`, `sendPhoto`, `getFile`,
`setMessageReaction`, `sendChatAction` and `setMyCommands`, plus file downloads
over a real HTTP listener, and exposes helpers to queue updates, inspect sent
messages, register files and inject API failures. Tests point the
adapter at it with `telegram.Options.ServerURL`; the emulator is never used by
production code. Emulated tests cover the acknowledgment reaction, the typing
action, and command menu registration.

Run the hermetic suite with:

```bash
go test -race -count=1 -v -run EmulatedTelegram ./internal/comm/telegram/... ./internal/daemon/
```

The live E2E suite also starts the real daemon against the emulator and a real
OpenCode service (`e2e/telegram_test.go`, build tag `e2e`).

For a local Bot API server, set `ACOLYTE_TELEGRAM_API_URL`. Because the bot
token is sent there, plain `http` is accepted only for loopback hosts; use
`https` for anything remote.

## Config

Non-secret settings live in `comm_tg_settings`, seeded by `acolyte new`:

- `channels` — JSON array; defaults to `["telegram"]` when absent.
- `telegram.allowed_users` — JSON array of numeric IDs or `@usernames`.
- `telegram.still_processing_after` — Go duration for the slow-turn notice (default `15m`);
  `off` disables it. Telegram-only; other modules keep their own procedures.
- `telegram.group_mode` — `all` (default) or `mentions`; how non-private chats are admitted
  (see [Group chats](#group-chats)).

The bot **token** is a secret resolved from four layers, highest first: `--env
TELEGRAM_BOT_TOKEN=…` on the invocation, the process environment, `<workspace>/.env`, then
`$ACOLYTE_HOME/.env`. `acolyte config <agent> env TELEGRAM_BOT_TOKEN` reports the winning layer.
Neither file is ever committed or scaffolded. See `SPEC.md` §4.

Runtime config mutation is available without re-running `acolyte new`:

```bash
acolyte config valet set communication.channels '["telegram"]'
acolyte config valet set communication.telegram.allowed_users '@alice,@bob'
acolyte config valet set communication.telegram.still_processing_after 30m
acolyte config valet set communication.telegram.group_mode mentions
```

See `docs/orchestrator/config.md` for validation, `--dry-run`, and the full key list.
