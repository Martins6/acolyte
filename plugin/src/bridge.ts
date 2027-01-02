import { existsSync, readFileSync } from "node:fs"
import { homedir } from "node:os"
import path from "node:path"

export interface BridgeInfo {
  url: string
  token: string
  pid?: number
  version?: string
  protocol?: number
  workspace?: string
  startedAt?: string
}

export interface JsonSchema {
  type?: string
  properties?: Record<string, unknown>
  required?: string[]
  additionalProperties?: boolean | JsonSchema
  [key: string]: unknown
}

export interface ToolDescriptor {
  name: string
  description: string
  input: JsonSchema
  codemode: boolean
  idempotent: boolean
}

export interface CommandDescriptor {
  name: string
  description: string
}

export interface SkillDescriptor {
  id: string
  name: string
  description: string
  content: string
  autoinvoke?: boolean
}

export interface Catalog {
  protocol: number
  revision: string
  namespace: { name: string; description: string }
  tools: ToolDescriptor[]
  commands: CommandDescriptor[]
  skills: SkillDescriptor[]
}

export interface ToolResult {
  content: string
  metadata?: Record<string, unknown>
}

export interface CommandResult {
  text: string
}

export interface BridgeHealth {
  status: string
  version: string
  protocol: number
  workspace: string
}

export const SUPPORTED_BRIDGE_PROTOCOL = 1

export function assertCompatible(health: BridgeHealth): void {
  if (health.protocol !== SUPPORTED_BRIDGE_PROTOCOL) {
    throw new BridgeError(
      "incompatible_bridge",
      0,
      `acolyte sidecar bridge protocol ${health.protocol} is not supported (expected ${SUPPORTED_BRIDGE_PROTOCOL}); upgrade acolyte`,
    )
  }
}

export class BridgeError extends Error {
  readonly code: string
  readonly status: number

  constructor(code: string, status: number, message: string) {
    super(message)
    this.name = "BridgeError"
    this.code = code
    this.status = status
  }
}

export function homeDir(option?: string): string {
  const trimmed = option?.trim()
  if (trimmed) return trimmed
  const env = process.env.ACOLYTE_HOME?.trim()
  if (env) return env
  return path.join(homedir(), ".acolyte")
}

export function infoPath(home: string): string {
  return path.join(home, "run", "bridge.json")
}

function isLoopbackUrl(raw: string): boolean {
  let parsed: URL
  try {
    parsed = new URL(raw)
  } catch {
    return false
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return false
  const host = parsed.hostname
  return host === "127.0.0.1" || host === "localhost" || host === "::1" || host === "[::1]"
}

export function readBridgeInfo(home: string): BridgeInfo | null {
  let raw: string
  try {
    raw = readFileSync(infoPath(home), "utf8")
  } catch {
    return null
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return null
  }
  if (!parsed || typeof parsed !== "object") return null
  const info = parsed as Partial<BridgeInfo>
  if (typeof info.url !== "string" || typeof info.token !== "string") return null
  if (!info.token || !isLoopbackUrl(info.url)) return null
  return info as BridgeInfo
}

export function isAcolyteWorkspace(directory: string): boolean {
  return (
    existsSync(path.join(directory, ".acolyte")) &&
    existsSync(path.join(directory, ".acolyte.sqlite.db"))
  )
}

export function codemodeOptions(tool: ToolDescriptor): boolean | { idempotent: boolean } {
  if (!tool.codemode) return false
  return { idempotent: tool.idempotent }
}

export class BridgeClient {
  private readonly info: BridgeInfo

  constructor(info: BridgeInfo) {
    this.info = info
  }

  private async request<T>(pathname: string, init: RequestInit, signal?: AbortSignal): Promise<T> {
    const headers = new Headers(init.headers)
    headers.set("Authorization", `Bearer ${this.info.token}`)
    if (init.body !== undefined && !headers.has("Content-Type")) {
      headers.set("Content-Type", "application/json")
    }
    let response: Response
    try {
      response = await fetch(new URL(pathname, this.info.url), {
        ...init,
        headers,
        signal: signal ?? init.signal,
      })
    } catch (error) {
      if (signal?.aborted || (error instanceof Error && error.name === "AbortError")) {
        throw new BridgeError("aborted", 0, "bridge request aborted")
      }
      throw new BridgeError("unreachable", 0, `acolyte bridge unreachable: ${String(error)}`)
    }
    if (!response.ok) {
      let code = "http_error"
      let message = `bridge returned HTTP ${response.status}`
      try {
        const body = (await response.json()) as { error?: { code?: string; message?: string } }
        if (body.error?.code) code = body.error.code
        if (body.error?.message) message = body.error.message
      } catch {
        // keep defaults
      }
      throw new BridgeError(code, response.status, message)
    }
    return (await response.json()) as T
  }

  async health(signal?: AbortSignal): Promise<BridgeHealth> {
    return this.request<BridgeHealth>("/v1/health", { method: "GET" }, signal)
  }

  async catalog(signal?: AbortSignal): Promise<Catalog> {
    return this.request<Catalog>("/v1/catalog", { method: "GET" }, signal)
  }

  async callTool(name: string, input: unknown, signal?: AbortSignal): Promise<ToolResult> {
    const result = await this.request<ToolResult>(
      `/v1/tools/${encodeURIComponent(name)}`,
      { method: "POST", body: JSON.stringify(input ?? {}) },
      signal,
    )
    if (typeof result?.content !== "string") {
      throw new BridgeError("invalid_response", 0, "tool response missing string content")
    }
    return result
  }

  async callCommand(name: string, input: unknown, signal?: AbortSignal): Promise<CommandResult> {
    const result = await this.request<CommandResult>(
      `/v1/commands/${encodeURIComponent(name)}`,
      { method: "POST", body: JSON.stringify(input ?? {}) },
      signal,
    )
    if (typeof result?.text !== "string") {
      throw new BridgeError("invalid_response", 0, "command response missing string text")
    }
    return result
  }

  eventsUrl(since?: number): string {
    const url = new URL("/v1/events", this.info.url)
    if (since !== undefined) url.searchParams.set("since", String(since))
    return url.toString()
  }
}

export interface DiscoveredBridge {
  info: BridgeInfo
  client: BridgeClient
}

export function isRetryableBridgeError(error: unknown): boolean {
  return (
    error instanceof BridgeError &&
    (error.code === "unauthorized" || error.code === "unreachable")
  )
}

export function discoverBridge(options?: { home?: string }): DiscoveredBridge | null {
  const info = readBridgeInfo(homeDir(options?.home))
  if (!info) return null
  return { info, client: new BridgeClient(info) }
}
