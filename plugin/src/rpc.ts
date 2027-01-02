import { Rpc } from "@opencode/plugin/rpc"

// Acolyte plugin RPC contract. The TUI/Desktop parts call these methods with
// an explicit workspace location; the server plugin instance for that location
// proxies them to the sidecar bridge.
export const Acolyte = Rpc.define({
  id: "acolyte.v1",
  methods: {
    "status.get": {
      input: { type: "object", properties: {}, additionalProperties: false },
      output: {
        type: "object",
        properties: {
          version: { type: "string" },
          workspace: { type: "string" },
          protocol: { type: "number" },
          catalogRevision: { type: "string" },
        },
        required: ["version", "workspace", "protocol", "catalogRevision"],
        additionalProperties: false,
      },
    },
    "delivery.list": {
      input: {
        type: "object",
        properties: {
          all: { type: "boolean" },
          workspace: { type: "string" },
          agent: { type: "string" },
          after: { type: "number" },
          limit: { type: "number" },
        },
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: {
          deliveries: { type: "array", items: { type: "object" } },
          revision: { type: "number" },
        },
        required: ["deliveries", "revision"],
        additionalProperties: false,
      },
    },
    "delivery.markRead": {
      input: {
        type: "object",
        properties: { id: { type: "string" }, clientId: { type: "string" } },
        required: ["id"],
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: { ok: { type: "boolean" } },
        required: ["ok"],
        additionalProperties: false,
      },
    },
    "delivery.prepareReply": {
      input: {
        type: "object",
        properties: { id: { type: "string" } },
        required: ["id"],
        additionalProperties: false,
      },
      output: { type: "object", additionalProperties: true },
    },
    "delivery.reply": {
      input: {
        type: "object",
        properties: {
          id: { type: "string" },
          text: { type: "string" },
          includeContext: { type: "boolean" },
          delivery: { type: "string" },
        },
        required: ["id", "text"],
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: {
          ok: { type: "boolean" },
          sessionId: { type: "string" },
          thread: { type: "string" },
          messageId: { type: "string" },
        },
        additionalProperties: true,
      },
    },
    "presence.register": {
      input: {
        type: "object",
        properties: {
          clientId: { type: "string" },
          installId: { type: "string" },
          incarnationId: { type: "string" },
          surface: { type: "string" },
          server: { type: "string" },
          location: { type: "string" },
          workspace: { type: "string" },
          focused: { type: "boolean" },
          hidden: { type: "boolean" },
          minimized: { type: "boolean" },
          activeSessionId: { type: "string" },
          capabilities: { type: "object" },
        },
        required: ["clientId", "surface"],
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: { ok: { type: "boolean" } },
        required: ["ok"],
        additionalProperties: false,
      },
    },
    "presence.heartbeat": {
      input: {
        type: "object",
        properties: {
          clientId: { type: "string" },
          installId: { type: "string" },
          incarnationId: { type: "string" },
          surface: { type: "string" },
          server: { type: "string" },
          location: { type: "string" },
          workspace: { type: "string" },
          focused: { type: "boolean" },
          hidden: { type: "boolean" },
          minimized: { type: "boolean" },
          visible: { type: "boolean" },
          activeSessionId: { type: "string" },
        },
        required: ["clientId"],
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: { ok: { type: "boolean" }, present: { type: "boolean" } },
        required: ["ok", "present"],
        additionalProperties: false,
      },
    },
    "presence.unregister": {
      input: {
        type: "object",
        properties: { clientId: { type: "string" } },
        required: ["clientId"],
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: { ok: { type: "boolean" } },
        required: ["ok"],
        additionalProperties: false,
      },
    },
    "presence.list": {
      input: { type: "object", properties: {}, additionalProperties: false },
      output: {
        type: "object",
        properties: { clients: { type: "array", items: { type: "object" } } },
        required: ["clients"],
        additionalProperties: false,
      },
    },
    "notify.claim": {
      input: {
        type: "object",
        properties: {
          id: { type: "string" },
          clientId: { type: "string" },
          leaseSeconds: { type: "number" },
        },
        required: ["id", "clientId"],
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: { claimed: { type: "boolean" } },
        required: ["claimed"],
        additionalProperties: false,
      },
    },
    "notify.result": {
      input: {
        type: "object",
        properties: {
          id: { type: "string" },
          clientId: { type: "string" },
          result: { type: "string" },
          reason: { type: "string" },
        },
        required: ["id", "clientId", "result"],
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: { ok: { type: "boolean" } },
        required: ["ok"],
        additionalProperties: false,
      },
    },
  },
  events: {
    "inbox.updated": {
      schema: {
        type: "object",
        properties: {
          deliveryId: { type: "string" },
          revision: { type: "number" },
          read: { type: "boolean" },
          notify: { type: "string" },
        },
        additionalProperties: true,
      },
    },
    "presence.updated": {
      schema: {
        type: "object",
        properties: {
          clientId: { type: "string" },
          removed: { type: "boolean" },
        },
        additionalProperties: true,
      },
    },
  },
} as const)
