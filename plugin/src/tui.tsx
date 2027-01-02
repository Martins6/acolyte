/** @jsxImportSource @opentui/solid */
import { For, Show, createSignal, onCleanup, onMount } from "solid-js"
import { randomUUID } from "node:crypto"
import { Plugin, usePlugin } from "@opencode/plugin/tui"
import { Acolyte } from "./rpc.ts"

type TuiContext = ReturnType<typeof usePlugin>
type DeliveryItem = {
  id: string
  agent: string
  workspace: string
  source: string
  sessionId?: string
  title?: string
  body: string
  level: string
  revision: number
  createdAt: string
  readAt?: string
}
type PresenceItem = {
  clientId: string
  installId: string
  incarnationId: string
  surface: string
  server?: string
  location?: string
  workspace?: string
  focused: boolean
  hidden: boolean
  minimized: boolean
  activeSessionId?: string
}

function directoryOf(context: TuiContext): string {
  return context.location?.directory ?? context.data.location.default().directory
}

function rpcOptions(context: TuiContext) {
  return { location: { directory: directoryOf(context) } }
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error)
}

type DeliveryListRpc = {
  "delivery.list": (
    input: { after?: number; limit?: number },
    options: { location: { directory: string } },
  ) => Promise<unknown>
}

async function loadDeliveriesWith(
  rpc: DeliveryListRpc,
  options: { location: { directory: string } },
): Promise<DeliveryItem[]> {
  const all: DeliveryItem[] = []
  let after = 0
  for (;;) {
    const res = (await rpc["delivery.list"]({ after, limit: 100 }, options)) as {
      deliveries?: DeliveryItem[]
    }
    const list = res.deliveries ?? []
    all.push(...list)
    if (list.length < 100) break
    const next = list[list.length - 1]?.revision ?? after
    if (next <= after) break
    after = next
  }
  return all
}

function AcolytePage() {
  const context = usePlugin()
  const rpc = context.client.rpc(Acolyte)
  const [deliveries, setDeliveries] = createSignal<DeliveryItem[]>([])
  const [clients, setClients] = createSignal<PresenceItem[]>([])
  const [error, setError] = createSignal("")

  const refresh = async () => {
    try {
      const [list, presence] = await Promise.all([
        loadDeliveriesWith(rpc as unknown as DeliveryListRpc, rpcOptions(context)),
        rpc["presence.list"]({}, rpcOptions(context)),
      ])
      setDeliveries(list)
      setClients(((presence as { clients?: PresenceItem[] }).clients ?? []))
      setError("")
    } catch (err) {
      setError(errorText(err))
    }
  }

  onMount(() => {
    void refresh()
    const offInbox = rpc.events.on("inbox.updated", () => {
      void refresh()
    })
    const offPresence = rpc.events.on("presence.updated", () => {
      void refresh()
    })
    const timer = setInterval(() => {
      void refresh()
    }, 5000)
    onCleanup(() => {
      offInbox()
      offPresence()
      clearInterval(timer)
    })
  })

  return (
    <box flexDirection="column" flexGrow={1} paddingLeft={2} paddingRight={2} paddingTop={1} paddingBottom={1}>
      <text>Acolyte inbox</text>
      <Show when={error()}>
        <text>{`error: ${error()}`}</text>
      </Show>
      <text>{`UIs connected: ${clients().length}`}</text>
      <For each={clients()}>
        {(client) => (
          <text>
            {`  · ${client.surface} ${client.clientId}${client.focused ? " (focused)" : ""}${client.minimized ? " (minimized)" : ""}${client.activeSessionId ? ` · session ${client.activeSessionId}` : ""}`}
          </text>
        )}
      </For>
      <text> </text>
      <For each={deliveries()}>
        {(d) => (
          <text>
            {`${d.readAt ? "✓" : "•"} [${d.source}] ${d.agent}: ${d.title || d.body.slice(0, 100)}${d.readAt ? "" : "  (unread)"}`}
          </text>
        )}
      </For>
      <Show when={deliveries().length === 0}>
        <text>No deliveries yet.</text>
      </Show>
      <text> </text>
      <text>Use /acolyte-reply &lt;delivery-id&gt; to reply; /acolyte reopens this page.</text>
    </box>
  )
}

export default Plugin.define({
  id: "acolyte.tui",
  setup(context) {
    const rpc = context.client.rpc(Acolyte)
    const opts = () => rpcOptions(context)

    const [install, mutateInstall] = context.storage.store("acolyte-install", { initial: { id: "" } })
    let installId = install.id
    if (!installId) {
      installId = randomUUID()
      void mutateInstall((draft) => {
        draft.id = installId
      })
    }
    const [incarnation] = context.storage.memory("acolyte-incarnation", { initial: { id: randomUUID() } })
    const incarnationId = incarnation.id
    const clientId = `${installId}/${incarnationId}`

    const [unread, setUnread] = createSignal(0)
    const seen = new Set<string>()
    let initialized = false

    const notifyDelivery = async (d: DeliveryItem) => {
      try {
        const claim = (await rpc["notify.claim"]({ id: d.id, clientId, leaseSeconds: 30 }, opts())) as {
          claimed?: boolean
        }
        if (!claim.claimed) return
        const message = (d.title || d.body).slice(0, 140)
        const result = await context.attention.notify({
          title: `Acolyte · ${d.agent}`,
          message,
          notification: { when: "blurred" },
          sound: { when: "blurred" },
        })
        if (result.ok) {
          await rpc["notify.result"]({ id: d.id, clientId, result: "dispatched" }, opts())
          return
        }
        const reason = result.skipped ?? "unknown"
        if (reason === "focused") {
          context.ui.toast.show({ title: `Acolyte · ${d.agent}`, message })
          await rpc["notify.result"]({ id: d.id, clientId, result: "dispatched", reason: "toast" }, opts())
          return
        }
        await rpc["notify.result"]({ id: d.id, clientId, result: "skipped", reason }, opts())
      } catch {
        // notification failures never break the inbox
      }
    }

    const refreshInbox = async () => {
      try {
        const list = await loadDeliveriesWith(rpc as unknown as DeliveryListRpc, opts())
        setUnread(list.filter((d) => !d.readAt).length)
        const fresh = list.filter((d) => !seen.has(d.id))
        for (const d of list) seen.add(d.id)
        if (!initialized) {
          initialized = true
          return
        }
        for (const d of fresh) {
          if (d.readAt || d.level === "silent") continue
          void notifyDelivery(d)
        }
      } catch {
        // sidecar unavailable: keep the last known badge
      }
    }

    const registerPresence = async () => {
      try {
        await rpc["presence.register"](
          {
            clientId,
            installId,
            incarnationId,
            surface: "tui",
            location: directoryOf(context),
            workspace: directoryOf(context),
            focused: false,
            hidden: false,
            minimized: false,
            capabilities: { attention: true, toast: true },
          },
          opts(),
        )
      } catch {
        // presence is best-effort
      }
    }

    void registerPresence()
    void refreshInbox()

    const heartbeat = setInterval(async () => {
      try {
        const res = (await rpc["presence.heartbeat"](
          {
            clientId,
            installId,
            incarnationId,
            surface: "tui",
            location: directoryOf(context),
            workspace: directoryOf(context),
          },
          opts(),
        )) as { present?: boolean }
        if (!res.present) await registerPresence()
      } catch {
        // ignore transient bridge errors
      }
    }, 15000)
    const inboxTimer = setInterval(() => {
      void refreshInbox()
    }, 5000)
    const offInbox = rpc.events.on("inbox.updated", () => {
      void refreshInbox()
    })

    const unregisterRoute = context.ui.router.register({
      name: "acolyte",
      render: () => <AcolytePage />,
    })
    const unregisterSlot = context.ui.slot({
      append: "home.footer.status",
      render: () => <text>{unread() > 0 ? `✉ ${unread()} Acolyte` : ""}</text>,
    })

    context.keymap.layer(() => ({
      mode: "global",
      priority: 20,
      commands: [
        {
          id: "acolyte.tui.open",
          title: "Acolyte: open inbox",
          description: "Open the Acolyte deliveries and connected UIs page",
          group: "Acolyte",
          palette: true,
          slash: { name: "acolyte" },
          run: () => {
            context.ui.router.navigate({ type: "plugin", name: "acolyte" })
          },
        },
        {
          id: "acolyte.tui.markRead",
          title: "Acolyte: mark a delivery read",
          description: "Mark an Acolyte delivery read and refresh the unread badge",
          group: "Acolyte",
          palette: true,
          slash: { name: "acolyte-read", arguments: true },
          run: async (input) => {
            let id = (input ?? "").trim()
            if (!id) {
              id =
                (
                  await context.ui.dialog.prompt({
                    title: "Acolyte delivery id to mark read",
                    placeholder: "dlv_...",
                  })
                )?.trim() ?? ""
            }
            if (!id) return
            try {
              await rpc["delivery.markRead"]({ id, clientId }, opts())
              context.ui.toast.show({ message: "Marked read", variant: "success" })
              void refreshInbox()
            } catch (err) {
              context.ui.toast.show({ message: `Mark read failed: ${errorText(err)}`, variant: "error" })
            }
          },
        },
        {
          id: "acolyte.tui.openDelivery",
          title: "Acolyte: open a delivery's chat session",
          description: "Open the agent's marked interactive chat session for a delivery",
          group: "Acolyte",
          palette: true,
          slash: { name: "acolyte-open", arguments: true },
          run: async (input) => {
            let id = (input ?? "").trim()
            if (!id) {
              id =
                (
                  await context.ui.dialog.prompt({
                    title: "Acolyte delivery id to open",
                    placeholder: "dlv_...",
                  })
                )?.trim() ?? ""
            }
            if (!id) return
            try {
              const prepared = (await rpc["delivery.prepareReply"]({ id }, opts())) as { sessionId?: string }
              const sessionId = prepared.sessionId
              if (!sessionId) {
                context.ui.toast.show({ message: "No interactive session available", variant: "warning" })
                return
              }
              const opened = context.ui.tabs.enabled() && context.ui.tabs.focus(sessionId)
              if (!opened) context.ui.router.navigate({ type: "session", sessionID: sessionId })
            } catch (err) {
              context.ui.toast.show({ message: `Open failed: ${errorText(err)}`, variant: "error" })
            }
          },
        },
        {
          id: "acolyte.tui.reply",
          title: "Acolyte: reply to a delivery",
          description: "Send a user reply to an Acolyte delivery's interactive session",
          group: "Acolyte",
          palette: true,
          slash: { name: "acolyte-reply", arguments: true },
          run: async (input) => {
            let id = (input ?? "").trim()
            if (!id) {
              id =
                (
                  await context.ui.dialog.prompt({
                    title: "Acolyte delivery id",
                    placeholder: "dlv_...",
                  })
                )?.trim() ?? ""
            }
            if (!id) return
            const text = await context.ui.dialog.prompt({
              title: "Reply text",
              placeholder: "Type your reply",
            })
            if (!text || !text.trim()) return
            const includeContext =
              (await context.ui.dialog.confirm({
                title: "Include delivery context?",
                message:
                  "Include the delivery text as an escaped, provenance-tagged untrusted block? Only include it if you trust the source.",
                label: { confirm: "Include", cancel: "Text only" },
              })) ?? false
            const confirmed = await context.ui.dialog.confirm({
              title: "Send reply",
              message: "Send this as your message to the agent's interactive session?",
              label: { confirm: "Send", cancel: "Cancel" },
            })
            if (!confirmed) return
            try {
              await rpc["delivery.reply"](
                {
                  id,
                  text: text.trim(),
                  includeContext,
                  delivery: "queue",
                },
                opts(),
              )
              context.ui.toast.show({ message: "Reply queued", variant: "success" })
              void refreshInbox()
            } catch (err) {
              context.ui.toast.show({ message: `Reply failed: ${errorText(err)}`, variant: "error" })
            }
          },
        },
      ],
    }))

    return () => {
      clearInterval(heartbeat)
      clearInterval(inboxTimer)
      offInbox()
      unregisterRoute()
      unregisterSlot()
      void rpc["presence.unregister"]({ clientId }, opts()).catch(() => {})
    }
  },
})
