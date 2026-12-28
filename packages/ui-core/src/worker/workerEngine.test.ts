import { describe, expect, it } from 'vitest'
import { WireChannel, WireFlag, WireFrameKind } from '../generated/contracts.gen'
import { createMemoryCacheStore } from './idbStore'
import { decodeWireEnvelope, decodeWireFrame, encodeWireJsonFrame } from './wireCodec'
import { createWorkerEngine, type WorkerWebSocketLike } from './workerEngine'

class MockWs implements WorkerWebSocketLike {
  binaryType = 'arraybuffer'
  readyState = 1
  sent: Uint8Array[] = []
  closed = false
  onopen: ((ev: unknown) => void) | null = null
  onmessage: ((ev: { data: unknown }) => void) | null = null
  onclose: ((ev: { code?: number; reason?: string }) => void) | null = null
  onerror: ((ev: unknown) => void) | null = null

  send(data: Uint8Array | ArrayBuffer): void {
    this.sent.push(data instanceof Uint8Array ? data.slice() : new Uint8Array(data).slice())
  }
  close(): void {
    this.closed = true
    this.readyState = 3
  }
  emitOpen(): void {
    this.onopen?.({})
  }
  emitFrame(frame: Uint8Array): void {
    this.onmessage?.({ data: frame.buffer.slice(frame.byteOffset, frame.byteOffset + frame.byteLength) })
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
    sockets[0]!.emitFrame(encodeWireJsonFrame(WireChannel.Ctrl, 'ctrl.hello_ok', { session_id: 'ses_1' }, { flags: WireFlag.None }))
    await new Promise((r) => setTimeout(r, 20))
    const replayed = sockets[0]!.sent.slice(1).map((f) => decodeWireEnvelope(decodeWireFrame(f)))
    expect(replayed.some((e) => e?.op === 'im.send' && (e.data as { client_msg_id: string }).client_msg_id === 'cmsg_1')).toBe(true)

    // Echoed im.event persists message, advances seq cursor, and clears outbox entry
    sockets[0]!.emitFrame(
      encodeWireJsonFrame(
        WireChannel.Im,
        'im.event',
        { message: { id: 'msg_1', channel_id: 'chn_1', conversation_id: 'cnv_1', seq: 5, client_msg_id: 'cmsg_1', body: 'hello offline' } },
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
