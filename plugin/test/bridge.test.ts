import test from "node:test"
import assert from "node:assert/strict"
import { createServer } from "node:http"
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import path from "node:path"
import {
  BridgeClient,
  BridgeError,
  assertCompatible,
  codemodeOptions,
  discoverBridge,
  homeDir,
  infoPath,
  isAcolyteWorkspace,
  isRetryableBridgeError,
  readBridgeInfo,
  type BridgeInfo,
  type ToolDescriptor,
} from "../src/bridge.ts"

function tempHome(): string {
  return mkdtempSync(path.join(tmpdir(), "acolyte-plugin-test-"))
}

test("homeDir precedence: option, env, default", () => {
  const prev = process.env.ACOLYTE_HOME
  try {
    delete process.env.ACOLYTE_HOME
    assert.match(homeDir(), /\.acolyte$/)
    process.env.ACOLYTE_HOME = "/tmp/env-home"
    assert.equal(homeDir(), "/tmp/env-home")
    assert.equal(homeDir("/tmp/opt-home"), "/tmp/opt-home")
  } finally {
    if (prev === undefined) delete process.env.ACOLYTE_HOME
    else process.env.ACOLYTE_HOME = prev
  }
})

test("readBridgeInfo validates file, token, and loopback URL", () => {
  const home = tempHome()
  try {
    assert.equal(readBridgeInfo(home), null)
    mkdirSync(path.join(home, "run"), { recursive: true })
    writeFileSync(infoPath(home), "{not json")
    assert.equal(readBridgeInfo(home), null)
    writeFileSync(infoPath(home), JSON.stringify({ url: "http://example.com:1234", token: "t" }))
    assert.equal(readBridgeInfo(home), null)
    writeFileSync(infoPath(home), JSON.stringify({ url: "http://127.0.0.1:1234", token: "" }))
    assert.equal(readBridgeInfo(home), null)
    writeFileSync(infoPath(home), JSON.stringify({ url: "http://127.0.0.1:1234", token: "tok", protocol: 1 }))
    const info = readBridgeInfo(home)
    assert.equal(info?.url, "http://127.0.0.1:1234")
    assert.equal(info?.token, "tok")
    assert.equal(info?.protocol, 1)
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
})

test("discoverBridge returns null without a discovery file", () => {
  const home = tempHome()
  try {
    assert.equal(discoverBridge({ home }), null)
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
})

test("isAcolyteWorkspace requires marker directory and store", () => {
  const dir = mkdtempSync(path.join(tmpdir(), "acolyte-ws-"))
  try {
    assert.equal(isAcolyteWorkspace(dir), false)
    mkdirSync(path.join(dir, ".acolyte"))
    assert.equal(isAcolyteWorkspace(dir), false)
    writeFileSync(path.join(dir, ".acolyte.sqlite.db"), "")
    assert.equal(isAcolyteWorkspace(dir), true)
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test("isRetryableBridgeError identifies stale-token/unreachable bridge failures", () => {
  assert.equal(isRetryableBridgeError(new BridgeError("unauthorized", 401, "nope")), true)
  assert.equal(isRetryableBridgeError(new BridgeError("unreachable", 0, "down")), true)
  assert.equal(isRetryableBridgeError(new BridgeError("not_found", 404, "missing")), false)
  assert.equal(isRetryableBridgeError(new Error("other")), false)
})

test("discoverBridge reflects a restarted bridge token", () => {
  const home = tempHome()
  try {
    mkdirSync(path.join(home, "run"), { recursive: true })
    writeFileSync(infoPath(home), JSON.stringify({ url: "http://127.0.0.1:1234", token: "old" }))
    const first = discoverBridge({ home })
    assert.equal(first?.info.token, "old")
    writeFileSync(infoPath(home), JSON.stringify({ url: "http://127.0.0.1:2345", token: "new" }))
    const second = discoverBridge({ home })
    assert.equal(second?.info.token, "new")
    assert.equal(second?.info.url, "http://127.0.0.1:2345")
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
})

test("assertCompatible rejects unsupported bridge protocols", () => {
  assert.doesNotThrow(() => assertCompatible({ status: "ok", version: "v1", protocol: 1, workspace: "/ws" }))
  assert.throws(
    () => assertCompatible({ status: "ok", version: "v1", protocol: 2, workspace: "/ws" }),
    (error: unknown) => error instanceof BridgeError && error.code === "incompatible_bridge",
  )
})

test("codemodeOptions respects codemode and idempotency flags", () => {
  const base: ToolDescriptor = {
    name: "x",
    description: "x",
    input: { type: "object" },
    codemode: true,
    idempotent: true,
  }
  assert.deepEqual(codemodeOptions(base), { idempotent: true })
  assert.deepEqual(codemodeOptions({ ...base, idempotent: false }), { idempotent: false })
  assert.equal(codemodeOptions({ ...base, codemode: false }), false)
})

test("BridgeClient talks to an authenticated bridge and maps errors", async () => {
  const seen: Array<{ url?: string; auth?: string; body?: string }> = []
  const server = createServer((req, res) => {
    let body = ""
    req.on("data", (chunk) => (body += chunk))
    req.on("end", () => {
      seen.push({ url: req.url, auth: req.headers.authorization, body })
      if (req.headers.authorization !== "Bearer good-token") {
        res.writeHead(401, { "content-type": "application/json" })
        res.end(JSON.stringify({ error: { code: "unauthorized", message: "bad token" } }))
        return
      }
      res.setHeader("content-type", "application/json")
      if (req.url === "/v1/health") {
        res.end(JSON.stringify({ status: "ok", version: "v1", protocol: 1, workspace: "/ws" }))
      } else if (req.url === "/v1/catalog") {
        res.end(
          JSON.stringify({
            protocol: 1,
            revision: "abc",
            namespace: { name: "acolyte", description: "tools" },
            tools: [],
            commands: [],
            skills: [],
          }),
        )
      } else if (req.url === "/v1/tools/status") {
        res.end(JSON.stringify({ content: "ok", metadata: { protocol: 1 } }))
      } else if (req.url === "/v1/tools/broken") {
        res.end(JSON.stringify({ content: 42 }))
      } else if (req.url === "/v1/commands/acolyte") {
        res.end(JSON.stringify({ text: "prefixed" }))
      } else if (req.url === "/v1/tools/slow") {
        setTimeout(() => res.end(JSON.stringify({ content: "late" })), 200)
      } else if (req.url === "/v1/tools/missing") {
        res.writeHead(404)
        res.end(JSON.stringify({ error: { code: "not_found", message: "unknown tool" } }))
      } else {
        res.writeHead(404)
        res.end(JSON.stringify({ error: { code: "not_found", message: "no route" } }))
      }
    })
  })
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve))
  const address = server.address()
  if (!address || typeof address === "string") throw new Error("no address")
  const info: BridgeInfo = {
    url: `http://127.0.0.1:${address.port}`,
    token: "good-token",
    protocol: 1,
  }
  const client = new BridgeClient(info)
  try {
    const health = await client.health()
    assert.equal(health.status, "ok")
    const catalog = await client.catalog()
    assert.equal(catalog.revision, "abc")
    const tool = await client.callTool("status", {})
    assert.equal(tool.content, "ok")
    assert.equal(tool.metadata?.protocol, 1)
    const command = await client.callCommand("acolyte", { text: "hi" })
    assert.equal(command.text, "prefixed")
    assert.equal(seen[0].auth, "Bearer good-token")
    assert.equal(seen.find((s) => s.url === "/v1/commands/acolyte")?.body, '{"text":"hi"}')

    await assert.rejects(
      () => client.callTool("missing", {}),
      (error: unknown) =>
        error instanceof BridgeError && error.code === "not_found" && error.status === 404,
    )
    await assert.rejects(
      () => client.callTool("broken", {}),
      (error: unknown) => error instanceof BridgeError && error.code === "invalid_response",
    )
    await assert.rejects(
      () => client.callCommand("nope", {}),
      (error: unknown) => error instanceof BridgeError && error.code === "not_found",
    )

    const controller = new AbortController()
    controller.abort()
    await assert.rejects(
      () => client.callTool("status", {}, controller.signal),
      (error: unknown) => error instanceof BridgeError && error.code === "aborted",
    )

    const badClient = new BridgeClient({ ...info, token: "bad-token" })
    await assert.rejects(
      () => badClient.health(),
      (error: unknown) => error instanceof BridgeError && error.code === "unauthorized" && error.status === 401,
    )

    assert.equal(client.eventsUrl(7), `${info.url}/v1/events?since=7`)
  } finally {
    server.close()
  }

  await assert.rejects(
    () => client.health(),
    (error: unknown) => error instanceof BridgeError && error.code === "unreachable",
  )
})
