import { createRestClient, type DenvApiError, type RestClient } from './rest'
import type {
  AdapterCommand,
  AdapterEvent,
  AdapterEventHandler,
  AdapterStartConfig,
  AdapterStatus,
  IDenvClientAdapter,
  SendImRequest,
} from './types'

export const WorkerOp = {
  ChannelRegister: 'channel.register',
  ChannelConnect: 'channel.connect',
  ChannelDisconnect: 'channel.disconnect',
  ChannelStatus: 'channel.status',
  ChannelSendWireFrame: 'channel.send_wire_frame',
  ImSend: 'im.send',
  ImApplyGapFill: 'im.apply_gap_fill',
  OutboxList: 'outbox.list',
  OutboxReplay: 'outbox.replay',
  CacheUpsertConversations: 'cache.upsert_conversations',
  CacheListConversations: 'cache.list_conversations',
  CacheUpsertMessages: 'cache.upsert_messages',
  CacheListMessages: 'cache.list_messages',
  CacheUpsertTodayInbox: 'cache.upsert_today_inbox',
  CacheRemoveTodayInboxItem: 'cache.remove_today_inbox_item',
  CacheGetTodayInbox: 'cache.get_today_inbox',
  VaultGet: 'vault.get',
  VaultSet: 'vault.set',
  VaultDelete: 'vault.delete',
  PermEvaluateResource: 'perm.evaluate_resource',
  PermEvaluateAgent: 'perm.evaluate_agent',
  P2pInitReceive: 'p2p.init_receive',
  P2pGetMissingChunks: 'p2p.get_missing_chunks',
  P2pFinalize: 'p2p.finalize',
  P2pComputeChunkSha256: 'p2p.compute_chunk_sha256',
} as const

export interface WebWorkerAdapterOptions {
  useSharedWorker?: boolean
  getAccessToken?: () => string | null
  onUnauthorized?: (error: DenvApiError) => void
}

interface PendingCommand {
  resolve: (value: unknown) => void
  reject: (reason: Error) => void
  timeout: ReturnType<typeof setTimeout>
}

interface WorkerCommandResponse {
  ok: boolean
  op: string
  request_id?: string | null
  data?: unknown
  error?: { code: string; message: string } | null
}

function isCommandResponse(event: AdapterEvent): event is AdapterEvent & WorkerCommandResponse {
  return event.type === 'worker.command_response' && typeof event.ok === 'boolean'
}

interface WorkerEndpoint {
  postMessage(data: unknown): void
  onmessage: ((ev: MessageEvent) => void) | null
  onerror: ((ev: ErrorEvent) => void) | null
  close(): void
}

function createDedicatedEndpoint(): WorkerEndpoint {
  const worker = new Worker(new URL('../worker/dedicatedWorker.ts', import.meta.url), {
    type: 'module',
  })
  return {
    postMessage: (data) => worker.postMessage(data),
    get onmessage() {
      return worker.onmessage
    },
    set onmessage(fn) {
      worker.onmessage = fn
    },
    get onerror() {
      return worker.onerror
    },
    set onerror(fn) {
      worker.onerror = fn
    },
    close: () => worker.terminate(),
  }
}

function createSharedEndpoint(): WorkerEndpoint {
  const shared = new SharedWorker(new URL('../worker/sharedWorker.ts', import.meta.url), {
    type: 'module',
  })
  const port = shared.port
  port.start()
  return {
    postMessage: (data) => port.postMessage(data),
    get onmessage() {
      return port.onmessage
    },
    set onmessage(fn) {
      port.onmessage = fn
    },
    get onerror() {
      return shared.onerror
    },
    set onerror(fn) {
      shared.onerror = fn
    },
    close: () => {
      try {
        port.postMessage({ type: 'port_close' })
      } catch {
        // Ignore port close failure
      }
      port.close()
    },
  }
}

/** Pure TypeScript SharedWorker / Worker adapter (zero .NET WASM, zero _framework probe). */
export function createWebWorkerAdapter(options: WebWorkerAdapterOptions = {}): IDenvClientAdapter {
  const eventHandlers = new Set<AdapterEventHandler>()
  const statusHandlers = new Set<(status: AdapterStatus) => void>()
  const pending = new Map<string, PendingCommand>()
  const errorLog: Array<{ code: string; message: string }> = []

  let endpoint: WorkerEndpoint | null = null
  let currentStatus: AdapterStatus = 'idle'
  let requestCounter = 0
  let activeConfigKey: string | null = null
  let generation = 0
  let cleanupWakeListeners: (() => void) | null = null

  function teardown(reason: string): void {
    if (cleanupWakeListeners) {
      cleanupWakeListeners()
      cleanupWakeListeners = null
    }
    if (endpoint) {
      endpoint.onmessage = null
      endpoint.onerror = null
      endpoint.close()
      endpoint = null
    }
    activeConfigKey = null
    for (const waiter of pending.values()) {
      clearTimeout(waiter.timeout)
      waiter.reject(new Error(reason))
    }
    pending.clear()
  }

  function resolveWsUrl(config: AdapterStartConfig): string {
    if (config.wsUrl) return config.wsUrl
    if (config.baseUrl) {
      try {
        const parsed = new URL(config.baseUrl)
        const scheme = parsed.protocol === 'https:' ? 'wss' : 'ws'
        return `${scheme}://${parsed.host}/ws/v1`
      } catch {
        // Ignore invalid baseUrl
      }
    }
    return ''
  }

  const rest: RestClient = createRestClient({
    baseUrl: '',
    getAccessToken: options.getAccessToken,
    onUnauthorized: options.onUnauthorized,
  })

  function setStatus(next: AdapterStatus): void {
    if (next === currentStatus) return
    currentStatus = next
    for (const handler of statusHandlers) handler(next)
  }

  function recordError(code: string, message: string): void {
    if (errorLog.length >= 100) errorLog.shift()
    errorLog.push({ code, message })
  }

  function emit(event: AdapterEvent): void {
    for (const handler of eventHandlers) handler(event)
  }

  function handleMessage(event: AdapterEvent): void {
    if (isCommandResponse(event)) {
      const requestId = event.request_id
      if (requestId) {
        const waiter = pending.get(requestId)
        if (waiter) {
          clearTimeout(waiter.timeout)
          pending.delete(requestId)
          if (event.ok) waiter.resolve(event.data)
          else waiter.reject(new Error(event.error?.message ?? `Worker command ${event.op} failed`))
        }
      }
    } else if (event.type === 'worker.ready') {
      if (currentStatus !== 'ws_connected') setStatus('ready')
    } else if (event.type === 'worker.error') {
      recordError(String(event.code ?? 'worker_error'), String(event.message ?? ''))
    } else if (event.type === 'ws.hello_ok') {
      setStatus('ws_connected')
    } else if (event.type === 'ws.disconnected') {
      if (currentStatus === 'ws_connected') setStatus('ready')
    } else if (event.type === 'ws.auth_error') {
      setStatus('auth_error')
    }
    emit(event)
  }

  function command(cmd: AdapterCommand): Promise<unknown> {
    if (!endpoint) return Promise.reject(new Error('Worker is not started'))
    requestCounter += 1
    const requestId = `req_${requestCounter}_${Date.now()}`
    const envelope = {
      op: cmd.op,
      request_id: requestId,
      channel_id: cmd.channel_id,
      data: cmd.data,
    }
    return new Promise<unknown>((resolve, reject) => {
      endpoint!.postMessage(envelope)
      const timeout = setTimeout(() => {
        pending.delete(requestId)
        reject(new Error(`Worker command ${cmd.op} timed out`))
      }, 30_000)
      pending.set(requestId, { resolve, reject, timeout })
    })
  }

  function attachWakeListeners(target: WorkerEndpoint): void {
    if (typeof window === 'undefined' || typeof document === 'undefined') return
    const wake = () => {
      if (document.visibilityState === 'visible') {
        try {
          target.postMessage({ type: 'reconnect_all' })
        } catch {
          // Ignore wakeup errors
        }
      }
    }
    const onPageHide = (event: PageTransitionEvent) => {
      if (!event.persisted && endpoint === target) {
        generation++
        teardown('Page closed')
        setStatus('idle')
      }
    }
    window.addEventListener('pagehide', onPageHide)
    window.addEventListener('online', wake)
    document.addEventListener('visibilitychange', wake)
    cleanupWakeListeners = () => {
      window.removeEventListener('pagehide', onPageHide)
      window.removeEventListener('online', wake)
      document.removeEventListener('visibilitychange', wake)
    }
  }

  return {
    kind: 'web-worker',
    rest,
    get status() {
      return currentStatus
    },
    get errors() {
      return errorLog
    },

    async start(config: AdapterStartConfig): Promise<void> {
      const resolvedWsUrl = resolveWsUrl(config)
      const nextKey = JSON.stringify([config.baseUrl, resolvedWsUrl, config.channelId, config.userId, config.deviceId, config.token])
      if (endpoint && activeConfigKey === nextKey) return
      const current = ++generation
      teardown('Worker restarted')
      setStatus('booting')

      try {
        const canShare = options.useSharedWorker !== false && typeof SharedWorker === 'function'
        if (canShare) {
          try {
            endpoint = createSharedEndpoint()
          } catch {
            endpoint = createDedicatedEndpoint()
          }
        } else {
          endpoint = createDedicatedEndpoint()
        }
      } catch (err) {
        if (current !== generation) return
        recordError('worker_start_failed', String(err))
        setStatus('error')
        return
      }

      activeConfigKey = nextKey
      endpoint.onmessage = (message: MessageEvent) => {
        if (current === generation) handleMessage(message.data as AdapterEvent)
      }
      endpoint.onerror = (event: ErrorEvent) => {
        if (current !== generation) return
        generation++
        teardown('Worker crashed')
        recordError('worker_crash', event.message)
        setStatus('error')
      }
      attachWakeListeners(endpoint)
      endpoint.postMessage({
        type: 'init',
        user_id: config.userId,
        device_id: config.deviceId,
        channel_id: config.channelId,
        base_url: config.baseUrl ?? '',
        wsUrl: resolvedWsUrl,
        endpoint_url: resolvedWsUrl,
        token: config.token,
      })
    },

    async stop(): Promise<void> {
      generation++
      teardown('Worker stopped')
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
      await command({
        op: WorkerOp.ImSend,
        channel_id: request.channel_id,
        data: {
          channel_id: request.channel_id,
          force_offline: request.force_offline ?? false,
          payload: {
            client_msg_id: request.client_msg_id,
            conversation_id: request.conversation_id,
            kind: request.kind,
            body: request.body_text,
            body_text: request.body_text,
          },
        },
      })
    },

    command,
  }
}
