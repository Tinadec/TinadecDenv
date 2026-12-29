import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createWebWorkerAdapter } from './web-worker'

const login = {
  channelId: 'c', userId: 'a', deviceId: 'd', token: 'test',
  wsUrl: 'wss://example.test/ws/v1', baseUrl: 'https://example.test',
}

const workers: TestWorker[] = []
class TestWorker {
  constructor() { workers.push(this) }
  port = {
    start: vi.fn(),
    postMessage: vi.fn(),
    close: vi.fn(),
    onmessage: null as null | ((event: MessageEvent) => void),
  }
  send(data: Record<string, unknown>) {
    this.port.onmessage?.(new MessageEvent('message', { data }))
  }
}

describe('web worker tab lifecycle', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.stubGlobal('window', new EventTarget())
    vi.stubGlobal('document', Object.assign(new EventTarget(), { visibilityState: 'visible' }))
    vi.stubGlobal('SharedWorker', TestWorker)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.useRealTimers()
    workers.length = 0
  })

  it('releases the local port only on final navigation and removes its wake handlers', async () => {
    const adapter = createWebWorkerAdapter()
    await adapter.start(login)
    await adapter.start(login)
    expect(workers).toHaveLength(1)
    const worker = workers[0]!
    worker.send({ type: 'ws.hello_ok' })
    window.dispatchEvent(Object.assign(new Event('pagehide'), { persisted: true }))
    expect(adapter.status).toBe('ws_connected')
    window.dispatchEvent(new Event('online'))
    expect(worker.port.postMessage).toHaveBeenLastCalledWith({ type: 'reconnect_all' })
    window.dispatchEvent(Object.assign(new Event('pagehide'), { persisted: false }))
    window.dispatchEvent(new Event('online'))
    expect(adapter.status).toBe('idle')
    expect(worker.port.postMessage).toHaveBeenLastCalledWith({ type: 'port_close' })
    expect(worker.port.postMessage).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'disconnect' }))
    expect(worker.port.close).toHaveBeenCalledTimes(1)
  })

  it('settles commands on timeout, response and account switch without leaking timers or late replies', async () => {
    const adapter = createWebWorkerAdapter()
    const command = () => adapter.command({ op: 'channel.status', channel_id: 'c', data: {} })
    await adapter.start(login)
    const worker = workers[0]!
    const timeout = expect(command()).rejects.toThrow(/timed out/)
    await vi.advanceTimersByTimeAsync(30_000)
    await timeout
    const response = command()
    const request_id = worker.port.postMessage.mock.calls.at(-1)![0].request_id
    worker.send({ type: 'worker.command_response', op: 'channel.status', request_id, ok: true, data: 'ok' })
    expect(await response).toBe('ok')
    expect(vi.getTimerCount()).toBe(0)
    const restarted = expect(command()).rejects.toThrow(/restarted/)
    await adapter.start({ ...login, userId: 'b', token: 'replacement' })
    await restarted
    worker.send({ type: 'ws.auth_error' })
    expect(adapter.status).toBe('booting')
    expect(vi.getTimerCount()).toBe(0)
    await adapter.stop()
  })
})
