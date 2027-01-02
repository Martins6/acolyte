---
name: Acolyte setup
description: Guided setup for persona, Telegram, board/handoff and verification
---

# Acolyte setup

Guide the user through enabling Acolyte capabilities for this workspace:

1. Confirm the workspace is an Acolyte agent workspace (`.acolyte/` and `.acolyte.sqlite.db` exist) and that the Acolyte plugin is installed.
2. Persona: help the user seed or steer `.acolyte/SOUL.md`, `.acolyte/USER.md`, and `.acolyte/TOOLS.md`. Ask before scheduling learning runs; simple-dreaming should be opt-in.
3. External communication (Telegram): walk through creating a BotFather token, storing it in the layered secrets file without printing it, setting allowed users and group mode, then verify with the available tooling.
4. Internal communication: show how to use the board tools (`acolyte_board_*`) and handoff (`acolyte_handoff`) to reach other registered agents.
5. Verify status with `acolyte_status` and review the TUI /acolyte inbox page for deliveries and connected UIs.

Keep secrets out of chat and logs; never echo token values.
