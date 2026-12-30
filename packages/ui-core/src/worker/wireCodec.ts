import { Decompress } from 'fzstd'
import {
  WireChannel,
  WireFlag,
  WireFrameKind,
  WireProtocol,
} from '../generated/contracts.gen.ts'

export type WireDecodeErrorCode =
  | 'too_short'
  | 'invalid_magic'
  | 'unsupported_version'
  | 'invalid_channel'
  | 'invalid_frame_type'
  | 'invalid_reserved'
  | 'payload_too_large'
  | 'truncated'
  | 'trailing_bytes'
  | 'decompress_failed'

export class WireDecodeError extends Error {
  constructor(
    public readonly code: WireDecodeErrorCode,
    message: string,
  ) {
    super(message)
    this.name = 'WireDecodeError'
  }
}

export interface WireEnvelope {
  op: string
  data?: unknown
}

export interface DecodedWireFrame {
  channelId: number
  frameType: number
  flags: number
  reserved: number
  reqId: number
  payload: Uint8Array
}

export interface EncodeFrameInput {
  channelId: number
  frameType: number
  flags?: number
  reqId?: number
  payload?: Uint8Array
}

const textEncoder = new TextEncoder()
const textDecoder = new TextDecoder()

export function isValidWireChannel(channelId: number): boolean {
  return Number.isInteger(channelId) && channelId >= 0 && channelId <= WireChannel.Signal
}

export function isValidWireFrameType(frameType: number): boolean {
  return (
    Number.isInteger(frameType) &&
    frameType >= WireFrameKind.JsonEvent &&
    frameType <= WireFrameKind.Pong
  )
}

export function encodeWireFrame(input: EncodeFrameInput): Uint8Array<ArrayBuffer> {
  if (!isValidWireChannel(input.channelId)) {
    throw new WireDecodeError('invalid_channel', `Invalid channel id: 0x${input.channelId.toString(16)}`)
  }
  if (!isValidWireFrameType(input.frameType)) {
    throw new WireDecodeError('invalid_frame_type', `Invalid frame type: 0x${input.frameType.toString(16)}`)
  }
  const payload = input.payload ?? new Uint8Array(0)
  if (payload.byteLength > WireProtocol.MaxPayloadBytes) {
    throw new WireDecodeError('payload_too_large', `Payload length ${payload.byteLength} exceeds ${WireProtocol.MaxPayloadBytes}`)
  }

  const buf = new ArrayBuffer(WireProtocol.HeaderSize + payload.byteLength)
  const out = new Uint8Array(buf)
  const view = new DataView(buf)
  out[0] = WireProtocol.Magic
  out[1] = WireProtocol.Version
  out[2] = input.channelId & 0xff
  out[3] = input.frameType & 0xff
  view.setUint16(4, (input.flags ?? WireFlag.None) & 0xffff, false)
  view.setUint16(6, 0, false)
  view.setUint32(8, (input.reqId ?? 0) >>> 0, false)
  view.setUint32(12, payload.byteLength >>> 0, false)
  if (payload.byteLength > 0) {
    out.set(payload, WireProtocol.HeaderSize)
  }
  return out
}

export function encodeWireControlFrame(
  frameType: number,
  reqId = 0,
  channelId: number = WireChannel.Ctrl,
): Uint8Array<ArrayBuffer> {
  return encodeWireFrame({ channelId, frameType, flags: WireFlag.None, reqId })
}

export function encodeWireJsonFrame(
  channelId: number,
  op: string,
  data: unknown,
  options: { frameType?: number; flags?: number; reqId?: number } = {},
): Uint8Array<ArrayBuffer> {
  const payload = textEncoder.encode(JSON.stringify({ op, data }))
  return encodeWireFrame({
    channelId,
    frameType: options.frameType ?? WireFrameKind.JsonEvent,
    flags: options.flags ?? WireFlag.None,
    reqId: options.reqId ?? 0,
    payload,
  })
}

/** Streaming Zstd decompression with hard max-output limit to block zip bombs. */
export function decompressZstdBounded(
  compressed: Uint8Array,
  maxBytes: number = WireProtocol.MaxPayloadBytes,
): Uint8Array {
  const chunks: Uint8Array[] = []
  let total = 0
  let bombed = false
  try {
    const dec = new Decompress((chunk) => {
      if (bombed) return
      total += chunk.byteLength
      if (total > maxBytes) {
        bombed = true
        throw new WireDecodeError('payload_too_large', `Decompressed payload exceeds ${maxBytes} bytes`)
      }
      chunks.push(chunk.slice())
    })
    dec.push(compressed, true)
  } catch (err) {
    if (err instanceof WireDecodeError) throw err
    if (bombed) {
      throw new WireDecodeError('payload_too_large', `Decompressed payload exceeds ${maxBytes} bytes`)
    }
    throw new WireDecodeError('decompress_failed', err instanceof Error ? err.message : String(err))
  }
  if (bombed || total > maxBytes) {
    throw new WireDecodeError('payload_too_large', `Decompressed payload exceeds ${maxBytes} bytes`)
  }
  const out = new Uint8Array(total)
  let offset = 0
  for (const chunk of chunks) {
    out.set(chunk, offset)
    offset += chunk.byteLength
  }
  return out
}

export function decodeWireFrame(raw: Uint8Array): DecodedWireFrame {
  if (raw.byteLength < WireProtocol.HeaderSize) {
    throw new WireDecodeError('too_short', `Frame shorter than ${WireProtocol.HeaderSize}-byte header`)
  }
  const magic = raw[0]!
  if (magic !== WireProtocol.Magic) {
    throw new WireDecodeError('invalid_magic', `Invalid wire magic: 0x${magic.toString(16)}`)
  }
  const version = raw[1]!
  if (version !== WireProtocol.Version) {
    throw new WireDecodeError('unsupported_version', `Unsupported wire version: ${version}`)
  }
  const channelId = raw[2]!
  if (!isValidWireChannel(channelId)) {
    throw new WireDecodeError('invalid_channel', `Invalid channel id: 0x${channelId.toString(16)}`)
  }
  const frameType = raw[3]!
  if (!isValidWireFrameType(frameType)) {
    throw new WireDecodeError('invalid_frame_type', `Invalid frame type: 0x${frameType.toString(16)}`)
  }
  const view = new DataView(raw.buffer, raw.byteOffset, raw.byteLength)
  const flags = view.getUint16(4, false)
  const reserved = view.getUint16(6, false)
  if (reserved !== 0) throw new WireDecodeError('invalid_reserved', 'Non-zero reserved wire header')
  const reqId = view.getUint32(8, false)
  const payloadLen = view.getUint32(12, false)

  if (payloadLen > WireProtocol.MaxPayloadBytes) {
    throw new WireDecodeError('payload_too_large', `Payload length ${payloadLen} exceeds ${WireProtocol.MaxPayloadBytes}`)
  }
  const expectedLen = WireProtocol.HeaderSize + payloadLen
  if (raw.byteLength < expectedLen) {
    throw new WireDecodeError('truncated', `Truncated frame: have ${raw.byteLength}, need ${expectedLen}`)
  }
  if (raw.byteLength > expectedLen) {
    throw new WireDecodeError('trailing_bytes', `Unexpected trailing bytes: ${raw.byteLength - expectedLen}`)
  }

  const wirePayload = raw.subarray(WireProtocol.HeaderSize, expectedLen)
  const payload =
    (flags & WireFlag.CompressedZstd) !== 0
      ? decompressZstdBounded(wirePayload, WireProtocol.MaxPayloadBytes)
      : wirePayload

  return { channelId, frameType, flags, reserved, reqId, payload }
}

export function decodeWireEnvelope(frame: DecodedWireFrame): WireEnvelope | null {
  if (frame.frameType === WireFrameKind.Ping) return { op: 'ctrl.ping', data: null }
  if (frame.frameType === WireFrameKind.Pong) return { op: 'ctrl.pong', data: null }
  if (frame.payload.byteLength === 0) return null
  try {
    const parsed = JSON.parse(textDecoder.decode(frame.payload)) as { op?: unknown; data?: unknown }
    if (typeof parsed?.op !== 'string' || !parsed.op) return null
    return { op: parsed.op, data: parsed.data ?? null }
  } catch {
    return null
  }
}
