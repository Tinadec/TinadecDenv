import { createWorkerEngine } from './workerEngine.ts'

const engine = createWorkerEngine({
  emit: (event) => {
    self.postMessage(event)
  },
})

let queue: Promise<void> = Promise.resolve()
self.onmessage = (ev: MessageEvent) => {
  queue = queue.then(() => engine.handleMessage(ev.data)).catch((err) => {
    self.postMessage({ type: 'worker.error', code: 'worker_command_failed', message: String(err) })
  })
}
