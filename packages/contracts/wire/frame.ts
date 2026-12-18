import { type ConstantGroup } from "../schema/_dsl.ts";

export const WIRE_MAGIC = 0x44;
export const WIRE_VERSION = 0x01;
export const WIRE_HEADER_SIZE = 16;
export const WIRE_MAX_PAYLOAD_BYTES = 4_194_304;
export const WIRE_PING_INTERVAL_MS = 25_000;
export const WIRE_PONG_TIMEOUT_MS = 10_000;
export const WIRE_AUTH_TIMEOUT_MS = 5_000;
export const WIRE_DEFAULT_LEASE_SEC = 45;
export const WIRE_LEASE_RENEW_INTERVAL_SEC = 15;

export const WireChannelId = {
  Ctrl: 0x00,
  Im: 0x01,
  Exec: 0x02,
  Stream: 0x03,
  Signal: 0x04,
} as const;

export const WireFrameType = {
  JsonEvent: 0x01,
  Ack: 0x02,
  BinaryChunk: 0x03,
  Ping: 0x04,
  Pong: 0x05,
} as const;

export const WireFrameFlags = {
  None: 0x0000,
  ExpectAck: 0x0001,
  CompressedZstd: 0x0002,
  Error: 0x0004,
} as const;

export const WIRE_CONSTANTS: readonly ConstantGroup[] = [
  {
    name: "WireProtocol",
    valueType: "uint32",
    description: "16-byte Big-Endian multiplexed binary frame header constants",
    entries: {
      Magic: WIRE_MAGIC,
      Version: WIRE_VERSION,
      HeaderSize: WIRE_HEADER_SIZE,
      MaxPayloadBytes: WIRE_MAX_PAYLOAD_BYTES,
      PingIntervalMs: WIRE_PING_INTERVAL_MS,
      PongTimeoutMs: WIRE_PONG_TIMEOUT_MS,
      AuthTimeoutMs: WIRE_AUTH_TIMEOUT_MS,
      DefaultLeaseSec: WIRE_DEFAULT_LEASE_SEC,
      LeaseRenewIntervalSec: WIRE_LEASE_RENEW_INTERVAL_SEC,
    },
  },
  {
    name: "WireChannel",
    valueType: "uint8",
    description: "Multiplexed binary frame channel identifiers",
    entries: {
      Ctrl: WireChannelId.Ctrl,
      Im: WireChannelId.Im,
      Exec: WireChannelId.Exec,
      Stream: WireChannelId.Stream,
      Signal: WireChannelId.Signal,
    },
  },
  {
    name: "WireFrameKind",
    valueType: "uint8",
    description: "Binary frame payload encoding types",
    entries: {
      JsonEvent: WireFrameType.JsonEvent,
      Ack: WireFrameType.Ack,
      BinaryChunk: WireFrameType.BinaryChunk,
      Ping: WireFrameType.Ping,
      Pong: WireFrameType.Pong,
    },
  },
  {
    name: "WireFlag",
    valueType: "uint16",
    description: "Binary frame header flags bitmask",
    entries: {
      None: WireFrameFlags.None,
      ExpectAck: WireFrameFlags.ExpectAck,
      CompressedZstd: WireFrameFlags.CompressedZstd,
      Error: WireFrameFlags.Error,
    },
  },
];
