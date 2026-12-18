<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Check, Copy, QrCode, X } from '@lucide/vue'
import { UiBadge, UiButton } from '@denv/tinadec-ui/ui'
import { buildQrSvgPath, encodeQrMatrix } from '@/lib/qr'

interface Props {
  open: boolean
  title: string
  subtitle?: string
  value: string
  code?: string
  codeLabel?: string
  badge?: string
  footnote?: string
}

const props = defineProps<Props>()
const emit = defineEmits<{
  close: []
}>()

const copiedValue = ref(false)
const copiedCode = ref(false)

const qrSvg = computed(() => {
  if (!props.open || !props.value) return null
  return buildQrSvgPath(encodeQrMatrix(props.value), 3)
})

async function copyText(text: string, target: 'value' | 'code'): Promise<void> {
  if (!text || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(text)
    if (target === 'value') {
      copiedValue.value = true
      window.setTimeout(() => {
        copiedValue.value = false
      }, 1800)
    } else {
      copiedCode.value = true
      window.setTimeout(() => {
        copiedCode.value = false
      }, 1800)
    }
  } catch {
    // ignore clipboard errors in restricted contexts
  }
}

function handleKeydown(e: KeyboardEvent): void {
  if (e.key === 'Escape' && props.open) {
    emit('close')
  }
}

onMounted(() => {
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <Teleport to="body">
    <Transition name="console-modal">
      <div
        v-if="open"
        class="console-modal-backdrop"
        role="dialog"
        aria-modal="true"
        :aria-label="title"
        data-testid="admin-qr-modal"
        @click.self="emit('close')"
      >
        <div class="console-modal-surface">
          <div class="settings-group-header">
            <div class="min-w-0">
              <h3 class="settings-group-title">
                <QrCode :size="15" />
                <span>{{ title }}</span>
              </h3>
              <p v-if="subtitle" class="settings-group-desc">{{ subtitle }}</p>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <UiBadge v-if="badge" variant="secondary">{{ badge }}</UiBadge>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭二维码弹窗"
                @click="emit('close')"
              >
                <X :size="15" />
              </UiButton>
            </div>
          </div>

          <div class="settings-group-body items-center text-center">
            <div v-if="qrSvg" class="qr-frame" data-testid="admin-qr-svg-wrap">
              <svg
                :viewBox="`0 0 ${qrSvg.viewBoxSize} ${qrSvg.viewBoxSize}`"
                width="208"
                height="208"
                shape-rendering="crispEdges"
                role="img"
                :aria-label="`${title} 二维码`"
              >
                <rect width="100%" height="100%" fill="#ffffff" />
                <path :d="qrSvg.path" fill="#09090b" />
              </svg>
            </div>

            <div v-if="code" class="flex flex-col items-center gap-1.5 w-full">
              <span class="text-[11px] text-[var(--text-muted)]">{{ codeLabel || '6 位快捷码' }}</span>
              <div class="flex flex-wrap items-center justify-center gap-2 max-w-full">
                <span class="code-badge-6">{{ code }}</span>
                <UiButton
                  variant="outline"
                  size="sm"
                  @click="copyText(code, 'code')"
                >
                  <Check v-if="copiedCode" :size="13" />
                  <Copy v-else :size="13" />
                  <span>{{ copiedCode ? '已复制' : '复制码' }}</span>
                </UiButton>
              </div>
            </div>

            <div class="w-full rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] px-3 py-2 text-left">
              <div class="text-[11px] text-[var(--text-muted)] mb-1">完整链接 / 内容</div>
              <div class="mono-code text-[var(--text-primary)] text-[11px]">{{ value }}</div>
            </div>

            <p v-if="footnote" class="text-[11px] text-[var(--text-muted)]">
              {{ footnote }}
            </p>
          </div>

          <div class="settings-group-footer">
            <UiButton variant="outline" size="sm" @click="emit('close')">
              <span>关闭</span>
            </UiButton>
            <UiButton size="sm" @click="copyText(value, 'value')">
              <Check v-if="copiedValue" :size="13" />
              <Copy v-else :size="13" />
              <span>{{ copiedValue ? '已复制链接' : '复制完整链接' }}</span>
            </UiButton>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>
