<script setup lang="ts">
/**
 * Full-viewport opaque frosted image lightbox (`@denv/chat-kit`).
 *
 * - Gallery navigation (prev/next buttons + thumbnails + counter).
 * - Zoom in / out / reset (`0.5x`–`4x`), wheel zoom, double-click zoom, pointer drag pan when zoomed.
 * - Keyboard navigation: `Escape`, `ArrowLeft`, `ArrowRight`, `+`/`=`, `-`/`_`, `0`.
 * - Caption, dimensions, file size, and 1-click download (supports async `resolveUrl` & `downloadHandler`).
 * - Pure Props/Events component, Monochrome Zinc styling, opaque frosted overlay (96% + blur).
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import {
  ChevronLeft,
  ChevronRight,
  Download,
  LoaderCircle,
  RotateCcw,
  X,
  ZoomIn,
  ZoomOut,
} from '@lucide/vue'
import { formatAttachmentSize } from './chatLayout'
import {
  formatDimensions,
  isSafeMediaUrl,
  triggerBlobDownload,
  type DenvLightboxItem,
} from './chatMedia'

const MIN_ZOOM = 0.5
const MAX_ZOOM = 4

const props = withDefaults(defineProps<{
  open: boolean
  items: readonly DenvLightboxItem[]
  initialIndex?: number
  locale?: string
  resolveUrl?: (item: DenvLightboxItem) => Promise<string> | string
  downloadHandler?: (item: DenvLightboxItem) => Promise<void> | void
}>(), {
  initialIndex: 0,
  locale: 'zh-CN',
  resolveUrl: undefined,
  downloadHandler: undefined,
})

const emit = defineEmits<{
  close: []
  'update:index': [index: number]
  download: [item: DenvLightboxItem]
}>()

const currentIndex = ref(0)
const zoom = ref(1)
const panX = ref(0)
const panY = ref(0)
const isDragging = ref(false)
const resolvedSrc = ref('')
const loadingSrc = ref(false)
const downloading = ref(false)
const loadError = ref(false)

let dragStartX = 0
let dragStartY = 0
let dragOriginX = 0
let dragOriginY = 0
let resolveSeq = 0

const isZh = computed(() => props.locale.startsWith('zh'))
const totalCount = computed(() => props.items.length)
const activeItem = computed<DenvLightboxItem | null>(() => {
  if (!props.items.length) return null
  const clamped = Math.max(0, Math.min(props.items.length - 1, currentIndex.value))
  return props.items[clamped] ?? null
})
const hasMultiple = computed(() => totalCount.value > 1)
const canPrev = computed(() => hasMultiple.value)
const canNext = computed(() => hasMultiple.value)
const zoomPercent = computed(() => Math.round(zoom.value * 100))

const metaLine = computed(() => {
  const item = activeItem.value
  if (!item) return ''
  const parts: string[] = []
  const dims = formatDimensions(item.width, item.height)
  if (dims) parts.push(dims)
  if (typeof item.size === 'number' && item.size > 0) {
    parts.push(formatAttachmentSize(item.size))
  }
  return parts.join(isZh.value ? '，' : ', ')
})

const imageTransformStyle = computed<Record<string, string>>(() => ({
  transform: `translate(${panX.value}px, ${panY.value}px) scale(${zoom.value})`,
}))

function resetView(): void {
  zoom.value = 1
  panX.value = 0
  panY.value = 0
  isDragging.value = false
}

function setZoom(next: number): void {
  const clamped = Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, Number(next.toFixed(2))))
  zoom.value = clamped
  if (clamped <= 1) {
    panX.value = 0
    panY.value = 0
  }
}

function zoomIn(): void {
  setZoom(zoom.value + 0.25)
}

function zoomOut(): void {
  setZoom(zoom.value - 0.25)
}

function goToIndex(nextIndex: number): void {
  if (!props.items.length) return
  const wrapped = ((nextIndex % props.items.length) + props.items.length) % props.items.length
  currentIndex.value = wrapped
  resetView()
  emit('update:index', wrapped)
}

function goPrev(): void {
  if (!canPrev.value) return
  goToIndex(currentIndex.value - 1)
}

function goNext(): void {
  if (!canNext.value) return
  goToIndex(currentIndex.value + 1)
}

async function refreshActiveSrc(): Promise<void> {
  const item = activeItem.value
  resolveSeq += 1
  const seq = resolveSeq
  loadError.value = false

  if (!props.open || !item) {
    resolvedSrc.value = ''
    loadingSrc.value = false
    return
  }

  const direct = item.url || item.previewUrl || ''
  if (props.resolveUrl) {
    loadingSrc.value = true
    try {
      const nextUrl = await props.resolveUrl(item)
      if (seq !== resolveSeq) return
      resolvedSrc.value = isSafeMediaUrl(nextUrl) ? nextUrl : (isSafeMediaUrl(direct) ? direct : '')
    } catch {
      if (seq !== resolveSeq) return
      resolvedSrc.value = isSafeMediaUrl(direct) ? direct : ''
    } finally {
      if (seq === resolveSeq) loadingSrc.value = false
    }
    return
  }

  resolvedSrc.value = isSafeMediaUrl(direct) ? direct : ''
  loadingSrc.value = false
}

async function handleDownload(): Promise<void> {
  const item = activeItem.value
  if (!item || downloading.value) return
  downloading.value = true
  try {
    emit('download', item)
    if (props.downloadHandler) {
      await props.downloadHandler(item)
      return
    }
    let targetUrl = item.downloadUrl || resolvedSrc.value || item.url || item.previewUrl || ''
    if (!targetUrl && props.resolveUrl) {
      targetUrl = await props.resolveUrl(item)
    }
    if (targetUrl && isSafeMediaUrl(targetUrl)) {
      triggerBlobDownload(targetUrl, item.name || 'image')
    }
  } finally {
    downloading.value = false
  }
}

function onStageWheel(event: WheelEvent): void {
  if (!props.open) return
  event.preventDefault()
  setZoom(zoom.value + (event.deltaY < 0 ? 0.2 : -0.2))
}

function onImageDoubleClick(): void {
  if (zoom.value > 1.05) {
    resetView()
  } else {
    setZoom(2)
  }
}

function onImagePointerDown(event: PointerEvent): void {
  if (zoom.value <= 1) return
  isDragging.value = true
  dragStartX = event.clientX
  dragStartY = event.clientY
  dragOriginX = panX.value
  dragOriginY = panY.value
  const target = event.currentTarget as HTMLElement | null
  try {
    target?.setPointerCapture(event.pointerId)
  } catch {
    // Ignore pointer capture errors.
  }
}

function onImagePointerMove(event: PointerEvent): void {
  if (!isDragging.value) return
  panX.value = dragOriginX + (event.clientX - dragStartX)
  panY.value = dragOriginY + (event.clientY - dragStartY)
}

function onImagePointerUp(event: PointerEvent): void {
  if (!isDragging.value) return
  isDragging.value = false
  const target = event.currentTarget as HTMLElement | null
  try {
    if (target?.hasPointerCapture(event.pointerId)) {
      target.releasePointerCapture(event.pointerId)
    }
  } catch {
    // Ignore release error.
  }
}

function onWindowKeydown(event: KeyboardEvent): void {
  if (!props.open) return
  switch (event.key) {
    case 'Escape':
      event.preventDefault()
      emit('close')
      break
    case 'ArrowLeft':
      if (canPrev.value) {
        event.preventDefault()
        goPrev()
      }
      break
    case 'ArrowRight':
      if (canNext.value) {
        event.preventDefault()
        goNext()
      }
      break
    case '+':
    case '=':
      event.preventDefault()
      zoomIn()
      break
    case '-':
    case '_':
      event.preventDefault()
      zoomOut()
      break
    case '0':
      event.preventDefault()
      resetView()
      break
  }
}

function bindKeydown(): void {
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', onWindowKeydown)
  }
}

function unbindKeydown(): void {
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', onWindowKeydown)
  }
}

watch(
  () => [props.open, props.initialIndex, props.items.length] as const,
  ([isOpen, initIdx]) => {
    if (isOpen) {
      const clamped = Math.max(0, Math.min(Math.max(0, props.items.length - 1), initIdx))
      currentIndex.value = clamped
      resetView()
      bindKeydown()
      void refreshActiveSrc()
    } else {
      unbindKeydown()
    }
  },
  { immediate: true },
)

watch(
  () => activeItem.value?.id,
  () => {
    if (props.open) void refreshActiveSrc()
  },
)

onBeforeUnmount(() => {
  unbindKeydown()
})
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-lightbox-fade">
      <div
        v-if="open && activeItem"
        class="denv-lightbox-overlay"
        role="dialog"
        aria-modal="true"
        :aria-label="activeItem.caption || activeItem.name || (isZh ? '图片预览' : 'Image preview')"
        data-testid="denv-media-lightbox"
        @click.self="emit('close')"
        @wheel="onStageWheel"
      >
        <!-- Top Frosted Toolbar -->
        <header class="lightbox-topbar">
          <div class="lightbox-meta">
            <strong class="lightbox-filename" :title="activeItem.caption || activeItem.name" data-testid="lightbox-caption">
              {{ activeItem.caption || activeItem.name }}
            </strong>
            <span v-if="metaLine" class="lightbox-submeta" data-testid="lightbox-meta">
              {{ metaLine }}
            </span>
            <span v-if="hasMultiple" class="lightbox-counter" data-testid="lightbox-counter">
              {{ currentIndex + 1 }} / {{ totalCount }}
            </span>
          </div>

          <div class="lightbox-tools">
            <button
              type="button"
              class="lightbox-tool-btn"
              :disabled="zoom <= MIN_ZOOM"
              :title="isZh ? '缩小 (-)' : 'Zoom out (-)'"
              :aria-label="isZh ? '缩小' : 'Zoom out'"
              data-testid="lightbox-zoom-out"
              @click.stop="zoomOut"
            >
              <ZoomOut :size="15" aria-hidden="true" />
            </button>

            <span class="lightbox-zoom-label" data-testid="lightbox-zoom-label">{{ zoomPercent }}%</span>

            <button
              type="button"
              class="lightbox-tool-btn"
              :disabled="zoom >= MAX_ZOOM"
              :title="isZh ? '放大 (+)' : 'Zoom in (+)'"
              :aria-label="isZh ? '放大' : 'Zoom in'"
              data-testid="lightbox-zoom-in"
              @click.stop="zoomIn"
            >
              <ZoomIn :size="15" aria-hidden="true" />
            </button>

            <button
              type="button"
              class="lightbox-tool-btn"
              :disabled="zoom === 1 && panX === 0 && panY === 0"
              :title="isZh ? '重置视图 (0)' : 'Reset zoom (0)'"
              :aria-label="isZh ? '重置视图' : 'Reset zoom'"
              data-testid="lightbox-zoom-reset"
              @click.stop="resetView"
            >
              <RotateCcw :size="14" aria-hidden="true" />
            </button>

            <span class="lightbox-divider" aria-hidden="true" />

            <button
              type="button"
              class="lightbox-tool-btn is-labeled"
              :disabled="downloading"
              :title="isZh ? '下载原图' : 'Download image'"
              data-testid="lightbox-download"
              @click.stop="handleDownload"
            >
              <LoaderCircle v-if="downloading" :size="14" class="is-spin" aria-hidden="true" />
              <Download v-else :size="14" aria-hidden="true" />
              <span>{{ isZh ? '下载' : 'Download' }}</span>
            </button>

            <button
              type="button"
              class="lightbox-tool-btn"
              :title="isZh ? '关闭 (Esc)' : 'Close (Esc)'"
              :aria-label="isZh ? '关闭' : 'Close'"
              data-testid="lightbox-close"
              @click.stop="emit('close')"
            >
              <X :size="16" aria-hidden="true" />
            </button>
          </div>
        </header>

        <!-- Main Image Canvas -->
        <div class="lightbox-stage" @click.self="emit('close')">
          <button
            v-if="canPrev"
            type="button"
            class="lightbox-nav-btn is-prev"
            :title="isZh ? '上一张 (←)' : 'Previous (←)'"
            :aria-label="isZh ? '上一张' : 'Previous'"
            data-testid="lightbox-prev"
            @click.stop="goPrev"
          >
            <ChevronLeft :size="20" aria-hidden="true" />
          </button>

          <div class="lightbox-canvas" @click.self="emit('close')">
            <div v-if="loadingSrc" class="lightbox-status">
              <LoaderCircle :size="22" class="is-spin" aria-hidden="true" />
              <span>{{ isZh ? '正在加载图片…' : 'Loading image...' }}</span>
            </div>

            <div v-else-if="loadError || !resolvedSrc" class="lightbox-status" data-testid="lightbox-error">
              <span>{{ isZh ? '无法加载此图片' : 'Unable to load image' }}</span>
            </div>

            <img
              v-else
              :src="resolvedSrc"
              :alt="activeItem.caption || activeItem.name"
              class="lightbox-img"
              :class="{ 'is-zoomed': zoom > 1, 'is-dragging': isDragging }"
              :style="imageTransformStyle"
              draggable="false"
              data-testid="lightbox-image"
              @dblclick.stop="onImageDoubleClick"
              @pointerdown.stop="onImagePointerDown"
              @pointermove.stop="onImagePointerMove"
              @pointerup.stop="onImagePointerUp"
              @pointercancel.stop="onImagePointerUp"
              @error="loadError = true"
            />
          </div>

          <button
            v-if="canNext"
            type="button"
            class="lightbox-nav-btn is-next"
            :title="isZh ? '下一张 (→)' : 'Next (→)'"
            :aria-label="isZh ? '下一张' : 'Next'"
            data-testid="lightbox-next"
            @click.stop="goNext"
          >
            <ChevronRight :size="20" aria-hidden="true" />
          </button>
        </div>

        <!-- Gallery Thumbnail Strip -->
        <footer v-if="hasMultiple" class="lightbox-filmstrip" data-testid="lightbox-filmstrip">
          <button
            v-for="(item, idx) in items"
            :key="item.id"
            type="button"
            class="lightbox-thumb-btn"
            :class="{ 'is-active': idx === currentIndex }"
            :title="item.caption || item.name"
            :aria-label="`${idx + 1}: ${item.name}`"
            :data-testid="`lightbox-thumb-${idx}`"
            @click.stop="goToIndex(idx)"
          >
            <img
              v-if="isSafeMediaUrl(item.previewUrl || item.url)"
              :src="(item.previewUrl || item.url)!"
              :alt="item.name"
              class="lightbox-thumb-img"
            />
            <span v-else class="lightbox-thumb-fallback">{{ idx + 1 }}</span>
          </button>
        </footer>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.denv-lightbox-overlay {
  position: fixed;
  inset: 0;
  z-index: 10080;
  display: flex;
  flex-direction: column;
  background: color-mix(in srgb, var(--bg-overlay, #18181b) 96%, transparent);
  backdrop-filter: blur(16px);
  -webkit-backdrop-filter: blur(16px);
  color: var(--text-primary, #f4f4f5);
  user-select: none;
}

.lightbox-topbar {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 16px;
  border-bottom: 1px solid var(--border-card, rgba(161, 161, 170, 0.22));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  min-width: 0;
}

.lightbox-meta {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1 1 auto;
}

.lightbox-filename {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}

.lightbox-submeta,
.lightbox-counter {
  flex-shrink: 0;
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
  font-variant-numeric: tabular-nums;
}

.lightbox-counter {
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card, rgba(161, 161, 170, 0.25));
  background: var(--surface-raised);
  color: var(--text-secondary);
}

.lightbox-tools {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.lightbox-zoom-label {
  min-width: 40px;
  text-align: center;
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  color: var(--text-secondary);
  white-space: nowrap;
}

.lightbox-divider {
  width: 1px;
  height: 16px;
  margin: 0 4px;
  background: var(--border-card, rgba(161, 161, 170, 0.28));
  flex-shrink: 0;
}

.lightbox-tool-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 30px;
  min-width: 30px;
  padding: 0 7px;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease,
    border-color var(--duration-tap, 120ms) ease;
}

.lightbox-tool-btn.is-labeled {
  padding: 0 10px;
  border-color: var(--border-card, rgba(161, 161, 170, 0.28));
  background: var(--surface-raised);
  color: var(--text-primary);
}

.lightbox-tool-btn svg {
  flex-shrink: 0;
}

.lightbox-tool-btn:hover:not(:disabled) {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.lightbox-tool-btn:disabled {
  opacity: 0.42;
  cursor: not-allowed;
}

.lightbox-stage {
  position: relative;
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: hidden;
  padding: 20px 56px;
}

.lightbox-canvas {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  height: 100%;
  overflow: hidden;
}

.lightbox-img {
  max-width: 100%;
  max-height: 100%;
  object-fit: contain;
  border-radius: 8px;
  box-shadow: 0 12px 36px rgba(0, 0, 0, 0.22);
  transition: transform 90ms ease-out;
  cursor: zoom-in;
}

.lightbox-img.is-zoomed {
  cursor: grab;
}

.lightbox-img.is-dragging {
  cursor: grabbing;
  transition: none;
}

.lightbox-status {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  padding: 10px 14px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 13px;
  white-space: nowrap;
}

.lightbox-status svg {
  flex-shrink: 0;
}

.lightbox-nav-btn {
  position: absolute;
  top: 50%;
  transform: translateY(-50%);
  z-index: 3;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 38px;
  height: 38px;
  padding: 0;
  border-radius: 999px;
  border: 1px solid var(--border-card, rgba(161, 161, 170, 0.28));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(12px);
  -webkit-backdrop-filter: blur(12px);
  color: var(--text-primary);
  cursor: pointer;
  box-shadow: 0 4px 16px rgba(0, 0, 0, 0.16);
  transition:
    background-color var(--duration-tap, 120ms) ease,
    transform var(--duration-tap, 120ms) ease;
}

.lightbox-nav-btn svg {
  flex-shrink: 0;
}

.lightbox-nav-btn.is-prev {
  left: 14px;
}

.lightbox-nav-btn.is-next {
  right: 14px;
}

.lightbox-nav-btn:hover {
  background: var(--surface-hover);
  transform: translateY(-50%) scale(1.04);
}

.lightbox-filmstrip {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 6px;
  padding: 10px 16px 14px;
  overflow-x: auto;
  border-top: 1px solid var(--border-card, rgba(161, 161, 170, 0.2));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
}

.lightbox-thumb-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 44px;
  height: 44px;
  padding: 0;
  border-radius: 8px;
  border: 2px solid transparent;
  background: var(--surface-raised);
  overflow: hidden;
  flex-shrink: 0;
  cursor: pointer;
  opacity: 0.65;
  transition:
    opacity var(--duration-tap, 120ms) ease,
    border-color var(--duration-tap, 120ms) ease;
}

.lightbox-thumb-btn:hover {
  opacity: 0.92;
}

.lightbox-thumb-btn.is-active {
  opacity: 1;
  border-color: var(--accent-primary, #18181b);
}

.lightbox-thumb-img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}

.lightbox-thumb-fallback {
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  color: var(--text-muted);
}

.is-spin {
  animation: denv-lightbox-spin 0.8s linear infinite;
}

@keyframes denv-lightbox-spin {
  to {
    transform: rotate(360deg);
  }
}

.denv-lightbox-fade-enter-active,
.denv-lightbox-fade-leave-active {
  transition: opacity var(--duration-pop, 180ms) ease;
}

.denv-lightbox-fade-enter-from,
.denv-lightbox-fade-leave-to {
  opacity: 0;
}

@media (prefers-reduced-motion: reduce) {
  .denv-lightbox-fade-enter-active,
  .denv-lightbox-fade-leave-active,
  .lightbox-img,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-lightbox-fade-enter-active,
:global(:root[data-reduced-motion='true']) .denv-lightbox-fade-leave-active,
:global(:root[data-reduced-motion='true']) .lightbox-img,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
