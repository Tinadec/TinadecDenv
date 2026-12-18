/**
 * Pure rich-media helpers, avatar cropper math/export, and leak-free voice recorder
 * controller for `@denv/chat-kit`.
 */

function isImageMediaMimeOrName(mimeType: string | null | undefined, name?: string | null): boolean {
  const baseMime = (mimeType ?? '').split(';', 1)[0]!.trim().toLowerCase()
  if (baseMime === 'image/svg+xml' || baseMime.includes('svg')) return false
  if (baseMime.startsWith('image/')) return true
  const file = (name ?? '').toLowerCase()
  return /\.(png|jpe?g|gif|webp|avif|bmp|ico)$/.test(file)
}

export type ChatAttachmentKind = 'image' | 'video' | 'audio' | 'file'

export type ChatFileCategory =
  | 'pdf'
  | 'code'
  | 'archive'
  | 'sheet'
  | 'doc'
  | 'video'
  | 'audio'
  | 'image'
  | 'file'

export interface DenvLightboxItem {
  id: string
  name: string
  url?: string | null
  previewUrl?: string | null
  downloadUrl?: string | null
  mimeType?: string
  size?: number
  width?: number | null
  height?: number | null
  caption?: string | null
}

export interface DenvVoiceRecordingResult {
  blob: Blob
  mimeType: string
  durationMs: number
  waveform: number[]
}

export type VoiceRecorderState = 'idle' | 'recording' | 'processing' | 'error'

export const AVATAR_CROPPER_DEFAULT_SIZE = 256
export const AVATAR_CROPPER_DEFAULT_QUALITY = 0.86
export const AVATAR_CROPPER_MIN_ZOOM = 1
export const AVATAR_CROPPER_MAX_ZOOM = 3

export const PREFERRED_VOICE_MIME_TYPES: readonly string[] = [
  'audio/webm;codecs=opus',
  'audio/webm',
  'audio/ogg;codecs=opus',
  'audio/ogg',
  'audio/mp4',
]

export function isVideoMimeOrName(mimeType: string | null | undefined, name?: string | null): boolean {
  const mime = (mimeType ?? '').toLowerCase()
  if (mime.startsWith('video/')) return true
  if (mime.startsWith('audio/') || mime.startsWith('image/')) return false
  const file = (name ?? '').toLowerCase()
  if (/\.(mp4|mov|m4v|ogv|mkv|avi)$/.test(file)) return true
  if (/\.webm$/.test(file) && !/(^|[-_.])(voice|audio|rec|record)/i.test(file)) return true
  return false
}

export function isAudioMimeOrName(mimeType: string | null | undefined, name?: string | null): boolean {
  const mime = (mimeType ?? '').toLowerCase()
  if (mime.startsWith('audio/')) return true
  if (mime.startsWith('video/') || mime.startsWith('image/')) return false
  const file = (name ?? '').toLowerCase()
  if (/\.(mp3|wav|ogg|oga|opus|m4a|aac|flac|weba)$/.test(file)) return true
  if (/\.webm$/.test(file) && /(^|[-_.])(voice|audio|rec|record)/i.test(file)) return true
  return false
}

export function classifyAttachmentKind(
  mimeType: string | null | undefined,
  name?: string | null,
  explicitKind?: string | null,
  isVoice?: boolean,
): ChatAttachmentKind {
  if (isVoice) return 'audio'
  if (explicitKind === 'image' || explicitKind === 'video' || explicitKind === 'audio' || explicitKind === 'file') {
    return explicitKind
  }
  if (isImageMediaMimeOrName(mimeType, name)) return 'image'
  if (isAudioMimeOrName(mimeType, name)) return 'audio'
  if (isVideoMimeOrName(mimeType, name)) return 'video'
  return 'file'
}

export function resolveAttachmentFileCategory(
  mimeType: string | null | undefined,
  name?: string | null,
): ChatFileCategory {
  const mime = (mimeType ?? '').toLowerCase()
  const file = (name ?? '').toLowerCase()
  if (mime === 'application/pdf' || /\.pdf$/.test(file)) return 'pdf'
  if (isImageMediaMimeOrName(mime, file)) return 'image'
  if (isAudioMimeOrName(mime, file)) return 'audio'
  if (isVideoMimeOrName(mime, file)) return 'video'
  if (
    /\.(zip|tar|gz|tgz|bz2|xz|7z|rar)$/.test(file)
    || mime.includes('zip')
    || mime.includes('tar')
    || mime.includes('compressed')
    || mime.includes('archive')
  ) {
    return 'archive'
  }
  if (
    /\.(csv|tsv|xls|xlsx|ods)$/.test(file)
    || mime.includes('spreadsheet')
    || mime.includes('excel')
    || mime === 'text/csv'
  ) {
    return 'sheet'
  }
  if (
    /\.(ts|tsx|js|jsx|mjs|cjs|vue|go|rs|py|java|kt|c|cc|cpp|h|hpp|cs|rb|php|sh|bash|zsh|ps1|sql|json|yaml|yml|toml|xml|html|css|scss|md|dockerfile)$/.test(file)
    || mime.includes('javascript')
    || mime.includes('typescript')
    || mime.includes('json')
    || mime.includes('xml')
  ) {
    return 'code'
  }
  if (
    /\.(doc|docx|odt|rtf|txt|log|pages)$/.test(file)
    || mime.includes('wordprocessing')
    || mime === 'text/plain'
    || mime === 'application/msword'
  ) {
    return 'doc'
  }
  return 'file'
}

export function extractFileExtension(name: string | null | undefined): string {
  const clean = (name ?? '').trim()
  const lastDot = clean.lastIndexOf('.')
  if (lastDot <= 0 || lastDot >= clean.length - 1) return ''
  return clean.slice(lastDot + 1, lastDot + 7).toUpperCase()
}

const FORBIDDEN_MEDIA_QUERY_KEYS = new Set([
  'token',
  'access_token',
  'jwt',
  'auth_token',
  'id_token',
  'api_key',
  'apikey',
  'secret',
])

function hasSvgExtension(pathname: string): boolean {
  let decoded = pathname
  try {
    decoded = decodeURIComponent(pathname)
  } catch {
    // Keep raw pathname if percent-encoding is malformed.
  }
  return /\.svgz?$/i.test(decoded.trim())
}

function hasForbiddenCredentialQuery(searchParams: URLSearchParams): boolean {
  for (const key of searchParams.keys()) {
    if (FORBIDDEN_MEDIA_QUERY_KEYS.has(key.toLowerCase())) {
      return true
    }
  }
  return false
}

/**
 * Validates that a URL is safe to bind to `<img>`, `<video>`, `<audio>`, or `<a download>`.
 * Blocks `javascript:`, `vbscript:`, protocol-relative `//`, HTML/SVG data URLs, `.svg`/`.svgz` paths,
 * and credential query parameters (`token`, `access_token`, `jwt`, etc.), while permitting clean
 * same-origin `/api/v1/media/*?mt=...` and safe `http:`/`https:`/`blob:` URLs.
 */
export function isSafeMediaUrl(url: string | null | undefined): boolean {
  if (!url || typeof url !== 'string') return false
  const trimmed = url.trim()
  if (!trimmed) return false
  const lower = trimmed.toLowerCase()

  if (lower.startsWith('data:')) {
    // Allow raster images, audio, and video base64 data URIs; explicitly disallow SVG/HTML.
    return /^data:(image\/(png|jpe?g|webp|gif|avif|bmp|x-icon)|audio\/[a-z0-9.+-]+|video\/[a-z0-9.+-]+)(;[a-z0-9=_-]+)*;base64,/i.test(trimmed)
  }

  if (trimmed.startsWith('/')) {
    if (trimmed.startsWith('//')) return false
    try {
      const parsed = new URL(trimmed, 'https://denv.local')
      if (hasSvgExtension(parsed.pathname)) return false
      if (hasForbiddenCredentialQuery(parsed.searchParams)) return false
      return true
    } catch {
      return false
    }
  }

  if (lower.startsWith('blob:')) {
    try {
      const inner = trimmed.slice(5)
      const parsed = new URL(inner)
      if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return false
      if (hasSvgExtension(parsed.pathname)) return false
      if (hasForbiddenCredentialQuery(parsed.searchParams)) return false
      return true
    } catch {
      return false
    }
  }

  if (lower.startsWith('https://') || lower.startsWith('http://')) {
    try {
      const parsed = new URL(trimmed)
      if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') return false
      if (hasSvgExtension(parsed.pathname)) return false
      if (hasForbiddenCredentialQuery(parsed.searchParams)) return false
      return true
    } catch {
      return false
    }
  }

  return false
}

export function sanitizeDownloadFilename(name: string | null | undefined, fallback = 'download'): string {
  const leaf = (name ?? '').split(/[/\\]/).pop() ?? ''
  const base = leaf
    .replace(/[\r\n\0:*?"<>|]+/g, '_')
    .replace(/^\.+/, '')
    .trim()
  return base || fallback
}

export function triggerBlobDownload(source: Blob | string, filename: string): boolean {
  if (typeof document === 'undefined') return false
  const safeName = sanitizeDownloadFilename(filename)
  let href = ''
  let ownedBlobUrl = false

  if (typeof source === 'string') {
    if (!isSafeMediaUrl(source)) return false
    href = source
  } else {
    if (typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') return false
    href = URL.createObjectURL(source)
    ownedBlobUrl = true
  }

  const link = document.createElement('a')
  link.href = href
  link.download = safeName
  link.rel = 'noopener noreferrer'
  link.style.display = 'none'
  document.body.appendChild(link)
  try {
    link.click()
    return true
  } finally {
    link.remove()
    if (ownedBlobUrl && typeof URL.revokeObjectURL === 'function') {
      setTimeout(() => {
        try {
          URL.revokeObjectURL(href)
        } catch {
          // Ignore revoke failures.
        }
      }, 1000)
    }
  }
}

export function formatMediaDuration(value: number | null | undefined, unit: 'ms' | 's' = 'ms'): string {
  if (value === null || value === undefined || !Number.isFinite(value) || value < 0) {
    return '0:00'
  }
  const totalSeconds = Math.floor(unit === 'ms' ? value / 1000 : value)
  const hours = Math.floor(totalSeconds / 3600)
  const minutes = Math.floor((totalSeconds % 3600) / 60)
  const seconds = totalSeconds % 60
  if (hours > 0) {
    return `${hours}:${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`
  }
  return `${minutes}:${String(seconds).padStart(2, '0')}`
}

export function formatDimensions(
  width: number | null | undefined,
  height: number | null | undefined,
): string {
  if (
    typeof width !== 'number'
    || typeof height !== 'number'
    || !Number.isFinite(width)
    || !Number.isFinite(height)
    || width <= 0
    || height <= 0
  ) {
    return ''
  }
  return `${Math.round(width)}×${Math.round(height)}`
}

export function computeAudioRms(samples: ArrayLike<number>, isByteTimeDomain = true): number {
  if (!samples.length) return 0
  let sumSq = 0
  for (let i = 0; i < samples.length; i += 1) {
    const raw = samples[i] ?? 0
    const normalized = isByteTimeDomain ? (raw - 128) / 128 : raw
    sumSq += normalized * normalized
  }
  const rms = Math.sqrt(sumSq / samples.length)
  return Math.max(0, Math.min(1, rms))
}

export function normalizeWaveform(
  samples: readonly number[] | null | undefined,
  barCount = 28,
): number[] {
  const count = Math.max(4, Math.min(96, Math.round(barCount)))
  if (!samples || samples.length === 0) {
    // Deterministic subtle fallback waveform when metadata has no peaks.
    const fallback: number[] = []
    for (let i = 0; i < count; i += 1) {
      const wave = 0.28 + 0.42 * Math.abs(Math.sin((i + 1) * 0.72) * Math.cos(i * 0.31))
      fallback.push(Number(Math.max(0.14, Math.min(0.92, wave)).toFixed(3)))
    }
    return fallback
  }

  const sanitized = samples.map((v) => (Number.isFinite(v) ? Math.max(0, v) : 0))
  const maxVal = Math.max(...sanitized, 0.001)
  const scale = maxVal > 1 ? maxVal : 1

  const out: number[] = []
  for (let i = 0; i < count; i += 1) {
    const start = Math.floor((i * sanitized.length) / count)
    const end = Math.max(start + 1, Math.floor(((i + 1) * sanitized.length) / count))
    let peak = 0
    for (let j = start; j < end && j < sanitized.length; j += 1) {
      const v = sanitized[j]! / scale
      if (v > peak) peak = v
    }
    const clamped = Math.max(0.12, Math.min(1, peak))
    out.push(Number(clamped.toFixed(3)))
  }
  return out
}

// ── Avatar Cropper Pure Math & Export ──

export interface AvatarCropViewport {
  naturalWidth: number
  naturalHeight: number
  viewportSize: number
  zoom: number
  offsetX: number
  offsetY: number
}

export interface AvatarCropDrawRect {
  drawX: number
  drawY: number
  drawWidth: number
  drawHeight: number
  clampedOffsetX: number
  clampedOffsetY: number
  maxOffsetX: number
  maxOffsetY: number
}

export function isAllowedAvatarImageFile(file: Pick<File, 'type' | 'name' | 'size'>, maxBytes = 10 * 1024 * 1024): {
  ok: boolean
  reason?: 'not_image' | 'svg_disallowed' | 'too_large'
} {
  const mime = (file.type ?? '').split(';', 1)[0]!.trim().toLowerCase()
  const name = (file.name ?? '').toLowerCase()
  if (mime === 'image/svg+xml' || mime.includes('svg') || /\.svgz?$/i.test(name)) {
    return { ok: false, reason: 'svg_disallowed' }
  }
  const allowedRaster = /^image\/(png|jpe?g|webp|gif|avif|bmp)$/.test(mime)
    || /\.(png|jpe?g|webp|gif|avif|bmp)$/i.test(name)
  if (!allowedRaster) {
    return { ok: false, reason: 'not_image' }
  }
  if (Number.isFinite(file.size) && file.size > maxBytes) {
    return { ok: false, reason: 'too_large' }
  }
  return { ok: true }
}

export function clampCropPan(params: AvatarCropViewport): { offsetX: number; offsetY: number; maxOffsetX: number; maxOffsetY: number } {
  const nw = Math.max(1, params.naturalWidth)
  const nh = Math.max(1, params.naturalHeight)
  const vp = Math.max(1, params.viewportSize)
  const zoom = Math.max(AVATAR_CROPPER_MIN_ZOOM, Math.min(AVATAR_CROPPER_MAX_ZOOM, params.zoom))
  const coverScale = Math.max(vp / nw, vp / nh)
  const scaledW = nw * coverScale * zoom
  const scaledH = nh * coverScale * zoom
  const maxOffsetX = Math.max(0, (scaledW - vp) / 2)
  const maxOffsetY = Math.max(0, (scaledH - vp) / 2)
  const offsetX = Math.max(-maxOffsetX, Math.min(maxOffsetX, params.offsetX))
  const offsetY = Math.max(-maxOffsetY, Math.min(maxOffsetY, params.offsetY))
  return { offsetX, offsetY, maxOffsetX, maxOffsetY }
}

export function computeAvatarCropDrawRect(
  params: AvatarCropViewport,
  targetSize = AVATAR_CROPPER_DEFAULT_SIZE,
): AvatarCropDrawRect {
  const nw = Math.max(1, params.naturalWidth)
  const nh = Math.max(1, params.naturalHeight)
  const vp = Math.max(1, params.viewportSize)
  const zoom = Math.max(AVATAR_CROPPER_MIN_ZOOM, Math.min(AVATAR_CROPPER_MAX_ZOOM, params.zoom))
  const coverScale = Math.max(vp / nw, vp / nh)
  const scaledW = nw * coverScale * zoom
  const scaledH = nh * coverScale * zoom
  const { offsetX, offsetY, maxOffsetX, maxOffsetY } = clampCropPan(params)
  const ratio = targetSize / vp
  const drawWidth = scaledW * ratio
  const drawHeight = scaledH * ratio
  const drawX = (targetSize - drawWidth) / 2 + offsetX * ratio
  const drawY = (targetSize - drawHeight) / 2 + offsetY * ratio
  return {
    drawX,
    drawY,
    drawWidth,
    drawHeight,
    clampedOffsetX: offsetX,
    clampedOffsetY: offsetY,
    maxOffsetX,
    maxOffsetY,
  }
}

export interface CanvasLike {
  width: number
  height: number
  getContext(type: '2d'): {
    clearRect(x: number, y: number, w: number, h: number): void
    fillStyle: string | CanvasGradient | CanvasPattern
    fillRect(x: number, y: number, w: number, h: number): void
    imageSmoothingEnabled?: boolean
    imageSmoothingQuality?: ImageSmoothingQuality
    drawImage(image: CanvasImageSource, dx: number, dy: number, dw: number, dh: number): void
  } | null
  toBlob(callback: (blob: Blob | null) => void, type?: string, quality?: number): void
}

function canvasToBlobPromise(canvas: CanvasLike, mimeType: string, quality: number): Promise<Blob | null> {
  return new Promise((resolve) => {
    try {
      canvas.toBlob((blob) => resolve(blob), mimeType, quality)
    } catch {
      resolve(null)
    }
  })
}

/**
 * Renders the cropped circular viewport into a crisp `outputSize x outputSize` (default `256x256`)
 * WebP Blob with automatic JPEG fallback if WebP encoding is unsupported.
 */
export async function exportCroppedAvatarBlob(
  image: CanvasImageSource,
  viewport: AvatarCropViewport,
  options?: {
    outputSize?: number
    quality?: number
    createCanvas?: (size: number) => CanvasLike
  },
): Promise<{ blob: Blob; mimeType: string }> {
  const outputSize = Math.max(64, Math.min(1024, Math.round(options?.outputSize ?? AVATAR_CROPPER_DEFAULT_SIZE)))
  const quality = Math.max(0.4, Math.min(0.98, options?.quality ?? AVATAR_CROPPER_DEFAULT_QUALITY))
  const canvas: CanvasLike = options?.createCanvas
    ? options.createCanvas(outputSize)
    : (() => {
        const el = document.createElement('canvas')
        el.width = outputSize
        el.height = outputSize
        return el
      })()

  canvas.width = outputSize
  canvas.height = outputSize
  const ctx = canvas.getContext('2d')
  if (!ctx) {
    throw new Error('Canvas 2D context is unavailable')
  }

  const rect = computeAvatarCropDrawRect(viewport, outputSize)
  ctx.clearRect(0, 0, outputSize, outputSize)
  ctx.fillStyle = '#ffffff'
  ctx.fillRect(0, 0, outputSize, outputSize)
  if ('imageSmoothingEnabled' in ctx) ctx.imageSmoothingEnabled = true
  if ('imageSmoothingQuality' in ctx) ctx.imageSmoothingQuality = 'high'
  ctx.drawImage(image, rect.drawX, rect.drawY, rect.drawWidth, rect.drawHeight)

  const webpBlob = await canvasToBlobPromise(canvas, 'image/webp', quality)
  if (webpBlob && webpBlob.size > 0 && (!webpBlob.type || webpBlob.type === 'image/webp')) {
    return { blob: webpBlob, mimeType: 'image/webp' }
  }

  const jpegBlob = await canvasToBlobPromise(canvas, 'image/jpeg', quality)
  if (jpegBlob && jpegBlob.size > 0) {
    return { blob: jpegBlob, mimeType: jpegBlob.type || 'image/jpeg' }
  }

  throw new Error('Failed to encode cropped avatar image')
}

// ── Leak-Free Voice Recorder Controller ──

export interface MediaTrackLike {
  stop(): void
  readyState?: string
}

export interface MediaStreamLike {
  getTracks(): readonly MediaTrackLike[]
}

export interface AnalyserNodeLike {
  fftSize: number
  frequencyBinCount: number
  getByteTimeDomainData(array: Uint8Array): void
  disconnect?(): void
}

export interface AudioSourceNodeLike {
  connect(destination: AnalyserNodeLike): void
  disconnect?(): void
}

export interface AudioContextLike {
  state?: string
  createMediaStreamSource(stream: MediaStreamLike): AudioSourceNodeLike
  createAnalyser(): AnalyserNodeLike
  close(): Promise<void> | void
}

export interface MediaRecorderLike {
  state: string
  mimeType?: string
  ondataavailable: ((event: { data: Blob }) => void) | null
  onstop: (() => void) | null
  onerror: ((event: unknown) => void) | null
  start(timeslice?: number): void
  stop(): void
}

export type VoiceTimerHandle = ReturnType<typeof globalThis.setInterval>

export interface VoiceRecorderEnvironment {
  getUserMedia: (constraints: MediaStreamConstraints) => Promise<MediaStreamLike>
  createMediaRecorder: (stream: MediaStreamLike, options?: MediaRecorderOptions) => MediaRecorderLike
  isTypeSupported?: (mimeType: string) => boolean
  createAudioContext?: () => AudioContextLike | null
  now?: () => number
  setInterval?: (fn: () => void, ms: number) => VoiceTimerHandle
  clearInterval?: (id: VoiceTimerHandle) => void
}

export interface VoiceRecorderSessionCallbacks {
  onLevel?: (level: number, waveform: number[]) => void
  onDuration?: (durationMs: number) => void
  onMaxDuration?: (result: DenvVoiceRecordingResult) => void
  onError?: (error: Error) => void
}

export interface VoiceRecorderSession {
  readonly isActive: boolean
  readonly mimeType: string
  start(): Promise<void>
  finish(): Promise<DenvVoiceRecordingResult>
  cancel(): void
  dispose(): void
}

export function selectSupportedVoiceMimeType(
  isTypeSupported?: (mimeType: string) => boolean,
): string {
  const checker = isTypeSupported
    ?? (typeof MediaRecorder !== 'undefined' && typeof MediaRecorder.isTypeSupported === 'function'
      ? (t: string) => MediaRecorder.isTypeSupported(t)
      : undefined)
  if (!checker) return ''
  for (const candidate of PREFERRED_VOICE_MIME_TYPES) {
    try {
      if (checker(candidate)) return candidate
    } catch {
      // Ignore probe error and try next MIME type.
    }
  }
  return ''
}

function resolveDefaultVoiceEnv(): VoiceRecorderEnvironment {
  return {
    getUserMedia: async (constraints) => {
      if (typeof navigator === 'undefined' || !navigator.mediaDevices?.getUserMedia) {
        throw new Error('Microphone recording is not supported in this browser')
      }
      return navigator.mediaDevices.getUserMedia(constraints)
    },
    createMediaRecorder: (stream, options) => {
      if (typeof MediaRecorder === 'undefined') {
        throw new Error('MediaRecorder API is not supported in this browser')
      }
      const instance = options?.mimeType
        ? new MediaRecorder(stream as unknown as MediaStream, options)
        : new MediaRecorder(stream as unknown as MediaStream)
      return instance as unknown as MediaRecorderLike
    },
    isTypeSupported: typeof MediaRecorder !== 'undefined' && typeof MediaRecorder.isTypeSupported === 'function'
      ? (mime) => MediaRecorder.isTypeSupported(mime)
      : undefined,
    createAudioContext: () => {
      if (typeof window === 'undefined') return null
      const Ctor = window.AudioContext
        ?? (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
      if (!Ctor) return null
      try {
        return new Ctor() as unknown as AudioContextLike
      } catch {
        return null
      }
    },
    now: () => Date.now(),
    setInterval: (fn: () => void, ms: number): VoiceTimerHandle => globalThis.setInterval(fn, ms),
    clearInterval: (id: VoiceTimerHandle): void => {
      globalThis.clearInterval(id)
    },
  }
}

/**
 * Creates a single voice recording session with guaranteed cleanup of all
 * `MediaStream` tracks, `AudioContext`, `AnalyserNode`, and timers across
 * `finish()`, `cancel()`, `dispose()`, max-duration cutoff, and error paths.
 */
export function createVoiceRecorderSession(
  callbacks: VoiceRecorderSessionCallbacks = {},
  options: {
    maxDurationMs?: number
    sampleIntervalMs?: number
    waveformBars?: number
    env?: VoiceRecorderEnvironment
  } = {},
): VoiceRecorderSession {
  const env = options.env ?? resolveDefaultVoiceEnv()
  const now = env.now ?? (() => Date.now())
  const scheduleInterval = env.setInterval ?? ((fn: () => void, ms: number): VoiceTimerHandle => globalThis.setInterval(fn, ms))
  const cancelInterval = env.clearInterval ?? ((id: VoiceTimerHandle): void => {
    globalThis.clearInterval(id)
  })
  const maxDurationMs = Math.max(1000, options.maxDurationMs ?? 120_000)
  const sampleIntervalMs = Math.max(40, options.sampleIntervalMs ?? 80)
  const waveformBars = Math.max(8, Math.min(64, options.waveformBars ?? 32))

  let stream: MediaStreamLike | null = null
  let recorder: MediaRecorderLike | null = null
  let audioCtx: AudioContextLike | null = null
  let sourceNode: AudioSourceNodeLike | null = null
  let analyser: AnalyserNodeLike | null = null
  let meterTimer: VoiceTimerHandle | null = null
  let startedAt = 0
  let chunks: Blob[] = []
  let rawPeaks: number[] = []
  let active = false
  let resolvedMimeType = ''
  let disposed = false
  let autoStopping = false

  function releaseMediaResources(): void {
    active = false
    if (meterTimer !== null) {
      cancelInterval(meterTimer)
      meterTimer = null
    }
    if (sourceNode) {
      try {
        sourceNode.disconnect?.()
      } catch {
        // Ignore disconnect error.
      }
      sourceNode = null
    }
    if (analyser) {
      try {
        analyser.disconnect?.()
      } catch {
        // Ignore disconnect error.
      }
      analyser = null
    }
    if (audioCtx) {
      const ctx = audioCtx
      audioCtx = null
      if (ctx.state !== 'closed') {
        try {
          const maybePromise = ctx.close()
          if (maybePromise && typeof (maybePromise as Promise<void>).catch === 'function') {
            ;(maybePromise as Promise<void>).catch(() => {})
          }
        } catch {
          // Ignore close error.
        }
      }
    }
    if (stream) {
      const currentStream = stream
      stream = null
      for (const track of currentStream.getTracks()) {
        try {
          track.stop()
        } catch {
          // Ignore track stop error.
        }
      }
    }
  }

  function buildResult(): DenvVoiceRecordingResult {
    const durationMs = Math.max(0, startedAt > 0 ? now() - startedAt : 0)
    const mimeType = (recorder?.mimeType || resolvedMimeType || 'audio/webm').trim() || 'audio/webm'
    const blob = new Blob(chunks, { type: mimeType })
    const waveform = normalizeWaveform(rawPeaks, waveformBars)
    return {
      blob,
      mimeType,
      durationMs,
      waveform,
    }
  }

  async function start(): Promise<void> {
    if (active || disposed) return
    chunks = []
    rawPeaks = []
    autoStopping = false

    const acquiredStream = await env.getUserMedia({
      audio: {
        echoCancellation: true,
        noiseSuppression: true,
        autoGainControl: true,
      },
    })

    // Guard against dispose/cancel racing with async getUserMedia permission prompt!
    if (disposed) {
      for (const track of acquiredStream.getTracks()) {
        try {
          track.stop()
        } catch {
          // Ignore stop error.
        }
      }
      return
    }

    stream = acquiredStream

    try {
      resolvedMimeType = selectSupportedVoiceMimeType(env.isTypeSupported)
      recorder = env.createMediaRecorder(
        stream,
        resolvedMimeType ? { mimeType: resolvedMimeType } : undefined,
      )
      if (recorder.mimeType) {
        resolvedMimeType = recorder.mimeType
      }

      recorder.ondataavailable = (event) => {
        if (event?.data && event.data.size > 0) {
          chunks.push(event.data)
        }
      }

      recorder.onerror = () => {
        releaseMediaResources()
        callbacks.onError?.(new Error('Voice recording failed'))
      }

      // Attach AudioContext + AnalyserNode for live waveform capture (optional if unsupported).
      if (env.createAudioContext) {
        try {
          const ctx = env.createAudioContext()
          if (ctx) {
            audioCtx = ctx
            sourceNode = ctx.createMediaStreamSource(stream)
            analyser = ctx.createAnalyser()
            analyser.fftSize = 256
            sourceNode.connect(analyser)
          }
        } catch {
          // Clean up partial AudioContext if wiring failed.
          if (audioCtx && audioCtx.state !== 'closed') {
            try {
              void audioCtx.close()
            } catch {
              // Ignore close error.
            }
          }
          audioCtx = null
          sourceNode = null
          analyser = null
        }
      }

      startedAt = now()
      active = true
      recorder.start(150)

      const timeDomainBuf = analyser ? new Uint8Array(analyser.frequencyBinCount || 128) : null
      meterTimer = scheduleInterval(() => {
        if (!active) return
        const elapsed = Math.max(0, now() - startedAt)
        callbacks.onDuration?.(elapsed)

        let level = 0.16
        if (analyser && timeDomainBuf) {
          try {
            analyser.getByteTimeDomainData(timeDomainBuf)
            level = Math.min(1, computeAudioRms(timeDomainBuf, true) * 2.6)
          } catch {
            level = 0.16
          }
        }
        rawPeaks.push(level)
        callbacks.onLevel?.(level, normalizeWaveform(rawPeaks.slice(-waveformBars), waveformBars))

        if (elapsed >= maxDurationMs && !autoStopping) {
          autoStopping = true
          void finish()
            .then((result) => callbacks.onMaxDuration?.(result))
            .catch((err) => callbacks.onError?.(err instanceof Error ? err : new Error(String(err))))
        }
      }, sampleIntervalMs)
    } catch (err) {
      recorder = null
      releaseMediaResources()
      throw err
    }
  }

  function finish(): Promise<DenvVoiceRecordingResult> {
    if (!recorder || !active) {
      releaseMediaResources()
      return Promise.resolve(buildResult())
    }

    const currentRecorder = recorder
    return new Promise<DenvVoiceRecordingResult>((resolve) => {
      let settled = false
      const settle = () => {
        if (settled) return
        settled = true
        const result = buildResult()
        recorder = null
        releaseMediaResources()
        resolve(result)
      }

      currentRecorder.onstop = settle
      try {
        if (currentRecorder.state !== 'inactive') {
          currentRecorder.stop()
        } else {
          settle()
        }
      } catch {
        settle()
      }
    })
  }

  function cancel(): void {
    const currentRecorder = recorder
    recorder = null
    chunks = []
    rawPeaks = []
    if (currentRecorder) {
      currentRecorder.ondataavailable = null
      currentRecorder.onstop = null
      currentRecorder.onerror = null
      if (currentRecorder.state !== 'inactive') {
        try {
          currentRecorder.stop()
        } catch {
          // Ignore stop error on cancel.
        }
      }
    }
    releaseMediaResources()
  }

  function dispose(): void {
    disposed = true
    cancel()
  }

  return {
    get isActive() {
      return active
    },
    get mimeType() {
      return resolvedMimeType || 'audio/webm'
    },
    start,
    finish,
    cancel,
    dispose,
  }
}
