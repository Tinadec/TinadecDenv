<script setup lang="ts">
/**
 * Lazy-loaded, DOMPurify-sanitized Mermaid diagram block (`@denv/chat-kit`, Phase 2 Pillar 3.1).
 *
 * Security invariants:
 * - Dynamically imports `mermaid` on demand (zero initial bundle cost).
 * - Enforces `securityLevel: 'strict'` and `flowchart: { htmlLabels: false }`.
 * - ALWAYS sanitizes rendered SVG through `sanitizeMermaidSvg` before `v-html` mounting.
 * - Supports Diagram / Source toggle, dark mode adaptation, full-screen frosted zoom modal,
 *   and graceful plain-text source fallback on syntax errors.
 */
import { computed, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { Code2, Eye, LoaderCircle, Maximize2, X, ZoomIn, ZoomOut, RotateCcw } from '@lucide/vue'
import { sanitizeMermaidSvg } from './sanitizeHtml'

const props = withDefaults(defineProps<{
  code: string
  locale?: string
  theme?: 'auto' | 'light' | 'dark'
  maxHeight?: number
}>(), {
  locale: 'zh-CN',
  theme: 'auto',
  maxHeight: 420,
})

const emit = defineEmits<{
  rendered: []
  error: [message: string]
}>()

const uid = useId().replace(/[^a-zA-Z0-9_-]/g, '')
const viewMode = ref<'diagram' | 'source'>('diagram')
const loading = ref(false)
const renderedSvg = ref('')
const renderError = ref('')
const zoomOpen = ref(false)
const zoomScale = ref(1)
const darkActive = ref(false)

let renderSeq = 0
let themeObserver: MutationObserver | null = null

const isZh = computed(() => props.locale.startsWith('zh'))
const effectiveTheme = computed<'dark' | 'neutral'>(() => {
  if (props.theme === 'dark') return 'dark'
  if (props.theme === 'light') return 'neutral'
  return darkActive.value ? 'dark' : 'neutral'
})

function detectDarkTheme(): boolean {
  if (typeof document === 'undefined') return false
  const root = document.documentElement
  if (root.getAttribute('data-theme') === 'dark' || root.classList.contains('dark')) {
    return true
  }
  return false
}

async function renderDiagram(): Promise<void> {
  const source = props.code.trim()
  const seq = ++renderSeq
  renderError.value = ''

  if (!source) {
    renderedSvg.value = ''
    return
  }

  // Skip DOM rendering in non-browser environments (Node/SSR)
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    renderedSvg.value = ''
    return
  }

  loading.value = true
  try {
    const mod = await import('mermaid')
    if (seq !== renderSeq) return
    const mermaid = mod.default
    mermaid.initialize({
      startOnLoad: false,
      securityLevel: 'strict',
      theme: effectiveTheme.value,
      flowchart: {
        htmlLabels: false,
      },
      fontFamily: 'inherit',
    })

    const diagramId = `denv-mmd-${uid}-${seq}`
    const { svg } = await mermaid.render(diagramId, source)
    if (seq !== renderSeq) return

    const safeSvg = sanitizeMermaidSvg(svg)
    if (!safeSvg.trim()) {
      throw new Error(isZh.value ? '图表输出为空' : 'Empty diagram output')
    }
    renderedSvg.value = safeSvg
    emit('rendered')
  } catch (err) {
    if (seq !== renderSeq) return
    const msg = err instanceof Error ? err.message : String(err)
    renderError.value = msg || (isZh.value ? 'Mermaid 语法解析失败' : 'Mermaid syntax error')
    renderedSvg.value = ''
    emit('error', renderError.value)
  } finally {
    if (seq === renderSeq) loading.value = false
  }
}

function openZoom(): void {
  if (!renderedSvg.value) return
  zoomScale.value = 1
  zoomOpen.value = true
}

function closeZoom(): void {
  zoomOpen.value = false
}

function onWindowKeydown(event: KeyboardEvent): void {
  if (!zoomOpen.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    closeZoom()
  } else if (event.key === '+' || event.key === '=') {
    event.preventDefault()
    zoomScale.value = Math.min(3, Number((zoomScale.value + 0.2).toFixed(2)))
  } else if (event.key === '-' || event.key === '_') {
    event.preventDefault()
    zoomScale.value = Math.max(0.5, Number((zoomScale.value - 0.2).toFixed(2)))
  } else if (event.key === '0') {
    event.preventDefault()
    zoomScale.value = 1
  }
}

watch(
  () => [props.code, effectiveTheme.value] as const,
  () => {
    void renderDiagram()
  },
  { immediate: true },
)

onMounted(() => {
  darkActive.value = detectDarkTheme()
  if (typeof MutationObserver !== 'undefined' && typeof document !== 'undefined') {
    themeObserver = new MutationObserver(() => {
      const next = detectDarkTheme()
      if (next !== darkActive.value) {
        darkActive.value = next
      }
    })
    themeObserver.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['data-theme', 'class'],
    })
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', onWindowKeydown)
  }
})

onBeforeUnmount(() => {
  renderSeq += 1
  themeObserver?.disconnect()
  themeObserver = null
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', onWindowKeydown)
  }
})
</script>

<template>
  <div class="denv-mermaid-block" data-testid="denv-mermaid-block">
    <header class="mermaid-header">
      <span class="mermaid-badge">mermaid</span>
      <div class="mermaid-actions">
        <button
          type="button"
          class="mermaid-btn"
          :class="{ 'is-active': viewMode === 'diagram' }"
          :title="isZh ? '查看图表' : 'View diagram'"
          data-testid="mermaid-mode-diagram"
          @click.stop="viewMode = 'diagram'"
        >
          <Eye :size="12" aria-hidden="true" />
          <span>{{ isZh ? '图表' : 'Diagram' }}</span>
        </button>

        <button
          type="button"
          class="mermaid-btn"
          :class="{ 'is-active': viewMode === 'source' }"
          :title="isZh ? '查看源码' : 'View source'"
          data-testid="mermaid-mode-source"
          @click.stop="viewMode = 'source'"
        >
          <Code2 :size="12" aria-hidden="true" />
          <span>{{ isZh ? '源码' : 'Source' }}</span>
        </button>

        <button
          v-if="renderedSvg && viewMode === 'diagram'"
          type="button"
          class="mermaid-btn is-icon"
          :title="isZh ? '放大查看' : 'Zoom diagram'"
          :aria-label="isZh ? '放大查看' : 'Zoom diagram'"
          data-testid="mermaid-zoom-open"
          @click.stop="openZoom"
        >
          <Maximize2 :size="12" aria-hidden="true" />
        </button>
      </div>
    </header>

    <div v-if="viewMode === 'source'" class="mermaid-source" data-testid="mermaid-source-view">
      <pre class="mermaid-pre"><code>{{ code }}</code></pre>
    </div>

    <div
      v-else
      class="mermaid-stage"
      :style="{ maxHeight: `${maxHeight}px` }"
      data-testid="mermaid-diagram-view"
    >
      <div v-if="loading" class="mermaid-status">
        <LoaderCircle :size="14" class="is-spin" aria-hidden="true" />
        <span>{{ isZh ? '正在渲染图表…' : 'Rendering diagram...' }}</span>
      </div>

      <div v-else-if="renderError" class="mermaid-error-wrap" data-testid="mermaid-error">
        <p class="mermaid-error-msg">{{ renderError }}</p>
        <pre class="mermaid-pre"><code>{{ code }}</code></pre>
      </div>

      <div
        v-else-if="renderedSvg"
        class="mermaid-svg-host"
        role="button"
        tabindex="0"
        :aria-label="isZh ? '点击放大 Mermaid 图表' : 'Click to zoom Mermaid diagram'"
        @click.stop="openZoom"
        @keydown.enter.prevent="openZoom"
        v-html="renderedSvg"
      />

      <pre v-else class="mermaid-pre"><code>{{ code }}</code></pre>
    </div>

    <!-- Full-viewport frosted zoom modal -->
    <Teleport to="body">
      <Transition name="denv-mermaid-fade">
        <div
          v-if="zoomOpen && renderedSvg"
          class="mermaid-zoom-overlay"
          role="dialog"
          aria-modal="true"
          :aria-label="isZh ? 'Mermaid 图表放大预览' : 'Mermaid diagram preview'"
          data-testid="mermaid-zoom-modal"
          @click.self="closeZoom"
        >
          <header class="mermaid-zoom-bar">
            <span class="mermaid-badge">mermaid</span>
            <div class="mermaid-actions">
              <button
                type="button"
                class="mermaid-btn is-icon"
                :aria-label="isZh ? '缩小' : 'Zoom out'"
                @click.stop="zoomScale = Math.max(0.5, Number((zoomScale - 0.2).toFixed(2)))"
              >
                <ZoomOut :size="14" aria-hidden="true" />
              </button>
              <span class="mermaid-zoom-readout">{{ Math.round(zoomScale * 100) }}%</span>
              <button
                type="button"
                class="mermaid-btn is-icon"
                :aria-label="isZh ? '放大' : 'Zoom in'"
                @click.stop="zoomScale = Math.min(3, Number((zoomScale + 0.2).toFixed(2)))"
              >
                <ZoomIn :size="14" aria-hidden="true" />
              </button>
              <button
                type="button"
                class="mermaid-btn is-icon"
                :aria-label="isZh ? '重置' : 'Reset'"
                @click.stop="zoomScale = 1"
              >
                <RotateCcw :size="13" aria-hidden="true" />
              </button>
              <button
                type="button"
                class="mermaid-btn is-icon"
                :aria-label="isZh ? '关闭' : 'Close'"
                data-testid="mermaid-zoom-close"
                @click.stop="closeZoom"
              >
                <X :size="15" aria-hidden="true" />
              </button>
            </div>
          </header>

          <div class="mermaid-zoom-stage" @click.self="closeZoom">
            <div
              class="mermaid-zoom-svg"
              :style="{ transform: `scale(${zoomScale})` }"
              v-html="renderedSvg"
            />
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>

<style scoped>
.denv-mermaid-block {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  border-radius: var(--radius-card, 10px);
  background: var(--surface-section, #f4f4f5);
  color: var(--text-primary, #18181b);
}

.mermaid-header {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 5px 10px;
  border-bottom: 1px solid var(--border-muted, #e4e4e7);
  background: color-mix(in srgb, var(--surface-raised, #fafafa) 78%, transparent);
}

.mermaid-badge {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 11px;
  font-weight: 500;
  color: var(--text-muted);
  white-space: nowrap;
}

.mermaid-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.mermaid-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 22px;
  padding: 0 7px;
  border: 1px solid transparent;
  border-radius: 5px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition: background-color 120ms ease, color 120ms ease, border-color 120ms ease;
}

.mermaid-btn.is-icon {
  width: 24px;
  padding: 0;
}

.mermaid-btn svg {
  flex-shrink: 0;
}

.mermaid-btn:hover {
  background: var(--surface-hover, #e4e4e7);
  color: var(--text-primary);
}

.mermaid-btn.is-active {
  background: var(--surface-raised, #ffffff);
  border-color: var(--border-card, #d4d4d8);
  color: var(--text-primary);
}

.mermaid-stage {
  padding: 10px 12px;
  overflow: auto;
  display: flex;
  align-items: center;
  justify-content: center;
}

.mermaid-svg-host {
  max-width: 100%;
  cursor: zoom-in;
}

.mermaid-svg-host :deep(svg) {
  display: block;
  max-width: 100%;
  height: auto;
}

.mermaid-status {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--text-muted);
  white-space: nowrap;
}

.mermaid-status svg {
  flex-shrink: 0;
}

.mermaid-source,
.mermaid-error-wrap {
  width: 100%;
}

.mermaid-error-msg {
  margin: 0 0 6px;
  padding: 5px 8px;
  border-radius: 6px;
  font-size: 11.5px;
  color: var(--accent-danger, #dc2626);
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 10%, transparent);
}

.mermaid-pre {
  margin: 0;
  padding: 10px 12px;
  overflow-x: auto;
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-primary);
}

.mermaid-zoom-overlay {
  position: fixed;
  inset: 0;
  z-index: 10075;
  display: flex;
  flex-direction: column;
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(16px);
  -webkit-backdrop-filter: blur(16px);
}

.mermaid-zoom-bar {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  padding: 10px 16px;
  border-bottom: 1px solid var(--border-card, #d4d4d8);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
}

.mermaid-zoom-readout {
  min-width: 38px;
  text-align: center;
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  color: var(--text-secondary);
}

.mermaid-zoom-stage {
  flex: 1 1 auto;
  min-height: 0;
  display: grid;
  place-items: safe center;
  padding: 24px;
  overflow: auto;
}

.mermaid-zoom-svg {
  transform-origin: center top;
  transition: transform var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.is-spin {
  animation: denv-mmd-spin 0.8s linear infinite;
}

@keyframes denv-mmd-spin {
  to { transform: rotate(360deg); }
}

.denv-mermaid-fade-enter-active,
.denv-mermaid-fade-leave-active {
  transition: opacity var(--duration-pop, 180ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.denv-mermaid-fade-enter-from,
.denv-mermaid-fade-leave-to {
  opacity: 0;
}

@media (prefers-reduced-motion: reduce) {
  .mermaid-btn,
  .mermaid-zoom-svg,
  .denv-mermaid-fade-enter-active,
  .denv-mermaid-fade-leave-active,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .mermaid-btn,
:global(:root[data-reduced-motion='true']) .mermaid-zoom-svg,
:global(:root[data-reduced-motion='true']) .denv-mermaid-fade-enter-active,
:global(:root[data-reduced-motion='true']) .denv-mermaid-fade-leave-active,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
