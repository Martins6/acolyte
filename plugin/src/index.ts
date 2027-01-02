import path from "node:path"
import { fileURLToPath } from "node:url"
import { Plugin } from "@opencode/plugin"
import {
  BridgeError,
  assertCompatible,
  codemodeOptions,
  discoverBridge,
  isAcolyteWorkspace,
  type BridgeHealth,
  type Catalog,
} from "./bridge.ts"
import { Acolyte } from "./rpc.ts"

const pluginDir = path.dirname(fileURLToPath(import.meta.url))
const skillsDir = path.resolve(pluginDir, "..", "skills")
const CATALOG_POLL_MS = 30_000

interface Registration {
  dispose: () => Promise<void>
}

export default Plugin.define({
  id: "acolyte",
  async setup(ctx) {
    const directory = ctx.location?.directory
    if (!directory || !isAcolyteWorkspace(directory)) return

    const homeOption = typeof ctx.options?.home === "string" ? ctx.options.home : undefined
    const found = discoverBridge({ home: homeOption })
    if (!found) {
      console.warn("acolyte: sidecar bridge is not running for", directory)
      return
    }
    const client = found.client

    let health: BridgeHealth
    let current: Catalog
    try {
      health = await client.health()
      assertCompatible(health)
      current = await client.catalog()
    } catch (error) {
      console.warn("acolyte: cannot reach sidecar bridge:", error instanceof BridgeError ? error.message : String(error))
      return
    }

    const registrations: Registration[] = []

    registrations.push(
      await ctx.tool.transform((editor) => {
        editor.namespace({ name: current.namespace.name, description: current.namespace.description })
        for (const tool of current.tools) {
          editor.add({
            name: tool.name,
            description: tool.description,
            input: tool.input,
            options: {
              namespace: current.namespace.name,
              codemode: codemodeOptions(tool),
            },
            execute: async (input, context) => {
              const result = await client.callTool(tool.name, input, context.signal)
              return result.metadata
                ? { content: result.content, metadata: result.metadata }
                : { content: result.content }
            },
          })
        }
      }),
    )

    registrations.push(
      await ctx.command.transform((editor) => {
        for (const command of current.commands) {
          editor.add({
            name: command.name,
            description: command.description,
            execute: async ({ sessionID, prompt, delivery }) => {
              const result = await client.callCommand(command.name, {
                sessionID,
                text: prompt.text,
                delivery,
              })
              await ctx.session.prompt({
                ...prompt,
                sessionID,
                text: result.text,
                delivery,
              })
            },
          })
        }
      }),
    )

    registrations.push(
      await ctx.skill.transform((editor) => {
        for (const skill of current.skills) {
          editor.add({
            id: skill.id as never,
            name: skill.name as never,
            description: skill.description,
            path: path.join(skillsDir, `${skill.id}.md`) as never,
            content: skill.content,
            autoinvoke: skill.autoinvoke ?? false,
          })
        }
      }),
    )

    const rpcRegistration = await ctx.rpc.register(Acolyte, {
      "status.get": async () => ({
        version: health.version,
        workspace: health.workspace,
        protocol: health.protocol,
        catalogRevision: current.revision,
      }),
    })
    registrations.push(rpcRegistration)

    const timer = setInterval(async () => {
      try {
        const next = await client.catalog()
        if (next.revision === current.revision) return
        current = next
        await Promise.all([ctx.tool.reload(), ctx.command.reload(), ctx.skill.reload()])
      } catch (error) {
        console.warn("acolyte: catalog refresh failed:", error instanceof BridgeError ? error.message : String(error))
      }
    }, CATALOG_POLL_MS)
    if (typeof timer.unref === "function") timer.unref()

    return async () => {
      clearInterval(timer)
      for (const registration of registrations.reverse()) {
        try {
          await registration.dispose()
        } catch {
          // best-effort cleanup
        }
      }
    }
  },
})
