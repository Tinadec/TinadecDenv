/**
 * Minimal pure-TypeScript ISO 18004 QR Code (Byte mode, ECC Level L, Versions 1–10)
 * SVG generator for local zero-dependency Invite QR codes.
 */

// Version 1..10 total codewords, EC codewords per block, and block counts (Level L)
// [version, size, totalDataBytes, ecPerBlock, blocksG1, dataG1, blocksG2, dataG2, alignments]
type VersionSpec = readonly [
  version: number,
  size: number,
  totalData: number,
  ecPerBlock: number,
  blocksG1: number,
  dataG1: number,
  blocksG2: number,
  dataG2: number,
  alignments: readonly number[],
]

const VERSION_SPECS: readonly VersionSpec[] = [
  [1, 21, 19, 7, 1, 19, 0, 0, []],
  [2, 25, 34, 10, 1, 34, 0, 0, [6, 18]],
  [3, 29, 55, 15, 1, 55, 0, 0, [6, 22]],
  [4, 33, 80, 20, 1, 80, 0, 0, [6, 26]],
  [5, 37, 108, 26, 1, 108, 0, 0, [6, 30]],
  [6, 41, 136, 18, 2, 68, 0, 0, [6, 34]],
  [7, 45, 156, 20, 2, 78, 0, 0, [6, 22, 38]],
  [8, 49, 194, 24, 2, 97, 0, 0, [6, 24, 42]],
  [9, 53, 232, 30, 2, 116, 0, 0, [6, 26, 46]],
  [10, 57, 274, 18, 2, 68, 2, 69, [6, 28, 50]],
]

// Precomputed GF(256) exp/log tables with primitive polynomial 0x11d
const GF_EXP = new Uint8Array(512)
const GF_LOG = new Uint8Array(256)
{
  let x = 1
  for (let i = 0; i < 255; i += 1) {
    GF_EXP[i] = x
    GF_LOG[x] = i
    x <<= 1
    if (x & 0x100) x ^= 0x11d
  }
  for (let i = 255; i < 512; i += 1) {
    GF_EXP[i] = GF_EXP[i - 255]!
  }
}

function gfMul(a: number, b: number): number {
  if (a === 0 || b === 0) return 0
  return GF_EXP[GF_LOG[a]! + GF_LOG[b]!]!
}

function rsGeneratorPoly(degree: number): Uint8Array {
  let poly = new Uint8Array([1])
  for (let i = 0; i < degree; i += 1) {
    const next = new Uint8Array(poly.length + 1)
    const factor = GF_EXP[i]!
    for (let j = 0; j < poly.length; j += 1) {
      next[j]! ^= poly[j]!
      next[j + 1]! ^= gfMul(poly[j]!, factor)
    }
    poly = next
  }
  return poly
}

function rsComputeEc(data: Uint8Array, ecCount: number): Uint8Array {
  const gen = rsGeneratorPoly(ecCount)
  const out = new Uint8Array(ecCount)
  for (let i = 0; i < data.length; i += 1) {
    const factor = data[i]! ^ out[0]!
    for (let j = 0; j < ecCount - 1; j += 1) {
      out[j] = out[j + 1]!
    }
    out[ecCount - 1] = 0
    if (factor !== 0) {
      for (let j = 0; j < ecCount; j += 1) {
        out[j]! ^= gfMul(gen[j + 1]!, factor)
      }
    }
  }
  return out
}

function encodeUtf8(text: string): Uint8Array {
  if (typeof TextEncoder !== 'undefined') {
    return new TextEncoder().encode(text)
  }
  const bytes: number[] = []
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i)
    if (code < 0x80) bytes.push(code)
    else if (code < 0x800) bytes.push(0xc0 | (code >> 6), 0x80 | (code & 0x3f))
    else bytes.push(0xe0 | (code >> 12), 0x80 | ((code >> 6) & 0x3f), 0x80 | (code & 0x3f))
  }
  return new Uint8Array(bytes)
}

function pickVersion(byteLen: number): VersionSpec {
  for (const spec of VERSION_SPECS) {
    const version = spec[0]
    const totalDataBits = spec[2] * 8
    const countBits = version <= 9 ? 8 : 16
    const neededBits = 4 + countBits + byteLen * 8
    if (neededBits <= totalDataBits) return spec
  }
  return VERSION_SPECS[VERSION_SPECS.length - 1]!
}

function buildDataCodewords(bytes: Uint8Array, spec: VersionSpec): Uint8Array {
  const version = spec[0]
  const totalData = spec[2]
  const countBits = version <= 9 ? 8 : 16
  const maxBytes = Math.floor((totalData * 8 - 4 - countBits) / 8)
  const payload = bytes.length > maxBytes ? bytes.slice(0, maxBytes) : bytes

  const bits: number[] = []
  const pushBits = (val: number, len: number): void => {
    for (let i = len - 1; i >= 0; i -= 1) {
      bits.push((val >>> i) & 1)
    }
  }

  // Byte mode indicator (0100)
  pushBits(0b0100, 4)
  pushBits(payload.length, countBits)
  for (let i = 0; i < payload.length; i += 1) {
    pushBits(payload[i]!, 8)
  }

  const totalBits = totalData * 8
  const terminator = Math.min(4, totalBits - bits.length)
  pushBits(0, terminator)
  while (bits.length % 8 !== 0) bits.push(0)

  const out = new Uint8Array(totalData)
  let byteIdx = 0
  for (let i = 0; i < bits.length; i += 8) {
    let b = 0
    for (let j = 0; j < 8; j += 1) {
      b = (b << 1) | (bits[i + j] ?? 0)
    }
    out[byteIdx] = b
    byteIdx += 1
  }
  const padBytes = [0xec, 0x11]
  let p = 0
  while (byteIdx < totalData) {
    out[byteIdx] = padBytes[p % 2]!
    byteIdx += 1
    p += 1
  }
  return out
}

function interleaveCodewords(data: Uint8Array, spec: VersionSpec): Uint8Array {
  const [, , , ecPerBlock, blocksG1, dataG1, blocksG2, dataG2] = spec
  const dataBlocks: Uint8Array[] = []
  const ecBlocks: Uint8Array[] = []
  let offset = 0

  for (let i = 0; i < blocksG1; i += 1) {
    const blk = data.slice(offset, offset + dataG1)
    offset += dataG1
    dataBlocks.push(blk)
    ecBlocks.push(rsComputeEc(blk, ecPerBlock))
  }
  for (let i = 0; i < blocksG2; i += 1) {
    const blk = data.slice(offset, offset + dataG2)
    offset += dataG2
    dataBlocks.push(blk)
    ecBlocks.push(rsComputeEc(blk, ecPerBlock))
  }

  const maxDataLen = Math.max(dataG1, dataG2)
  const totalLen = data.length + (blocksG1 + blocksG2) * ecPerBlock
  const result = new Uint8Array(totalLen)
  let idx = 0

  for (let i = 0; i < maxDataLen; i += 1) {
    for (const blk of dataBlocks) {
      if (i < blk.length) {
        result[idx] = blk[i]!
        idx += 1
      }
    }
  }
  for (let i = 0; i < ecPerBlock; i += 1) {
    for (const blk of ecBlocks) {
      result[idx] = blk[i]!
      idx += 1
    }
  }
  return result
}

function formatInfoBits(mask: number): number {
  // ECC Level L = 01
  const data = (0b01 << 3) | (mask & 0b111)
  let rem = data
  for (let i = 0; i < 10; i += 1) {
    rem = (rem << 1) ^ ((rem >>> 9) * 0x537)
  }
  return ((data << 10) | rem) ^ 0x5412
}

function versionInfoBits(version: number): number {
  let rem = version
  for (let i = 0; i < 12; i += 1) {
    rem = (rem << 1) ^ ((rem >>> 11) * 0x1f25)
  }
  return (version << 12) | rem
}

export interface QrMatrix {
  size: number
  modules: boolean[][]
}

export function generateQrMatrix(text: string): QrMatrix {
  const bytes = encodeUtf8(text)
  const spec = pickVersion(bytes.length)
  const [version, size, , , , , , , alignments] = spec
  const data = buildDataCodewords(bytes, spec)
  const codewords = interleaveCodewords(data, spec)

  const modules: boolean[][] = Array.from({ length: size }, () => Array<boolean>(size).fill(false))
  const isFunction: boolean[][] = Array.from({ length: size }, () => Array<boolean>(size).fill(false))

  const setFn = (r: number, c: number, dark: boolean): void => {
    if (r < 0 || c < 0 || r >= size || c >= size) return
    modules[r]![c] = dark
    isFunction[r]![c] = true
  }

  const drawFinder = (top: number, left: number): void => {
    for (let dr = -1; dr <= 7; dr += 1) {
      for (let dc = -1; dc <= 7; dc += 1) {
        const r = top + dr
        const c = left + dc
        if (r < 0 || c < 0 || r >= size || c >= size) continue
        const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6
        const onOuterBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6
        const inCenter = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
        setFn(r, c, inOuter && (onOuterBorder || inCenter))
      }
    }
  }

  drawFinder(0, 0)
  drawFinder(0, size - 7)
  drawFinder(size - 7, 0)

  // Timing patterns
  for (let i = 8; i < size - 8; i += 1) {
    setFn(6, i, i % 2 === 0)
    setFn(i, 6, i % 2 === 0)
  }

  // Alignment patterns
  for (const r of alignments) {
    for (const c of alignments) {
      const overlapsFinder =
        (r <= 8 && c <= 8) || (r <= 8 && c >= size - 9) || (r >= size - 9 && c <= 8)
      if (overlapsFinder) continue
      for (let dr = -2; dr <= 2; dr += 1) {
        for (let dc = -2; dc <= 2; dc += 1) {
          const dist = Math.max(Math.abs(dr), Math.abs(dc))
          setFn(r + dr, c + dc, dist !== 1)
        }
      }
    }
  }

  // Reserve format info & dark module
  for (let i = 0; i <= 8; i += 1) {
    if (i !== 6) {
      setFn(8, i, false)
      setFn(i, 8, false)
    }
  }
  for (let i = size - 8; i < size; i += 1) {
    setFn(8, i, false)
    setFn(i, 8, false)
  }
  setFn(size - 8, 8, true)

  // Version info for v >= 7
  if (version >= 7) {
    const vBits = versionInfoBits(version)
    for (let i = 0; i < 18; i += 1) {
      const bit = ((vBits >>> i) & 1) !== 0
      const a = size - 11 + (i % 3)
      const b = Math.floor(i / 3)
      setFn(a, b, bit)
      setFn(b, a, bit)
    }
  }

  // Place data bits in upward/downward zigzag columns
  let bitIdx = 0
  const totalBits = codewords.length * 8
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5
    const upward = ((size - 1 - right) & 2) === 0
    for (let step = 0; step < size; step += 1) {
      const r = upward ? size - 1 - step : step
      for (let j = 0; j < 2; j += 1) {
        const c = right - j
        if (isFunction[r]![c]) continue
        let dark = false
        if (bitIdx < totalBits) {
          const byte = codewords[bitIdx >>> 3]!
          dark = ((byte >>> (7 - (bitIdx & 7))) & 1) !== 0
          bitIdx += 1
        }
        // Apply mask 0: (r + c) % 2 === 0
        if ((r + c) % 2 === 0) dark = !dark
        modules[r]![c] = dark
      }
    }
  }

  // Write format info for mask 0
  const fmt = formatInfoBits(0)
  for (let i = 0; i <= 5; i += 1) {
    const bit = ((fmt >>> i) & 1) !== 0
    modules[8]![i] = bit
  }
  modules[8]![7] = ((fmt >>> 6) & 1) !== 0
  modules[8]![8] = ((fmt >>> 7) & 1) !== 0
  modules[7]![8] = ((fmt >>> 8) & 1) !== 0
  for (let i = 9; i < 15; i += 1) {
    modules[14 - i]![8] = ((fmt >>> i) & 1) !== 0
  }
  for (let i = 0; i < 8; i += 1) {
    modules[size - 1 - i]![8] = ((fmt >>> i) & 1) !== 0
  }
  for (let i = 8; i < 15; i += 1) {
    modules[8]![size - 15 + i] = ((fmt >>> i) & 1) !== 0
  }

  return { size, modules }
}

/**
 * Generates an SVG `<path>` `d` attribute string and viewBox dimension (including quiet zone)
 * suitable for inline Vue `<svg :viewBox="..."> <path :d="..." /> </svg>`.
 */
export function buildQrSvgPath(
  text: string,
  quietZone = 3,
): { viewBoxSize: number; pathD: string; moduleCount: number } {
  const { size, modules } = generateQrMatrix(text)
  const parts: string[] = []
  for (let r = 0; r < size; r += 1) {
    const row = modules[r]!
    for (let c = 0; c < size; c += 1) {
      if (row[c]) {
        parts.push(`M${c + quietZone},${r + quietZone}h1v1h-1z`)
      }
    }
  }
  return {
    viewBoxSize: size + quietZone * 2,
    pathD: parts.join(''),
    moduleCount: size,
  }
}
