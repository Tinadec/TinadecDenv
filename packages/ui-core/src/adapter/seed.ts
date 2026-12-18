import type { ApiRouteName, RestCallOptions, RestClient } from './rest'
import type {
  AdapterCommand,
  AdapterEvent,
  AdapterEventHandler,
  AdapterStartConfig,
  AdapterStatus,
  IDenvClientAdapter,
  SendImRequest,
} from './types'

/**
 * In-memory transport for offline development and for surfaces that must render
 * before a session exists. It answers REST from a caller-supplied table and
 * treats worker commands as no-ops, so no view has to branch on transport kind.
 */
export interface SeedRouteTable {
  [route: string]: unknown | ((options: RestCallOptions<unknown>) => unknown)
}

export interface SeedAdapterOptions {
  routes: SeedRouteTable
  getAccessToken?: () => string | null
}

export function createSeedAdapter(options: SeedAdapterOptions): IDenvClientAdapter {
  const eventHandlers = new Set<AdapterEventHandler>()
  const statusHandlers = new Set<(status: AdapterStatus) => void>()
  const errorLog: Array<{ code: string; message: string }> = []
  let currentStatus: AdapterStatus = 'idle'

  const rest: RestClient = {
    async call<TResponse, TBody = never>(
      name: ApiRouteName,
      callOptions: RestCallOptions<TBody> = {},
    ): Promise<TResponse> {
      const entry = options.routes[name]
      if (entry === undefined) {
        throw new Error(`Seed adapter has no fixture for route "${name}"`)
      }
      const value =
        typeof entry === 'function'
          ? (entry as (opts: RestCallOptions<unknown>) => unknown)(callOptions)
          : entry
      return (await value) as TResponse
    },
  }

  function setStatus(next: AdapterStatus): void {
    if (next === currentStatus) return
    currentStatus = next
    for (const handler of statusHandlers) handler(next)
  }

  function emit(event: AdapterEvent): void {
    for (const handler of eventHandlers) handler(event)
  }

  return {
    kind: 'seed',
    rest,
    get status() {
      return currentStatus
    },
    get errors() {
      return errorLog
    },

    async start(_config: AdapterStartConfig): Promise<void> {
      setStatus('ready')
      emit({ type: 'worker.ready' })
    },

    async stop(): Promise<void> {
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
      emit({ type: 'outbox.queued', client_msg_id: request.client_msg_id })
    },

    async command(command: AdapterCommand): Promise<unknown> {
      return { ok: true, op: command.op }
    },
  }
}
