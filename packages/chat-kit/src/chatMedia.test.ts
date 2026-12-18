import { describe, expect, it, vi } from 'vitest'
import { extractAttachmentsFromPayload } from './chatLayout'
import {
  clampCropPan,
  classifyAttachmentKind,
  computeAudioRms,
  computeAvatarCropDrawRect,
  createVoiceRecorderSession,
  exportCroppedAvatarBlob,
  extractFileExtension,
  formatDimensions,
  formatMediaDuration,
  isAllowedAvatarImageFile,
  isAudioMimeOrName,
  isSafeMediaUrl,
  isVideoMimeOrName,
  normalizeWaveform,
  resolveAttachmentFileCategory,
  sanitizeDownloadFilename,
  selectSupportedVoiceMimeType,
  type AnalyserNodeLike,
  type AudioContextLike,
  type AudioSourceNodeLike,
  type CanvasLike,
  type MediaRecorderLike,
  type MediaStreamLike,
  type MediaTrackLike,
  type VoiceRecorderEnvironment,
} from './chatMedia'
import attachmentCardSfc from './DenvAttachmentCard.vue?raw'
import audioPlayerSfc from './DenvAudioPlayer.vue?raw'
import avatarCropperSfc from './DenvAvatarCropper.vue?raw'
import composerSfc from './DenvComposer.vue?raw'
import mediaLightboxSfc from './DenvMediaLightbox.vue?raw'
import messageItemSfc from './DenvMessageItem.vue?raw'
import messageStreamSfc from './DenvMessageStream.vue?raw'
import voiceRecorderSfc from './DenvVoiceRecorder.vue?raw'

function makeMockCanvas(options: {
  webpSupported?: boolean
  webpReturnsPng?: boolean
  jpegSupported?: boolean
} = {}): { canvas: CanvasLike; drawCalls: Array<[number, number, number, number]>; requestedMimes: string[] } {
  const drawCalls: Array<[number, number, number, number]> = []
  const requestedMimes: string[] = []
  const canvas: CanvasLike = {
    width: 0,
    height: 0,
    getContext() {
      return {
        fillStyle: '',
        clearRect: vi.fn(),
        fillRect: vi.fn(),
        drawImage(_img, dx, dy, dw, dh) {
          drawCalls.push([dx, dy, dw, dh])
        },
      }
    },
    toBlob(cb, type) {
      const mime = type ?? 'image/png'
      requestedMimes.push(mime)
      if (mime === 'image/webp') {
        if (options.webpReturnsPng) {
          cb(new Blob(['png-bytes'], { type: 'image/png' }))
          return
        }
        if (options.webpSupported === false) {
          cb(null)
          return
        }
        cb(new Blob(['webp-avatar-bytes'], { type: 'image/webp' }))
        return
      }
      if (mime === 'image/jpeg') {
        if (options.jpegSupported === false) {
          cb(null)
          return
        }
        cb(new Blob(['jpeg-avatar-bytes'], { type: 'image/jpeg' }))
        return
      }
      cb(null)
    },
  }
  return { canvas, drawCalls, requestedMimes }
}

function createVoiceMocks(overrides: {
  supportedMimes?: string[]
  throwOnCreateRecorder?: boolean
  deferredGetUserMedia?: { resolve: (stream: MediaStreamLike) => void }
} = {}) {
  const tracks: Array<MediaTrackLike & { stopped: boolean; stop: ReturnType<typeof vi.fn> }> = [
    {
      stopped: false,
      readyState: 'live',
      stop: vi.fn(function (this: { stopped: boolean; readyState: string }) {
        this.stopped = true
        this.readyState = 'ended'
      }),
    },
    {
      stopped: false,
      readyState: 'live',
      stop: vi.fn(function (this: { stopped: boolean; readyState: string }) {
        this.stopped = true
        this.readyState = 'ended'
      }),
    },
  ]

  const stream: MediaStreamLike = {
    getTracks: () => tracks,
  }

  const sourceNode: AudioSourceNodeLike & { disconnect: ReturnType<typeof vi.fn<() => void>> } = {
    connect: vi.fn(),
    disconnect: vi.fn<() => void>(),
  }

  const analyser: AnalyserNodeLike & { disconnect: ReturnType<typeof vi.fn<() => void>> } = {
    fftSize: 256,
    frequencyBinCount: 16,
    getByteTimeDomainData: vi.fn((arr: Uint8Array) => {
      for (let i = 0; i < arr.length; i += 1) {
        arr[i] = i % 2 === 0 ? 180 : 80
      }
    }),
    disconnect: vi.fn<() => void>(),
  }

  const audioCtx: AudioContextLike & { close: ReturnType<typeof vi.fn> } = {
    state: 'running',
    createMediaStreamSource: vi.fn(() => sourceNode),
    createAnalyser: vi.fn(() => analyser),
    close: vi.fn(async function (this: { state: string }) {
      this.state = 'closed'
    }),
  }

  let latestRecorder: (MediaRecorderLike & { emitChunk: (bytes: string) => void; triggerError: () => void }) | null = null
  let intervalCallback: (() => void) | null = null
  let clearedInterval = false
  let clock = 10_000

  const env: VoiceRecorderEnvironment = {
    getUserMedia: vi.fn(async () => {
      if (overrides.deferredGetUserMedia) {
        return new Promise<MediaStreamLike>((resolve) => {
          overrides.deferredGetUserMedia!.resolve = resolve
        })
      }
      return stream
    }),
    isTypeSupported: (mime) => (overrides.supportedMimes ?? ['audio/webm;codecs=opus']).includes(mime),
    createMediaRecorder: vi.fn((_stream, options) => {
      if (overrides.throwOnCreateRecorder) {
        throw new Error('Unsupported recorder config')
      }
      const rec: MediaRecorderLike & { emitChunk: (bytes: string) => void; triggerError: () => void } = {
        state: 'inactive',
        mimeType: options?.mimeType || 'audio/webm',
        ondataavailable: null,
        onstop: null,
        onerror: null,
        start() {
          this.state = 'recording'
        },
        stop() {
          this.state = 'inactive'
          this.onstop?.()
        },
        emitChunk(bytes: string) {
          this.ondataavailable?.({ data: new Blob([bytes], { type: this.mimeType }) })
        },
        triggerError() {
          this.onerror?.(new Error('device lost'))
        },
      }
      latestRecorder = rec
      return rec
    }),
    createAudioContext: vi.fn(() => audioCtx),
    now: () => clock,
    setInterval: (fn: () => void) => {
      intervalCallback = fn
      return 123 as unknown as ReturnType<typeof globalThis.setInterval>
    },
    clearInterval: () => {
      clearedInterval = true
      intervalCallback = null
    },
  }

  return {
    env,
    tracks,
    stream,
    sourceNode,
    analyser,
    audioCtx,
    getRecorder: () => latestRecorder,
    advanceClock: (ms: number) => {
      clock += ms
    },
    tickInterval: () => {
      intervalCallback?.()
    },
    wasIntervalCleared: () => clearedInterval,
  }
}

describe('@denv/chat-kit DenvAvatarCropper math, validation & WebP/JPEG Canvas export', () => {
  it('validates raster avatar files and strictly rejects SVG/XSS and oversized inputs', () => {
    expect(isAllowedAvatarImageFile({ type: 'image/png', name: 'me.png', size: 120_000 })).toEqual({ ok: true })
    expect(isAllowedAvatarImageFile({ type: 'image/webp', name: 'me.webp', size: 32_000 })).toEqual({ ok: true })
    expect(isAllowedAvatarImageFile({ type: 'image/svg+xml', name: 'xss.svg', size: 500 })).toEqual({
      ok: false,
      reason: 'svg_disallowed',
    })
    expect(isAllowedAvatarImageFile({ type: 'application/octet-stream', name: 'sneaky.SVG', size: 500 })).toEqual({
      ok: false,
      reason: 'svg_disallowed',
    })
    expect(isAllowedAvatarImageFile({ type: 'text/html', name: 'index.html', size: 500 })).toEqual({
      ok: false,
      reason: 'not_image',
    })
    expect(isAllowedAvatarImageFile({ type: 'image/jpeg', name: 'huge.jpg', size: 20 * 1024 * 1024 }, 10 * 1024 * 1024)).toEqual({
      ok: false,
      reason: 'too_large',
    })
  })

  it('clamps pan offsets cleanly so the circular viewport never exposes empty margins', () => {
    // 1000x500 landscape in 240px viewport at 1x zoom -> scaled to 480x240 -> maxOffsetX=120, maxOffsetY=0
    const landscape = clampCropPan({
      naturalWidth: 1000,
      naturalHeight: 500,
      viewportSize: 240,
      zoom: 1,
      offsetX: 500,
      offsetY: -80,
    })
    expect(landscape.maxOffsetX).toBeCloseTo(120)
    expect(landscape.maxOffsetY).toBeCloseTo(0)
    expect(landscape.offsetX).toBeCloseTo(120)
    expect(landscape.offsetY).toBeCloseTo(0)

    // 500x500 square at 2x zoom -> scaled to 480x480 -> maxOffsetX=120, maxOffsetY=120
    const rect = computeAvatarCropDrawRect(
      {
        naturalWidth: 500,
        naturalHeight: 500,
        viewportSize: 240,
        zoom: 2,
        offsetX: -60,
        offsetY: 30,
      },
      256,
    )
    expect(rect.drawWidth).toBeCloseTo(512)
    expect(rect.drawHeight).toBeCloseTo(512)
    expect(rect.clampedOffsetX).toBe(-60)
    expect(rect.clampedOffsetY).toBe(30)
  })

  it('exports 256x256 WebP Blob via Canvas and automatically falls back to JPEG when WebP is unavailable', async () => {
    const fakeImg = {} as CanvasImageSource
    const viewport = {
      naturalWidth: 800,
      naturalHeight: 800,
      viewportSize: 240,
      zoom: 1.5,
      offsetX: 10,
      offsetY: -10,
    }

    const webpMock = makeMockCanvas({ webpSupported: true })
    const webpResult = await exportCroppedAvatarBlob(fakeImg, viewport, {
      outputSize: 256,
      quality: 0.86,
      createCanvas: () => webpMock.canvas,
    })
    expect(webpMock.canvas.width).toBe(256)
    expect(webpMock.canvas.height).toBe(256)
    expect(webpMock.drawCalls).toHaveLength(1)
    expect(webpResult.mimeType).toBe('image/webp')
    expect(webpResult.blob.type).toBe('image/webp')

    // Fallback when browser returns null or image/png instead of image/webp
    const jpegFallbackMock = makeMockCanvas({ webpReturnsPng: true, jpegSupported: true })
    const jpegResult = await exportCroppedAvatarBlob(fakeImg, viewport, {
      outputSize: 256,
      createCanvas: () => jpegFallbackMock.canvas,
    })
    expect(jpegFallbackMock.requestedMimes).toEqual(['image/webp', 'image/jpeg'])
    expect(jpegResult.mimeType).toBe('image/jpeg')
    expect(jpegResult.blob.type).toBe('image/jpeg')
  })
})

describe('@denv/chat-kit DenvVoiceRecorder lifecycle & strict zero-leak MediaStream/AudioContext cleanup', () => {
  it('prefers audio/webm;codecs=opus and falls back cleanly when unsupported', () => {
    expect(selectSupportedVoiceMimeType((m) => m === 'audio/webm;codecs=opus')).toBe('audio/webm;codecs=opus')
    expect(selectSupportedVoiceMimeType((m) => m === 'audio/ogg;codecs=opus')).toBe('audio/ogg;codecs=opus')
    expect(selectSupportedVoiceMimeType((m) => m === 'audio/mp4')).toBe('audio/mp4')
    expect(selectSupportedVoiceMimeType(() => false)).toBe('')
  })

  it('captures audio chunks, waveform & duration on finish() and stops all MediaStream tracks + closes AudioContext', async () => {
    const mocks = createVoiceMocks({ supportedMimes: ['audio/webm;codecs=opus'] })
    const durations: number[] = []
    const levels: number[] = []

    const session = createVoiceRecorderSession(
      {
        onDuration: (ms) => durations.push(ms),
        onLevel: (lvl) => levels.push(lvl),
      },
      { env: mocks.env, maxDurationMs: 60_000, waveformBars: 16 },
    )

    await session.start()
    expect(session.isActive).toBe(true)
    expect(session.mimeType).toBe('audio/webm;codecs=opus')

    mocks.getRecorder()!.emitChunk('opus-frame-1')
    mocks.advanceClock(1200)
    mocks.tickInterval()
    mocks.getRecorder()!.emitChunk('opus-frame-2')
    mocks.advanceClock(800)
    mocks.tickInterval()

    const result = await session.finish()
    expect(session.isActive).toBe(false)
    expect(result.mimeType).toBe('audio/webm;codecs=opus')
    expect(result.durationMs).toBe(2000)
    expect(result.blob.size).toBeGreaterThan(0)
    expect(result.waveform).toHaveLength(16)
    expect(durations).toEqual([1200, 2000])
    expect(levels.length).toBe(2)

    // Strict zero-leak verification!
    for (const track of mocks.tracks) {
      expect(track.stop).toHaveBeenCalledTimes(1)
      expect(track.stopped).toBe(true)
    }
    expect(mocks.sourceNode.disconnect).toHaveBeenCalledTimes(1)
    expect(mocks.analyser.disconnect).toHaveBeenCalledTimes(1)
    expect(mocks.audioCtx.close).toHaveBeenCalledTimes(1)
    expect(mocks.audioCtx.state).toBe('closed')
    expect(mocks.wasIntervalCleared()).toBe(true)
  })

  it('stops all MediaStream tracks and closes AudioContext immediately on cancel()', async () => {
    const mocks = createVoiceMocks()
    const session = createVoiceRecorderSession({}, { env: mocks.env })

    await session.start()
    mocks.getRecorder()!.emitChunk('discard-me')
    session.cancel()

    expect(session.isActive).toBe(false)
    for (const track of mocks.tracks) {
      expect(track.stop).toHaveBeenCalledTimes(1)
      expect(track.stopped).toBe(true)
    }
    expect(mocks.audioCtx.close).toHaveBeenCalledTimes(1)
    expect(mocks.wasIntervalCleared()).toBe(true)
  })

  it('releases late-resolving MediaStream tracks if disposed/unmounted during async getUserMedia permission prompt', async () => {
    const deferred = { resolve: (_s: MediaStreamLike) => {} }
    const mocks = createVoiceMocks({ deferredGetUserMedia: deferred })
    const session = createVoiceRecorderSession({}, { env: mocks.env })

    const startPromise = session.start()
    // Simulate component unmounting before the user accepts the mic permission dialog!
    session.dispose()
    deferred.resolve(mocks.stream)
    await startPromise

    expect(session.isActive).toBe(false)
    for (const track of mocks.tracks) {
      expect(track.stop).toHaveBeenCalledTimes(1)
      expect(track.stopped).toBe(true)
    }
  })

  it('stops all MediaStream tracks when MediaRecorder creation fails or runtime error occurs', async () => {
    const failingMocks = createVoiceMocks({ throwOnCreateRecorder: true })
    const failSession = createVoiceRecorderSession({}, { env: failingMocks.env })
    await expect(failSession.start()).rejects.toThrow('Unsupported recorder config')
    for (const track of failingMocks.tracks) {
      expect(track.stop).toHaveBeenCalledTimes(1)
    }

    const runtimeMocks = createVoiceMocks()
    const onError = vi.fn()
    const runtimeSession = createVoiceRecorderSession({ onError }, { env: runtimeMocks.env })
    await runtimeSession.start()
    runtimeMocks.getRecorder()!.triggerError()
    expect(onError).toHaveBeenCalledTimes(1)
    for (const track of runtimeMocks.tracks) {
      expect(track.stop).toHaveBeenCalledTimes(1)
    }
    expect(runtimeMocks.audioCtx.close).toHaveBeenCalledTimes(1)
  })

  it('auto-finishes and cleans up all tracks & AudioContext when maxDurationMs is reached', async () => {
    const mocks = createVoiceMocks()
    const onMaxDuration = vi.fn()
    const session = createVoiceRecorderSession(
      { onMaxDuration },
      { env: mocks.env, maxDurationMs: 5_000, waveformBars: 12 },
    )

    await session.start()
    mocks.getRecorder()!.emitChunk('max-dur-audio')
    mocks.advanceClock(5_000)
    mocks.tickInterval()
    await Promise.resolve()

    expect(onMaxDuration).toHaveBeenCalledTimes(1)
    expect(onMaxDuration.mock.calls[0]![0].durationMs).toBe(5_000)
    expect(session.isActive).toBe(false)
    for (const track of mocks.tracks) {
      expect(track.stop).toHaveBeenCalledTimes(1)
    }
    expect(mocks.audioCtx.close).toHaveBeenCalledTimes(1)
  })
})

describe('@denv/chat-kit media classification, URL safety, waveform & payload extraction', () => {
  it('classifies images, videos, audio/voice, and generic files accurately', () => {
    expect(isVideoMimeOrName('video/mp4', 'demo.mp4')).toBe(true)
    expect(isVideoMimeOrName('application/octet-stream', 'clip.webm')).toBe(true)
    expect(isVideoMimeOrName('audio/webm;codecs=opus', 'voice-1.webm')).toBe(false)

    expect(isAudioMimeOrName('audio/webm;codecs=opus', 'voice.webm')).toBe(true)
    expect(isAudioMimeOrName('application/octet-stream', 'voice_note.webm')).toBe(true)
    expect(isAudioMimeOrName('application/octet-stream', 'podcast.mp3')).toBe(true)

    expect(classifyAttachmentKind('image/webp', 'photo.webp')).toBe('image')
    expect(classifyAttachmentKind('image/svg+xml', 'vector.svg')).toBe('file')
    expect(classifyAttachmentKind('image/svg+xml;charset=utf-8', 'vector.bin')).toBe('file')
    expect(classifyAttachmentKind('application/octet-stream', 'evil.svg')).toBe('file')
    expect(classifyAttachmentKind('video/mp4', 'screen.mp4')).toBe('video')
    expect(classifyAttachmentKind('audio/ogg', 'note.ogg')).toBe('audio')
    expect(classifyAttachmentKind('application/octet-stream', 'blob', null, true)).toBe('audio')
    expect(classifyAttachmentKind('application/pdf', 'spec.pdf')).toBe('file')

    expect(resolveAttachmentFileCategory('application/pdf', 'spec.pdf')).toBe('pdf')
    expect(resolveAttachmentFileCategory('application/zip', 'release.zip')).toBe('archive')
    expect(resolveAttachmentFileCategory('text/plain', 'main.ts')).toBe('code')
    expect(resolveAttachmentFileCategory('text/csv', 'metrics.csv')).toBe('sheet')
    expect(extractFileExtension('archive.tar.gz')).toBe('GZ')
    expect(sanitizeDownloadFilename('../../evil:name?.pdf')).toBe('evil_name_.pdf')
    expect(sanitizeDownloadFilename('..')).toBe('download')
  })

  it('enforces safe media URLs and blocks javascript:, vbscript:, protocol-relative, HTML/SVG, .svg paths & credential query params', () => {
    expect(isSafeMediaUrl('/api/v1/media/attachments/att_1?mt=abc')).toBe(true)
    expect(isSafeMediaUrl('/api/v1/media/attachments/att_1?mt=abc&download=1')).toBe(true)
    expect(isSafeMediaUrl('https://cdn.example.com/a.webp')).toBe(true)
    expect(isSafeMediaUrl('blob:https://app.local/1234')).toBe(true)
    expect(isSafeMediaUrl('data:image/webp;base64,UklGRh4=')).toBe(true)
    expect(isSafeMediaUrl('data:audio/webm;codecs=opus;base64,GkXfo=')).toBe(true)

    expect(isSafeMediaUrl('javascript:alert(1)')).toBe(false)
    expect(isSafeMediaUrl('vbscript:msgbox(1)')).toBe(false)
    expect(isSafeMediaUrl('//evil.example/payload.png')).toBe(false)
    expect(isSafeMediaUrl('data:image/svg+xml;base64,PHN2Zz4=')).toBe(false)
    expect(isSafeMediaUrl('data:text/html;base64,PHNjcmlwdD4=')).toBe(false)
    expect(isSafeMediaUrl('https://cdn.example.com/xss.svg')).toBe(false)
    expect(isSafeMediaUrl('https://cdn.example.com/xss.svgz?v=1')).toBe(false)
    expect(isSafeMediaUrl('/api/v1/media/evil.svg?mt=abc')).toBe(false)
    expect(isSafeMediaUrl('/api/v1/media/attachments/att_1?token=secret')).toBe(false)
    expect(isSafeMediaUrl('https://cdn.example.com/a.png?access_token=xyz')).toBe(false)
    expect(isSafeMediaUrl('https://cdn.example.com/a.png?jwt=eyJhbGciOiJIUzI1NiJ9')).toBe(false)
  })

  it('formats durations, dimensions, audio RMS, and normalized waveforms cleanly', () => {
    expect(formatMediaDuration(0, 'ms')).toBe('0:00')
    expect(formatMediaDuration(65_000, 'ms')).toBe('1:05')
    expect(formatMediaDuration(3_661, 's')).toBe('1:01:01')
    expect(formatDimensions(1920, 1080)).toBe('1920×1080')
    expect(formatDimensions(0, 1080)).toBe('')

    expect(computeAudioRms(new Uint8Array([128, 128, 128, 128]), true)).toBe(0)
    expect(computeAudioRms(new Uint8Array([255, 0, 255, 0]), true)).toBeGreaterThan(0.9)

    const fallbackWave = normalizeWaveform(null, 20)
    expect(fallbackWave).toHaveLength(20)
    expect(fallbackWave.every((v) => v >= 0.12 && v <= 1)).toBe(true)

    const resampled = normalizeWaveform([0.1, 0.5, 1.0, 0.25], 8)
    expect(resampled).toHaveLength(8)
    expect(Math.max(...resampled)).toBe(1)
  })

  it('extracts both frontend camelCase and backend AttachmentDto snake_case media fields', () => {
    const extracted = extractAttachmentsFromPayload({
      attachments: [
        {
          attachment_id: 'att_vid_1',
          filename: 'walkthrough.mp4',
          content_type: 'video/mp4',
          size_bytes: 5_242_880,
          media_url: '/api/v1/media/attachments/att_vid_1?mt=tok1',
          download_url: '/api/v1/media/attachments/att_vid_1?mt=tok1&download=1',
          duration_ms: 42_000,
          width: 1280,
          height: 720,
        },
        {
          id: 'att_voice_1',
          name: 'voice-1700.webm',
          mime_type: 'audio/webm;codecs=opus',
          size: 18_432,
          media_url: '/api/v1/media/attachments/att_voice_1?mt=tok2',
          duration_ms: 8_500,
          is_voice: true,
          waveform: [0.2, 0.6, 0.9, 0.4],
        },
      ],
    })

    expect(extracted).toHaveLength(2)
    expect(extracted[0]).toMatchObject({
      id: 'att_vid_1',
      name: 'walkthrough.mp4',
      mimeType: 'video/mp4',
      size: 5_242_880,
      url: '/api/v1/media/attachments/att_vid_1?mt=tok1',
      downloadUrl: '/api/v1/media/attachments/att_vid_1?mt=tok1&download=1',
      kind: 'video',
      isImage: false,
      durationMs: 42_000,
      width: 1280,
      height: 720,
    })
    expect(extracted[1]).toMatchObject({
      id: 'att_voice_1',
      kind: 'audio',
      isVoice: true,
      durationMs: 8_500,
      waveform: [0.2, 0.6, 0.9, 0.4],
    })
  })
})

describe('@denv/chat-kit Module 2 Rich Media SFC contracts, purity & styling invariants', () => {
  const richSfcs: Array<[string, string]> = [
    ['DenvAvatarCropper.vue', avatarCropperSfc],
    ['DenvMediaLightbox.vue', mediaLightboxSfc],
    ['DenvVoiceRecorder.vue', voiceRecorderSfc],
    ['DenvAudioPlayer.vue', audioPlayerSfc],
    ['DenvAttachmentCard.vue', attachmentCardSfc],
  ]

  it('keeps all new SFCs pure Props/Events with zero PWA store imports and svg flex-shrink: 0', () => {
    for (const [name, src] of richSfcs) {
      expect(src, `${name} must not import PWA stores`).not.toMatch(
        /useWorkspaceStore|from ['"].*stores\/|from ['"]pinia['"]|apps\/client-web/,
      )
      expect(src, `${name} must guard SVG icons against shrinking`).toContain('flex-shrink: 0;')
      expect(src, `${name} must respect prefers-reduced-motion`).toContain('prefers-reduced-motion: reduce')
    }
  })

  it('verifies DenvAvatarCropper frosted modal, circular mask, zoom/pan/reset & 256px WebP export contracts', () => {
    expect(avatarCropperSfc).toContain('var(--bg-overlay')
    expect(avatarCropperSfc).toContain('96%')
    expect(avatarCropperSfc).toContain('backdrop-filter: blur(')
    expect(avatarCropperSfc).toContain('cropper-circle-mask')
    expect(avatarCropperSfc).toContain('avatar-cropper-zoom-slider')
    expect(avatarCropperSfc).toContain('avatar-cropper-reset')
    expect(avatarCropperSfc).toContain('exportCroppedAvatarBlob')
    expect(avatarCropperSfc).toContain("emit('confirm', blob, mimeType)")
    expect(avatarCropperSfc).toContain('revokeOwnedUrl')
  })

  it('verifies DenvMediaLightbox frosted overlay, gallery nav, keyboard shortcuts & 1-click download', () => {
    expect(mediaLightboxSfc).toContain('var(--bg-overlay')
    expect(mediaLightboxSfc).toContain('96%')
    expect(mediaLightboxSfc).toContain('backdrop-filter: blur(')
    expect(mediaLightboxSfc).toContain("case 'Escape':")
    expect(mediaLightboxSfc).toContain("case 'ArrowLeft':")
    expect(mediaLightboxSfc).toContain("case 'ArrowRight':")
    expect(mediaLightboxSfc).toContain("case '+':")
    expect(mediaLightboxSfc).toContain("case '-':")
    expect(mediaLightboxSfc).toContain('lightbox-prev')
    expect(mediaLightboxSfc).toContain('lightbox-next')
    expect(mediaLightboxSfc).toContain('lightbox-download')
    expect(mediaLightboxSfc).toContain('unbindKeydown')
  })

  it('verifies DenvVoiceRecorder, DenvAudioPlayer, DenvAttachmentCard & DenvComposer integration contracts', () => {
    expect(voiceRecorderSfc).toContain('createVoiceRecorderSession')
    expect(voiceRecorderSfc).toContain('onBeforeUnmount')
    expect(voiceRecorderSfc).toContain('disposeSession')
    expect(voiceRecorderSfc).toContain('voice-recorder-cancel')
    expect(voiceRecorderSfc).toContain('voice-recorder-send')

    expect(audioPlayerSfc).toContain('PLAYBACK_RATES = [1, 1.5, 2]')
    expect(audioPlayerSfc).toContain('role="slider"')
    expect(audioPlayerSfc).toContain('audio-player-speed')
    expect(audioPlayerSfc).toContain('resolveUrl')
    expect(audioPlayerSfc).toContain('onBeforeUnmount')

    expect(attachmentCardSfc).toContain('<video')
    expect(attachmentCardSfc).toContain('controls')
    expect(attachmentCardSfc).toContain('preload="metadata"')
    expect(attachmentCardSfc).toContain('DenvAudioPlayer')
    expect(attachmentCardSfc).toContain("emit('open-lightbox', attachment)")
    expect(attachmentCardSfc).toContain('msg-attachment-video')
    expect(attachmentCardSfc).toContain('msg-attachment-audio')
    expect(attachmentCardSfc).toContain('msg-attachment-file-download')

    expect(messageItemSfc).toContain('DenvAttachmentCard')
    expect(messageItemSfc).toContain("'open-media'")
    expect(messageItemSfc).toContain("'download-attachment'")

    expect(messageStreamSfc).toContain('DenvMediaLightbox')
    expect(messageStreamSfc).toContain('autoLightbox')

    expect(composerSfc).toContain('DenvVoiceRecorder')
    expect(composerSfc).toContain('composer-voice-trigger')
    expect(composerSfc).toContain("'voice-send'")
    expect(composerSfc).not.toContain('composer-p2p-trigger')
    expect(composerSfc).not.toContain('p2pEnabled')
    expect(composerSfc).not.toContain("'p2p-trigger'")
  })
})
