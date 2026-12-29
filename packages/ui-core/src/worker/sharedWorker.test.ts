import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { WireChannel, WireFrameKind } from '../generated/contracts.gen'
import { decodeWireFrame, encodeWireJsonFrame } from './wireCodec'

type EventData = Record<string, unknown>
const init = {
  type: 'init', channel_id: 'chn_one', user_id: 'usr_one', device_id: 'dev_one',
  wsUrl: 'wss://one.test/ws/v1', token: 'login-one',
}
const scope = { onconnect: null as ((ev: { ports: Port[] }) => void) | null }
const sockets: Socket[] = []

class Port {
  events: EventData[] = []
  onmessage: ((ev: { data: EventData }) => void) | null = null
  onclose: (() => void) | null = null
  constructor() { scope.onconnect!({ ports: [this] }) }
  postMessage(event: EventData) { this.events.push(event) }
  start() {}
  send(data: EventData) { this.onmessage!({ data }) }
  received(type: string) { return this.events.filter((event) => event.type === type) }
}

class Socket {
  sent: Uint8Array[] = []
  readyState = 1
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: Uint8Array }) => void) | null = null
  constructor(readonly url: string) { sockets.push(this) }
  send(frame: Uint8Array) { this.sent.push(frame) }
  close() { this.readyState = 3 }
  hello() {
    this.onopen!()
    const reqId = decodeWireFrame(this.sent[0]!).reqId
    this.onmessage!({ data: encodeWireJsonFrame(WireChannel.Ctrl, 'ctrl.hello_ok',
      { channel_id: init.channel_id, user: { id: init.user_id } }, { reqId, frameType: WireFrameKind.Ack }) })
  }
}

// Drain the worker queues without sleeping or depending on real network timing.
const drain = () => new Promise<void>((resolve) => setTimeout(resolve, 0))

describe('SharedWorker tabs', () => {
  beforeEach(async () => {
    vi.resetModules()
    vi.stubGlobal('self', scope)
    vi.stubGlobal('WebSocket', Socket)
    await import('./sharedWorker')
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    sockets.length = 0
  })

  it('shares one handshake, catches up a later tab and closes only after the last tab leaves', async () => {
    const a = new Port()
    a.send(init)
    await drain()
    sockets[0]!.hello()
    await drain()
    const b = new Port()
    b.send(init)
    await drain()
    expect(sockets).toHaveLength(1)
    expect(a.received('worker.ready')).toHaveLength(1)
    expect(b.received('worker.ready')).toHaveLength(1)
    expect(b.received('ws.hello_ok')).toHaveLength(1)

    a.send({ type: 'port_close' })
    await drain()
    expect(sockets[0]!.readyState).toBe(1)
    sockets[0]!.onmessage!({ data: encodeWireJsonFrame(WireChannel.Im, 'typing.update', { typing: true }) })
    await drain()
    expect(b.received('channel.wire_event').at(-1)?.payload).toMatchObject({ op: 'typing.update' })
    expect(a.received('channel.wire_event').at(-1)?.payload).toMatchObject({ op: 'ctrl.hello_ok' })
    b.send({ type: 'port_close' })
    await drain()
    expect(sockets[0]!.readyState).toBe(3)
  })

  it('returns each command only to its sender even if tabs use the same request id', async () => {
    const a = new Port()
    const b = new Port()
    a.send(init)
    b.send(init)
    a.send({ op: 'vault.set', data: { key: 'sample', value: 'private' }, request_id: 'same' })
    b.send({ op: 'channel.status', channel_id: init.channel_id, request_id: 'same' })
    await drain()
    expect(a.received('worker.command_response').map((e) => e.op)).toEqual(['vault.set'])
    expect(b.received('worker.command_response').map((e) => e.op)).toEqual(['channel.status'])
    a.send({ type: 'port_close' })
    b.send({ type: 'port_close' })
  })

  it.each([
    { wsUrl: 'wss://two.test/ws/v1' }, { user_id: 'usr_two' }, { token: 'login-two' },
    { channel_id: 'chn_two' }, { device_id: 'dev_two' },
  ])('keeps sessions separate when the other tab changes %o', async (change) => {
    const a = new Port()
    a.send(init)
    await drain()
    const b = new Port()
    b.send({ ...init, ...change })
    await drain()
    expect(sockets.map((s) => s.readyState)).toEqual([1, 1])
    sockets[0]!.hello()
    await drain()
    expect(a.received('ws.hello_ok')).toHaveLength(1)
    expect(b.received('ws.hello_ok')).toHaveLength(0)
    expect(b.received('channel.wire_event')).toHaveLength(0)
    a.send({ type: 'port_close' })
    b.send({ type: 'port_close' })
    await drain()
    expect(sockets.map((s) => s.readyState)).toEqual([3, 3])
  })
})
