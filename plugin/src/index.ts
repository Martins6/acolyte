import path from "node:path"
import { fileURLToPath } from "node:url"
import { Plugin } from "@opencode/plugin"
import {
  BridgeClient,
  BridgeError,
  assertCompatible,
  codemodeOptions,
  discoverBridge,
  isAcolyteWorkspace,
  isRetryableBridgeError,
  type BridgeHealth,
  type Catalog,
  type DiscoveredBridge,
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
    let bridge: DiscoveredBridge = found

    let health: BridgeHealth
    let current: Catalog
    try {
      health = await bridge.client.health()
      assertCompatible(health)
      current = await bridge.client.catalog()
    } catch (error) {
      console.warn("acolyte: cannot reach sidecar bridge:", error instanceof BridgeError ? error.message : String(error))
      return
    }

    const refreshBridge = async (): Promise<boolean> => {
      const next = discoverBridge({ home: homeOption })
      if (!next) return false
      const nextHealth = await next.client.health()
      assertCompatible(nextHealth)
      bridge = next
      health = nextHealth
      return true
    }

    const withBridge = async <T>(call: (client: BridgeClient) => Promise<T>): Promise<T> => {
      try {
        return await call(bridge.client)
      } catch (error) {
        if (!isRetryableBridgeError(error)) throw error
        if (!(await refreshBridge())) throw error
        return await call(bridge.client)
      }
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
              const result = await withBridge((client) => client.callTool(tool.name, input, context.signal, directory))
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
              const result = await withBridge((client) =>
                client.callCommand(command.name, {
                  sessionID,
                  text: prompt.text,
                  delivery,
                }),
              )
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
      "delivery.list": async (input) => {
        const req = input as { all?: boolean; workspace?: string; agent?: string; after?: number; limit?: number }
        return withBridge(async (client) => {
          const result = await client.deliveryList({
            all: req.all === true,
            workspace: req.workspace || directory,
            agent: req.agent,
            after: req.after,
            limit: req.limit,
          })
          return { deliveries: result.deliveries as never, revision: result.revision }
        })
      },
      "delivery.markRead": async (input) => {
        const req = input as { id: string; clientId?: string }
        return withBridge((client) => client.deliveryMarkRead(req.id, req.clientId))
      },
      "delivery.prepareReply": async (input) => {
        const req = input as { id: string }
        return withBridge((client) => client.deliveryPrepareReply(req.id))
      },
      "delivery.reply": async (input) => {
        const req = input as { id: string; text: string; includeContext?: boolean; delivery?: string }
        return withBridge((client) =>
          client.deliveryReply({
            id: req.id,
            text: req.text,
            includeContext: req.includeContext === true,
            delivery: req.delivery === "steer" ? "steer" : "queue",
          }),
        )
      },
      "presence.register": async (input) => {
        const req = input as Record<string, never> & {
          clientId: string
          installId?: string
          incarnationId?: string
          surface: string
          server?: string
          location?: string
          workspace?: string
          focused?: boolean
          hidden?: boolean
          minimized?: boolean
          activeSessionId?: string
          capabilities?: Record<string, never>
        }
        return withBridge((client) =>
          client.presenceRegister({
            clientId: req.clientId,
            installId: req.installId ?? "",
            incarnationId: req.incarnationId ?? "",
            surface: req.surface,
            server: req.server ?? "",
            location: req.location || directory,
            workspace: req.workspace || directory,
            focused: req.focused === true,
            hidden: req.hidden === true,
            minimized: req.minimized === true,
            activeSessionId: req.activeSessionId,
            capabilities: req.capabilities,
          }),
        )
      },
      "presence.heartbeat": async (input) => {
        const req = input as Record<string, never> & { clientId: string }
        return withBridge((client) =>
          client.presenceHeartbeat({
            ...(req as Record<string, never>),
            location: (req as { location?: string }).location || directory,
            workspace: (req as { workspace?: string }).workspace || directory,
          }),
        )
      },
      "presence.unregister": async (input) => {
        const req = input as { clientId: string }
        return withBridge((client) => client.presenceUnregister(req.clientId))
      },
      "presence.list": async () =>
        withBridge(async (client) => ({ clients: (await client.presenceList()) as never })),
      "notify.claim": async (input) => {
        const req = input as { id: string; clientId: string; leaseSeconds?: number }
        return withBridge((client) => client.notifyClaim(req.id, req.clientId, req.leaseSeconds))
      },
      "notify.result": async (input) => {
        const req = input as { id: string; clientId: string; result: string; reason?: string }
        return withBridge((client) => client.notifyResult(req.id, req.clientId, req.result, req.reason))
      },
    })
    registrations.push(rpcRegistration)

    const eventsAbort = new AbortController()
    let lastRevision = 0
    const streamEvents = async () => {
      while (!eventsAbort.signal.aborted) {
        try {
          await bridge.client.streamEvents(
            lastRevision,
            (event) => {
              if (event.revision > lastRevision) lastRevision = event.revision
              const data =
                event.data && typeof event.data === "object" ? (event.data as Record<string, never>) : ({} as Record<string, never>)
              if (event.type === "inbox.updated") {
                void rpcRegistration.events.emit("inbox.updated", data)
              } else if (event.type === "presence.updated") {
                void rpcRegistration.events.emit("presence.updated", data)
              }
            },
            eventsAbort.signal,
          )
        } catch (error) {
          if (eventsAbort.signal.aborted) return
          if (isRetryableBridgeError(error)) {
            try {
              await refreshBridge()
            } catch {
              // keep retrying below
            }
          }
        }
        if (eventsAbort.signal.aborted) return
        await new Promise((resolve) => setTimeout(resolve, 2000))
      }
    }
    void streamEvents()

    const timer = setInterval(async () => {
      try {
        const next = await withBridge((client) => client.catalog())
        if (next.revision === current.revision) return
        current = next
        await Promise.all([ctx.tool.reload(), ctx.command.reload(), ctx.skill.reload()])
      } catch (error) {
        console.warn("acolyte: catalog refresh failed:", error instanceof BridgeError ? error.message : String(error))
      }
    }, CATALOG_POLL_MS)
    if (typeof timer.unref === "function") timer.unref()

    return async () => {
      eventsAbort.abort()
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
