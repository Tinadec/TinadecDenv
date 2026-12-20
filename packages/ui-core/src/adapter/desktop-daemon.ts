import { API_ROUTE_SPECS, LocalApiDefaults } from '../generated/contracts.gen'
import {
  createRestClient,
  fillPath,
  type ApiRouteName,
  type DenvApiError,
  type RestCallOptions,
  type RestClient,
} from './rest'
import type {
  AdapterCommand,
  AdapterEvent,
  AdapterEventHandler,
  AdapterStartConfig,
  AdapterStatus,
  IDenvClientAdapter,
  SendImRequest,
} from './types'

export interface DesktopDaemonOptions {
  /** Loopback denv-clientd; the renderer reaches it through the native host bridge. */
  daemonUrl?: string
  /** Official Hub base URL for official/shared scoped routes. */
  officialUrl: string
  channelId: string
  /** Current user's session JWT, used only for official/shared REST. */
  getAccessToken?: () => string | null
  /** Loopback credential, never sent to the official Hub. */
  getLocalToken?: () => string | null
  onUnauthorized?: (error: DenvApiError) => void
}

interface LocalWsEnvelope {
  event_type: string
  channel_id?: string
  payload?: unknown
}

function isLocalWsEnvelope(value: unknown): value is LocalWsEnvelope {
  return typeof value === 'object' && value !== null && typeof (value as LocalWsEnvelope).event_type === 'string'
}

function toWsUrl(httpUrl: string): string {
  return httpUrl.replace(/^http/, 'ws')
}

function createDeferred<T>(): {
  promise: Promise<T>
  resolve: (value: T | PromiseLike<T>) => void
  reject: (reason?: unknown) => void
} {
  let resolve!: (value: T | PromiseLike<T>) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const OFFICIAL_ROUTES = new Set<string>()
for (const spec of API_ROUTE_SPECS) {
  if (spec.scope === 'official' || spec.scope === 'shared') OFFICIAL_ROUTES.add(spec.name)
}

const INITIAL_RETRY_DELAY_MS = 500
const MAX_RETRY_DELAY_MS = 30_000
const COMMAND_TIMEOUT_MS = 15_000

export function createDesktopDaemonAdapter(options: DesktopDaemonOptions): IDenvClientAdapter {
  const daemonUrl = (options.daemonUrl ?? `http://127.0.0.1:${LocalApiDefaults.DefaultPort}`).replace(/\/$/, '')
  const officialUrl = options.officialUrl.replace(/\/$/, '')
  const eventHandlers = new Set<AdapterEventHandler>()
  const statusHandlers = new Set<(status: AdapterStatus) => void>()
  const errorLog: Array<{ code: string; message: string }> = []

  let socket: WebSocket | null = null
  let currentStatus: AdapterStatus = 'idle'
  let activeChannelId = options.channelId
  let activeConfigKey: string | null = null
  let activeToken = ''
  let generation = 0
  let retryTimer: ReturnType<typeof setTimeout> | null = null
  let retryDelayMs = INITIAL_RETRY_DELAY_MS
  let commandSequence = 0
  const pendingCommands = new Map<string, {
    channelId: string
    resolve: (value: unknown) => void
    reject: (error: Error) => void
    timer: ReturnType<typeof setTimeout>
  }>()

  const officialRest = createRestClient({
    baseUrl: officialUrl,
    getAccessToken: options.getAccessToken,
    onUnauthorized: options.onUnauthorized,
    fetchImpl: (input, init) => globalThis.fetch(input, init),
  })
  const daemonRest = createRestClient({
    baseUrl: daemonUrl,
    getAccessToken: options.getLocalToken ?? (() => activeToken),
    onUnauthorized: options.onUnauthorized,
    fetchImpl: (input, init) => globalThis.fetch(input, init),
    resolvePath: (spec, pathParams) => {
      const filled = fillPath(spec.path, pathParams)
      if (spec.scope === 'channel') {
        return `${daemonUrl}/api/v1/channels/${encodeURIComponent(activeChannelId)}/${filled.replace(/^\/api\/v1\//, '')}`
      }
      return `${daemonUrl}${filled}`
    },
  })
  const rest: RestClient = {
    call<TResponse, TBody = never>(name: ApiRouteName, callOptions?: RestCallOptions<TBody>): Promise<TResponse> {
      const client = OFFICIAL_ROUTES.has(name) ? officialRest : daemonRest
      return client.call<TResponse, TBody>(name, callOptions)
    },
  }

  function setStatus(next: AdapterStatus): void {
    if (next === currentStatus) return
    currentStatus = next
    for (const handler of statusHandlers) {
      // A handler can stop or switch synchronously; never deliver a superseded status.
      if (currentStatus !== next) return
      handler(next)
    }
  }

  function emit(event: AdapterEvent): void {
    for (const handler of eventHandlers) handler(event)
  }

  function rejectPendingCommands(message: string): void {
    for (const pending of pendingCommands.values()) {
      clearTimeout(pending.timer)
      pending.reject(new Error(message))
    }
    pendingCommands.clear()
  }

  function cancelConnection(): void {
    generation += 1
    rejectPendingCommands('Local WS connection stopped')
    if (retryTimer !== null) {
      clearTimeout(retryTimer)
      retryTimer = null
    }
    const previous = socket
    socket = null
    previous?.close()
  }

  function scheduleRetry(connectionGeneration: number): void {
    if (connectionGeneration !== generation || activeConfigKey === null || retryTimer !== null) return
    retryTimer = setTimeout(() => {
      retryTimer = null
      if (connectionGeneration === generation && activeConfigKey !== null) connect(connectionGeneration)
    }, retryDelayMs)
    retryDelayMs = Math.min(retryDelayMs * 2, MAX_RETRY_DELAY_MS)
  }

  function connect(connectionGeneration: number): void {
    if (connectionGeneration !== generation || activeConfigKey === null || socket !== null) return
    setStatus('booting')
    // A status subscriber can stop or switch the adapter synchronously.
    if (connectionGeneration !== generation || activeConfigKey === null) return

    let currentSocket: WebSocket
    try {
      currentSocket = new WebSocket(`${toWsUrl(daemonUrl)}/local/ws?token=${encodeURIComponent(activeToken)}`)
    } catch (error) {
      errorLog.push({ code: 'local_ws_error', message: String(error) })
      setStatus('error')
      scheduleRetry(connectionGeneration)
      return
    }
    socket = currentSocket
    const isCurrent = () => connectionGeneration === generation && socket === currentSocket

    currentSocket.onopen = () => {
      if (!isCurrent()) return
      retryDelayMs = INITIAL_RETRY_DELAY_MS
      // This authenticates only the loopback transport, not the upstream channel.
      setStatus('ready')
    }
    currentSocket.onclose = () => {
      if (!isCurrent()) return
      socket = null
      rejectPendingCommands('Local WS disconnected before command acknowledgement')
      setStatus('error')
      scheduleRetry(connectionGeneration)
    }
    currentSocket.onerror = () => {
      if (!isCurrent()) return
      errorLog.push({ code: 'local_ws_error', message: `Failed to reach ${daemonUrl}/local/ws` })
      socket = null
      rejectPendingCommands('Local WS failed before command acknowledgement')
      currentSocket.close()
      setStatus('error')
      scheduleRetry(connectionGeneration)
    }
    currentSocket.onmessage = (message: MessageEvent) => {
      if (!isCurrent()) return
      let parsed: unknown
      try {
        parsed = JSON.parse(String(message.data))
      } catch {
        errorLog.push({ code: 'invalid_event_json', message: String(message.data) })
        return
      }
      if (!isLocalWsEnvelope(parsed)) return
      if (parsed.event_type === 'command.result' && typeof parsed.payload === 'object' && parsed.payload !== null) {
        const result = parsed.payload as { request_id?: unknown; ok?: unknown; error?: { code?: unknown; message?: unknown } }
        if (typeof result.request_id === 'string' && typeof result.ok === 'boolean') {
          const pending = pendingCommands.get(result.request_id)
          if (pending && pending.channelId === parsed.channel_id) {
            pendingCommands.delete(result.request_id)
            clearTimeout(pending.timer)
            if (result.ok) pending.resolve(undefined)
            else pending.reject(new Error(typeof result.error?.message === 'string' ? result.error.message : 'Local command failed'))
          }
        }
      }
      if (parsed.event_type === 'channel.wire_event' && parsed.channel_id === activeChannelId &&
        typeof parsed.payload === 'object' && parsed.payload !== null && 'op' in parsed.payload) {
        if (parsed.payload.op === 'ctrl.hello_ok') setStatus('ws_connected')
        else if (parsed.payload.op === 'ctrl.error') setStatus('auth_error')
        else if (parsed.payload.op === 'ctrl.disconnected') setStatus('ready')
      }
      if (isCurrent()) emit({ type: parsed.event_type, channel_id: parsed.channel_id, payload: parsed.payload })
    }
  }

  return {
    kind: 'desktop-daemon',
    rest,
    get status() {
      return currentStatus
    },
    get errors() {
      return errorLog
    },

    async start(config: AdapterStartConfig): Promise<void> {
      const nextKey = JSON.stringify([
        config.userId, config.deviceId, config.channelId, config.baseUrl ?? '', config.wsUrl, config.token,
      ])
      if (activeConfigKey === nextKey && (socket !== null || retryTimer !== null)) return
      cancelConnection()
      activeConfigKey = nextKey
      activeChannelId = config.channelId
      activeToken = config.token
      retryDelayMs = INITIAL_RETRY_DELAY_MS
      connect(generation)
    },

    async stop(): Promise<void> {
      activeConfigKey = null
      activeToken = ''
      cancelConnection()
      setStatus('idle')
    },

    onEvent(handler: AdapterEventHandler): () => void {
      eventHandlers.add(handler)
      return () => eventHandlers.delete(handler)
    },

    onStatus(handler: (status: AdapterStatus) => void): () => void {
      statusHandlers.add(handler)
      return () => statusHandlers.delete(handler)
    },

    async sendIm(request: SendImRequest): Promise<void> {
      await this.command({
        op: 'im.send',
        channel_id: request.channel_id,
        data: {
          client_msg_id: request.client_msg_id,
          conversation_id: request.conversation_id,
          kind: request.kind,
          body: request.body_text,
        },
      })
    },

    async command(command: AdapterCommand): Promise<unknown> {
      if (!socket || socket.readyState !== WebSocket.OPEN) {
        throw new Error('Local WS is not connected')
      }
      const currentSocket = socket
      const requestId = `${generation}:${++commandSequence}`
      const { promise, resolve, reject } = createDeferred<unknown>()
      const timer = setTimeout(() => {
        pendingCommands.delete(requestId)
        reject(new Error('Local command acknowledgement timed out'))
      }, COMMAND_TIMEOUT_MS)
      pendingCommands.set(requestId, { channelId: command.channel_id, resolve, reject, timer })
      try {
        currentSocket.send(JSON.stringify({
          command: command.op,
          channel_id: command.channel_id,
          request_id: requestId,
          payload: command.data,
        }))
      } catch (error) {
        pendingCommands.delete(requestId)
        clearTimeout(timer)
        reject(error)
      }
      return promise
    },
  }
}
