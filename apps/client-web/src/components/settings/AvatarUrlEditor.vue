<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ImageUp, Link2, Trash2 } from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { AVATAR_MAX_BYTES, formatKiB, prepareAvatarFileForUpload } from '../../lib/avatarCompress'
import { resolveMediaAssetUrl } from '../../lib/realApi'
import { setupStatus } from '../../lib/sessionBoot'

const props = withDefaults(defineProps<{
  id: string
  name: string
  avatarUrl?: string | null
  kind?: 'user' | 'agent' | 'channel'
  rounded?: 'circle' | 'rounded'
  size?: number
  busy?: boolean
  error?: string
  placeholderZh?: string
  placeholderEn?: string
}>(), {
  avatarUrl: null,
  kind: 'channel',
  rounded: 'rounded',
  size: 40,
  busy: false,
  error: '',
  placeholderZh: '输入头像图片链接（https://...）',
  placeholderEn: 'Paste image URL (https://...)',
})

const emit = defineEmits<{
  (e: 'save-url', url: string): void
  (e: 'upload-file', file: File): void
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

const urlDraft = ref(props.avatarUrl ?? '')
const localError = ref('')
const localNotice = ref('')
const compressing = ref(false)
const fileInputRef = ref<HTMLInputElement | null>(null)

const uploadEnabled = computed(() => setupStatus.value?.avatar_upload_enabled !== false)
const maxAvatarBytes = computed(() => setupStatus.value?.avatar_max_bytes ?? AVATAR_MAX_BYTES)
const maxAvatarLabel = computed(() => formatKiB(maxAvatarBytes.value))
const isWorking = computed(() => props.busy || compressing.value)

const previewSrc = computed(() => {
  const candidate = urlDraft.value.trim()
  return candidate ? resolveMediaAssetUrl(candidate) : null
})

watch(
  [() => props.id, () => props.kind, () => props.avatarUrl],
  ([id, kind, url], [oldId, oldKind, oldUrl]) => {
    const draft = urlDraft.value.trim()
    if (id !== oldId || kind !== oldKind || draft === (oldUrl ?? '') || draft === (url ?? '')) {
      urlDraft.value = url ?? ''
      localError.value = ''
      localNotice.value = ''
    }
  },
)

function handleSave(): void {
  if (isWorking.value) return
  const trimmed = urlDraft.value.trim()
  localError.value = ''
  localNotice.value = ''
  if (trimmed !== '' && !/^https?:\/\/\S+$/i.test(trimmed) && !/^vector:/i.test(trimmed) && !trimmed.startsWith('/api/v1/media/avatars/')) {
    localError.value = isZh.value
      ? '请输入有效的 https:// 或 http:// 图片链接'
      : 'Please enter a valid https:// or http:// image URL'
    return
  }
  emit('save-url', trimmed)
}

function handleClear(): void {
  if (isWorking.value) return
  urlDraft.value = ''
  localError.value = ''
  localNotice.value = ''
  emit('save-url', '')
}

function triggerUpload(): void {
  if (!uploadEnabled.value || isWorking.value) return
  fileInputRef.value?.click()
}

async function onFileChange(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  if (input) input.value = ''
  if (!file || isWorking.value || !uploadEnabled.value) return

  localError.value = ''
  localNotice.value = ''
  compressing.value = true
  try {
    const prepared = await prepareAvatarFileForUpload(file, {
      maxBytes: maxAvatarBytes.value,
      isZh: isZh.value,
    })
    if (prepared.compressed) {
      localNotice.value = isZh.value
        ? `已自动压缩：${formatKiB(prepared.originalBytes)} → ${formatKiB(prepared.finalBytes)}`
        : `Auto-compressed: ${formatKiB(prepared.originalBytes)} → ${formatKiB(prepared.finalBytes)}`
    }
    emit('upload-file', prepared.file)
  } catch (err) {
    localError.value = err instanceof Error ? err.message : String(err)
  } finally {
    compressing.value = false
  }
}
</script>

<template>
  <div class="ave-root">
    <div class="ave-preview-row">
      <DenvAvatar
        :id="id"
        :name="name"
        :avatar="previewSrc"
        :kind="kind"
        :rounded="rounded"
        :size="size"
      />
      <div class="ave-controls">
        <div class="ave-url-row">
          <UiInput
            v-model="urlDraft"
            type="url"
            :disabled="isWorking"
            :placeholder="isZh ? placeholderZh : placeholderEn"
            class="ave-input"
            @keydown.enter="handleSave"
          />
          <UiButton
            type="button"
            variant="default"
            size="sm"
            :disabled="isWorking"
            @click="handleSave"
          >
            <Link2 :size="13" aria-hidden="true" />
            <span>{{ isZh ? '保存' : 'Save' }}</span>
          </UiButton>
          <UiButton
            v-if="avatarUrl || urlDraft"
            type="button"
            variant="ghost"
            size="sm"
            :disabled="isWorking"
            :title="isZh ? '清除头像' : 'Clear avatar'"
            @click="handleClear"
          >
            <Trash2 :size="13" aria-hidden="true" />
          </UiButton>
        </div>

        <div class="ave-upload-row">
          <input
            ref="fileInputRef"
            type="file"
            accept="image/png,image/jpeg,image/webp,image/gif"
            class="ave-sr-only"
            @change="onFileChange"
          />
          <UiButton
            type="button"
            variant="outline"
            size="xs"
            :disabled="!uploadEnabled || isWorking"
            :title="uploadEnabled ? (isZh ? `上传本地图片（≤ ${maxAvatarLabel}，超限自动压缩）` : `Upload local image (≤ ${maxAvatarLabel}, auto-compressed)`) : (isZh ? '当前服务器暂未开启头像上传' : 'Avatar upload is disabled on this server')"
            @click="triggerUpload"
          >
            <ImageUp :size="12" aria-hidden="true" />
            <span>{{ compressing ? (isZh ? '正在压缩…' : 'Compressing…') : (isZh ? '上传图片' : 'Upload image') }}</span>
          </UiButton>
          <span v-if="uploadEnabled" class="ave-hint">
            {{ isZh ? `PNG / JPG / WebP / GIF · ≤ ${maxAvatarLabel}（超限自动压缩）` : `PNG / JPG / WebP / GIF · ≤ ${maxAvatarLabel} (auto-compress)` }}
          </span>
          <span v-else class="ave-hint">
            {{ isZh ? '当前服务器暂未开启头像上传，请使用图片链接' : 'Avatar upload disabled on this server; use an image URL' }}
          </span>
        </div>
      </div>
    </div>

    <p v-if="localNotice && !localError && !error" class="ave-notice" role="status">
      {{ localNotice }}
    </p>
    <p v-if="localError || error" class="ave-error" role="alert">
      {{ localError || error }}
    </p>
  </div>
</template>

<style scoped>
.ave-root {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.ave-preview-row {
  display: flex;
  align-items: flex-start;
  gap: 12px;
}
.ave-controls {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.ave-url-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.ave-input {
  flex: 1;
  min-width: 0;
}
.ave-upload-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.ave-hint {
  font-size: 11px;
  color: var(--text-muted);
}
.ave-notice {
  margin: 0;
  font-size: 11px;
  color: var(--accent, #2563eb);
}
.ave-error {
  margin: 0;
  font-size: 12px;
  color: var(--danger, #dc2626);
}
.ave-sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}
</style>
