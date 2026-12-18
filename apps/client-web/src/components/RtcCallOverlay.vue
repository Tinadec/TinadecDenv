<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Camera,
  CameraOff,
  Check,
  CheckSquare,
  ChevronDown,
  ChevronUp,
  FileAudio,
  Maximize2,
  Mic,
  MicOff,
  Minimize2,
  Monitor,
  MonitorOff,
  NotebookPen,
  PhoneOff,
  PictureInPicture2,
  Send,
  Settings2,
  Sparkles,
  Square,
  Volume2,
  Wand2,
  X,
} from '@lucide/vue'
import { UiSelectField } from '@denv/tinadec-ui/ui'
import {
  activeRtcCall,
  addTranscriptSegment,
  closeViewingMeetingNote,
  hangupRtcCall,
  isBrowserSttSupported,
  rtcAudioLevel,
  rtcBackgroundBlur,
  rtcCameraEnabled,
  rtcDevices,
  rtcError,
  rtcGeneratingNotes,
  rtcLatestNote,
  rtcLocalStream,
  rtcMeeting,
  rtcMuted,
  rtcNoteFallbackReason,
  rtcPipActive,
  rtcPublicConfig,
  rtcPublishingNotes,
  rtcRemoteStreams,
  rtcScreenSharing,
  rtcScreenStream,
  rtcSelectedAudioInput,
  rtcSelectedVideoInput,
  rtcSttActive,
  rtcSttInterimText,
  rtcTranscripts,
  setRtcOverlayMode,
  startBrowserStt,
  stopBrowserStt,
  switchRtcAudioInput,
  switchRtcVideoInput,
  toggleRtcBackgroundBlur,
  toggleRtcCamera,
  toggleRtcMute,
  toggleRtcPictureInPicture,
  toggleRtcScreenShare,
  triggerGenerateMeetingNotes,
  triggerPublishMeetingNotes,
  uploadAudioClipForTranscription,
  viewingMeetingNote,
} from '../lib/rtcClient'
import { useUserProfile } from '../lib/userProfile'
import { useWorkspaceStore } from '../stores/workspace'

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const { userProfile } = useUserProfile()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const notesOpen = ref(true)
const notesTab = ref<'transcript' | 'summary'>('transcript')
const devicesMenuOpen = ref(false)
const manualNoteText = ref('')
const createWorkItems = ref(true)
const selectedActionIndices = ref<number[]>([])
const publishSuccessNotice = ref('')
const audioClipInputRef = ref<HTMLInputElement | null>(null)
const audioClipUploading = ref(false)

const localVideoRef = ref<HTMLVideoElement | null>(null)
const screenVideoRef = ref<HTMLVideoElement | null>(null)
const elapsedSec = ref(0)
let elapsedTimer: ReturnType<typeof setInterval> | null = null

const audioInputs = computed(() => rtcDevices.value.filter((d) => d.kind === 'audioinput'))
const videoInputs = computed(() => rtcDevices.value.filter((d) => d.kind === 'videoinput'))
const audioDeviceOptions = computed(() =>
  audioInputs.value.length === 0
    ? [{ value: '', label: copy('系统默认麦克风', 'System default') }]
    : audioInputs.value.map((d) => ({ value: d.deviceId, label: d.label || `Mic ${d.deviceId.slice(0, 6)}` })),
)
const videoDeviceOptions = computed(() =>
  videoInputs.value.length === 0
    ? [{ value: '', label: copy('系统默认摄像头', 'System default') }]
    : videoInputs.value.map((d) => ({ value: d.deviceId, label: d.label || `Cam ${d.deviceId.slice(0, 6)}` })),
)
const sttSupported = computed(() => isBrowserSttSupported())

const formattedElapsed = computed(() => {
  const s = Math.max(0, elapsedSec.value)
  const mins = Math.floor(s / 60)
  const secs = s % 60
  return `${String(mins).padStart(2, '0')}:${String(secs).padStart(2, '0')}`
})

const connectionBadgeLabel = computed(() => {
  const phase = activeRtcCall.value?.phase
  if (phase === 'reconnecting') return copy('重新连接中…', 'Reconnecting…')
  if (phase === 'connecting') return copy('正在连接…', 'Connecting…')
  return copy('通话已加密连接', 'Encrypted call')
})

const tierBadgeLabel = computed(() => {
  const tier = rtcLatestNote.value?.generator_tier ?? rtcPublicConfig.value?.ai_notes?.active_tier
  if (tier === 'offline_extractor') return copy('智能总结', 'Smart Summary')
  return copy('AI 纪要', 'AI Notes')
})

function formatTranscriptSource(source: string): string {
  if (source === 'manual') return copy('手动记录', 'Note')
  if (source === 'stt_provider') return copy('音频转写', 'Audio')
  return copy('实时转写', 'Live')
}

function formatTimestampMs(ms: number): string {
  const totalSec = Math.max(0, Math.floor(ms / 1000))
  const m = Math.floor(totalSec / 60)
  const s = totalSec % 60
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`
}

watch(
  () => rtcLatestNote.value,
  (note) => {
    if (note?.action_items?.length) {
      selectedActionIndices.value = note.action_items.map((_, idx) => idx)
    } else {
      selectedActionIndices.value = []
    }
  },
  { immediate: true },
)

watch(
  [localVideoRef, rtcLocalStream],
  ([el, stream]) => {
    if (el) {
      el.srcObject = stream
    }
  },
  { immediate: true },
)

watch(
  [screenVideoRef, rtcScreenStream],
  ([el, stream]) => {
    if (el) {
      el.srcObject = stream
    }
  },
  { immediate: true },
)

const boundRemoteMediaEls = new Set<HTMLMediaElement>()

function bindRemoteVideo(el: unknown, stream: MediaStream): void {
  if (el && typeof el === 'object' && 'srcObject' in el) {
    const mediaEl = el as HTMLMediaElement
    boundRemoteMediaEls.add(mediaEl)
    mediaEl.srcObject = stream
  }
}

watch(
  () => activeRtcCall.value?.startedAt,
  (startedAt) => {
    if (elapsedTimer) {
      clearInterval(elapsedTimer)
      elapsedTimer = null
    }
    if (!startedAt) {
      elapsedSec.value = 0
      return
    }
    elapsedSec.value = Math.max(0, Math.floor((Date.now() - startedAt) / 1000))
    elapsedTimer = setInterval(() => {
      if (activeRtcCall.value?.startedAt) {
        elapsedSec.value = Math.max(0, Math.floor((Date.now() - activeRtcCall.value.startedAt) / 1000))
      }
    }, 1000)
  },
  { immediate: true },
)

onMounted(() => {
  if (activeRtcCall.value?.startedAt) {
    elapsedSec.value = Math.max(0, Math.floor((Date.now() - activeRtcCall.value.startedAt) / 1000))
  }
})

onBeforeUnmount(() => {
  if (elapsedTimer) {
    clearInterval(elapsedTimer)
    elapsedTimer = null
  }
  stopBrowserStt()
  if (localVideoRef.value) {
    localVideoRef.value.srcObject = null
  }
  if (screenVideoRef.value) {
    screenVideoRef.value.srcObject = null
  }
  for (const el of boundRemoteMediaEls) {
    el.srcObject = null
  }
  boundRemoteMediaEls.clear()
})

function toggleStt(): void {
  if (rtcSttActive.value) {
    stopBrowserStt()
    return
  }
  startBrowserStt({
    speakerId: workspace.selfUserId || undefined,
    speakerName: userProfile.value.displayName || workspace.principalName(workspace.selfUserId) || 'Me',
    language: isZh.value ? 'zh-CN' : 'en-US',
  })
}

async function submitManualTranscript(): Promise<void> {
  const clean = manualNoteText.value.trim()
  if (!clean) return
  manualNoteText.value = ''
  await addTranscriptSegment({
    source: 'manual',
    speakerId: workspace.selfUserId || undefined,
    speakerName: userProfile.value.displayName || workspace.principalName(workspace.selfUserId) || 'Me',
    text: clean,
    language: isZh.value ? 'zh-CN' : 'en-US',
  })
}

function triggerAudioClipPicker(): void {
  audioClipInputRef.value?.click()
}

async function onAudioClipSelected(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  audioClipUploading.value = true
  try {
    await uploadAudioClipForTranscription(file, {
      fileName: file.name,
      speakerId: workspace.selfUserId || undefined,
      speakerName: userProfile.value.displayName || 'Me',
      language: isZh.value ? 'zh-CN' : 'en-US',
    })
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
  } finally {
    audioClipUploading.value = false
  }
}

async function handleGenerateNotes(): Promise<void> {
  publishSuccessNotice.value = ''
  const note = await triggerGenerateMeetingNotes({
    title: activeRtcCall.value ? `${activeRtcCall.value.conversationTitle} ${copy('会议纪要', 'Meeting Notes')}` : undefined,
    language: isZh.value ? 'zh-CN' : 'en-US',
  })
  if (note) {
    notesTab.value = 'summary'
  }
}

function toggleActionItemIndex(idx: number): void {
  if (selectedActionIndices.value.includes(idx)) {
    selectedActionIndices.value = selectedActionIndices.value.filter((i) => i !== idx)
  } else {
    selectedActionIndices.value = [...selectedActionIndices.value, idx].sort((a, b) => a - b)
  }
}

async function handlePublishNotes(): Promise<void> {
  publishSuccessNotice.value = ''
  const res = await triggerPublishMeetingNotes({
    createWorkItems: createWorkItems.value,
    actionItemIndices: createWorkItems.value ? selectedActionIndices.value : [],
  })
  if (res) {
    const count = res.work_items?.length ?? 0
    publishSuccessNotice.value =
      count > 0
        ? copy(`已发布至频道，并创建 ${count} 个工作项任务`, `Published to channel with ${count} work item(s)`)
        : copy('已发布会议纪要到当前频道', 'Published meeting notes to channel')
  }
}

async function handlePip(): Promise<void> {
  await toggleRtcPictureInPicture(screenVideoRef.value || localVideoRef.value)
}

async function handleHangup(): Promise<void> {
  devicesMenuOpen.value = false
  await hangupRtcCall()
}
</script>

<template>
  <section
    v-if="activeRtcCall"
    class="rtc-overlay"
    :class="`rtc-overlay--${activeRtcCall.overlayMode}`"
    data-testid="rtc-call-overlay"
    role="region"
    :aria-label="copy('音视频通话与 AI 会议纪要', 'Voice/Video Call and AI Meeting Notes')"
  >
    <!-- Collapsed compact live call pill -->
    <div v-if="activeRtcCall.overlayMode === 'collapsed'" class="rtc-collapsed-bar" data-testid="rtc-collapsed-bar">
      <span class="rtc-live-dot" />
      <strong class="rtc-collapsed-title">{{ activeRtcCall.conversationTitle }}</strong>
      <span class="rtc-elapsed-pill">{{ formattedElapsed }}</span>
      <span class="rtc-provider-pill">{{ connectionBadgeLabel }}</span>
      <div class="rtc-collapsed-actions">
        <button
          type="button"
          class="rtc-mini-btn"
          :class="{ 'is-active': rtcMuted }"
          data-testid="rtc-collapsed-mute"
          @click="toggleRtcMute"
        >
          <MicOff v-if="rtcMuted" :size="13" aria-hidden="true" />
          <Mic v-else :size="13" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="rtc-mini-btn"
          data-testid="rtc-expand-from-collapsed"
          @click="setRtcOverlayMode('floating')"
        >
          <ChevronUp :size="13" aria-hidden="true" />
          <span>{{ copy('展开', 'Expand') }}</span>
        </button>
        <button
          type="button"
          class="rtc-mini-btn rtc-mini-btn--danger"
          data-testid="rtc-collapsed-hangup"
          @click="handleHangup"
        >
          <PhoneOff :size="13" aria-hidden="true" />
        </button>
      </div>
    </div>

    <!-- Floating / Expanded immersive call stage + AI Meeting Notes sidebar -->
    <template v-else>
      <header class="rtc-header">
        <div class="rtc-header-left">
          <span class="rtc-live-dot" />
          <strong class="rtc-title">{{ activeRtcCall.conversationTitle }}</strong>
          <span class="rtc-elapsed-pill" data-testid="rtc-call-elapsed">{{ formattedElapsed }}</span>
          <span class="rtc-provider-pill" data-testid="rtc-provider-badge">{{ connectionBadgeLabel }}</span>
        </div>
        <div class="rtc-header-right">
          <button
            type="button"
            class="rtc-hdr-btn"
            :class="{ 'is-active': notesOpen }"
            data-testid="rtc-toggle-notes-sidebar"
            @click="notesOpen = !notesOpen"
          >
            <NotebookPen :size="13" aria-hidden="true" />
            <span>{{ copy('AI 纪要', 'AI Notes') }}</span>
          </button>
          <button
            type="button"
            class="rtc-hdr-btn"
            data-testid="rtc-toggle-fullscreen"
            :title="activeRtcCall.overlayMode === 'expanded' ? copy('浮窗', 'Float') : copy('全屏', 'Fullscreen')"
            @click="setRtcOverlayMode(activeRtcCall.overlayMode === 'expanded' ? 'floating' : 'expanded')"
          >
            <Minimize2 v-if="activeRtcCall.overlayMode === 'expanded'" :size="13" aria-hidden="true" />
            <Maximize2 v-else :size="13" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="rtc-hdr-btn"
            data-testid="rtc-collapse-btn"
            :title="copy('收起', 'Collapse')"
            @click="setRtcOverlayMode('collapsed')"
          >
            <ChevronDown :size="13" aria-hidden="true" />
          </button>
        </div>
      </header>

      <div v-if="rtcError" class="rtc-error-strip" role="alert" data-testid="rtc-error-banner">
        <span>{{ rtcError }}</span>
      </div>

      <div class="rtc-body">
        <!-- Media Stage -->
        <div class="rtc-stage">
          <div class="rtc-video-grid" :class="{ 'has-screen': rtcScreenSharing }">
            <!-- Screen Share Tile -->
            <div v-if="rtcScreenSharing" class="rtc-tile rtc-tile--screen" data-testid="rtc-screen-tile">
              <video ref="screenVideoRef" class="rtc-video" autoplay playsinline muted />
              <span class="rtc-tile-badge">{{ copy('正在共享屏幕', 'Screen share') }}</span>
            </div>

            <!-- Remote Participant Tiles -->
            <div
              v-for="remote in rtcRemoteStreams"
              :key="remote.streamId"
              class="rtc-tile"
              data-testid="rtc-remote-tile"
            >
              <video
                :ref="(el) => bindRemoteVideo(el, remote.stream)"
                class="rtc-video"
                autoplay
                playsinline
              />
              <span class="rtc-tile-badge">{{ workspace.principalName(remote.peerId) }}</span>
            </div>

            <!-- Local Participant Tile -->
            <div class="rtc-tile rtc-tile--local" data-testid="rtc-local-tile">
              <video
                v-show="rtcCameraEnabled"
                ref="localVideoRef"
                class="rtc-video"
                :class="{ 'is-blurred-bg': rtcBackgroundBlur }"
                autoplay
                playsinline
                muted
              />
              <div v-if="!rtcCameraEnabled" class="rtc-audio-avatar">
                <div class="rtc-audio-ring" :style="{ '--level': `${rtcAudioLevel}%` }">
                  <Volume2 :size="22" aria-hidden="true" />
                </div>
                <span class="rtc-audio-name">{{ userProfile.displayName || copy('我', 'Me') }}</span>
              </div>
              <span class="rtc-tile-badge">
                {{ copy('我', 'Me') }}{{ rtcMuted ? (isZh ? '（已静音）' : ' (Muted)') : '' }}
              </span>
            </div>
          </div>

          <!-- Audio level & Device Switcher popover -->
          <div v-if="devicesMenuOpen" class="rtc-devices-popover" data-testid="rtc-devices-popover">
            <label class="rtc-device-field">
              <span>{{ copy('麦克风', 'Microphone') }}</span>
              <UiSelectField
                :value="rtcSelectedAudioInput"
                :options="audioDeviceOptions"
                :aria-label="copy('麦克风', 'Microphone')"
                data-testid="rtc-audio-device-select"
                @change="switchRtcAudioInput($event)"
              />
            </label>
            <label class="rtc-device-field">
              <span>{{ copy('摄像头', 'Camera') }}</span>
              <UiSelectField
                :value="rtcSelectedVideoInput"
                :options="videoDeviceOptions"
                :aria-label="copy('摄像头', 'Camera')"
                data-testid="rtc-video-device-select"
                @change="switchRtcVideoInput($event)"
              />
            </label>
          </div>

          <!-- Controls Dock -->
          <footer class="rtc-controls-bar">
            <div class="rtc-level-meter" :title="copy('麦克风电平', 'Mic level')">
              <span class="rtc-level-fill" :style="{ width: `${rtcAudioLevel}%` }" />
            </div>

            <button
              type="button"
              class="rtc-ctrl-btn"
              :class="{ 'is-active': rtcMuted }"
              data-testid="rtc-mute-btn"
              @click="toggleRtcMute"
            >
              <MicOff v-if="rtcMuted" :size="15" aria-hidden="true" />
              <Mic v-else :size="15" aria-hidden="true" />
              <span>{{ rtcMuted ? copy('取消静音', 'Unmute') : copy('静音', 'Mute') }}</span>
            </button>

            <button
              type="button"
              class="rtc-ctrl-btn"
              :class="{ 'is-active': rtcCameraEnabled }"
              data-testid="rtc-camera-btn"
              @click="toggleRtcCamera"
            >
              <Camera v-if="rtcCameraEnabled" :size="15" aria-hidden="true" />
              <CameraOff v-else :size="15" aria-hidden="true" />
              <span>{{ rtcCameraEnabled ? copy('关摄像头', 'Cam off') : copy('开摄像头', 'Camera') }}</span>
            </button>

            <button
              type="button"
              class="rtc-ctrl-btn"
              :class="{ 'is-active': rtcScreenSharing }"
              data-testid="rtc-screen-btn"
              @click="toggleRtcScreenShare"
            >
              <MonitorOff v-if="rtcScreenSharing" :size="15" aria-hidden="true" />
              <Monitor v-else :size="15" aria-hidden="true" />
              <span>{{ rtcScreenSharing ? copy('停止共享', 'Stop share') : copy('共享屏幕', 'Share') }}</span>
            </button>

            <button
              type="button"
              class="rtc-ctrl-btn"
              :class="{ 'is-active': rtcBackgroundBlur }"
              data-testid="rtc-blur-btn"
              :title="copy('轻量背景虚化', 'Background blur')"
              @click="toggleRtcBackgroundBlur"
            >
              <Wand2 :size="14" aria-hidden="true" />
              <span>{{ copy('背景虚化', 'Blur') }}</span>
            </button>

            <button
              type="button"
              class="rtc-ctrl-btn"
              :class="{ 'is-active': rtcPipActive }"
              data-testid="rtc-pip-btn"
              :title="copy('画中画', 'Picture-in-Picture')"
              @click="handlePip"
            >
              <PictureInPicture2 :size="14" aria-hidden="true" />
              <span>PiP</span>
            </button>

            <button
              type="button"
              class="rtc-ctrl-btn"
              :class="{ 'is-active': devicesMenuOpen }"
              data-testid="rtc-devices-btn"
              :title="copy('切换设备', 'Switch devices')"
              @click="devicesMenuOpen = !devicesMenuOpen"
            >
              <Settings2 :size="14" aria-hidden="true" />
              <span>{{ copy('设备', 'Devices') }}</span>
            </button>

            <button
              type="button"
              class="rtc-ctrl-btn rtc-ctrl-btn--hangup"
              data-testid="rtc-hangup-btn"
              @click="handleHangup"
            >
              <PhoneOff :size="15" aria-hidden="true" />
              <span>{{ copy('挂断', 'Hang up') }}</span>
            </button>
          </footer>
        </div>

        <!-- AI Meeting Notes Sidebar -->
        <aside v-if="notesOpen" class="rtc-notes-sidebar" data-testid="rtc-ai-notes-sidebar">
          <div class="rtc-notes-head">
            <div class="rtc-notes-tabs" role="tablist">
              <button
                type="button"
                role="tab"
                class="rtc-notes-tab"
                :class="{ 'is-active': notesTab === 'transcript' }"
                data-testid="rtc-notes-tab-transcript"
                @click="notesTab = 'transcript'"
              >
                <span>{{ copy('实时转写', 'Transcript') }} ({{ rtcTranscripts.length }})</span>
              </button>
              <button
                type="button"
                role="tab"
                class="rtc-notes-tab"
                :class="{ 'is-active': notesTab === 'summary' }"
                data-testid="rtc-notes-tab-summary"
                @click="notesTab = 'summary'"
              >
                <Sparkles :size="12" aria-hidden="true" />
                <span>{{ copy('AI 纪要', 'AI Notes') }}</span>
              </button>
            </div>
            <span class="rtc-tier-pill">{{ tierBadgeLabel }}</span>
          </div>

          <!-- Transcript Stream Tab -->
          <div v-if="notesTab === 'transcript'" class="rtc-notes-pane">
            <div class="rtc-stt-toolbar">
              <button
                type="button"
                class="rtc-action-btn"
                :class="{ 'is-active': rtcSttActive }"
                :disabled="!sttSupported"
                data-testid="rtc-stt-toggle-btn"
                @click="toggleStt"
              >
                <Square v-if="rtcSttActive" :size="12" aria-hidden="true" />
                <Mic v-else :size="12" aria-hidden="true" />
                <span>
                  {{
                    rtcSttActive
                      ? copy('停止实时转写', 'Stop Transcript')
                      : copy('开启实时转写', 'Live Transcript')
                  }}
                </span>
              </button>

              <input
                ref="audioClipInputRef"
                type="file"
                accept="audio/*"
                class="sr-only"
                data-testid="rtc-audio-clip-input"
                @change="onAudioClipSelected"
              />
              <button
                type="button"
                class="rtc-action-btn"
                :disabled="audioClipUploading || !rtcMeeting"
                data-testid="rtc-audio-transcribe-btn"
                @click="triggerAudioClipPicker"
              >
                <FileAudio :size="12" aria-hidden="true" />
                <span>{{ audioClipUploading ? copy('转写中…', 'Transcribing…') : copy('音频转写', 'Audio Transcript') }}</span>
              </button>
            </div>

            <div class="rtc-transcript-list" data-testid="rtc-transcript-list">
              <p v-if="rtcTranscripts.length === 0 && !rtcSttInterimText" class="rtc-empty-hint">
                {{
                  copy(
                    '开启实时语音转写、上传会议音频片段，或在下方手动补充会议要点。',
                    'Enable live voice transcript, upload an audio clip, or add manual notes below.',
                  )
                }}
              </p>
              <article
                v-for="seg in rtcTranscripts"
                :key="seg.id"
                class="rtc-seg-item"
                data-testid="rtc-transcript-segment"
              >
                <div class="rtc-seg-meta">
                  <strong>{{ seg.speaker_name }}</strong>
                  <span class="rtc-seg-time">{{ formatTimestampMs(seg.start_ms) }}</span>
                  <span class="rtc-seg-src">{{ formatTranscriptSource(seg.source) }}</span>
                </div>
                <p class="rtc-seg-text">{{ seg.text }}</p>
              </article>
              <div v-if="rtcSttInterimText" class="rtc-seg-interim">
                <span>{{ rtcSttInterimText }}…</span>
              </div>
            </div>

            <form class="rtc-manual-form" @submit.prevent="submitManualTranscript">
              <input
                v-model="manualNoteText"
                type="text"
                class="rtc-manual-input"
                data-testid="rtc-manual-note-input"
                :placeholder="copy('手动补充会议要点或决议…', 'Add a manual meeting note or decision…')"
              />
              <button
                type="submit"
                class="rtc-action-btn"
                :disabled="!manualNoteText.trim()"
                data-testid="rtc-manual-note-submit"
              >
                <Send :size="12" aria-hidden="true" />
                <span>{{ copy('记录', 'Add') }}</span>
              </button>
            </form>
          </div>

          <!-- AI Summary / Decisions / Action Items Tab -->
          <div v-else class="rtc-notes-pane" data-testid="rtc-notes-summary-pane">
            <div v-if="!rtcLatestNote" class="rtc-empty-note">
              <p class="rtc-empty-hint">
                {{
                  copy(
                    '点击下方按钮，自动基于转写内容生成结构化摘要、关键决议与待办清单。',
                    'Click below to generate structured summary, decisions, and action items from transcripts.',
                  )
                }}
              </p>
            </div>

            <div v-else class="rtc-note-content" data-testid="rtc-generated-note">
              <h4 class="rtc-note-title">{{ rtcLatestNote.title }}</h4>
              <p v-if="rtcNoteFallbackReason" class="rtc-note-fallback-hint">
                {{ rtcNoteFallbackReason }}
              </p>

              <div class="rtc-note-block">
                <h5>{{ copy('核心摘要', 'Summary') }}</h5>
                <p>{{ rtcLatestNote.summary }}</p>
              </div>

              <div v-if="rtcLatestNote.decisions.length > 0" class="rtc-note-block">
                <h5>{{ copy('关键决议', 'Decisions') }}</h5>
                <ul class="rtc-note-list">
                  <li v-for="(d, i) in rtcLatestNote.decisions" :key="i">{{ d }}</li>
                </ul>
              </div>

              <div v-if="rtcLatestNote.action_items.length > 0" class="rtc-note-block">
                <h5>{{ copy('行动待办', 'Action Items') }}</h5>
                <ul class="rtc-action-list">
                  <li
                    v-for="(item, idx) in rtcLatestNote.action_items"
                    :key="idx"
                    class="rtc-action-item"
                  >
                    <label class="rtc-action-check">
                      <input
                        type="checkbox"
                        :checked="selectedActionIndices.includes(idx)"
                        :data-testid="`rtc-action-item-check-${idx}`"
                        @change="toggleActionItemIndex(idx)"
                      />
                      <span>{{ item.title }}</span>
                      <em v-if="item.assignee_name" class="rtc-action-assignee">
                        {{ item.assignee_name }}
                      </em>
                    </label>
                  </li>
                </ul>
              </div>
            </div>

            <div v-if="publishSuccessNotice" class="rtc-publish-ok" data-testid="rtc-publish-success">
              <Check :size="13" aria-hidden="true" />
              <span>{{ publishSuccessNotice }}</span>
            </div>
          </div>

          <footer class="rtc-notes-footer">
            <button
              type="button"
              class="rtc-primary-btn"
              :disabled="rtcGeneratingNotes || !rtcMeeting"
              data-testid="rtc-generate-notes-btn"
              @click="handleGenerateNotes"
            >
              <Sparkles :size="13" aria-hidden="true" />
              <span>
                {{ rtcGeneratingNotes ? copy('生成中…', 'Generating…') : copy('生成 AI 纪要', 'Generate AI Notes') }}
              </span>
            </button>

            <template v-if="rtcLatestNote">
              <label class="rtc-workitem-toggle">
                <input
                  v-model="createWorkItems"
                  type="checkbox"
                  data-testid="rtc-create-workitems-checkbox"
                />
                <CheckSquare :size="12" aria-hidden="true" />
                <span>{{ copy('将待办转为工作项任务', 'Convert action items to work items') }}</span>
              </label>

              <button
                type="button"
                class="rtc-publish-btn"
                :disabled="rtcPublishingNotes"
                data-testid="rtc-publish-notes-btn"
                @click="handlePublishNotes"
              >
                <Send :size="13" aria-hidden="true" />
                <span>
                  {{ rtcPublishingNotes ? copy('发布中…', 'Publishing…') : copy('发送到频道', 'Publish to Channel') }}
                </span>
              </button>
            </template>
          </footer>
        </aside>
      </div>
    </template>
  </section>

  <!-- Standalone AI Meeting Note Viewer Modal (opened from ended Call Cards) -->
  <Teleport to="body">
    <Transition name="denv-modal-pop">
      <div
        v-if="viewingMeetingNote"
        class="rtc-note-modal-backdrop"
        data-testid="rtc-meeting-note-modal"
        @click.self="closeViewingMeetingNote"
      >
        <div
          class="rtc-note-modal"
          role="dialog"
          aria-modal="true"
          :aria-label="copy('AI 会议纪要', 'AI Meeting Notes')"
        >
          <header class="rtc-note-modal-head">
            <div class="rtc-note-modal-title">
              <Sparkles :size="14" aria-hidden="true" />
              <strong>{{ viewingMeetingNote.note.title || viewingMeetingNote.meetingTitle }}</strong>
            </div>
            <button
              type="button"
              class="rtc-hdr-btn"
              data-testid="rtc-meeting-note-close"
              :aria-label="copy('关闭', 'Close')"
              @click="closeViewingMeetingNote"
            >
              <X :size="14" aria-hidden="true" />
            </button>
          </header>
          <div class="rtc-note-modal-body">
            <p v-if="viewingMeetingNote.note.summary" class="rtc-note-summary">
              {{ viewingMeetingNote.note.summary }}
            </p>
            <div v-if="viewingMeetingNote.note.decisions?.length" class="rtc-note-section">
              <h5>{{ copy('关键决议', 'Decisions') }}</h5>
              <ul>
                <li v-for="(d, idx) in viewingMeetingNote.note.decisions" :key="idx">{{ d }}</li>
              </ul>
            </div>
            <div v-if="viewingMeetingNote.note.action_items?.length" class="rtc-note-section">
              <h5>{{ copy('待办事项', 'Action Items') }}</h5>
              <ul>
                <li v-for="(item, idx) in viewingMeetingNote.note.action_items" :key="idx">
                  {{ item.title }}
                  <span v-if="item.assignee_name" class="rtc-note-meta">
                    {{ isZh ? `（${item.assignee_name}）` : ` — ${item.assignee_name}` }}
                  </span>
                </li>
              </ul>
            </div>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.rtc-note-modal-backdrop {
  position: fixed;
  inset: 0;
  z-index: 95;
  background: color-mix(in srgb, #000000 36%, transparent);
  backdrop-filter: blur(4px);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
}

.rtc-note-modal {
  width: min(520px, 100%);
  max-height: min(76vh, 640px);
  display: flex;
  flex-direction: column;
  border-radius: 14px;
  border: 1px solid var(--border-card);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated);
  overflow: hidden;
}

.rtc-note-modal-head {
  display: flex;
  flex-direction: row;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--border-card);
}

.rtc-note-modal-title {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  min-width: 0;
}

.rtc-note-modal-title svg {
  flex-shrink: 0;
}

.rtc-note-modal-body {
  padding: 14px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 12px;
  font-size: 13px;
  line-height: 1.55;
}

.rtc-note-summary {
  margin: 0;
  color: var(--text-primary);
}

.rtc-note-section h5 {
  margin: 0 0 6px;
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
}

.rtc-note-section ul {
  margin: 0;
  padding-left: 18px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.rtc-note-meta {
  color: var(--text-muted);
  font-size: 12px;
}

.rtc-overlay {
  pointer-events: auto;
  border: 1px solid var(--border-card);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.rtc-overlay--floating {
  width: min(860px, calc(100vw - 36px));
  height: min(560px, calc(100vh - 84px));
  border-radius: 14px;
}

.rtc-overlay--expanded {
  position: fixed;
  inset: 14px;
  z-index: 85;
  border-radius: 14px;
}

.rtc-overlay--collapsed {
  border-radius: 999px;
}

.rtc-collapsed-bar {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  max-width: calc(100vw - 24px);
  padding: 6px 10px 6px 12px;
  white-space: nowrap;
}

.rtc-collapsed-title {
  font-size: 12.5px;
  max-width: 160px;
  overflow: hidden;
  text-overflow: ellipsis;
}

.rtc-collapsed-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
}

.rtc-live-dot {
  width: 8px;
  height: 8px;
  border-radius: 999px;
  background: var(--accent-success);
  flex-shrink: 0;
}

.rtc-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--border-muted);
  flex-shrink: 0;
}

.rtc-header-left,
.rtc-header-right {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.rtc-title {
  font-size: 13.5px;
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rtc-elapsed-pill,
.rtc-provider-pill,
.rtc-tier-pill {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  padding: 2px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  flex-shrink: 0;
}

.rtc-hdr-btn,
.rtc-mini-btn,
.rtc-ctrl-btn,
.rtc-action-btn,
.rtc-primary-btn,
.rtc-publish-btn,
.rtc-notes-tab {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  white-space: nowrap;
  border-radius: 8px;
  font: inherit;
  cursor: pointer;
  transition: background-color 120ms ease, border-color 120ms ease, color 120ms ease;
}

.rtc-hdr-btn svg,
.rtc-mini-btn svg,
.rtc-ctrl-btn svg,
.rtc-action-btn svg,
.rtc-primary-btn svg,
.rtc-publish-btn svg,
.rtc-notes-tab svg,
.rtc-workitem-toggle svg {
  flex-shrink: 0;
}

.rtc-hdr-btn,
.rtc-mini-btn {
  padding: 4px 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 12px;
}

.rtc-hdr-btn.is-active,
.rtc-mini-btn.is-active {
  background: var(--bg-primary-button);
  color: var(--text-on-primary);
  border-color: transparent;
}

.rtc-mini-btn--danger {
  background: var(--accent-danger);
  color: #ffffff;
  border-color: transparent;
}

.rtc-error-strip {
  padding: 6px 14px;
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error, var(--accent-danger));
  font-size: 12px;
  border-bottom: 1px solid var(--border-muted);
  flex-shrink: 0;
}

.rtc-body {
  flex: 1 1 0;
  min-height: 0;
  display: flex;
  flex-direction: row;
}

.rtc-stage {
  flex: 1 1 0;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  position: relative;
  background: var(--surface-section);
}

.rtc-video-grid {
  flex: 1 1 0;
  min-height: 0;
  padding: 12px;
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 10px;
  overflow: auto;
}

.rtc-tile {
  position: relative;
  min-height: 150px;
  border-radius: 10px;
  overflow: hidden;
  border: 1px solid var(--border-card);
  background: #18181b;
  display: flex;
  align-items: center;
  justify-content: center;
}

.rtc-tile--screen {
  grid-column: 1 / -1;
  min-height: 220px;
}

.rtc-video {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.rtc-video.is-blurred-bg {
  filter: blur(4px) contrast(1.04);
}

.rtc-audio-avatar {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  color: #f4f4f5;
}

.rtc-audio-ring {
  width: 56px;
  height: 56px;
  border-radius: 999px;
  background: #27272a;
  border: 2px solid color-mix(in srgb, #fafafa var(--level, 20%), #52525b);
  display: flex;
  align-items: center;
  justify-content: center;
}

.rtc-audio-name {
  font-size: 12.5px;
  color: #e4e4e7;
}

.rtc-tile-badge {
  position: absolute;
  left: 8px;
  bottom: 8px;
  padding: 2px 8px;
  border-radius: 6px;
  background: rgba(24, 24, 27, 0.78);
  color: #fafafa;
  font-size: 11px;
}

.rtc-devices-popover {
  position: absolute;
  left: 12px;
  right: 12px;
  bottom: 58px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 10px;
  z-index: 4;
}

.rtc-device-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.rtc-controls-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 6px;
  padding: 8px 10px;
  border-top: 1px solid var(--border-muted);
  background: var(--surface-raised);
  flex-shrink: 0;
}

.rtc-level-meter {
  width: 44px;
  height: 6px;
  border-radius: 999px;
  background: var(--border-muted);
  overflow: hidden;
  flex-shrink: 0;
}

.rtc-level-fill {
  display: block;
  height: 100%;
  background: var(--text-primary);
  transition: width 90ms linear;
}

.rtc-ctrl-btn {
  padding: 5px 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  font-size: 11.5px;
}

.rtc-ctrl-btn.is-active {
  background: var(--bg-primary-button);
  color: var(--text-on-primary);
  border-color: transparent;
}

.rtc-ctrl-btn--hangup {
  background: var(--accent-danger);
  color: #ffffff;
  border-color: transparent;
}

.rtc-notes-sidebar {
  width: 310px;
  flex-shrink: 0;
  border-left: 1px solid var(--border-muted);
  display: flex;
  flex-direction: column;
  min-height: 0;
  background: var(--surface-raised);
}

.rtc-notes-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--border-muted);
  flex-shrink: 0;
}

.rtc-notes-tabs {
  display: inline-flex;
  gap: 4px;
}

.rtc-notes-tab {
  padding: 4px 8px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-secondary);
  font-size: 11.5px;
}

.rtc-notes-tab.is-active {
  border-color: var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  font-weight: 600;
}

.rtc-notes-pane {
  flex: 1 1 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 8px 10px;
  gap: 8px;
  overflow: hidden;
}

.rtc-stt-toolbar {
  display: flex;
  flex-wrap: nowrap;
  gap: 6px;
  flex-shrink: 0;
}

.rtc-action-btn {
  padding: 4px 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  font-size: 11.5px;
}

.rtc-action-btn.is-active {
  background: var(--bg-primary-button);
  color: var(--text-on-primary);
  border-color: transparent;
}

.rtc-action-btn:disabled,
.rtc-primary-btn:disabled,
.rtc-publish-btn:disabled {
  opacity: 0.55;
  cursor: not-allowed;
}

.rtc-transcript-list,
.rtc-note-content {
  flex: 1 1 0;
  min-height: 0;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.rtc-empty-hint {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
  line-height: 1.5;
}

.rtc-seg-item {
  padding: 7px 9px;
  border-radius: 8px;
  border: 1px solid var(--border-muted);
  background: var(--surface-section);
  flex-shrink: 0;
}

.rtc-seg-meta {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--text-muted);
  margin-bottom: 3px;
}

.rtc-seg-meta strong {
  color: var(--text-primary);
}

.rtc-seg-src {
  margin-left: auto;
  text-transform: uppercase;
  font-size: 9.5px;
}

.rtc-seg-text {
  margin: 0;
  font-size: 12px;
  line-height: 1.45;
  color: var(--text-primary);
}

.rtc-seg-interim {
  font-size: 11.5px;
  font-style: italic;
  color: var(--text-muted);
}

.rtc-manual-form {
  display: flex;
  flex-direction: row;
  gap: 6px;
  flex-shrink: 0;
}

.rtc-manual-input {
  flex: 1 1 0;
  min-width: 0;
  height: 30px;
  padding: 0 9px;
  border-radius: 7px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  font-size: 12px;
}

.rtc-note-title {
  margin: 0;
  font-size: 13px;
  font-weight: 700;
}

.rtc-note-fallback-hint {
  margin: 0;
  font-size: 11px;
  color: var(--text-muted);
}

.rtc-note-block h5 {
  margin: 0 0 4px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.rtc-note-block p {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
}

.rtc-note-list,
.rtc-action-list {
  margin: 0;
  padding-left: 16px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
}

.rtc-action-list {
  list-style: none;
  padding-left: 0;
}

.rtc-action-check {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  font-size: 12px;
  cursor: pointer;
}

.rtc-action-assignee {
  margin-left: 4px;
  font-style: normal;
  font-size: 11px;
  color: var(--text-muted);
}

.rtc-publish-ok {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border-radius: 7px;
  background: color-mix(in srgb, var(--accent-success) 14%, transparent);
  color: var(--text-primary);
  font-size: 11.5px;
}

.rtc-notes-footer {
  padding: 8px 10px;
  border-top: 1px solid var(--border-muted);
  display: flex;
  flex-direction: column;
  gap: 6px;
  flex-shrink: 0;
}

.rtc-primary-btn,
.rtc-publish-btn {
  width: 100%;
  padding: 7px 10px;
  font-size: 12px;
  font-weight: 600;
  border: 1px solid var(--border-card);
}

.rtc-primary-btn {
  background: var(--bg-primary-button);
  color: var(--text-on-primary);
  border-color: transparent;
}

.rtc-publish-btn {
  background: var(--surface-section);
  color: var(--text-primary);
}

.rtc-workitem-toggle {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
  color: var(--text-secondary);
  white-space: nowrap;
  cursor: pointer;
}

.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
}

@media (max-width: 768px) {
  .rtc-body {
    flex-direction: column;
  }
  .rtc-notes-sidebar {
    width: 100%;
    height: 48%;
    border-left: none;
    border-top: 1px solid var(--border-muted);
  }
}
</style>
