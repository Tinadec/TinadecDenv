<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ImageUp, Link2, Trash2 } from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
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
const fileInputRef = ref<HTMLInputElement | null>(null)

const uploadEnabled = computed(() => setupStatus.value?.avatar_upload_enabled !== false)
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
    }
  },
)

function handleSave(): void {
  if (props.busy) return
  const trimmed = urlDraft.value.trim()
  localError.value = ''
  if (trimmed !== '' && !/^https?:\/\/\S+$/i.test(trimmed) && !/^vector:/i.test(trimmed) && !trimmed.startsWith('/api/v1/media/avatars/')) {
    localError.value = isZh.value
      ? '请输入有效的 https:// 或 http:// 图片链接'
      : 'Please enter a valid https:// or http:// image URL'
    return
  }
  emit('save-url', trimmed)
}

function handleClear(): void {
  if (props.busy) return
  urlDraft.value = ''
  localError.value = ''
  emit('save-url', '')
}

function triggerUpload(): void {
  if (!uploadEnabled.value || props.busy) return
  fileInputRef.value?.click()
}

function onFileChange(event: Event): void {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  if (input) input.value = ''
  if (!file || props.busy || !uploadEnabled.value) return
  emit('upload-file', file)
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
            :disabled="busy"
            :placeholder="isZh ? placeholderZh : placeholderEn"
            class="ave-input"
            @keydown.enter="handleSave"
          />
          <UiButton
            type="button"
            variant="default"
            size="sm"
            :disabled="busy"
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
            :disabled="busy"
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
            :disabled="!uploadEnabled || busy"
            :title="uploadEnabled ? (isZh ? '上传本地图片' : 'Upload local image') : (isZh ? '官方云暂未开启文件存储' : 'File upload is unavailable on Official Cloud')"
            @click="triggerUpload"
          >
            <ImageUp :size="12" aria-hidden="true" />
            <span>{{ isZh ? '上传图片' : 'Upload image' }}</span>
          </UiButton>
          <span v-if="!uploadEnabled" class="ave-hint">
            {{ isZh ? '官方云暂不支持上传文件，请使用图片链接' : 'File upload unavailable on Official Cloud; use an image URL' }}
          </span>
        </div>
      </div>
    </div>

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
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.ave-hint {
  font-size: 11px;
  line-height: 16px;
  color: var(--text-muted);
}
.ave-error {
  margin: 0;
  font-size: 12px;
  line-height: 18px;
  color: #dc2626;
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
