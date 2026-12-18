<script setup lang="ts">
/**
 * Voice message recorder (`@denv/chat-kit`).
 *
 * - Supports both click-to-record and press-and-hold recording via `MediaRecorder`
 *   (`audio/webm;codecs=opus` with graceful fallback).
 * - Captures live audio levels & waveform via `AudioContext` + `AnalyserNode`.
 * - Displays elapsed duration timer, live waveform bars, Cancel & Send buttons.
 * - Strictly stops all `MediaStream` tracks and closes `AudioContext` on cancel, send,
 *   error, and unmount (zero microphone leaks).
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { LoaderCircle, Mic, Send, X } from '@lucide/vue'
import {
  createVoiceRecorderSession,
  formatMediaDuration,
  normalizeWaveform,
  type DenvVoiceRecordingResult,
  type VoiceRecorderSession,
  type VoiceRecorderState,
} from './chatMedia'

const HOLD_THRESHOLD_MS = 380

const props = withDefaults(defineProps<{
  disabled?: boolean
  maxDurationMs?: number
  minDurationMs?: number
  autoStart?: boolean
  compact?: boolean
  locale?: string
}>(), {
  disabled: false,
  maxDurationMs: 120_000,
  minDurationMs: 400,
  autoStart: false,
  compact: false,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  send: [payload: DenvVoiceRecordingResult]
  cancel: []
  'state-change': [state: VoiceRecorderState]
  error: [message: string]
}>()

const state = ref<VoiceRecorderState>('idle')
const durationMs = ref(0)
const liveBars = ref<number[]>(normalizeWaveform(null, 24).map(() => 0.16))
const errorMessage = ref('')

let session: VoiceRecorderSession | null = null
let pressStartedAt = 0
let holdModeArmed = false

const isZh = computed(() => props.locale.startsWith('zh'))
const isRecording = computed(() => state.value === 'recording')
const isProcessing = computed(() => state.value === 'processing')
const formattedDuration = computed(() => formatMediaDuration(durationMs.value, 'ms'))
const formattedMax = computed(() => formatMediaDuration(props.maxDurationMs, 'ms'))

function setState(next: VoiceRecorderState): void {
  state.value = next
  emit('state-change', next)
}

function disposeSession(): void {
  if (session) {
    session.dispose()
    session = null
  }
}

async function startRecording(): Promise<void> {
  if (props.disabled || state.value === 'recording' || state.value === 'processing') return
  errorMessage.value = ''
  durationMs.value = 0
  liveBars.value = Array.from({ length: 24 }, () => 0.16)
  disposeSession()

  const nextSession = createVoiceRecorderSession(
    {
      onDuration: (ms) => {
        durationMs.value = ms
      },
      onLevel: (_level, waveform) => {
        liveBars.value = waveform
      },
      onMaxDuration: (result) => {
        session = null
        setState('idle')
        emit('send', result)
      },
      onError: (err) => {
        session = null
        const msg = err.message || (isZh.value ? '录音失败' : 'Recording failed')
        errorMessage.value = msg
        setState('error')
        emit('error', msg)
      },
    },
    {
      maxDurationMs: props.maxDurationMs,
      waveformBars: 24,
    },
  )

  session = nextSession
  try {
    setState('recording')
    await nextSession.start()
    // If cancelled/unmounted while waiting for mic permission, do not stay in recording state.
    if (session !== nextSession || !nextSession.isActive) {
      if ((state.value as VoiceRecorderState) === 'recording') setState('idle')
    }
  } catch (err) {
    if (session === nextSession) session = null
    nextSession.dispose()
    const rawMsg = err instanceof Error ? err.message : String(err)
    const friendly = /NotAllowedError|Permission|denied/i.test(rawMsg)
      ? (isZh.value ? '未获得麦克风权限，请在浏览器中允许访问麦克风' : 'Microphone permission denied.')
      : (rawMsg || (isZh.value ? '无法启动麦克风录音' : 'Unable to start microphone recording.'))
    errorMessage.value = friendly
    setState('error')
    emit('error', friendly)
  }
}

async function confirmSend(): Promise<void> {
  if (!session || state.value !== 'recording') return
  const activeSession = session
  session = null
  setState('processing')
  try {
    const result = await activeSession.finish()
    if (result.durationMs < props.minDurationMs && result.blob.size === 0) {
      const msg = isZh.value ? '录音时间太短，请重试' : 'Recording too short.'
      errorMessage.value = msg
      setState('idle')
      emit('error', msg)
      emit('cancel')
      return
    }
    setState('idle')
    durationMs.value = 0
    emit('send', result)
  } catch (err) {
    activeSession.dispose()
    const msg = err instanceof Error ? err.message : (isZh.value ? '语音封装失败' : 'Failed to finalize recording.')
    errorMessage.value = msg
    setState('error')
    emit('error', msg)
  }
}

function cancelRecording(): void {
  holdModeArmed = false
  disposeSession()
  durationMs.value = 0
  errorMessage.value = ''
  setState('idle')
  emit('cancel')
}

function onTriggerPointerDown(event: PointerEvent): void {
  if (props.disabled || isRecording.value || isProcessing.value) return
  try {
    ;(event.currentTarget as HTMLElement | null)?.setPointerCapture?.(event.pointerId)
  } catch {
    // Ignore pointer capture errors on synthetic or unsupported events.
  }
  pressStartedAt = Date.now()
  holdModeArmed = true
  void startRecording()
}

function onTriggerPointerUp(event?: PointerEvent): void {
  if (event) {
    try {
      ;(event.currentTarget as HTMLElement | null)?.releasePointerCapture?.(event.pointerId)
    } catch {
      // Ignore release errors.
    }
  }
  if (!holdModeArmed) return
  holdModeArmed = false
  const heldFor = Date.now() - pressStartedAt
  if (heldFor >= HOLD_THRESHOLD_MS && isRecording.value) {
    void confirmSend()
  }
}

function onTriggerPointerCancel(event: PointerEvent): void {
  try {
    ;(event.currentTarget as HTMLElement | null)?.releasePointerCapture?.(event.pointerId)
  } catch {
    // Ignore release errors.
  }
  holdModeArmed = false
}

onMounted(() => {
  if (props.autoStart && !props.disabled) {
    void startRecording()
  }
})

onBeforeUnmount(() => {
  disposeSession()
})

defineExpose({
  startRecording,
  confirmSend,
  cancelRecording,
  state,
})
</script>

<template>
  <div
    class="denv-voice-recorder"
    :class="{ 'is-recording': isRecording, 'is-compact': compact }"
    data-testid="denv-voice-recorder"
  >
    <!-- Idle / Error Trigger -->
    <template v-if="!isRecording && !isProcessing">
      <button
        type="button"
        class="voice-trigger-btn"
        :disabled="disabled"
        :title="isZh ? '点击或按住录制语音消息' : 'Click or hold to record voice message'"
        :aria-label="isZh ? '录制语音消息' : 'Record voice message'"
        data-testid="voice-recorder-start"
        @pointerdown.prevent="onTriggerPointerDown"
        @pointerup="onTriggerPointerUp"
        @pointercancel="onTriggerPointerCancel"
        @keydown.enter.prevent="startRecording"
        @keydown.space.prevent="startRecording"
      >
        <Mic :size="14" aria-hidden="true" />
        <span v-if="!compact">{{ isZh ? '按住或点击录音' : 'Click or hold to record' }}</span>
      </button>

      <span v-if="errorMessage" class="voice-error-inline" role="alert" data-testid="voice-recorder-error">
        {{ errorMessage }}
      </span>
    </template>

    <!-- Active Recording / Finalizing Bar -->
    <div v-else class="voice-active-bar" data-testid="voice-recorder-active">
      <div class="voice-status-group">
        <span class="voice-live-dot" :class="{ 'is-pulsing': isRecording }" aria-hidden="true" />
        <span class="voice-timer" data-testid="voice-recorder-timer">
          {{ formattedDuration }}
        </span>
        <span class="voice-max-hint">/ {{ formattedMax }}</span>
      </div>

      <div class="voice-live-wave" aria-hidden="true" data-testid="voice-recorder-waveform">
        <span
          v-for="(bar, idx) in liveBars"
          :key="idx"
          class="voice-live-bar"
          :style="{ height: `${Math.max(16, Math.round(bar * 100))}%` }"
        />
      </div>

      <div class="voice-actions">
        <button
          type="button"
          class="voice-action-btn"
          :disabled="isProcessing"
          :title="isZh ? '取消录音' : 'Cancel recording'"
          data-testid="voice-recorder-cancel"
          @click.stop="cancelRecording"
        >
          <X :size="13" aria-hidden="true" />
          <span>{{ isZh ? '取消' : 'Cancel' }}</span>
        </button>

        <button
          type="button"
          class="voice-action-btn is-send"
          :disabled="isProcessing"
          :title="isZh ? '发送语音' : 'Send voice message'"
          data-testid="voice-recorder-send"
          @click.stop="confirmSend"
        >
          <LoaderCircle v-if="isProcessing" :size="13" class="is-spin" aria-hidden="true" />
          <Send v-else :size="13" aria-hidden="true" />
          <span>{{ isProcessing ? (isZh ? '处理中' : 'Sending') : (isZh ? '发送' : 'Send') }}</span>
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.denv-voice-recorder {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
  width: 100%;
}

.denv-voice-recorder.is-compact:not(.is-recording) {
  width: auto;
}

.voice-trigger-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #fafafa);
  color: var(--text-primary, #18181b);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  user-select: none;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    border-color var(--duration-tap, 120ms) ease;
}

.voice-trigger-btn svg {
  flex-shrink: 0;
}

.voice-trigger-btn:hover:not(:disabled) {
  background: var(--surface-hover, #e4e4e7);
}

.voice-trigger-btn:disabled {
  opacity: 0.48;
  cursor: not-allowed;
}

.voice-error-inline {
  font-size: 11.5px;
  color: var(--accent-danger, #dc2626);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}

.voice-active-bar {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 10px;
  width: 100%;
  min-width: 0;
  padding: 5px 8px;
  border-radius: 10px;
  border: 1px solid var(--border-default, var(--border-card, #d4d4d8));
  background: var(--surface-raised, #fafafa);
  box-sizing: border-box;
}

.voice-status-group {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  flex-shrink: 0;
  white-space: nowrap;
}

.voice-live-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--accent-danger, #dc2626);
  flex-shrink: 0;
}

.voice-live-dot.is-pulsing {
  animation: denv-voice-pulse 1.1s ease-in-out infinite;
}

.voice-timer {
  font-size: 12px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  color: var(--text-primary);
}

.voice-max-hint {
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  color: var(--text-muted);
}

.voice-live-wave {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 2px;
  flex: 1 1 auto;
  min-width: 48px;
  height: 22px;
  overflow: hidden;
}

.voice-live-bar {
  flex: 1 1 0;
  min-width: 2px;
  max-width: 4px;
  border-radius: 999px;
  background: var(--text-primary, #18181b);
  opacity: 0.72;
  transition: height 75ms ease-out;
}

.voice-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  flex-shrink: 0;
}

.voice-action-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 26px;
  padding: 0 9px;
  border-radius: 7px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-section, #f4f4f5);
  color: var(--text-secondary, #52525b);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.voice-action-btn svg {
  flex-shrink: 0;
}

.voice-action-btn:hover:not(:disabled) {
  background: var(--surface-hover, #e4e4e7);
  color: var(--text-primary, #18181b);
}

.voice-action-btn.is-send {
  border-color: transparent;
  background: var(--bg-primary-button, var(--accent-primary, #18181b));
  color: var(--text-on-primary, #ffffff);
}

.voice-action-btn.is-send:hover:not(:disabled) {
  background: var(--bg-primary-button-hover, #27272a);
  color: var(--text-on-primary, #ffffff);
}

.voice-action-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.is-spin {
  animation: denv-voice-spin 0.8s linear infinite;
}

@keyframes denv-voice-pulse {
  0%, 100% {
    opacity: 1;
    transform: scale(1);
  }
  50% {
    opacity: 0.35;
    transform: scale(0.85);
  }
}

@keyframes denv-voice-spin {
  to {
    transform: rotate(360deg);
  }
}

@media (prefers-reduced-motion: reduce) {
  .voice-live-dot.is-pulsing,
  .voice-live-bar,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .voice-live-dot.is-pulsing,
:global(:root[data-reduced-motion='true']) .voice-live-bar,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
