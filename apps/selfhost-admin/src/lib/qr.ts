/**
 * Pure TypeScript, zero-dependency ISO/IEC 18004 QR Code encoder (Byte mode, ECC Level M)
 * for generating crisp local SVG QR codes for invite links & Office pairing payloads.
 */

export interface QrMatrix {
  size: number
  modules: boolean[][]
}

// Capacity in bytes for Byte Mode, ECC Level M (versions 1..10)
const VERSION_CAPACITY_M = [0, 14, 26, 42, 62, 84, 106, 122, 152, 180, 213] as const

// [totalCodewords, ecCodewordsPerBlock, group1Blocks, group1DataCW, group2Blocks, group2DataCW]
const RS_BLOCKS_M: readonly (readonly [number, number, number, number, number, number])[] = [
  [0, 0, 0, 0, 0, 0], // placeholder v0
  [26, 10, 1, 16, 0, 0], // v1
  [44, 16, 1, 28, 0, 0], // v2
  [70, 26, 1, 44, 0, 0], // v3
  [100, 18, 2, 32, 0, 0], // v4
  [134, 24, 2, 43, 0, 0], // v5
  [172, 16, 4, 27, 0, 0], // v6
  [196, 18, 4, 31, 0, 0], // v7
  [242, 22, 2, 38, 2, 39], // v8
  [292, 22, 3, 36, 2, 37], // v9
  [346, 26, 4, 43, 1, 44], // v10
]

const ALIGNMENT_PATTERNS: readonly (readonly number[])[] = [
  [],
  [],
  [6, 18],
  [6, 22],
  [6, 26],
  [6, 30],
  [6, 34],
  [6, 22, 38],
  [6, 24, 42],
  [6, 26, 46],
  [6, 28, 50],
]

// GF(256) log / exp tables with primitive polynomial 0x11d
const GF_EXP = new Uint8Array(512)
const GF_LOG = new Uint8Array(256)
{
  let x = 1
  for (let i = 0; i < 255; i++) {
    GF_EXP[i] = x
    GF_LOG[x] = i
    x <<= 1
    if (x & 0x100) x ^= 0x11d
  }
  for (let i = 255; i < 512; i++) {
    GF_EXP[i] = GF_EXP[i - 255]
  }
}

function gfMul(a: number, b: number): number {
  if (a === 0 || b === 0) return 0
  return GF_EXP[GF_LOG[a] + GF_LOG[b]]
}

function rsGeneratorPoly(degree: number): Uint8Array {
  let poly = new Uint8Array([1])
  for (let i = 0; i < degree; i++) {
    const next = new Uint8Array(poly.length + 1)
    const factor = GF_EXP[i]
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j]
      next[j + 1] ^= gfMul(poly[j], factor)
    }
    poly = next
  }
  return poly
}

function rsRemainder(data: Uint8Array, ecLen: number): Uint8Array {
  const gen = rsGeneratorPoly(ecLen)
  const res = new Uint8Array(ecLen)
  for (let i = 0; i < data.length; i++) {
    const factor = data[i] ^ res[0]
    res.copyWithin(0, 1)
    res[ecLen - 1] = 0
    for (let j = 0; j < ecLen; j++) {
      res[j] ^= gfMul(gen[j + 1], factor)
    }
  }
  return res
}

function pickVersion(byteLength: number): number {
  for (let v = 1; v <= 10; v++) {
    if (byteLength <= VERSION_CAPACITY_M[v]) return v
  }
  return 10
}

function encodeDataCodewords(bytes: Uint8Array, version: number): Uint8Array {
  const [, , g1Blocks, g1Data, g2Blocks, g2Data] = RS_BLOCKS_M[version]
  const totalDataBytes = g1Blocks * g1Data + g2Blocks * g2Data
  const maxBytes = VERSION_CAPACITY_M[version]
  const payload = bytes.length > maxBytes ? bytes.slice(0, maxBytes) : bytes

  const bits: number[] = []
  const pushBits = (val: number, len: number) => {
    for (let i = len - 1; i >= 0; i--) {
      bits.push((val >>> i) & 1)
    }
  }

  // Mode indicator: Byte mode = 0100
  pushBits(0b0100, 4)
  // Character count indicator: 8 bits for versions 1..9, 16 bits for version 10+
  pushBits(payload.length, version >= 10 ? 16 : 8)
  for (let i = 0; i < payload.length; i++) {
    pushBits(payload[i], 8)
  }

  const totalDataBits = totalDataBytes * 8
  const terminatorLen = Math.min(4, totalDataBits - bits.length)
  pushBits(0, terminatorLen)
  while (bits.length % 8 !== 0) bits.push(0)

  const out = new Uint8Array(totalDataBytes)
  for (let i = 0; i < bits.length / 8; i++) {
    let b = 0
    for (let j = 0; j < 8; j++) b = (b << 1) | bits[i * 8 + j]
    out[i] = b
  }

  let padIdx = 0
  const padBytes = [0xec, 0x11]
  for (let i = bits.length / 8; i < totalDataBytes; i++) {
    out[i] = padBytes[padIdx % 2]
    padIdx++
  }
  return out
}

function interleaveBlocks(data: Uint8Array, version: number): Uint8Array {
  const [totalCW, ecPerBlock, g1Blocks, g1Data, g2Blocks, g2Data] = RS_BLOCKS_M[version]
  const dataBlocks: Uint8Array[] = []
  const ecBlocks: Uint8Array[] = []

  let offset = 0
  for (let i = 0; i < g1Blocks; i++) {
    const block = data.slice(offset, offset + g1Data)
    offset += g1Data
    dataBlocks.push(block)
    ecBlocks.push(rsRemainder(block, ecPerBlock))
  }
  for (let i = 0; i < g2Blocks; i++) {
    const block = data.slice(offset, offset + g2Data)
    offset += g2Data
    dataBlocks.push(block)
    ecBlocks.push(rsRemainder(block, ecPerBlock))
  }

  const result = new Uint8Array(totalCW)
  let pos = 0
  const maxDataLen = Math.max(g1Data, g2Data)
  for (let i = 0; i < maxDataLen; i++) {
    for (const block of dataBlocks) {
      if (i < block.length) result[pos++] = block[i]
    }
  }
  for (let i = 0; i < ecPerBlock; i++) {
    for (const block of ecBlocks) {
      result[pos++] = block[i]
    }
  }
  return result
}

function drawFinder(modules: boolean[][], isFunc: boolean[][], row: number, col: number): void {
  const size = modules.length
  for (let dr = -1; dr <= 7; dr++) {
    for (let dc = -1; dc <= 7; dc++) {
      const r = row + dr
      const c = col + dc
      if (r < 0 || r >= size || c < 0 || c >= size) continue
      const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6
      const onBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6
      const inCenter = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
      modules[r][c] = inOuter && (onBorder || inCenter)
      isFunc[r][c] = true
    }
  }
}

function drawAlignment(modules: boolean[][], isFunc: boolean[][], row: number, col: number): void {
  for (let dr = -2; dr <= 2; dr++) {
    for (let dc = -2; dc <= 2; dc++) {
      const dist = Math.max(Math.abs(dr), Math.abs(dc))
      modules[row + dr][col + dc] = dist !== 1
      isFunc[row + dr][col + dc] = true
    }
  }
}

function computeFormatBits(mask: number): number {
  // ECC Level M = 00 (2 bits) + 3-bit mask
  const data = (0b00 << 3) | mask
  let rem = data << 10
  for (let i = 14; i >= 10; i--) {
    if ((rem >>> i) & 1) rem ^= 0x537 << (i - 10)
  }
  return ((data << 10) | rem) ^ 0x5412
}

function computeVersionBits(version: number): number {
  let rem = version << 12
  for (let i = 17; i >= 12; i--) {
    if ((rem >>> i) & 1) rem ^= 0x1f25 << (i - 12)
  }
  return (version << 12) | rem
}

function drawFormatBits(modules: boolean[][], isFunc: boolean[][], mask: number): void {
  const size = modules.length
  const bits = computeFormatBits(mask)
  const bit = (i: number) => ((bits >>> i) & 1) === 1

  for (let i = 0; i <= 5; i++) {
    modules[8][i] = bit(14 - i)
    isFunc[8][i] = true
  }
  modules[8][7] = bit(8)
  isFunc[8][7] = true
  modules[8][8] = bit(7)
  isFunc[8][8] = true
  modules[7][8] = bit(6)
  isFunc[7][8] = true
  for (let i = 9; i <= 14; i++) {
    modules[14 - i][8] = bit(14 - i)
    isFunc[14 - i][8] = true
  }

  for (let i = 0; i <= 7; i++) {
    modules[8][size - 1 - i] = bit(i)
    isFunc[8][size - 1 - i] = true
  }
  for (let i = 8; i <= 14; i++) {
    modules[size - 15 + i][8] = bit(i)
    isFunc[size - 15 + i][8] = true
  }
  modules[size - 8][8] = true
  isFunc[size - 8][8] = true
}

function drawVersionBits(modules: boolean[][], isFunc: boolean[][], version: number): void {
  if (version < 7) return
  const size = modules.length
  const bits = computeVersionBits(version)
  for (let i = 0; i < 18; i++) {
    const val = ((bits >>> i) & 1) === 1
    const a = size - 11 + (i % 3)
    const b = Math.floor(i / 3)
    modules[a][b] = val
    isFunc[a][b] = true
    modules[b][a] = val
    isFunc[b][a] = true
  }
}

function applyMask(modules: boolean[][], isFunc: boolean[][], mask: number): boolean[][] {
  const size = modules.length
  const out = modules.map((row) => [...row])
  for (let r = 0; r < size; r++) {
    for (let c = 0; c < size; c++) {
      if (isFunc[r][c]) continue
      let invert = false
      switch (mask) {
        case 0:
          invert = (r + c) % 2 === 0
          break
        case 1:
          invert = r % 2 === 0
          break
        case 2:
          invert = c % 3 === 0
          break
        case 3:
          invert = (r + c) % 3 === 0
          break
        case 4:
          invert = (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0
          break
        case 5:
          invert = ((r * c) % 2) + ((r * c) % 3) === 0
          break
        case 6:
          invert = (((r * c) % 2) + ((r * c) % 3)) % 2 === 0
          break
        case 7:
          invert = (((r + c) % 2) + ((r * c) % 3)) % 2 === 0
          break
      }
      if (invert) out[r][c] = !out[r][c]
    }
  }
  return out
}

function penaltyScore(m: boolean[][]): number {
  const n = m.length
  let score = 0
  // Horizontal & vertical runs
  for (let r = 0; r < n; r++) {
    let runH = 1
    let runV = 1
    for (let c = 1; c < n; c++) {
      if (m[r][c] === m[r][c - 1]) {
        runH++
        if (runH === 5) score += 3
        else if (runH > 5) score += 1
      } else {
        runH = 1
      }
      if (m[c][r] === m[c - 1][r]) {
        runV++
        if (runV === 5) score += 3
        else if (runV > 5) score += 1
      } else {
        runV = 1
      }
    }
  }
  // 2x2 blocks
  for (let r = 0; r < n - 1; r++) {
    for (let c = 0; c < n - 1; c++) {
      const v = m[r][c]
      if (v === m[r][c + 1] && v === m[r + 1][c] && v === m[r + 1][c + 1]) {
        score += 3
      }
    }
  }
  // Balance of dark modules
  let dark = 0
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) {
      if (m[r][c]) dark++
    }
  }
  const pct = (dark * 100) / (n * n)
  score += Math.floor(Math.abs(pct - 50) / 5) * 10
  return score
}

export function encodeQrMatrix(text: string): QrMatrix {
  const utf8 = new TextEncoder().encode(text || ' ')
  const version = pickVersion(utf8.length)
  const size = version * 4 + 17

  const modules: boolean[][] = Array.from({ length: size }, () => Array<boolean>(size).fill(false))
  const isFunc: boolean[][] = Array.from({ length: size }, () => Array<boolean>(size).fill(false))

  // Finder patterns
  drawFinder(modules, isFunc, 0, 0)
  drawFinder(modules, isFunc, 0, size - 7)
  drawFinder(modules, isFunc, size - 7, 0)

  // Timing patterns
  for (let i = 8; i < size - 8; i++) {
    modules[6][i] = i % 2 === 0
    isFunc[6][i] = true
    modules[i][6] = i % 2 === 0
    isFunc[i][6] = true
  }

  // Alignment patterns
  const align = ALIGNMENT_PATTERNS[version]
  for (const r of align) {
    for (const c of align) {
      if (isFunc[r][c]) continue
      drawAlignment(modules, isFunc, r, c)
    }
  }

  // Reserve format & version areas before placing data
  drawFormatBits(modules, isFunc, 0)
  drawVersionBits(modules, isFunc, version)

  // Encode & interleave codewords
  const dataCW = encodeDataCodewords(utf8, version)
  const allCW = interleaveBlocks(dataCW, version)

  // Place data bits in zigzag
  let bitIdx = 0
  const totalBits = allCW.length * 8
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5
    const upward = ((right + 1) & 2) === 0
    for (let vert = 0; vert < size; vert++) {
      const r = upward ? size - 1 - vert : vert
      for (let j = 0; j < 2; j++) {
        const c = right - j
        if (isFunc[r][c]) continue
        let dark = false
        if (bitIdx < totalBits) {
          dark = ((allCW[bitIdx >>> 3] >>> (7 - (bitIdx & 7))) & 1) === 1
        }
        modules[r][c] = dark
        bitIdx++
      }
    }
  }

  // Choose mask with lowest penalty
  let bestMask = 0
  let bestScore = Number.POSITIVE_INFINITY
  let bestModules = modules
  for (let mask = 0; mask < 8; mask++) {
    const candidate = applyMask(modules, isFunc, mask)
    drawFormatBits(candidate, isFunc, mask)
    const score = penaltyScore(candidate)
    if (score < bestScore) {
      bestScore = score
      bestMask = mask
      bestModules = candidate
    }
  }
  drawFormatBits(bestModules, isFunc, bestMask)

  return { size, modules: bestModules }
}

/**
 * Generates a single-path crisp SVG data structure for Vue rendering.
 */
export function buildQrSvgPath(matrix: QrMatrix, quietZone = 3): { viewBoxSize: number; path: string } {
  const { size, modules } = matrix
  const parts: string[] = []
  for (let r = 0; r < size; r++) {
    let c = 0
    while (c < size) {
      if (!modules[r][c]) {
        c++
        continue
      }
      let run = 1
      while (c + run < size && modules[r][c + run]) run++
      parts.push(`M${c + quietZone},${r + quietZone}h${run}v1h-${run}z`)
      c += run
    }
  }
  return {
    viewBoxSize: size + quietZone * 2,
    path: parts.join(''),
  }
}
