import { createWorkerEngine } from './workerEngine.ts'

interface SharedWorkerPortLike {
  postMessage(data: unknown): void
  onmessage: ((ev: MessageEvent) => void) | null
  start(): void
}

const ports = new Set<SharedWorkerPortLike>()

const engine = createWorkerEngine({
  emit: (event) => {
    for (const port of [...ports]) {
      try {
        port.postMessage(event)
      } catch {
        ports.delete(port)
      }
    }
  },
})

let queue: Promise<void> = Promise.resolve()

;(self as unknown as { onconnect: (ev: { ports: SharedWorkerPortLike[] }) => void }).onconnect = (ev) => {
  const port = ev.ports[0]
  if (!port) return
  ports.add(port)
  port.onmessage = (msgEv: MessageEvent) => {
    const data = msgEv.data as Record<string, unknown> | null
    if (data && data.type === 'port_close') {
      ports.delete(port)
      return
    }
    queue = queue.then(() => engine.handleMessage(data)).catch((err) => {
      try {
        port.postMessage({ type: 'worker.error', code: 'worker_command_failed', message: String(err) })
      } catch {
        ports.delete(port)
      }
    })
  }
  port.start()
}
