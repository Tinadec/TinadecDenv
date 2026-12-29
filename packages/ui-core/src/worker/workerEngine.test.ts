import { afterEach, describe, expect, it, vi } from 'vitest'
import { WireChannel, WireFlag, WireFrameKind, WireProtocol } from '../generated/contracts.gen'
import { createMemoryCacheStore } from './idbStore'
import { decodeWireEnvelope, decodeWireFrame, encodeWireJsonFrame } from './wireCodec'
import { createWorkerEngine, type WorkerWebSocketLike } from './workerEngine'

class MockWs implements WorkerWebSocketLike {
  binaryType = 'arraybuffer'
  readyState = 1
  sent: Uint8Array[] = []
  closed = false
  onopen: ((ev: Event) => void) | null = null
  onmessage: ((ev: MessageEvent) => void) | null = null
  onclose: ((ev: CloseEvent) => void) | null = null
  onerror: ((ev: Event) => void) | null = null

  send(data: Uint8Array<ArrayBuffer> | ArrayBuffer): void {
    this.sent.push(data instanceof Uint8Array ? data.slice() : new Uint8Array(data).slice())
  }
  close(): void {
    this.closed = true
    this.readyState = 3
  }
  emitOpen(): void {
    this.onopen?.(new Event('open'))
  }
  hello() {
    this.emitOpen()
    const reqId = decodeWireFrame(this.sent[0]!).reqId
    return this.emitFrame(encodeWireJsonFrame(WireChannel.Ctrl, 'ctrl.hello_ok',
      { channel_id: 'chn_1', user: { id: 'usr_1' } }, { reqId, frameType: WireFrameKind.Ack }))
  }
  emitFrame(frame: Uint8Array) {
    return this.onmessage?.(new MessageEvent('message', { data: frame.slice().buffer }))
  }
}

describe('workerEngine (pure TS)', () => {
  it('completes ctrl.hello using client_kind=web, queues offline im.send, and replays on reconnect', async () => {
    const events: Array<Record<string, unknown>> = []
    const sockets: MockWs[] = []
    const store = createMemoryCacheStore()

    const engine = createWorkerEngine({
      emit: (ev) => events.push(ev),
      store,
      createWebSocket: () => {
        const ws = new MockWs()
        sockets.push(ws)
        return ws
      },
      pingIntervalMs: 60_000,
    })

    await engine.handleMessage({
      type: 'init',
      user_id: 'usr_1',
      device_id: 'dev_1',
      channel_id: 'chn_1',
      wsUrl: 'wss://denv.test/ws/v1',
      token: 'tok_1',
    })

    expect(sockets).toHaveLength(1)
    sockets[0]!.emitOpen()
    const helloDecoded = decodeWireEnvelope(decodeWireFrame(sockets[0]!.sent[0]!))
    expect(helloDecoded?.op).toBe('ctrl.hello')
    expect((helloDecoded?.data as { client_kind: string }).client_kind).toBe('web')

    // Queue while not yet hello_ok -> stays in outbox
    const offlineSend = await engine.dispatchCommand({
      op: 'im.send',
      channel_id: 'chn_1',
      data: { payload: { conversation_id: 'cnv_1', client_msg_id: 'cmsg_1', kind: 'text', body_text: 'hello offline' } },
    })
    expect(offlineSend.ok).toBe(true)
    expect((offlineSend.data as { queued: boolean }).queued).toBe(true)
    expect(await store.listOutbox('chn_1')).toHaveLength(1)

    // Receiving hello_ok automatically replays pending outbox
    const reqId = decodeWireFrame(sockets[0]!.sent[0]!).reqId
    await sockets[0]!.emitFrame(encodeWireJsonFrame(WireChannel.Ctrl, 'ctrl.hello_ok',
      { session_id: 'ses_1' }, { reqId, frameType: WireFrameKind.Ack }))
    await new Promise((r) => setTimeout(r, 20))
    const replayed = sockets[0]!.sent.slice(1).map((f) => decodeWireEnvelope(decodeWireFrame(f)))
    expect(replayed.some((e) => e?.op === 'im.send' && (e.data as { client_msg_id: string }).client_msg_id === 'cmsg_1')).toBe(true)

    // Echoed im.event persists message, advances seq cursor, and clears outbox entry
    sockets[0]!.emitFrame(
      encodeWireJsonFrame(
        WireChannel.Im,
        'im.event',
        { message: { id: 'msg_1', channel_id: 'chn_1', conversation_id: 'cnv_1', seq: 5, sender_id: 'usr_1', sender_kind: 'user', client_msg_id: 'cmsg_1', body: 'hello offline' } },
        { frameType: WireFrameKind.JsonEvent },
      ),
    )
    await new Promise((r) => setTimeout(r, 20))
    expect(await store.listOutbox('chn_1')).toHaveLength(0)
    expect(await store.getCursor('chn_1', 'cnv_1')).toBe(5)
    expect(await store.listMessages('chn_1', 'cnv_1')).toHaveLength(1)

    engine.shutdown()
  })

  it('applies seq gap fill and computes P2P SHA-256 via WebCrypto', async () => {
    const store = createMemoryCacheStore()
    const engine = createWorkerEngine({ emit: () => {}, store })
    const res = await engine.dispatchCommand({
      op: 'im.apply_gap_fill',
      channel_id: 'chn_1',
      data: {
        conversation_id: 'cnv_1',
        messages: [
          { id: 'm2', channel_id: 'chn_1', conversation_id: 'cnv_1', seq: 2 },
          { id: 'm9', channel_id: 'chn_1', conversation_id: 'cnv_1', seq: 9 },
        ],
      },
    })
    expect((res.data as { last_seq: number }).last_seq).toBe(9)
    const hashRes = await engine.dispatchCommand({
      op: 'p2p.compute_chunk_sha256',
      channel_id: 'chn_1',
      data: { bytes: new TextEncoder().encode('abc') },
    })
    expect((hashRes.data as { sha256: string }).sha256).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad')
  })
})

describe('WebSocket lifecycle', () => {
  const init = { type: 'init', channel_id: 'chn_1', user_id: 'usr_1', device_id: 'dev_1',
    wsUrl: 'wss://denv.test/ws/v1', token: 'token' }
  const engines: ReturnType<typeof createWorkerEngine>[] = []
  function setup() {
    const events: Record<string, unknown>[] = []
    const sockets: MockWs[] = []
    const store = createMemoryCacheStore()
    const engine = createWorkerEngine({
      emit: (event) => events.push(event), store,
      createWebSocket() {
        const ws = new MockWs()
        sockets.push(ws)
        return ws
      },
    })
    engines.push(engine)
    return { engine, events, sockets, store }
  }
  afterEach(() => {
    for (const engine of engines.splice(0)) engine.shutdown()
    vi.useRealTimers()
  })

  it('ignores a stale hello, avoids a second dial on wake and rejects cross-channel sends', async () => {
    const { engine, events, sockets } = setup()
    await engine.handleMessage(init)
    await engine.handleMessage({ type: 'reconnect_all' })
    expect(sockets).toHaveLength(1)
    const ws = sockets[0]!
    ws.emitOpen()
    const reqId = decodeWireFrame(ws.sent[0]!).reqId
    const hello = (id: number) => ws.emitFrame(encodeWireJsonFrame(WireChannel.Ctrl, 'ctrl.hello_ok', {},
      { frameType: WireFrameKind.Ack, reqId: id }))
    await hello(reqId + 1)
    expect(events.map((e) => e.type)).not.toContain('ws.hello_ok')
    await hello(reqId)
    await hello(reqId)
    expect(events.filter((e) => e.type === 'ws.hello_ok')).toHaveLength(1)
    expect(await engine.dispatchCommand({ op: 'channel.send_wire_frame', channel_id: 'chn_missing' }))
      .toMatchObject({ ok: false, error: { code: 'ws_disconnected' } })
    expect(ws.sent).toHaveLength(1)
  })

  it('keeps the session connected on an operation-level forbidden response', async () => {
    const { engine, events, sockets } = setup()
    await engine.handleMessage(init)
    const ws = sockets[0]!
    await ws.hello()
    await ws.emitFrame(encodeWireJsonFrame(WireChannel.Im, 'ctrl.error', { status: 403, code: 'forbidden' },
      { frameType: WireFrameKind.Ack, reqId: 23, flags: WireFlag.Error }))
    expect(events.at(-1)).toMatchObject({ type: 'channel.wire_event', payload: { op: 'ctrl.error' } })
    expect(await engine.dispatchCommand({ op: 'channel.status' })).toMatchObject({ data: { connected: true } })
  })

  it('keeps live delivery independent of disk and only settles the sender’s matching conversation', async () => {
    const { engine, events, sockets, store } = setup()
    await engine.handleMessage(init)
    const ws = sockets[0]!
    await ws.hello()
    for (const conversation_id of ['first', 'second']) {
      await engine.dispatchCommand({ op: 'im.send', data: { client_msg_id: 'reused', conversation_id, body: 'hi' } })
    }
    const list = vi.spyOn(store, 'listOutbox')
    const receive = (sender_id: string, sender_kind: string, seq: number) => ws.emitFrame(
      encodeWireJsonFrame(WireChannel.Im, 'im.event', { message: {
        id: 'msg_' + seq, channel_id: 'chn_1', conversation_id: 'second', seq,
        sender_id, sender_kind, client_msg_id: 'reused',
      } }))
    await receive('other', 'user', 1)
    await receive('usr_1', 'agent', 2)
    expect(list).not.toHaveBeenCalled()
    expect(await store.listOutbox('chn_1')).toHaveLength(2)

    let release!: () => void
    const disk = new Promise<void>((resolve) => { release = resolve })
    const write = store.upsertMessages
    vi.spyOn(store, 'upsertMessages').mockImplementationOnce(async (...args) => {
      await disk
      await write(...args)
    })
    const first = receive('usr_1', 'user', 3)
    await receive('other', 'user', 4)
    const seqs = events.filter((e) => (e.payload as { op?: string })?.op === 'im.event')
      .map((e) => (e.payload as { data: { message: { seq: number } } }).data.message.seq)
    release()
    await first
    expect(seqs).toEqual([1, 2, 3, 4])
    expect(await store.getCursor('chn_1', 'second')).toBe(4)
    expect(await store.listOutbox('chn_1')).toMatchObject([{ conversation_id: 'first' }])
  })

  it('settles a deduplicated send ACK even when the server does not broadcast another echo', async () => {
    const { engine, sockets, store } = setup()
    await engine.handleMessage(init)
    const ws = sockets[0]!
    await ws.hello()
    await engine.dispatchCommand({ op: 'im.send', data: { client_msg_id: 'c1', conversation_id: 'first', body: 'hi' } })
    const reqId = decodeWireFrame(ws.sent.at(-1)!).reqId
    const ack = (id: number) => ws.emitFrame(encodeWireJsonFrame(WireChannel.Im, 'im.send',
      { message_id: 'server1', conversation_id: 'first', seq: 9, deduplicated: true },
      { reqId: id, frameType: WireFrameKind.Ack }))
    await ack(reqId + 10)
    expect(await store.listOutbox('chn_1')).toHaveLength(1)
    await ack(reqId)
    expect(await store.listOutbox('chn_1')).toHaveLength(0)
    expect(await engine.replayPendingOutbox('chn_1')).toBe(0)
  })

  it('stops retrying an expired login even when only the gateway close code arrives', async () => {
    vi.useFakeTimers()
    const { engine, events, sockets } = setup()
    await engine.handleMessage(init)
    sockets[0]!.onclose?.(new CloseEvent('close', { code: 4003, reason: 'unauthorized' }))
    await vi.advanceTimersByTimeAsync(60_000)
    expect(sockets).toHaveLength(1)
    expect(events.map((e) => e.type)).toContain('ws.auth_error')
  })

  it('recovers from a silent handshake and a lost pong without keeping old timers', async () => {
    vi.useFakeTimers()
    const { engine, sockets } = setup()
    await engine.handleMessage(init)
    sockets[0]!.emitOpen()
    await vi.advanceTimersByTimeAsync(WireProtocol.AuthTimeoutMs + 1500)
    expect(sockets[0]!.closed).toBe(true)
    expect(sockets).toHaveLength(2)
    await sockets[1]!.hello()
    await vi.advanceTimersByTimeAsync(20_000 + WireProtocol.PongTimeoutMs + 1500)
    expect(sockets[1]!.closed).toBe(true)
    expect(sockets).toHaveLength(3)
    engine.shutdown()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('settles a failed command instead of leaving the tab awaiting an answer forever', async () => {
    const { engine, sockets, events } = setup()
    await engine.handleMessage(init)
    await sockets[0]!.hello()
    await engine.handleMessage({ request_id: 'bad-frame', op: 'channel.send_wire_frame', data: { wire_channel: -1 } })
    expect(events.at(-1)).toMatchObject({ type: 'worker.command_response', request_id: 'bad-frame', ok: false })
  })
})
