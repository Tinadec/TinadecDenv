<script setup lang="ts">
/**
 * Rich media & file attachment card (`@denv/chat-kit`).
 *
 * Renders:
 * - Image attachments -> crisp thumbnail button emitting `open-lightbox`
 * - Video attachments -> inline HTML5 `<video controls preload="metadata">` with duration/dimensions/download
 * - Audio / Voice attachments -> `DenvAudioPlayer` with scrubbable waveform & speed toggle
 * - Generic files -> category-aware icon, extension pill, formatted size, and real working download action
 *   supporting authenticated `downloadHandler` or async `resolveUrl`.
 */
import { computed, ref, watch } from 'vue'
import {
  Download,
  File,
  FileArchive,
  FileCode,
  FileImage,
  FileMusic,
  FilePlay,
  FileSpreadsheet,
  FileText,
  Film,
  LoaderCircle,
  Maximize2,
} from '@lucide/vue'
import DenvAudioPlayer from './DenvAudioPlayer.vue'
import { formatAttachmentSize, type ChatMessageAttachment } from './chatLayout'
import {
  classifyAttachmentKind,
  extractFileExtension,
  formatDimensions,
  formatMediaDuration,
  isSafeMediaUrl,
  resolveAttachmentFileCategory,
  triggerBlobDownload,
} from './chatMedia'

const props = withDefaults(defineProps<{
  attachment: ChatMessageAttachment
  resolveUrl?: (attachment: ChatMessageAttachment) => Promise<string> | string
  downloadHandler?: (attachment: ChatMessageAttachment) => Promise<void> | void
  locale?: string
}>(), {
  resolveUrl: undefined,
  downloadHandler: undefined,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  'open-lightbox': [attachment: ChatMessageAttachment]
  download: [attachment: ChatMessageAttachment]
}>()

const resolvedUrl = ref<string>('')
const videoDurationSec = ref<number | null>(null)
const videoDimensions = ref<{ w: number; h: number } | null>(null)
const downloading = ref(false)
const imageBroken = ref(false)

let resolveSeq = 0

const isZh = computed(() => props.locale.startsWith('zh'))

const kind = computed(() =>
  classifyAttachmentKind(
    props.attachment.mimeType,
    props.attachment.name,
    props.attachment.kind,
    props.attachment.isVoice,
  ),
)

const fileCategory = computed(() =>
  resolveAttachmentFileCategory(props.attachment.mimeType, props.attachment.name),
)

const fileExtension = computed(() => extractFileExtension(props.attachment.name))

const formattedSize = computed(() =>
  props.attachment.size > 0 ? formatAttachmentSize(props.attachment.size) : '',
)

const displayDimensions = computed(() => {
  const w = props.attachment.width ?? videoDimensions.value?.w ?? null
  const h = props.attachment.height ?? videoDimensions.value?.h ?? null
  return formatDimensions(w, h)
})

const displayVideoDuration = computed(() => {
  if (typeof props.attachment.durationMs === 'number' && props.attachment.durationMs > 0) {
    return formatMediaDuration(props.attachment.durationMs, 'ms')
  }
  if (videoDurationSec.value && videoDurationSec.value > 0) {
    return formatMediaDuration(videoDurationSec.value, 's')
  }
  return ''
})

const videoMetaSummary = computed(() => {
  const parts: string[] = []
  if (displayVideoDuration.value) parts.push(displayVideoDuration.value)
  if (displayDimensions.value) parts.push(displayDimensions.value)
  if (formattedSize.value) parts.push(formattedSize.value)
  return parts.join(isZh.value ? '，' : ', ')
})

const safePosterUrl = computed(() =>
  isSafeMediaUrl(props.attachment.posterUrl) ? props.attachment.posterUrl! : undefined,
)

const audioResolveUrl = computed(() => {
  if (!props.resolveUrl) return undefined
  return () => props.resolveUrl!(props.attachment)
})

const fileIconComponent = computed(() => {
  switch (fileCategory.value) {
    case 'code':
      return FileCode
    case 'archive':
      return FileArchive
    case 'sheet':
      return FileSpreadsheet
    case 'pdf':
    case 'doc':
      return FileText
    case 'audio':
      return FileMusic
    case 'video':
      return FilePlay
    case 'image':
      return FileImage
    default:
      return File
  }
})

async function refreshUrl(): Promise<void> {
  const seq = ++resolveSeq
  imageBroken.value = false
  const direct = props.attachment.previewUrl || props.attachment.url || ''
  if (!props.resolveUrl || (kind.value !== 'image' && kind.value !== 'video') ||
      direct.startsWith('blob:') || direct.startsWith('data:')) {
    resolvedUrl.value = isSafeMediaUrl(direct) ? direct : ''
    return
  }

  // Durable media paths are not public URLs. Resolve them before mounting img/video.
  resolvedUrl.value = ''
  try {
    const next = await props.resolveUrl(props.attachment)
    if (seq === resolveSeq && isSafeMediaUrl(next)) resolvedUrl.value = next
  } catch {
    // Keep the file action available if preview authorization failed.
  }
}

function onVideoLoadedMetadata(event: Event): void {
  const video = event.target as HTMLVideoElement | null
  if (!video) return
  if (Number.isFinite(video.duration) && video.duration > 0) {
    videoDurationSec.value = video.duration
  }
  if (video.videoWidth > 0 && video.videoHeight > 0) {
    videoDimensions.value = { w: video.videoWidth, h: video.videoHeight }
  }
}

async function handleDownload(): Promise<void> {
  if (downloading.value) return
  downloading.value = true
  try {
    emit('download', props.attachment)
    if (props.downloadHandler) {
      await props.downloadHandler(props.attachment)
      return
    }
    let href = props.attachment.downloadUrl || props.attachment.url || resolvedUrl.value || ''
    if (!href && props.resolveUrl) {
      href = await props.resolveUrl(props.attachment)
    }
    if (href && isSafeMediaUrl(href)) {
      triggerBlobDownload(href, props.attachment.name || 'file')
    }
  } finally {
    downloading.value = false
  }
}

watch(
  () => [props.attachment.id, props.attachment.url, props.attachment.previewUrl] as const,
  () => {
    void refreshUrl()
  },
  { immediate: true },
)
</script>

<template>
  <!-- 1. Image Attachment -> click to open Lightbox -->
  <button
    v-if="kind === 'image' && resolvedUrl && !imageBroken"
    type="button"
    class="att-image-card"
    :title="attachment.name"
    data-testid="msg-attachment-image"
    @click.stop="emit('open-lightbox', attachment)"
  >
    <div class="att-image-frame">
      <img
        :src="resolvedUrl"
        :alt="attachment.name"
        class="att-image-thumb"
        loading="lazy"
        @error="imageBroken = true"
      />
      <span class="att-image-zoom-badge" aria-hidden="true">
        <Maximize2 :size="12" />
      </span>
    </div>
    <span class="att-image-caption">{{ attachment.name }}</span>
  </button>

  <!-- 2. Video Attachment -> Inline HTML5 Player -->
  <div
    v-else-if="kind === 'video' && resolvedUrl"
    class="att-video-card"
    data-testid="msg-attachment-video"
  >
    <video
      :src="resolvedUrl"
      :poster="safePosterUrl"
      controls
      preload="metadata"
      playsinline
      class="att-video-el"
      data-testid="msg-attachment-video-player"
      @loadedmetadata="onVideoLoadedMetadata"
    />
    <div class="att-video-footer">
      <Film :size="13" class="att-video-icon" aria-hidden="true" />
      <div class="att-video-meta">
        <span class="att-video-name" :title="attachment.name">{{ attachment.name }}</span>
        <span v-if="videoMetaSummary" class="att-video-sub" data-testid="msg-attachment-video-meta">
          {{ videoMetaSummary }}
        </span>
      </div>
      <button
        type="button"
        class="att-download-btn"
        :disabled="downloading"
        :title="isZh ? '下载视频' : 'Download video'"
        :aria-label="isZh ? '下载视频' : 'Download video'"
        data-testid="msg-attachment-video-download"
        @click.stop="handleDownload"
      >
        <LoaderCircle v-if="downloading" :size="13" class="is-spin" aria-hidden="true" />
        <Download v-else :size="13" aria-hidden="true" />
      </button>
    </div>
  </div>

  <!-- 3. Audio / Voice Attachment -> Scrubbable Waveform Player -->
  <div
    v-else-if="kind === 'audio'"
    class="att-audio-wrap"
    data-testid="msg-attachment-audio"
  >
    <DenvAudioPlayer
      :src="attachment.url || attachment.previewUrl || null"
      :resolve-url="audioResolveUrl"
      :duration-ms="attachment.durationMs ?? null"
      :waveform="attachment.waveform ?? null"
      :title="attachment.isVoice ? (isZh ? '语音消息' : 'Voice message') : attachment.name"
      :locale="locale"
    />
  </div>

  <!-- 4. Generic File Download Card -->
  <div
    v-else
    class="att-file-card"
    data-testid="msg-attachment-file"
  >
    <span class="att-file-icon-box" :data-category="fileCategory" aria-hidden="true">
      <component :is="fileIconComponent" :size="16" />
    </span>

    <div class="att-file-info">
      <span class="att-file-name" :title="attachment.name">{{ attachment.name }}</span>
      <div class="att-file-subrow">
        <span v-if="fileExtension" class="att-file-ext">{{ fileExtension }}</span>
        <span v-if="formattedSize" class="att-file-size" data-testid="msg-attachment-file-size">
          {{ formattedSize }}
        </span>
      </div>
    </div>

    <button
      type="button"
      class="att-download-btn is-labeled"
      :disabled="downloading"
      :title="isZh ? `下载 ${attachment.name}` : `Download ${attachment.name}`"
      :aria-label="isZh ? `下载 ${attachment.name}` : `Download ${attachment.name}`"
      data-testid="msg-attachment-file-download"
      @click.stop="handleDownload"
    >
      <LoaderCircle v-if="downloading" :size="13" class="is-spin" aria-hidden="true" />
      <Download v-else :size="13" aria-hidden="true" />
      <span>{{ isZh ? '下载' : 'Download' }}</span>
    </button>
  </div>
</template>

<style scoped>
/* ── Image Card ── */
.att-image-card {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  max-width: 240px;
  padding: 0;
  border-radius: 9px;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  background: var(--surface-section, #f4f4f5);
  color: var(--text-secondary);
  font: inherit;
  text-align: left;
  cursor: zoom-in;
  transition:
    border-color var(--duration-tap, 120ms) ease,
    box-shadow var(--duration-tap, 120ms) ease;
}

.att-image-card:hover {
  border-color: var(--border-default, var(--accent-primary, #18181b));
  box-shadow: 0 3px 12px rgba(0, 0, 0, 0.08);
}

.att-image-frame {
  position: relative;
  display: block;
  overflow: hidden;
  background: var(--surface-raised, #fafafa);
}

.att-image-thumb {
  display: block;
  max-width: 240px;
  max-height: 168px;
  width: 100%;
  object-fit: cover;
}

.att-image-zoom-badge {
  position: absolute;
  right: 6px;
  bottom: 6px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border-radius: 6px;
  border: 1px solid var(--border-card, rgba(0, 0, 0, 0.12));
  background: color-mix(in srgb, var(--bg-overlay, #18181b) 92%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-subtle, 0 1px 4px rgba(0, 0, 0, 0.12));
  opacity: 0;
  transition: opacity var(--duration-tap, 120ms) ease;
}

.att-image-zoom-badge svg {
  flex-shrink: 0;
}

.att-image-card:hover .att-image-zoom-badge {
  opacity: 1;
}

.att-image-caption {
  padding: 4px 8px;
  font-size: 11px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* ── Video Card ── */
.att-video-card {
  display: flex;
  flex-direction: column;
  width: min(100%, 340px);
  overflow: hidden;
  border-radius: 10px;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  background: var(--surface-section, #f4f4f5);
}

.att-video-el {
  display: block;
  width: 100%;
  max-height: 220px;
  background: #09090b;
}

.att-video-footer {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding: 6px 8px;
  border-top: 1px solid var(--border-muted, var(--border-card, #e4e4e7));
  min-width: 0;
}

.att-video-icon {
  color: var(--text-secondary);
  flex-shrink: 0;
}

.att-video-meta {
  display: flex;
  flex-direction: column;
  gap: 1px;
  flex: 1 1 auto;
  min-width: 0;
}

.att-video-name {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.att-video-sub {
  font-size: 10.5px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* ── Audio Wrapper ── */
.att-audio-wrap {
  display: inline-flex;
  max-width: 100%;
}

/* ── Generic File Card ── */
.att-file-card {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 9px;
  max-width: min(100%, 320px);
  min-width: 210px;
  padding: 7px 9px;
  border-radius: 10px;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  background: var(--surface-section, #f4f4f5);
  color: var(--text-primary);
  box-sizing: border-box;
}

.att-file-icon-box {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  border-radius: 8px;
  border: 1px solid var(--border-card, #e4e4e7);
  background: var(--surface-raised, #fafafa);
  color: var(--text-secondary);
  flex-shrink: 0;
}

.att-file-icon-box svg {
  flex-shrink: 0;
}

.att-file-info {
  display: flex;
  flex-direction: column;
  gap: 2px;
  flex: 1 1 auto;
  min-width: 0;
}

.att-file-name {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.att-file-subrow {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  min-width: 0;
}

.att-file-ext {
  display: inline-flex;
  align-items: center;
  height: 15px;
  padding: 0 4px;
  border-radius: 4px;
  background: var(--surface-hover, #e4e4e7);
  color: var(--text-secondary);
  font-size: 9.5px;
  font-weight: 600;
  letter-spacing: 0.02em;
  white-space: nowrap;
  flex-shrink: 0;
}

.att-file-size {
  font-size: 10.5px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.att-download-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 26px;
  min-width: 26px;
  padding: 0 6px;
  border-radius: 7px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #fafafa);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.att-download-btn.is-labeled {
  padding: 0 9px;
  color: var(--text-primary);
}

.att-download-btn svg {
  flex-shrink: 0;
}

.att-download-btn:hover:not(:disabled) {
  background: var(--surface-hover, #e4e4e7);
  color: var(--text-primary);
}

.att-download-btn:disabled {
  opacity: 0.5;
  cursor: wait;
}

.is-spin {
  animation: denv-att-spin 0.8s linear infinite;
}

@keyframes denv-att-spin {
  to {
    transform: rotate(360deg);
  }
}

@media (prefers-reduced-motion: reduce) {
  .att-image-card,
  .att-image-zoom-badge,
  .att-download-btn,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .att-image-card,
:global(:root[data-reduced-motion='true']) .att-image-zoom-badge,
:global(:root[data-reduced-motion='true']) .att-download-btn,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
