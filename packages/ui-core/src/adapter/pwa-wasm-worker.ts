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

/** Mirrors WasmWorkerOps in client-core/TinadecDenv.WasmWorker. */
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
  CoreSpawnRequested: 'core.spawn_requested',
} as const

const DEFAULT_WORKER_URL = '/_framework/denv-wasm-worker.mjs'
const FRAMEWORK_PROBE_URL = '/_framework/dotnet.js'

export interface PwaWasmWorkerOptions {
  workerUrl?: string
  getAccessToken?: () => string | null
  onUnauthorized?: (error: DenvApiError) => void
}

interface PendingCommand {
  resolve: (value: unknown) => void
  reject: (reason: Error) => void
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

export function createPwaWasmWorkerAdapter(options: PwaWasmWorkerOptions = {}): IDenvClientAdapter {
  const workerUrl = options.workerUrl ?? DEFAULT_WORKER_URL
  const eventHandlers = new Set<AdapterEventHandler>()
  const statusHandlers = new Set<(status: AdapterStatus) => void>()
  const pending = new Map<string, PendingCommand>()
  const errorLog: Array<{ code: string; message: string }> = []

  let worker: Worker | null = null
  let currentStatus: AdapterStatus = 'idle'
  let requestCounter = 0
  let activeConfigKey: string | null = null
  let generation = 0

  function teardown(reason: string): void {
    if (worker) {
      worker.onmessage = null
      worker.onerror = null
      worker.terminate()
      worker = null
    }
    activeConfigKey = null
    for (const waiter of pending.values()) waiter.reject(new Error(reason))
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
    errorLog.push({ code, message })
    if (code === 'missing_framework') setStatus('missing_framework')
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
          pending.delete(requestId)
          if (event.ok) waiter.resolve(event.data)
          else waiter.reject(new Error(event.error?.message ?? `Worker command ${event.op} failed`))
        }
      }
    } else if (event.type === 'worker.ready') {
      // Never downgrade an already-authenticated fast-path WS connection back to 'ready'.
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

  function command(command: AdapterCommand): Promise<unknown> {
    if (!worker) return Promise.reject(new Error('Worker is not started'))
    requestCounter += 1
    const requestId = `req_${requestCounter}_${Date.now()}`
    const envelope = {
      op: command.op,
      request_id: requestId,
      channel_id: command.channel_id,
      data: command.data,
    }
    return new Promise<unknown>((resolve, reject) => {
      worker!.postMessage(envelope)
      pending.set(requestId, { resolve, reject })
    })
  }

  return {
    kind: 'pwa-wasm',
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
      if (worker && activeConfigKey === nextKey) return
      const current = ++generation
      teardown('Worker restarted')
      setStatus('booting')

      // Even after stop(), a probe can resolve while another workspace is already connected.
      try {
        const probe = await fetch(FRAMEWORK_PROBE_URL, { method: 'HEAD' })
        if (current !== generation) return
        if (!probe.ok || probe.headers.get('content-type')?.includes('text/html')) {
          recordError('missing_framework', `${FRAMEWORK_PROBE_URL} returned ${probe.status}`)
          return
        }
        worker = new Worker(workerUrl, { type: 'module' })
      } catch (err) {
        if (current !== generation) return
        recordError('worker_start_failed', String(err))
        setStatus('error')
        return
      }
      activeConfigKey = nextKey
      worker.onmessage = (message: MessageEvent) => {
        if (current === generation) handleMessage(message.data as AdapterEvent)
      }
      worker.onerror = (event: ErrorEvent) => {
        if (current !== generation) return
        generation++
        teardown('Worker crashed')
        recordError('worker_crash', event.message)
        setStatus('error')
      }
      worker.postMessage({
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
          },
        },
      })
    },

    command,
  }
}
