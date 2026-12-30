import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import {
  decodeWireEnvelope,
  decodeWireFrame,
  encodeWireFrame,
  WireDecodeError,
} from './wireCodec'

const here = dirname(fileURLToPath(import.meta.url))
const vectorsPath = resolve(here, '../../../contracts/fixtures/wire_vectors.json')

interface VectorsFile {
  version: number
  valid: Array<{
    name: string
    channel_id: number
    frame_type: number
    flags: number
    req_id: number
    frame_base64: string
    payload_base64?: string
    payload_utf8?: string
    compressed_zstd?: boolean
  }>
  invalid: Array<{
    name: string
    frame_base64: string
    expected_err: string
  }>
}

function fromB64(b64 = ''): Uint8Array {
  if (!b64) return new Uint8Array(0)
  return new Uint8Array(Buffer.from(b64, 'base64'))
}

describe('TS wireCodec cross-language golden vectors', () => {
  const fx = JSON.parse(readFileSync(vectorsPath, 'utf8')) as VectorsFile

  it('reads uncompressed payloads in place and enforces the reserved header like the Go SDK', () => {
    const raw = encodeWireFrame({ channelId: 1, frameType: 1, payload: new Uint8Array([1, 2]) })
    expect(decodeWireFrame(raw).payload.buffer).toBe(raw.buffer)
    raw[7] = 1
    expect(() => decodeWireFrame(raw)).toThrowError(/reserved/)
  })

  it('decodes every valid Go-generated frame including real Zstd payloads', () => {
    expect(fx.version).toBe(1)
    for (const tc of fx.valid) {
      const frame = decodeWireFrame(fromB64(tc.frame_base64))
      expect(frame.channelId, tc.name).toBe(tc.channel_id)
      expect(frame.frameType, tc.name).toBe(tc.frame_type)
      expect(frame.flags, tc.name).toBe(tc.flags)
      expect(frame.reqId, tc.name).toBe(tc.req_id)
      expect(frame.reserved, tc.name).toBe(0)
      expect(Buffer.from(frame.payload).equals(Buffer.from(fromB64(tc.payload_base64))), tc.name).toBe(true)

      if (tc.payload_utf8) {
        const env = decodeWireEnvelope(frame)
        expect(env?.op, tc.name).toBeTruthy()
      }

      if (!tc.compressed_zstd) {
        const reencoded = encodeWireFrame({
          channelId: tc.channel_id,
          frameType: tc.frame_type,
          flags: tc.flags,
          reqId: tc.req_id,
          payload: fromB64(tc.payload_base64),
        })
        expect(Buffer.from(reencoded).equals(Buffer.from(fromB64(tc.frame_base64))), `reencode:${tc.name}`).toBe(true)
      }
    }
  })

  it('rejects every invalid frame including corrupt Zstd and 4 MiB zip bomb', () => {
    for (const tc of fx.invalid) {
      let thrown: unknown = null
      try {
        decodeWireFrame(fromB64(tc.frame_base64))
      } catch (err) {
        thrown = err
      }
      expect(thrown, tc.name).toBeInstanceOf(WireDecodeError)
      expect((thrown as WireDecodeError).code, tc.name).toBe(tc.expected_err)
    }
  })
})
