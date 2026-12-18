export const MAGIC = 0x44; // 'D'
export const VERSION = 0x01;
export const HEADER_LEN = 16;
export const MAX_PAYLOAD_BYTES = 4 * 1024 * 1024; // 4,194,304 bytes (4 MiB)
export const ZSTD_COMPRESS_THRESHOLD_BYTES = 2048;

export const ChannelId = {
  CTRL: 0x00,
  IM: 0x01,
  EXEC: 0x02,
  STREAM: 0x03,
  SIGNAL: 0x04,
} as const;

export const FrameType = {
  JSON_EVENT: 0x01,
  ACK: 0x02,
  BINARY_CHUNK: 0x03,
  PING: 0x04,
  PONG: 0x05,
} as const;

export const FrameFlags = {
  NONE: 0x0000,
  EXPECT_ACK: 0x0001,
  COMPRESSED_ZSTD: 0x0002,
  ERROR: 0x0004,
} as const;

export interface WireFrame {
  magic: number;
  version: number;
  channelId: number;
  frameType: number;
  flags: number;
  reserved: number;
  reqId: number;
  payload: Uint8Array;
}

const VALID_CHANNELS = new Set<number>(Object.values(ChannelId));
const VALID_FRAME_TYPES = new Set<number>(Object.values(FrameType));

export function encodeFrame(
  input: Omit<WireFrame, 'magic' | 'version' | 'reserved'> & {
    magic?: number;
    version?: number;
    reserved?: number;
  },
): Uint8Array {
  const magic = input.magic ?? MAGIC;
  const version = input.version ?? VERSION;
  // Defaults to 0x0000 per Doc 17 §2.1; input.reserved remains optional for negative/compat tests.
  const reserved = input.reserved ?? 0x0000;

  if (!VALID_CHANNELS.has(input.channelId)) {
    throw new Error(`Invalid ChannelId: 0x${input.channelId.toString(16)}`);
  }
  if (!VALID_FRAME_TYPES.has(input.frameType)) {
    throw new Error(`Invalid FrameType: 0x${input.frameType.toString(16)}`);
  }
  if (input.payload.byteLength > MAX_PAYLOAD_BYTES) {
    throw new Error(
      `Payload length ${input.payload.byteLength} exceeds MAX_PAYLOAD_BYTES (${MAX_PAYLOAD_BYTES})`,
    );
  }

  const out = new Uint8Array(HEADER_LEN + input.payload.byteLength);
  const view = new DataView(out.buffer, out.byteOffset, out.byteLength);
  view.setUint8(0, magic);
  view.setUint8(1, version);
  view.setUint8(2, input.channelId);
  view.setUint8(3, input.frameType);
  view.setUint16(4, input.flags & 0xffff, false);
  view.setUint16(6, reserved & 0xffff, false);
  view.setUint32(8, input.reqId >>> 0, false);
  view.setUint32(12, input.payload.byteLength >>> 0, false);
  out.set(input.payload, HEADER_LEN);
  return out;
}

export function encodeJsonFrame(
  channelId: number,
  op: string,
  data: unknown,
  opts: { reqId?: number; flags?: number; frameType?: number } = {},
): Uint8Array {
  const payloadText = JSON.stringify({ op, data });
  const payload = new TextEncoder().encode(payloadText);
  return encodeFrame({
    channelId,
    frameType: opts.frameType ?? FrameType.JSON_EVENT,
    flags: opts.flags ?? FrameFlags.NONE,
    reqId: opts.reqId ?? 0,
    payload,
  });
}

export function decodeFrame(buf: Uint8Array): { frame: WireFrame; bytesRead: number } {
  if (buf.byteLength < HEADER_LEN) {
    throw new Error(`Frame buffer too short: ${buf.byteLength} < ${HEADER_LEN}`);
  }
  const view = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
  const magic = view.getUint8(0);
  if (magic !== MAGIC) {
    throw new Error(`Invalid magic byte: expected 0x44, got 0x${magic.toString(16)}`);
  }
  const version = view.getUint8(1);
  if (version !== VERSION) {
    throw new Error(`Unsupported wire version: expected 0x01, got 0x${version.toString(16)}`);
  }
  const channelId = view.getUint8(2);
  if (!VALID_CHANNELS.has(channelId)) {
    throw new Error(`Unknown ChannelId: 0x${channelId.toString(16)}`);
  }
  const frameType = view.getUint8(3);
  if (!VALID_FRAME_TYPES.has(frameType)) {
    throw new Error(`Unknown FrameType: 0x${frameType.toString(16)}`);
  }
  const flags = view.getUint16(4, false);
  const reserved = view.getUint16(6, false);
  const reqId = view.getUint32(8, false);
  const payloadLen = view.getUint32(12, false);

  if (payloadLen > MAX_PAYLOAD_BYTES) {
    throw new Error(
      `Frame payload length ${payloadLen} exceeds MAX_PAYLOAD_BYTES (${MAX_PAYLOAD_BYTES})`,
    );
  }
  if (buf.byteLength < HEADER_LEN + payloadLen) {
    throw new Error(
      `Truncated frame payload: have ${buf.byteLength - HEADER_LEN} bytes, expected ${payloadLen}`,
    );
  }

  const payload = buf.slice(HEADER_LEN, HEADER_LEN + payloadLen);
  return {
    frame: {
      magic,
      version,
      channelId,
      frameType,
      flags,
      reserved,
      reqId,
      payload,
    },
    bytesRead: HEADER_LEN + payloadLen,
  };
}

export function decodeJsonPayload<T = Record<string, unknown>>(frame: WireFrame): T {
  const text = new TextDecoder().decode(frame.payload);
  return JSON.parse(text) as T;
}
