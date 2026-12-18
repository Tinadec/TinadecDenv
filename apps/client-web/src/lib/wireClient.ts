import {
  WireChannel,
  WireFlag,
  WireFrameKind,
  WireProtocol,
} from '@denv/ui-core/generated/contracts.gen'
import type { AdapterEvent } from '@denv/ui-core/adapter'
import { activeChannelId, adapter } from './client'

/** Wire frame codec retained for protocol consumers; all live traffic uses IDenvClientAdapter. */

export interface DecodedWireFrame {
  channelId: number
  frameType: number
  flags: number
  reqId: number
  op: string
  data: unknown
}

export type WireEventListener = (op: string, data: unknown, frame?: DecodedWireFrame) => void

const textEncoder = new TextEncoder()
const textDecoder = new TextDecoder()

export function encodeWireJsonFrame(
  channelId: number,
  op: string,
  data: unknown,
  options: { frameType?: number; flags?: number; reqId?: number } = {},
): Uint8Array<ArrayBuffer> {
  const frameType = options.frameType ?? WireFrameKind.JsonEvent
  const flags = options.flags ?? WireFlag.None
  const reqId = options.reqId ?? 0
  const payload = textEncoder.encode(JSON.stringify({ op, data }))
  if (payload.byteLength > WireProtocol.MaxPayloadBytes) {
    throw new Error(`Wire frame payload exceeds ${WireProtocol.MaxPayloadBytes} bytes`)
  }
  const buf = new ArrayBuffer(WireProtocol.HeaderSize + payload.byteLength)
  const out = new Uint8Array(buf)
  const view = new DataView(buf)
  out[0] = WireProtocol.Magic
  out[1] = WireProtocol.Version
  out[2] = channelId & 0xff
  out[3] = frameType & 0xff
  view.setUint16(4, flags & 0xffff, false)
  view.setUint16(6, 0, false)
  view.setUint32(8, reqId >>> 0, false)
  view.setUint32(12, payload.byteLength >>> 0, false)
  out.set(payload, WireProtocol.HeaderSize)
  return out
}


export function encodeWirePingFrame(reqId = 0): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(new ArrayBuffer(WireProtocol.HeaderSize))
  const view = new DataView(out.buffer)
  out[0] = WireProtocol.Magic
  out[1] = WireProtocol.Version
  out[2] = WireChannel.Ctrl
  out[3] = WireFrameKind.Ping
  view.setUint32(8, reqId, false)
  return out
}

export function decodeWireFrame(raw: Uint8Array): DecodedWireFrame | null {
  if (raw.byteLength < WireProtocol.HeaderSize) return null
  const magic = raw[0]
  const version = raw[1]
  if (magic !== WireProtocol.Magic || version !== WireProtocol.Version) return null
  const view = new DataView(raw.buffer, raw.byteOffset, raw.byteLength)
  const channelId = raw[2]!
  const frameType = raw[3]!
  const flags = view.getUint16(4, false)
  const reqId = view.getUint32(8, false)
  const payloadLen = view.getUint32(12, false)
  if (payloadLen > WireProtocol.MaxPayloadBytes || WireProtocol.HeaderSize + payloadLen !== raw.byteLength) return null
  if (view.getUint16(6, false) !== 0) return null

  if (frameType === WireFrameKind.Ping || frameType === WireFrameKind.Pong) {
    return {
      channelId,
      frameType,
      flags,
      reqId,
      op: frameType === WireFrameKind.Ping ? 'ctrl.ping' : 'ctrl.pong',
      data: null,
    }
  }

  // Zstd-compressed payloads cannot be decoded without a zstd decoder in plain JS;
  // ignore cleanly rather than throwing on binary bytes.
  if ((flags & WireFlag.CompressedZstd) !== 0) {
    return null
  }

  if (payloadLen === 0) {
    return { channelId, frameType, flags, reqId, op: '', data: null }
  }

  try {
    const jsonText = textDecoder.decode(
      raw.subarray(WireProtocol.HeaderSize, WireProtocol.HeaderSize + payloadLen),
    )
    const env = JSON.parse(jsonText) as { op?: unknown; data?: unknown }
    return {
      channelId,
      frameType,
      flags,
      reqId,
      op: typeof env.op === 'string' ? env.op : '',
      data: env.data ?? null,
    }
  } catch {
    return null
  }
}

const listenersByOp = new Map<string, Set<WireEventListener>>()
const wildcardListeners = new Set<WireEventListener>()

let reqCounter = 1

function dispatchWireEvent(op: string, data: unknown, frame?: DecodedWireFrame): void {
  if (!op) return
  const exact = listenersByOp.get(op)
  if (exact) {
    for (const fn of exact) {
      try {
        fn(op, data, frame)
      } catch {
        // Isolate subscriber errors.
      }
    }
  }
  for (const fn of wildcardListeners) {
    try {
      fn(op, data, frame)
    } catch {
      // Isolate subscriber errors.
    }
  }
}

adapter.onEvent((event: AdapterEvent) => {
  if (event.type !== 'channel.wire_event' || typeof event.payload !== 'object' || event.payload === null) return
  const eventChannelId = typeof event.channel_id === 'string' ? event.channel_id : event.channelId
  if (typeof eventChannelId === 'string' && eventChannelId !== activeChannelId()) return
  const envelope = event.payload
  if ('op' in envelope && typeof envelope.op === 'string') {
    dispatchWireEvent(envelope.op, 'data' in envelope ? envelope.data : null)
  }
})

export function onWireEvent(op: string, listener: WireEventListener): () => void {
  if (op === '*') {
    wildcardListeners.add(listener)
    return () => wildcardListeners.delete(listener)
  }
  let set = listenersByOp.get(op)
  if (!set) {
    set = new Set<WireEventListener>()
    listenersByOp.set(op, set)
  }
  set.add(listener)
  return () => {
    set?.delete(listener)
    if (set && set.size === 0) listenersByOp.delete(op)
  }
}

export function injectWireEventForTest(op: string, data: unknown): void {
  dispatchWireEvent(op, data)
}

export async function sendWireFrame(
  wireChannel: number,
  op: string,
  data: unknown,
  opts: { expectAck?: boolean } = {},
): Promise<boolean> {
  const channelId = activeChannelId()
  try {
    await adapter.command({
      op: 'channel.send_wire_frame',
      channel_id: channelId,
      data: {
        channel_id: channelId,
        wire_channel: wireChannel,
        frame_type: WireFrameKind.JsonEvent,
        flags: opts.expectAck ? WireFlag.ExpectAck : WireFlag.None,
        request_or_stream_id: ++reqCounter,
        op,
        data,
      },
    })
    return true
  } catch {
    return false
  }
}

