---
name: Acolyte
description: Acolyte agent capabilities in this workspace (status, modules, tools)
---

# Acolyte

This workspace is managed by Acolyte and exposes its capabilities through OpenCode tools in the `acolyte` namespace.

- Call `acolyte_status` to inspect the running Acolyte sidecar for this workspace.
- Acolyte tools are named `acolyte_<tool>` and are available directly in tool calls and Code Mode.

Module surfaces (persona, external communication, internal communication) are registered by their own slices. Prefer these tools over shelling out to the `acolyte` CLI.
