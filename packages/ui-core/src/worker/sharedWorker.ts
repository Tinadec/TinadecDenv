import { createWorkerEngine } from './workerEngine.ts'

type WorkerEvent = Record<string, unknown>

interface SharedWorkerPortLike {
  postMessage(data: unknown): void
  onmessage: ((ev: MessageEvent) => void) | null
  onclose: (() => void) | null
  start(): void
}

interface Tab {
  post(event: WorkerEvent): void
}

// A named SharedWorker belongs to an origin, which may host multiple Denv servers,
// identities and channels. Only identical live logins may reuse a connection.
const sessions = new Map<string, SharedSession>()

class SharedSession {
  readonly tabs = new Set<Tab>()
  private ready?: WorkerEvent
  private status?: WorkerEvent
  private queue = Promise.resolve()
  private readonly engine = createWorkerEngine({
    emit: (event) => {
      if (event.type === 'worker.ready') this.ready = event
      if (event.type === 'ws.hello_ok' || event.type === 'ws.auth_error') this.status = event
      if (event.type === 'ws.disconnected' && this.status?.type !== 'ws.auth_error') this.status = undefined
      for (const tab of this.tabs) tab.post(event)
    },
  })

  constructor(private readonly key: string) {}

  join(tab: Tab, init: WorkerEvent) {
    this.tabs.add(tab)
    if (this.tabs.size === 1) {
      this.enqueue(tab, init)
      return
    }
    // A late joiner needs the current status and quota, without a new handshake
    // or replaying every previous event to all the existing tabs.
    if (this.ready) tab.post(this.ready)
    if (this.status) {
      tab.post(this.status)
      if (this.status.type === 'ws.hello_ok') {
        tab.post({ type: 'channel.wire_event', channel_id: this.status.channel_id,
          payload: { op: 'ctrl.hello_ok', data: this.status.payload } })
      }
    }
  }

  leave(tab: Tab) {
    this.tabs.delete(tab)
    if (this.tabs.size > 0) return
    sessions.delete(this.key)
    this.engine.shutdown()
  }

  enqueue(tab: Tab, data: WorkerEvent) {
    this.queue = this.queue.then(async () => {
      if (!this.tabs.size) return
      await this.engine.handleMessage(data, (event) => {
        if (this.tabs.has(tab)) tab.post(event)
      })
    }).catch((err) => {
      if (this.tabs.has(tab)) tab.post({ type: 'worker.error', code: 'worker_command_failed', message: String(err) })
    })
  }
}

function attachPort(port: SharedWorkerPortLike) {
  let session: SharedSession | undefined
  const tab: Tab = {
    post(event) {
      try { port.postMessage(event) } catch { close() }
    },
  }
  function close() {
    session?.leave(tab)
    session = undefined
    port.onmessage = null
    port.onclose = null
  }

  port.onclose = close
  port.onmessage = ({ data }) => {
    if (!data || typeof data !== 'object') return
    if (data.type === 'port_close') return close()
    if (data.type === 'init') {
      // This key stays in the worker's memory. Never use a token as a worker
      // name, IndexedDB key, URL parameter or part of a diagnostic message.
      const key = JSON.stringify([
        data.base_url, data.wsUrl ?? data.ws_url ?? data.endpoint_url ?? data.endpointUrl,
        data.channel_id ?? data.channelId, data.user_id ?? data.userId, data.device_id ?? data.deviceId, data.token,
      ])
      const current = sessions.get(key)
      if (current && current === session) return
      session?.leave(tab)
      session = current ?? new SharedSession(key)
      sessions.set(key, session)
      session.join(tab, data)
      return
    }
    session?.enqueue(tab, data)
  }
  port.start()
}

;(self as unknown as { onconnect: (ev: { ports: SharedWorkerPortLike[] }) => void }).onconnect = (ev) => {
  if (ev.ports[0]) attachPort(ev.ports[0])
}
