import { Rpc } from "@opencode/plugin/rpc"

// Acolyte plugin RPC contract. Slice 1 defines the versioned id and a status
// method; the delivery/presence/persona/handoff methods are added by their
// slices. Every client call must pass an explicit workspace location.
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
  },
  events: {},
} as const)
