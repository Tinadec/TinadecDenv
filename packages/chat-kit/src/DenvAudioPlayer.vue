<script setup lang="ts">
/**
 * Scrubbable waveform audio / voice message player (`@denv/chat-kit`).
 *
 * - Play / Pause toggle, interactive waveform scrubbing (click, drag, keyboard Left/Right),
 *   elapsed / total duration (`tabular-nums`), and speed toggle (`1x` / `1.5x` / `2x`).
 * - Supports direct authenticated media URL (`src`) OR lazy async `resolveUrl` callback.
 * - Pure Props/Events, Monochrome Zinc palette, horizontal `nowrap`, `svg { flex-shrink: 0 }`.
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { LoaderCircle, Pause, Play } from '@lucide/vue'
import { formatMediaDuration, isSafeMediaUrl, normalizeWaveform } from './chatMedia'

const PLAYBACK_RATES = [1, 1.5, 2] as const

const props = withDefaults(defineProps<{
  src?: string | null
  resolveUrl?: () => Promise<string> | string
  durationMs?: number | null
  waveform?: readonly number[] | null
  title?: string | null
  barCount?: number
  compact?: boolean
  locale?: string
}>(), {
  src: null,
  resolveUrl: undefined,
  durationMs: null,
  waveform: null,
  title: null,
  barCount: 28,
  compact: false,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  play: []
  pause: []
  ended: []
  error: [message: string]
}>()

const audioRef = ref<HTMLAudioElement | null>(null)
const waveTrackRef = ref<HTMLElement | null>(null)

const resolvedSrc = ref<string>('')
const loading = ref(false)
const playing = ref(false)
const currentTimeSec = ref(0)
const detectedDurationSec = ref(0)
const rateIndex = ref(0)
const errorText = ref('')
const isScrubbing = ref(false)

let resolveSeq = 0

const isZh = computed(() => props.locale.startsWith('zh'))
const bars = computed(() => normalizeWaveform(props.waveform, props.barCount))
const playbackRate = computed(() => PLAYBACK_RATES[rateIndex.value] ?? 1)
const rateLabel = computed(() => `${playbackRate.value}x`)

const totalDurationSec = computed(() => {
  if (Number.isFinite(detectedDurationSec.value) && detectedDurationSec.value > 0) {
    return detectedDurationSec.value
  }
  if (typeof props.durationMs === 'number' && Number.isFinite(props.durationMs) && props.durationMs > 0) {
    return props.durationMs / 1000
  }
  return 0
})

const progressRatio = computed(() => {
  if (totalDurationSec.value <= 0) return 0
  return Math.max(0, Math.min(1, currentTimeSec.value / totalDurationSec.value))
})

const progressPercent = computed(() => Math.round(progressRatio.value * 100))

const timeReadout = computed(() => {
  const total = formatMediaDuration(totalDurationSec.value, 's')
  if (!playing.value && currentTimeSec.value <= 0 && totalDurationSec.value > 0) {
    return total
  }
  const elapsed = formatMediaDuration(currentTimeSec.value, 's')
  return totalDurationSec.value > 0 ? `${elapsed} / ${total}` : elapsed
})

async function ensureResolvedSrc(): Promise<string> {
  if (resolvedSrc.value && isSafeMediaUrl(resolvedSrc.value)) {
    return resolvedSrc.value
  }
  const seq = ++resolveSeq
  errorText.value = ''

  if (props.resolveUrl) {
    loading.value = true
    try {
      const next = await props.resolveUrl()
      if (seq !== resolveSeq) return ''
      if (next && isSafeMediaUrl(next)) {
        resolvedSrc.value = next
        return next
      }
      throw new Error(isZh.value ? '音频地址无效' : 'Invalid audio URL')
    } catch (err) {
      if (seq === resolveSeq) {
        const msg = err instanceof Error ? err.message : (isZh.value ? '音频加载失败' : 'Failed to load audio')
        errorText.value = msg
        emit('error', msg)
      }
      return ''
    } finally {
      if (seq === resolveSeq) loading.value = false
    }
  }

  if (props.src && isSafeMediaUrl(props.src)) {
    resolvedSrc.value = props.src
    return props.src
  }
  return ''
}

async function togglePlay(): Promise<void> {
  if (loading.value) return
  const audio = audioRef.value
  if (!audio) return

  if (playing.value) {
    audio.pause()
    return
  }

  const url = await ensureResolvedSrc()
  if (!url) return

  if (audio.getAttribute('src') !== url) {
    audio.src = url
    audio.load()
  }
  audio.playbackRate = playbackRate.value
  try {
    await audio.play()
  } catch (err) {
    const msg = err instanceof Error ? err.message : (isZh.value ? '无法播放音频' : 'Unable to play audio')
    errorText.value = msg
    emit('error', msg)
  }
}

function cyclePlaybackRate(): void {
  rateIndex.value = (rateIndex.value + 1) % PLAYBACK_RATES.length
  if (audioRef.value) {
    audioRef.value.playbackRate = playbackRate.value
  }
}

function seekToRatio(ratio: number): void {
  const clamped = Math.max(0, Math.min(1, ratio))
  const total = totalDurationSec.value
  if (total <= 0) return
  const nextSec = clamped * total
  currentTimeSec.value = nextSec
  if (audioRef.value && Number.isFinite(audioRef.value.duration) && audioRef.value.duration > 0) {
    audioRef.value.currentTime = Math.min(audioRef.value.duration, nextSec)
  }
}

function ratioFromPointerEvent(event: PointerEvent | MouseEvent): number {
  const track = waveTrackRef.value
  if (!track) return 0
  const rect = track.getBoundingClientRect()
  if (rect.width <= 0) return 0
  return Math.max(0, Math.min(1, (event.clientX - rect.left) / rect.width))
}

function onWavePointerDown(event: PointerEvent): void {
  isScrubbing.value = true
  seekToRatio(ratioFromPointerEvent(event))
  const target = event.currentTarget as HTMLElement | null
  try {
    target?.setPointerCapture(event.pointerId)
  } catch {
    // Ignore pointer capture errors.
  }
}

function onWavePointerMove(event: PointerEvent): void {
  if (!isScrubbing.value) return
  seekToRatio(ratioFromPointerEvent(event))
}

function onWavePointerUp(event: PointerEvent): void {
  if (!isScrubbing.value) return
  isScrubbing.value = false
  const target = event.currentTarget as HTMLElement | null
  try {
    if (target?.hasPointerCapture(event.pointerId)) {
      target.releasePointerCapture(event.pointerId)
    }
  } catch {
    // Ignore release errors.
  }
}

function onWaveKeydown(event: KeyboardEvent): void {
  const total = totalDurationSec.value
  if (total <= 0) return
  if (event.key === 'ArrowRight') {
    event.preventDefault()
    seekToRatio((currentTimeSec.value + 5) / total)
  } else if (event.key === 'ArrowLeft') {
    event.preventDefault()
    seekToRatio((currentTimeSec.value - 5) / total)
  } else if (event.key === ' ') {
    event.preventDefault()
    void togglePlay()
  }
}

function onLoadedMetadata(): void {
  const audio = audioRef.value
  if (!audio) return
  if (Number.isFinite(audio.duration) && audio.duration > 0) {
    detectedDurationSec.value = audio.duration
  }
  audio.playbackRate = playbackRate.value
}

function onTimeUpdate(): void {
  if (isScrubbing.value || !audioRef.value) return
  currentTimeSec.value = audioRef.value.currentTime || 0
}

function onAudioPlay(): void {
  playing.value = true
  errorText.value = ''
  emit('play')
}

function onAudioPause(): void {
  playing.value = false
  emit('pause')
}

function onAudioEnded(): void {
  playing.value = false
  currentTimeSec.value = 0
  emit('ended')
}

function onAudioError(): void {
  playing.value = false
  loading.value = false
  const msg = isZh.value ? '音频解码失败' : 'Audio playback failed'
  errorText.value = msg
  emit('error', msg)
}

watch(
  () => props.src,
  (next) => {
    resolveSeq += 1
    if (audioRef.value) {
      audioRef.value.pause()
      audioRef.value.removeAttribute('src')
    }
    playing.value = false
    currentTimeSec.value = 0
    detectedDurationSec.value = 0
    errorText.value = ''
    loading.value = false
    resolvedSrc.value = !props.resolveUrl && next && isSafeMediaUrl(next) ? next : ''
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  resolveSeq += 1
  const audio = audioRef.value
  if (audio) {
    try {
      audio.pause()
      audio.removeAttribute('src')
      audio.load()
    } catch {
      // Ignore audio teardown errors in non-DOM test envs.
    }
  }
})
</script>

<template>
  <div
    class="denv-audio-player"
    :class="{ 'is-playing': playing, 'is-compact': compact }"
    data-testid="denv-audio-player"
  >
    <audio
      ref="audioRef"
      preload="metadata"
      :src="resolvedSrc || undefined"
      class="audio-hidden-el"
      @loadedmetadata="onLoadedMetadata"
      @timeupdate="onTimeUpdate"
      @play="onAudioPlay"
      @pause="onAudioPause"
      @ended="onAudioEnded"
      @error="onAudioError"
    />

    <button
      type="button"
      class="audio-play-btn"
      :disabled="loading"
      :title="playing ? (isZh ? '暂停' : 'Pause') : (isZh ? '播放语音' : 'Play audio')"
      :aria-label="playing ? (isZh ? '暂停' : 'Pause') : (isZh ? '播放语音' : 'Play audio')"
      data-testid="audio-player-toggle"
      @click.stop="togglePlay"
    >
      <LoaderCircle v-if="loading" :size="14" class="is-spin" aria-hidden="true" />
      <Pause v-else-if="playing" :size="14" aria-hidden="true" />
      <Play v-else :size="14" aria-hidden="true" />
    </button>

    <div class="audio-body">
      <div
        ref="waveTrackRef"
        class="audio-waveform"
        role="slider"
        tabindex="0"
        :aria-label="title || (isZh ? '音频进度条' : 'Audio playback progress')"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-valuenow="progressPercent"
        data-testid="audio-player-waveform"
        @pointerdown.stop="onWavePointerDown"
        @pointermove.stop="onWavePointerMove"
        @pointerup.stop="onWavePointerUp"
        @pointercancel.stop="onWavePointerUp"
        @keydown="onWaveKeydown"
      >
        <span
          v-for="(level, idx) in bars"
          :key="idx"
          class="audio-wave-bar"
          :class="{ 'is-played': (idx + 0.5) / bars.length <= progressRatio }"
          :style="{ height: `${Math.max(18, Math.round(level * 100))}%` }"
        />
      </div>

      <div class="audio-meta-row">
        <span v-if="errorText" class="audio-error" data-testid="audio-player-error">{{ errorText }}</span>
        <span v-else-if="title && !compact" class="audio-title" :title="title">{{ title }}</span>
        <span class="audio-duration" data-testid="audio-player-duration">{{ timeReadout }}</span>
      </div>
    </div>

    <button
      type="button"
      class="audio-speed-btn"
      :title="isZh ? '切换倍速 (1x / 1.5x / 2x)' : 'Playback speed (1x / 1.5x / 2x)'"
      :aria-label="isZh ? `当前倍速 ${rateLabel}` : `Playback speed ${rateLabel}`"
      data-testid="audio-player-speed"
      @click.stop="cyclePlaybackRate"
    >
      {{ rateLabel }}
    </button>
  </div>
</template>

<style scoped>
.denv-audio-player {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  width: min(100%, 296px);
  min-width: 210px;
  padding: 7px 9px;
  border-radius: 10px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-section, #f4f4f5);
  color: var(--text-primary, #18181b);
  box-sizing: border-box;
}

.denv-audio-player.is-compact {
  padding: 5px 8px;
  min-width: 184px;
}

.audio-hidden-el {
  display: none;
}

.audio-play-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  padding: 0;
  border: 0;
  border-radius: 999px;
  background: var(--bg-primary-button, var(--accent-primary, #18181b));
  color: var(--text-on-primary, #ffffff);
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    transform var(--duration-tap, 120ms) ease;
}

.audio-play-btn svg {
  flex-shrink: 0;
}

.audio-play-btn:hover:not(:disabled) {
  background: var(--bg-primary-button-hover, #27272a);
}

.audio-play-btn:active:not(:disabled) {
  transform: scale(0.95);
}

.audio-play-btn:disabled {
  opacity: 0.55;
  cursor: wait;
}

.audio-body {
  display: flex;
  flex-direction: column;
  gap: 3px;
  flex: 1 1 auto;
  min-width: 0;
}

.audio-waveform {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 2px;
  height: 22px;
  cursor: pointer;
  touch-action: none;
  outline: none;
}

.audio-waveform:focus-visible {
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent-primary, #18181b) 30%, transparent);
  border-radius: 4px;
}

.audio-wave-bar {
  flex: 1 1 0;
  min-width: 2px;
  border-radius: 999px;
  background: var(--border-default, #a1a1aa);
  opacity: 0.55;
  transition: background-color 80ms ease, opacity 80ms ease;
}

.audio-wave-bar.is-played {
  background: var(--text-primary, #18181b);
  opacity: 1;
}

.audio-meta-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}

.audio-title {
  font-size: 10.5px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}

.audio-error {
  font-size: 10.5px;
  color: var(--accent-danger, #dc2626);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}

.audio-duration {
  margin-left: auto;
  font-size: 10.5px;
  font-variant-numeric: tabular-nums;
  color: var(--text-secondary);
  white-space: nowrap;
  flex-shrink: 0;
}

.audio-speed-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  min-width: 34px;
  height: 22px;
  padding: 0 6px;
  border-radius: 999px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #fafafa);
  color: var(--text-secondary);
  font: inherit;
  font-size: 10.5px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.audio-speed-btn:hover {
  background: var(--surface-hover, #e4e4e7);
  color: var(--text-primary);
}

.is-spin {
  animation: denv-audio-spin 0.8s linear infinite;
}

@keyframes denv-audio-spin {
  to {
    transform: rotate(360deg);
  }
}

@media (prefers-reduced-motion: reduce) {
  .audio-play-btn,
  .audio-wave-bar,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .audio-play-btn,
:global(:root[data-reduced-motion='true']) .audio-wave-bar,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
