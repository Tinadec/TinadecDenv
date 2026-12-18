<script setup lang="ts">
/**
 * Interactive circular avatar cropper (`@denv/chat-kit`).
 *
 * - File picker + drag-and-drop image loader (raster only; blocks SVG/scripts).
 * - Pointer drag to pan (clamped to cover circular viewport), zoom slider / wheel / buttons, and reset.
 * - Exports clean `256×256` WebP (automatic JPEG fallback) Blob via Canvas (~20–40 KB).
 * - Pure Props/Events component, Monochrome Zinc styling, opaque frosted modal (96% + blur).
 */
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Check, LoaderCircle, RotateCcw, Upload, X, ZoomIn, ZoomOut } from '@lucide/vue'
import {
  AVATAR_CROPPER_DEFAULT_QUALITY,
  AVATAR_CROPPER_DEFAULT_SIZE,
  AVATAR_CROPPER_MAX_ZOOM,
  AVATAR_CROPPER_MIN_ZOOM,
  clampCropPan,
  computeAvatarCropDrawRect,
  exportCroppedAvatarBlob,
  isAllowedAvatarImageFile,
  isSafeMediaUrl,
} from './chatMedia'

const STAGE_SIZE = 240

const props = withDefaults(defineProps<{
  open?: boolean
  inline?: boolean
  initialSrc?: string | null
  initialFile?: File | null
  outputSize?: number
  quality?: number
  maxFileSizeBytes?: number
  busy?: boolean
  title?: string
  locale?: string
}>(), {
  open: true,
  inline: false,
  initialSrc: null,
  initialFile: null,
  outputSize: AVATAR_CROPPER_DEFAULT_SIZE,
  quality: AVATAR_CROPPER_DEFAULT_QUALITY,
  maxFileSizeBytes: 10 * 1024 * 1024,
  busy: false,
  title: undefined,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  confirm: [blob: Blob, mimeType: string]
  cancel: []
  error: [message: string]
}>()

const fileInputRef = ref<HTMLInputElement | null>(null)
const imgRef = ref<HTMLImageElement | null>(null)

const imageSrc = ref<string>('')
const ownedObjectUrl = ref<string | null>(null)
const naturalWidth = ref(0)
const naturalHeight = ref(0)
const imageLoaded = ref(false)
const zoom = ref(1)
const offsetX = ref(0)
const offsetY = ref(0)
const isDraggingStage = ref(false)
const isDropActive = ref(false)
const exporting = ref(false)
const errorMessage = ref('')

let dragStartX = 0
let dragStartY = 0
let dragOriginOffsetX = 0
let dragOriginOffsetY = 0

const isZh = computed(() => props.locale.startsWith('zh'))
const resolvedTitle = computed(() =>
  props.title ?? (isZh.value ? '裁切头像' : 'Crop Avatar'),
)
const isWorking = computed(() => props.busy || exporting.value)
const canConfirm = computed(() => imageLoaded.value && naturalWidth.value > 0 && !isWorking.value)
const zoomPercent = computed(() => Math.round(zoom.value * 100))

const imageStyle = computed<Record<string, string>>(() => {
  if (!imageLoaded.value || naturalWidth.value <= 0 || naturalHeight.value <= 0) {
    return {} as Record<string, string>
  }
  const rect = computeAvatarCropDrawRect(
    {
      naturalWidth: naturalWidth.value,
      naturalHeight: naturalHeight.value,
      viewportSize: STAGE_SIZE,
      zoom: zoom.value,
      offsetX: offsetX.value,
      offsetY: offsetY.value,
    },
    STAGE_SIZE,
  )
  return {
    width: `${rect.drawWidth}px`,
    height: `${rect.drawHeight}px`,
    transform: `translate(${rect.drawX}px, ${rect.drawY}px)`,
  }
})

function revokeOwnedUrl(): void {
  if (ownedObjectUrl.value && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    try {
      URL.revokeObjectURL(ownedObjectUrl.value)
    } catch {
      // Ignore revoke error.
    }
  }
  ownedObjectUrl.value = null
}

function resetTransform(): void {
  zoom.value = 1
  offsetX.value = 0
  offsetY.value = 0
}

function applyClampedOffset(nextX: number, nextY: number, nextZoom = zoom.value): void {
  const clamped = clampCropPan({
    naturalWidth: naturalWidth.value || STAGE_SIZE,
    naturalHeight: naturalHeight.value || STAGE_SIZE,
    viewportSize: STAGE_SIZE,
    zoom: nextZoom,
    offsetX: nextX,
    offsetY: nextY,
  })
  offsetX.value = clamped.offsetX
  offsetY.value = clamped.offsetY
}

function setZoom(nextZoom: number): void {
  const clampedZoom = Math.max(AVATAR_CROPPER_MIN_ZOOM, Math.min(AVATAR_CROPPER_MAX_ZOOM, Number(nextZoom.toFixed(3))))
  zoom.value = clampedZoom
  applyClampedOffset(offsetX.value, offsetY.value, clampedZoom)
}

function loadFromFile(file: File): void {
  errorMessage.value = ''
  const check = isAllowedAvatarImageFile(file, props.maxFileSizeBytes)
  if (!check.ok) {
    const msg = check.reason === 'svg_disallowed'
      ? (isZh.value ? '不支持 SVG 图像，请选择 PNG / JPEG / WebP 图片' : 'SVG is not allowed. Choose a PNG, JPEG, or WebP image.')
      : check.reason === 'too_large'
        ? (isZh.value ? '图片体积过大，请选择更小的图片' : 'Image file is too large.')
        : (isZh.value ? '请选择有效的图片文件（PNG / JPEG / WebP）' : 'Please select a valid image file (PNG, JPEG, or WebP).')
    errorMessage.value = msg
    emit('error', msg)
    return
  }

  revokeOwnedUrl()
  if (typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') {
    const msg = isZh.value ? '当前环境不支持本地图片预览' : 'Local image preview is unavailable.'
    errorMessage.value = msg
    emit('error', msg)
    return
  }

  const url = URL.createObjectURL(file)
  ownedObjectUrl.value = url
  imageLoaded.value = false
  naturalWidth.value = 0
  naturalHeight.value = 0
  resetTransform()
  imageSrc.value = url
}

function loadFromSrc(src: string | null | undefined): void {
  revokeOwnedUrl()
  errorMessage.value = ''
  imageLoaded.value = false
  naturalWidth.value = 0
  naturalHeight.value = 0
  resetTransform()
  if (src && isSafeMediaUrl(src)) {
    imageSrc.value = src
  } else {
    imageSrc.value = ''
  }
}

function onImageLoad(event: Event): void {
  const img = event.target as HTMLImageElement | null
  if (!img) return
  naturalWidth.value = img.naturalWidth || STAGE_SIZE
  naturalHeight.value = img.naturalHeight || STAGE_SIZE
  imageLoaded.value = true
  resetTransform()
}

function onImageError(): void {
  imageLoaded.value = false
  const msg = isZh.value ? '图片加载失败，请重新选择' : 'Failed to load image. Please choose another file.'
  errorMessage.value = msg
  emit('error', msg)
}

function openFilePicker(): void {
  if (isWorking.value) return
  fileInputRef.value?.click()
}

function onFileChange(event: Event): void {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  if (file) {
    loadFromFile(file)
  }
  if (input) input.value = ''
}

function onDropZoneDragOver(event: DragEvent): void {
  event.preventDefault()
  if (isWorking.value) return
  isDropActive.value = true
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy'
}

function onDropZoneDragLeave(): void {
  isDropActive.value = false
}

function onDropZoneDrop(event: DragEvent): void {
  event.preventDefault()
  isDropActive.value = false
  if (isWorking.value) return
  const file = event.dataTransfer?.files?.[0]
  if (file) loadFromFile(file)
}

function onStagePointerDown(event: PointerEvent): void {
  if (!imageLoaded.value || isWorking.value) return
  isDraggingStage.value = true
  dragStartX = event.clientX
  dragStartY = event.clientY
  dragOriginOffsetX = offsetX.value
  dragOriginOffsetY = offsetY.value
  const target = event.currentTarget as HTMLElement | null
  try {
    target?.setPointerCapture(event.pointerId)
  } catch {
    // Ignore pointer capture errors in headless/synthetic environments.
  }
}

function onStagePointerMove(event: PointerEvent): void {
  if (!isDraggingStage.value) return
  const dx = event.clientX - dragStartX
  const dy = event.clientY - dragStartY
  applyClampedOffset(dragOriginOffsetX + dx, dragOriginOffsetY + dy)
}

function onStagePointerUp(event: PointerEvent): void {
  if (!isDraggingStage.value) return
  isDraggingStage.value = false
  const target = event.currentTarget as HTMLElement | null
  try {
    if (target?.hasPointerCapture(event.pointerId)) {
      target.releasePointerCapture(event.pointerId)
    }
  } catch {
    // Ignore release failure.
  }
}

function onStageWheel(event: WheelEvent): void {
  if (!imageLoaded.value || isWorking.value) return
  event.preventDefault()
  const step = event.deltaY < 0 ? 0.12 : -0.12
  setZoom(zoom.value + step)
}

function onZoomSliderInput(event: Event): void {
  const input = event.target as HTMLInputElement | null
  if (!input) return
  const val = Number(input.value)
  if (Number.isFinite(val)) setZoom(val)
}

async function handleConfirm(): Promise<void> {
  if (!canConfirm.value || !imgRef.value) return
  errorMessage.value = ''
  exporting.value = true
  try {
    const { blob, mimeType } = await exportCroppedAvatarBlob(
      imgRef.value,
      {
        naturalWidth: naturalWidth.value,
        naturalHeight: naturalHeight.value,
        viewportSize: STAGE_SIZE,
        zoom: zoom.value,
        offsetX: offsetX.value,
        offsetY: offsetY.value,
      },
      {
        outputSize: props.outputSize,
        quality: props.quality,
      },
    )
    emit('confirm', blob, mimeType)
  } catch (err) {
    const msg = err instanceof Error && err.message
      ? err.message
      : (isZh.value ? '头像导出失败，请重试' : 'Failed to export cropped avatar.')
    errorMessage.value = msg
    emit('error', msg)
  } finally {
    exporting.value = false
  }
}

function handleCancel(): void {
  if (isWorking.value) return
  emit('cancel')
}

function handleWindowKeydown(event: KeyboardEvent): void {
  if (!props.open || props.inline) return
  if (event.key === 'Escape') {
    event.preventDefault()
    handleCancel()
  }
}

watch(
  () => props.initialFile,
  (file) => {
    if (file) loadFromFile(file)
  },
  { immediate: true },
)

watch(
  () => props.initialSrc,
  (src) => {
    if (!props.initialFile) loadFromSrc(src)
  },
  { immediate: true },
)

watch(
  () => props.open,
  (isOpen) => {
    if (!isOpen && !props.inline) {
      isDraggingStage.value = false
      isDropActive.value = false
    }
  },
)

onMounted(() => {
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', handleWindowKeydown)
  }
})

onBeforeUnmount(() => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', handleWindowKeydown)
  }
  revokeOwnedUrl()
})
</script>

<template>
  <Teleport v-if="!inline" to="body">
    <Transition name="denv-cropper-pop">
      <div
        v-if="open"
        class="denv-cropper-backdrop"
        role="dialog"
        aria-modal="true"
        :aria-label="resolvedTitle"
        data-testid="denv-avatar-cropper-modal"
        @click.self="handleCancel"
      >
        <div class="denv-cropper-card" data-testid="denv-avatar-cropper">
          <header class="cropper-header">
            <h3 class="cropper-title">{{ resolvedTitle }}</h3>
            <button
              type="button"
              class="cropper-icon-btn"
              :disabled="isWorking"
              :title="isZh ? '关闭' : 'Close'"
              :aria-label="isZh ? '关闭' : 'Close'"
              data-testid="avatar-cropper-close"
              @click="handleCancel"
            >
              <X :size="15" aria-hidden="true" />
            </button>
          </header>

          <div
            class="cropper-stage-wrap"
            :class="{ 'is-drop-active': isDropActive }"
            @dragover="onDropZoneDragOver"
            @dragleave="onDropZoneDragLeave"
            @drop="onDropZoneDrop"
          >
            <div
              v-if="imageSrc"
              class="cropper-stage"
              :class="{ 'is-dragging': isDraggingStage }"
              data-testid="avatar-cropper-stage"
              @pointerdown="onStagePointerDown"
              @pointermove="onStagePointerMove"
              @pointerup="onStagePointerUp"
              @pointercancel="onStagePointerUp"
              @wheel="onStageWheel"
            >
              <img
                ref="imgRef"
                :src="imageSrc"
                :alt="resolvedTitle"
                class="cropper-img"
                :style="imageStyle"
                :crossorigin="imageSrc.startsWith('http') ? 'anonymous' : undefined"
                draggable="false"
                @load="onImageLoad"
                @error="onImageError"
              />
              <div class="cropper-circle-mask" aria-hidden="true" />
            </div>

            <button
              v-else
              type="button"
              class="cropper-dropzone"
              data-testid="avatar-cropper-dropzone"
              @click="openFilePicker"
            >
              <Upload :size="22" aria-hidden="true" />
              <span class="cropper-dropzone-title">
                {{ isZh ? '点击选择或拖入头像图片' : 'Click or drop an image here' }}
              </span>
              <span class="cropper-dropzone-hint">
                {{ isZh ? '支持 PNG / JPEG / WebP，导出 256×256 清晰头像' : 'PNG, JPEG, or WebP · exports 256×256 WebP' }}
              </span>
            </button>
          </div>

          <p v-if="errorMessage" class="cropper-error" role="alert" data-testid="avatar-cropper-error">
            {{ errorMessage }}
          </p>

          <div class="cropper-controls">
            <button
              type="button"
              class="cropper-icon-btn"
              :disabled="!imageLoaded || zoom <= AVATAR_CROPPER_MIN_ZOOM || isWorking"
              :title="isZh ? '缩小' : 'Zoom out'"
              :aria-label="isZh ? '缩小' : 'Zoom out'"
              data-testid="avatar-cropper-zoom-out"
              @click="setZoom(zoom - 0.15)"
            >
              <ZoomOut :size="14" aria-hidden="true" />
            </button>

            <input
              type="range"
              class="cropper-zoom-slider"
              :min="AVATAR_CROPPER_MIN_ZOOM"
              :max="AVATAR_CROPPER_MAX_ZOOM"
              step="0.02"
              :value="zoom"
              :disabled="!imageLoaded || isWorking"
              :aria-label="isZh ? '缩放比例' : 'Zoom level'"
              data-testid="avatar-cropper-zoom-slider"
              @input="onZoomSliderInput"
            />

            <button
              type="button"
              class="cropper-icon-btn"
              :disabled="!imageLoaded || zoom >= AVATAR_CROPPER_MAX_ZOOM || isWorking"
              :title="isZh ? '放大' : 'Zoom in'"
              :aria-label="isZh ? '放大' : 'Zoom in'"
              data-testid="avatar-cropper-zoom-in"
              @click="setZoom(zoom + 0.15)"
            >
              <ZoomIn :size="14" aria-hidden="true" />
            </button>

            <span class="cropper-zoom-readout">{{ zoomPercent }}%</span>

            <button
              type="button"
              class="cropper-text-btn"
              :disabled="!imageLoaded || isWorking"
              :title="isZh ? '重置位置与缩放' : 'Reset position and zoom'"
              data-testid="avatar-cropper-reset"
              @click="resetTransform"
            >
              <RotateCcw :size="13" aria-hidden="true" />
              <span>{{ isZh ? '重置' : 'Reset' }}</span>
            </button>
          </div>

          <footer class="cropper-footer">
            <button
              type="button"
              class="cropper-btn"
              :disabled="isWorking"
              data-testid="avatar-cropper-pick"
              @click="openFilePicker"
            >
              <Upload :size="13" aria-hidden="true" />
              <span>{{ imageSrc ? (isZh ? '重新选图' : 'Change image') : (isZh ? '选择图片' : 'Choose image') }}</span>
            </button>

            <div class="cropper-footer-right">
              <button
                type="button"
                class="cropper-btn"
                :disabled="isWorking"
                data-testid="avatar-cropper-cancel"
                @click="handleCancel"
              >
                <span>{{ isZh ? '取消' : 'Cancel' }}</span>
              </button>
              <button
                type="button"
                class="cropper-btn is-primary"
                :disabled="!canConfirm"
                data-testid="avatar-cropper-confirm"
                @click="handleConfirm"
              >
                <LoaderCircle v-if="isWorking" :size="13" class="is-spin" aria-hidden="true" />
                <Check v-else :size="13" aria-hidden="true" />
                <span>{{ isWorking ? (isZh ? '处理中…' : 'Saving...') : (isZh ? '确认使用' : 'Confirm') }}</span>
              </button>
            </div>
          </footer>

          <input
            ref="fileInputRef"
            type="file"
            accept="image/png,image/jpeg,image/webp,image/gif,image/avif"
            class="cropper-file-input"
            tabindex="-1"
            aria-hidden="true"
            data-testid="avatar-cropper-file-input"
            @change="onFileChange"
          />
        </div>
      </div>
    </Transition>
  </Teleport>

  <div v-else-if="open" class="denv-cropper-card is-inline" data-testid="denv-avatar-cropper">
    <header class="cropper-header">
      <h3 class="cropper-title">{{ resolvedTitle }}</h3>
      <button
        type="button"
        class="cropper-icon-btn"
        :disabled="isWorking"
        :title="isZh ? '关闭' : 'Close'"
        :aria-label="isZh ? '关闭' : 'Close'"
        data-testid="avatar-cropper-close"
        @click="handleCancel"
      >
        <X :size="15" aria-hidden="true" />
      </button>
    </header>

    <div
      class="cropper-stage-wrap"
      :class="{ 'is-drop-active': isDropActive }"
      @dragover="onDropZoneDragOver"
      @dragleave="onDropZoneDragLeave"
      @drop="onDropZoneDrop"
    >
      <div
        v-if="imageSrc"
        class="cropper-stage"
        :class="{ 'is-dragging': isDraggingStage }"
        data-testid="avatar-cropper-stage"
        @pointerdown="onStagePointerDown"
        @pointermove="onStagePointerMove"
        @pointerup="onStagePointerUp"
        @pointercancel="onStagePointerUp"
        @wheel="onStageWheel"
      >
        <img
          ref="imgRef"
          :src="imageSrc"
          :alt="resolvedTitle"
          class="cropper-img"
          :style="imageStyle"
          :crossorigin="imageSrc.startsWith('http') ? 'anonymous' : undefined"
          draggable="false"
          @load="onImageLoad"
          @error="onImageError"
        />
        <div class="cropper-circle-mask" aria-hidden="true" />
      </div>

      <button
        v-else
        type="button"
        class="cropper-dropzone"
        data-testid="avatar-cropper-dropzone"
        @click="openFilePicker"
      >
        <Upload :size="22" aria-hidden="true" />
        <span class="cropper-dropzone-title">
          {{ isZh ? '点击选择或拖入头像图片' : 'Click or drop an image here' }}
        </span>
        <span class="cropper-dropzone-hint">
          {{ isZh ? '支持 PNG / JPEG / WebP，导出 256×256 清晰头像' : 'PNG, JPEG, or WebP · exports 256×256 WebP' }}
        </span>
      </button>
    </div>

    <p v-if="errorMessage" class="cropper-error" role="alert" data-testid="avatar-cropper-error">
      {{ errorMessage }}
    </p>

    <div class="cropper-controls">
      <button
        type="button"
        class="cropper-icon-btn"
        :disabled="!imageLoaded || zoom <= AVATAR_CROPPER_MIN_ZOOM || isWorking"
        :title="isZh ? '缩小' : 'Zoom out'"
        :aria-label="isZh ? '缩小' : 'Zoom out'"
        data-testid="avatar-cropper-zoom-out"
        @click="setZoom(zoom - 0.15)"
      >
        <ZoomOut :size="14" aria-hidden="true" />
      </button>

      <input
        type="range"
        class="cropper-zoom-slider"
        :min="AVATAR_CROPPER_MIN_ZOOM"
        :max="AVATAR_CROPPER_MAX_ZOOM"
        step="0.02"
        :value="zoom"
        :disabled="!imageLoaded || isWorking"
        :aria-label="isZh ? '缩放比例' : 'Zoom level'"
        data-testid="avatar-cropper-zoom-slider"
        @input="onZoomSliderInput"
      />

      <button
        type="button"
        class="cropper-icon-btn"
        :disabled="!imageLoaded || zoom >= AVATAR_CROPPER_MAX_ZOOM || isWorking"
        :title="isZh ? '放大' : 'Zoom in'"
        :aria-label="isZh ? '放大' : 'Zoom in'"
        data-testid="avatar-cropper-zoom-in"
        @click="setZoom(zoom + 0.15)"
      >
        <ZoomIn :size="14" aria-hidden="true" />
      </button>

      <span class="cropper-zoom-readout">{{ zoomPercent }}%</span>

      <button
        type="button"
        class="cropper-text-btn"
        :disabled="!imageLoaded || isWorking"
        :title="isZh ? '重置位置与缩放' : 'Reset position and zoom'"
        data-testid="avatar-cropper-reset"
        @click="resetTransform"
      >
        <RotateCcw :size="13" aria-hidden="true" />
        <span>{{ isZh ? '重置' : 'Reset' }}</span>
      </button>
    </div>

    <footer class="cropper-footer">
      <button
        type="button"
        class="cropper-btn"
        :disabled="isWorking"
        data-testid="avatar-cropper-pick"
        @click="openFilePicker"
      >
        <Upload :size="13" aria-hidden="true" />
        <span>{{ imageSrc ? (isZh ? '重新选图' : 'Change image') : (isZh ? '选择图片' : 'Choose image') }}</span>
      </button>

      <div class="cropper-footer-right">
        <button
          type="button"
          class="cropper-btn"
          :disabled="isWorking"
          data-testid="avatar-cropper-cancel"
          @click="handleCancel"
        >
          <span>{{ isZh ? '取消' : 'Cancel' }}</span>
        </button>
        <button
          type="button"
          class="cropper-btn is-primary"
          :disabled="!canConfirm"
          data-testid="avatar-cropper-confirm"
          @click="handleConfirm"
        >
          <LoaderCircle v-if="isWorking" :size="13" class="is-spin" aria-hidden="true" />
          <Check v-else :size="13" aria-hidden="true" />
          <span>{{ isWorking ? (isZh ? '处理中…' : 'Saving...') : (isZh ? '确认使用' : 'Confirm') }}</span>
        </button>
      </div>
    </footer>

    <input
      ref="fileInputRef"
      type="file"
      accept="image/png,image/jpeg,image/webp,image/gif,image/avif"
      class="cropper-file-input"
      tabindex="-1"
      aria-hidden="true"
      data-testid="avatar-cropper-file-input"
      @change="onFileChange"
    />
  </div>
</template>

<style scoped>
.denv-cropper-backdrop {
  position: fixed;
  inset: 0;
  z-index: 10050;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: rgba(9, 9, 11, 0.56);
  backdrop-filter: blur(8px);
  -webkit-backdrop-filter: blur(8px);
}

.denv-cropper-card {
  display: flex;
  flex-direction: column;
  gap: 14px;
  width: min(100%, 380px);
  padding: 16px;
  border-radius: 14px;
  border: 1px solid var(--border-default, var(--border-card, #d4d4d8));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  color: var(--text-primary, #18181b);
  box-shadow: var(--shadow-elevated, 0 18px 48px rgba(0, 0, 0, 0.24));
  box-sizing: border-box;
}

.denv-cropper-card.is-inline {
  width: 100%;
  box-shadow: var(--shadow-card-subtle, 0 2px 10px rgba(0, 0, 0, 0.06));
}

.cropper-header {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.cropper-title {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.cropper-stage-wrap {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 12px;
  border-radius: 12px;
  border: 1px dashed var(--border-card, #d4d4d8);
  background: var(--surface-section, #f4f4f5);
  transition: border-color var(--duration-tap, 120ms) ease;
}

.cropper-stage-wrap.is-drop-active {
  border-color: var(--accent-primary, #18181b);
  background: var(--surface-hover, #e4e4e7);
}

.cropper-stage {
  position: relative;
  width: 240px;
  height: 240px;
  border-radius: 12px;
  overflow: hidden;
  background: #18181b;
  cursor: grab;
  touch-action: none;
  user-select: none;
}

.cropper-stage.is-dragging {
  cursor: grabbing;
}

.cropper-img {
  position: absolute;
  top: 0;
  left: 0;
  max-width: none;
  max-height: none;
  pointer-events: none;
  user-select: none;
  will-change: transform;
}

.cropper-circle-mask {
  position: absolute;
  inset: 0;
  pointer-events: none;
  border-radius: 50%;
  box-shadow:
    0 0 0 9999px rgba(9, 9, 11, 0.56),
    inset 0 0 0 1.5px rgba(255, 255, 255, 0.85);
}

.cropper-dropzone {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  width: 240px;
  height: 240px;
  padding: 16px;
  border: 0;
  border-radius: 10px;
  background: transparent;
  color: var(--text-secondary, #52525b);
  font: inherit;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.cropper-dropzone svg {
  flex-shrink: 0;
}

.cropper-dropzone:hover {
  background: var(--surface-hover, rgba(24, 24, 27, 0.06));
  color: var(--text-primary, #18181b);
}

.cropper-dropzone-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
}

.cropper-dropzone-hint {
  font-size: 11px;
  color: var(--text-muted);
  text-align: center;
  line-height: 1.4;
}

.cropper-error {
  margin: 0;
  padding: 6px 10px;
  border-radius: 8px;
  font-size: 12px;
  color: var(--accent-danger, #dc2626);
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 10%, transparent);
}

.cropper-controls {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.cropper-zoom-slider {
  flex: 1 1 auto;
  min-width: 0;
  accent-color: var(--accent-primary, #18181b);
  cursor: pointer;
}

.cropper-zoom-readout {
  min-width: 36px;
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  color: var(--text-muted);
  text-align: right;
  white-space: nowrap;
}

.cropper-footer {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-top: 4px;
  border-top: 1px solid var(--border-muted, var(--border-card, #e4e4e7));
}

.cropper-footer-right {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.cropper-icon-btn,
.cropper-text-btn,
.cropper-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border-radius: 7px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #fafafa);
  color: var(--text-primary, #18181b);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    border-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.cropper-icon-btn {
  width: 28px;
  padding: 0;
  border-color: transparent;
  background: transparent;
  color: var(--text-secondary);
}

.cropper-text-btn {
  height: 26px;
  padding: 0 7px;
  border-color: transparent;
  background: transparent;
  color: var(--text-secondary);
  font-size: 11.5px;
}

.cropper-icon-btn svg,
.cropper-text-btn svg,
.cropper-btn svg {
  flex-shrink: 0;
}

.cropper-icon-btn:hover:not(:disabled),
.cropper-text-btn:hover:not(:disabled),
.cropper-btn:hover:not(:disabled) {
  background: var(--surface-hover, #e4e4e7);
  color: var(--text-primary, #18181b);
}

.cropper-btn.is-primary {
  border-color: transparent;
  background: var(--bg-primary-button, var(--accent-primary, #18181b));
  color: var(--text-on-primary, #ffffff);
}

.cropper-btn.is-primary:hover:not(:disabled) {
  background: var(--bg-primary-button-hover, #27272a);
  color: var(--text-on-primary, #ffffff);
}

.cropper-icon-btn:disabled,
.cropper-text-btn:disabled,
.cropper-btn:disabled {
  opacity: 0.48;
  cursor: not-allowed;
}

.cropper-file-input {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  border: 0;
}

.is-spin {
  animation: denv-cropper-spin 0.8s linear infinite;
}

@keyframes denv-cropper-spin {
  to {
    transform: rotate(360deg);
  }
}

.denv-cropper-pop-enter-active,
.denv-cropper-pop-leave-active {
  transition: opacity var(--duration-pop, 180ms) ease;
}

.denv-cropper-pop-enter-from,
.denv-cropper-pop-leave-to {
  opacity: 0;
}

@media (prefers-reduced-motion: reduce) {
  .denv-cropper-pop-enter-active,
  .denv-cropper-pop-leave-active,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .denv-cropper-pop-enter-active,
:global(:root[data-reduced-motion='true']) .denv-cropper-pop-leave-active,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
