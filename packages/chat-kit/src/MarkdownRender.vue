<script setup lang="ts">
/**
 * Safe GFM Markdown renderer for TinadecDenv chat streams, aligned with TinadecOffice's MarkdownRender.
 *
 * Uses `@denv/tinadec-ui/ui` `UiIslandCard` for code blocks, tables, quotes, and callouts.
 * Supports crisp one-click code block copy with copied-state feedback and optional
 * `searchQuery` highlight (`<mark class="md-search-hit">`).
 * Pure Props component (zero store dependencies; ready for `@denv/chat-kit`).
 */
import { computed, defineAsyncComponent, onBeforeUnmount, reactive, ref, watch, type Component } from 'vue'
import {
  Check,
  ChevronDown,
  ChevronUp,
  Copy,
  Info,
  Lightbulb,
  MessageSquareWarning,
  OctagonAlert,
  TriangleAlert,
} from '@lucide/vue'
import 'katex/dist/katex.min.css'
import { UiIslandCard } from '@denv/tinadec-ui/ui'
import { highlightCodeAsync, resolveAllowlistedLanguage } from './codeHighlight'
import {
  escapeHtml,
  highlightSearchInHtml,
  parseMarkdownBlocks,
  UNLABELLED_CODE_LANGUAGES,
  type CalloutKind,
  type MarkdownBlock,
} from './markdown'
import { sanitizeMarkdownHtml } from './sanitizeHtml'

const MermaidBlock = defineAsyncComponent(() => import('./MermaidBlock.vue'))
const CODE_COLLAPSE_LINE_THRESHOLD = 25

const props = withDefaults(defineProps<{
  content: string
  searchQuery?: string
  copyLabel?: string
  copiedLabel?: string
  locale?: string
}>(), {
  searchQuery: '',
  copyLabel: '复制',
  copiedLabel: '已复制',
  locale: 'zh-CN',
})

const isZh = computed(() => props.locale.startsWith('zh'))

const CALLOUT_ICONS: Record<CalloutKind, Component> = {
  note: Info,
  tip: Lightbulb,
  important: MessageSquareWarning,
  warning: TriangleAlert,
  caution: OctagonAlert,
}

const CALLOUT_LABELS_ZH: Record<CalloutKind, string> = {
  note: '备注',
  tip: '提示',
  important: '重要',
  warning: '注意',
  caution: '警告',
}

const CALLOUT_LABELS_EN: Record<CalloutKind, string> = {
  note: 'Note',
  tip: 'Tip',
  important: 'Important',
  warning: 'Warning',
  caution: 'Caution',
}

function calloutDisplayTitle(kind: CalloutKind, title: string): string {
  if (!isZh.value) return title
  return title.toLowerCase() === CALLOUT_LABELS_EN[kind].toLowerCase()
    ? CALLOUT_LABELS_ZH[kind]
    : title
}

const parsedBlocks = computed<MarkdownBlock[]>(() => parseMarkdownBlocks(props.content))

const hljsCache = reactive<Record<string, string>>({})
const expandedCodeBlocks = reactive<Record<number, boolean>>({})
let highlightRunId = 0

function codeCacheKey(index: number, language: string | null, code: string): string {
  return `${index}:${language ?? ''}:${code.length}:${code.slice(0, 32)}`
}

function lineCountOf(code: string): number {
  if (!code) return 0
  return code.split('\n').length
}

function isCodeCollapsible(code: string): boolean {
  return lineCountOf(code) > CODE_COLLAPSE_LINE_THRESHOLD
}

function isCodeExpanded(index: number): boolean {
  return Boolean(expandedCodeBlocks[index])
}

function toggleCodeExpand(index: number): void {
  expandedCodeBlocks[index] = !expandedCodeBlocks[index]
}

watch(
  parsedBlocks,
  (list) => {
    const run = ++highlightRunId
    list.forEach((block, index) => {
      if (block.kind !== 'code') return
      const canonical = resolveAllowlistedLanguage(block.language)
      if (!canonical) return
      const key = codeCacheKey(index, block.language, block.code)
      if (hljsCache[key]) return
      void highlightCodeAsync(block.code, block.language).then((highlighted) => {
        if (run !== highlightRunId) return
        const langClass = block.language ? ` language-${escapeHtml(block.language)}` : ''
        hljsCache[key] = sanitizeMarkdownHtml(
          `<pre class="md-pre"><code class="md-code hljs${langClass}">${highlighted}</code></pre>`,
        )
      })
    })
  },
  { immediate: true },
)

const blocks = computed<MarkdownBlock[]>(() => {
  const query = props.searchQuery.trim()
  return parsedBlocks.value.map((block, index) => {
    let baseHtml = block.html
    if (block.kind === 'code') {
      const key = codeCacheKey(index, block.language, block.code)
      if (hljsCache[key]) {
        baseHtml = hljsCache[key]!
      }
    }
    const safeHtml = query ? highlightSearchInHtml(baseHtml, query) : sanitizeMarkdownHtml(baseHtml)
    return {
      ...block,
      html: safeHtml,
    }
  })
})

const copiedIndex = ref<number | null>(null)
let feedbackTimer: ReturnType<typeof setTimeout> | null = null

async function writeClipboard(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text)
      return
    } catch {
      // Fall back to execCommand in restricted/non-focused contexts.
    }
  }
  const area = document.createElement('textarea')
  area.value = text
  area.setAttribute('readonly', '')
  area.style.position = 'fixed'
  area.style.top = '-1000px'
  document.body.appendChild(area)
  try {
    area.select()
    document.execCommand('copy')
  } finally {
    area.remove()
  }
}

async function copyCode(block: Extract<MarkdownBlock, { kind: 'code' }>, index: number): Promise<void> {
  try {
    await writeClipboard(block.code)
    copiedIndex.value = index
    if (feedbackTimer) clearTimeout(feedbackTimer)
    feedbackTimer = setTimeout(() => {
      copiedIndex.value = null
    }, 1600)
  } catch {
    // Ignore clipboard rejection.
  }
}

onBeforeUnmount(() => {
  if (feedbackTimer) clearTimeout(feedbackTimer)
})
</script>

<template>
  <div class="markdown-body" data-testid="markdown-render">
    <template v-for="(block, index) in blocks" :key="index">
      <MermaidBlock
        v-if="block.kind === 'mermaid'"
        :code="block.code"
        :locale="locale"
      />

      <div
        v-else-if="block.kind === 'math'"
        class="markdown-math-block"
        data-testid="markdown-math-block"
        v-html="block.html"
      />

      <UiIslandCard
        v-else-if="block.kind === 'code'"
        class="markdown-island markdown-code"
        :class="{ 'is-collapsed': isCodeCollapsible(block.code) && !isCodeExpanded(index) }"
        padding="none"
        data-testid="markdown-code-block"
      >
        <div class="markdown-code-header">
          <span class="markdown-code-lang">
            {{ block.language && !UNLABELLED_CODE_LANGUAGES.has(block.language) ? block.language : (isZh ? '代码' : 'code') }}
          </span>
          <div class="markdown-code-actions">
            <button
              v-if="isCodeCollapsible(block.code)"
              type="button"
              class="markdown-copy"
              :aria-expanded="isCodeExpanded(index)"
              data-testid="markdown-code-toggle"
              @click.stop="toggleCodeExpand(index)"
            >
              <ChevronUp v-if="isCodeExpanded(index)" :size="12" aria-hidden="true" />
              <ChevronDown v-else :size="12" aria-hidden="true" />
              <span>
                {{
                  isCodeExpanded(index)
                    ? (isZh ? '收起' : 'Collapse')
                    : (isZh ? `展开 (${lineCountOf(block.code)} 行)` : `Expand (${lineCountOf(block.code)} lines)`)
                }}
              </span>
            </button>
            <button
              type="button"
              class="markdown-copy"
              :class="{ 'is-copied': copiedIndex === index }"
              :aria-label="copiedIndex === index ? copiedLabel : copyLabel"
              :title="copiedIndex === index ? copiedLabel : copyLabel"
              data-testid="markdown-code-copy"
              @click.stop="copyCode(block, index)"
            >
              <Check v-if="copiedIndex === index" :size="12" aria-hidden="true" />
              <Copy v-else :size="12" aria-hidden="true" />
              <span>{{ copiedIndex === index ? copiedLabel : copyLabel }}</span>
            </button>
          </div>
        </div>
        <div
          class="markdown-island-content markdown-code-scroll"
          :class="{ 'is-clamped': isCodeCollapsible(block.code) && !isCodeExpanded(index) }"
          v-html="block.html"
        />
      </UiIslandCard>

      <UiIslandCard
        v-else-if="block.kind === 'callout'"
        class="markdown-island markdown-callout"
        :class="`is-${block.callout}`"
        padding="none"
      >
        <div class="markdown-callout-head">
          <component :is="CALLOUT_ICONS[block.callout]" :size="14" aria-hidden="true" />
          <span class="markdown-callout-title">{{ calloutDisplayTitle(block.callout, block.title) }}</span>
        </div>
        <div v-if="block.html" class="markdown-island-content markdown-callout-body" v-html="block.html" />
      </UiIslandCard>

      <UiIslandCard v-else-if="block.kind === 'table'" class="markdown-island markdown-table-card" padding="none">
        <div class="markdown-island-content" v-html="block.html" />
      </UiIslandCard>

      <div v-else-if="block.kind === 'quote'" class="markdown-quote" v-html="block.html" />

      <div v-else class="markdown-prose" v-html="block.html" />
    </template>
  </div>
</template>

<style scoped>
.markdown-body {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  font-size: 13px;
  line-height: 1.55;
  color: inherit;
  overflow-wrap: anywhere;
}

.markdown-body :deep(.md-search-hit) {
  padding: 0 2px;
  border-radius: 3px;
  background: color-mix(in srgb, var(--accent-warning, #d29922) 34%, transparent);
  color: inherit;
}

.markdown-prose :deep(p) {
  margin: 0;
}

.markdown-prose :deep(h1),
.markdown-prose :deep(h2),
.markdown-prose :deep(h3),
.markdown-prose :deep(h4),
.markdown-prose :deep(h5),
.markdown-prose :deep(h6) {
  margin: 4px 0 2px;
  font-weight: 600;
  line-height: 1.35;
}

.markdown-prose :deep(h1) { font-size: 1.2em; }
.markdown-prose :deep(h2) { font-size: 1.12em; }
.markdown-prose :deep(h3) { font-size: 1.05em; }

.markdown-prose :deep(ul),
.markdown-prose :deep(ol) {
  margin: 2px 0;
  padding-left: 18px;
}

.markdown-prose :deep(ul) {
  list-style: disc;
}

.markdown-prose :deep(ol) {
  list-style: decimal;
}

.markdown-prose :deep(li) {
  margin: 2px 0;
}

.markdown-prose :deep(li.md-task-item) {
  list-style: none;
  margin-left: -16px;
  display: flex;
  align-items: baseline;
  gap: 6px;
}

.markdown-prose :deep(hr) {
  border: 0;
  border-top: 1px solid var(--border-muted);
  margin: 6px 0;
}

.markdown-prose :deep(a),
.markdown-quote :deep(a),
.markdown-island-content :deep(a) {
  color: var(--text-link, var(--accent-primary));
  text-decoration: underline;
  text-underline-offset: 2px;
}

.markdown-body :deep(.md-inline-code) {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 0.9em;
  padding: 1px 5px;
  border-radius: 5px;
  background: color-mix(in srgb, var(--surface-hover, rgba(128, 128, 128, 0.16)) 85%, transparent);
  border: 1px solid color-mix(in srgb, var(--border-muted) 70%, transparent);
}

.markdown-quote :deep(blockquote) {
  margin: 0;
  padding: 5px 10px;
  border-left: 3px solid var(--accent-primary);
  border-radius: 0 6px 6px 0;
  background: color-mix(in srgb, var(--surface-raised) 65%, transparent);
  color: var(--text-secondary);
}

.markdown-quote :deep(p) {
  margin: 0;
}

.markdown-island {
  overflow: hidden;
  border: 1px solid var(--border-card, var(--border-muted));
  border-radius: var(--radius-card, 10px);
  background: var(--surface-section);
  color: var(--text-primary);
}

.markdown-code {
  box-shadow: var(--shadow-subtle, 0 1px 4px rgba(24, 24, 27, 0.04));
}

.markdown-code-header {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 5px 10px;
  border-bottom: 1px solid var(--border-muted);
  background: color-mix(in srgb, var(--surface-raised) 78%, transparent);
  font-size: 11px;
  color: var(--text-muted);
}

.markdown-code-lang {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  text-transform: lowercase;
  font-weight: 500;
  white-space: nowrap;
}

.markdown-code-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.markdown-code-scroll.is-clamped {
  max-height: 360px;
  overflow: hidden;
  mask-image: linear-gradient(to bottom, #000 76%, transparent 100%);
  -webkit-mask-image: linear-gradient(to bottom, #000 76%, transparent 100%);
}

.markdown-math-block {
  overflow-x: auto;
  padding: 6px 8px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--surface-raised) 50%, transparent);
}

.markdown-body :deep(.md-inline-math) {
  display: inline-block;
  vertical-align: baseline;
}

.markdown-copy {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border: 1px solid transparent;
  border-radius: 5px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    transform var(--duration-tap, 120ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.markdown-copy svg {
  flex-shrink: 0;
}

.markdown-copy:hover {
  background: var(--surface-hover);
  border-color: var(--border-card, var(--border-muted));
  color: var(--text-primary);
}

.markdown-copy:active {
  transform: scale(0.97);
}

.markdown-copy.is-copied {
  color: var(--accent-success, #1a7f37);
  border-color: color-mix(in srgb, var(--accent-success, #1a7f37) 30%, transparent);
  background: color-mix(in srgb, var(--accent-success, #1a7f37) 10%, transparent);
}

.markdown-island-content :deep(.md-pre) {
  margin: 0;
  padding: 10px 12px;
  overflow-x: auto;
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 12px;
  line-height: 1.5;
  tab-size: 2;
}

.markdown-island-content :deep(.tok-comment),
.markdown-island-content :deep(.hljs-comment),
.markdown-island-content :deep(.hljs-quote) {
  color: var(--text-muted);
  font-style: italic;
}

.markdown-island-content :deep(.tok-keyword),
.markdown-island-content :deep(.hljs-keyword),
.markdown-island-content :deep(.hljs-selector-tag),
.markdown-island-content :deep(.hljs-built_in) {
  color: #6d28d9;
  font-weight: 500;
}

.markdown-island-content :deep(.tok-string),
.markdown-island-content :deep(.hljs-string),
.markdown-island-content :deep(.hljs-attr),
.markdown-island-content :deep(.hljs-addition) {
  color: #047857;
}

.markdown-island-content :deep(.tok-number),
.markdown-island-content :deep(.hljs-number),
.markdown-island-content :deep(.hljs-literal) {
  color: #b45309;
}

.markdown-island-content :deep(.hljs-deletion) {
  color: #b91c1c;
}

.markdown-island-content :deep(.hljs-title),
.markdown-island-content :deep(.hljs-section) {
  color: #1d4ed8;
  font-weight: 500;
}

:global(:root[data-theme='dark']) .markdown-island-content :deep(.tok-keyword),
:global(.dark) .markdown-island-content :deep(.tok-keyword),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-keyword),
:global(.dark) .markdown-island-content :deep(.hljs-keyword),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-selector-tag),
:global(.dark) .markdown-island-content :deep(.hljs-selector-tag),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-built_in),
:global(.dark) .markdown-island-content :deep(.hljs-built_in) {
  color: #a78bfa;
}

:global(:root[data-theme='dark']) .markdown-island-content :deep(.tok-string),
:global(.dark) .markdown-island-content :deep(.tok-string),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-string),
:global(.dark) .markdown-island-content :deep(.hljs-string),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-attr),
:global(.dark) .markdown-island-content :deep(.hljs-attr),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-addition),
:global(.dark) .markdown-island-content :deep(.hljs-addition) {
  color: #34d399;
}

:global(:root[data-theme='dark']) .markdown-island-content :deep(.tok-number),
:global(.dark) .markdown-island-content :deep(.tok-number),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-number),
:global(.dark) .markdown-island-content :deep(.hljs-number),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-literal),
:global(.dark) .markdown-island-content :deep(.hljs-literal) {
  color: #fbbf24;
}

:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-deletion),
:global(.dark) .markdown-island-content :deep(.hljs-deletion) {
  color: #f87171;
}

:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-title),
:global(.dark) .markdown-island-content :deep(.hljs-title),
:global(:root[data-theme='dark']) .markdown-island-content :deep(.hljs-section),
:global(.dark) .markdown-island-content :deep(.hljs-section) {
  color: #60a5fa;
}

.markdown-island-content :deep(.markdown-table-scroll) {
  overflow-x: auto;
}

.markdown-island-content :deep(table) {
  width: 100%;
  border-collapse: collapse;
  font-size: 12px;
}

.markdown-island-content :deep(th),
.markdown-island-content :deep(td) {
  padding: 6px 10px;
  border-bottom: 1px solid var(--border-muted);
  white-space: nowrap;
}

.markdown-island-content :deep(th) {
  font-weight: 600;
  color: var(--text-secondary);
  background: color-mix(in srgb, var(--surface-raised) 60%, transparent);
}

.markdown-island-content :deep(tr:last-child td) {
  border-bottom: 0;
}

.markdown-callout-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  font-size: 12px;
  font-weight: 600;
  border-bottom: 1px solid var(--border-muted);
}

.markdown-callout-head svg {
  flex-shrink: 0;
}

.markdown-callout.is-note .markdown-callout-head { color: var(--accent-info, #4a9eff); }
.markdown-callout.is-tip .markdown-callout-head { color: var(--accent-success, #1a7f37); }
.markdown-callout.is-important .markdown-callout-head { color: var(--accent-recovery, #7a4fd0); }
.markdown-callout.is-warning .markdown-callout-head { color: var(--accent-warning, #9a6700); }
.markdown-callout.is-caution .markdown-callout-head { color: var(--accent-danger, #cf222e); }

.markdown-callout-body {
  padding: 8px 10px;
  font-size: 12.5px;
}

.markdown-callout-body :deep(p) {
  margin: 0;
}

@media (prefers-reduced-motion: reduce) {
  .markdown-copy {
    transition: none;
  }

  .markdown-copy:active {
    transform: none;
  }
}

:global(:root[data-reduced-motion='true']) .markdown-copy {
  transition: none;
}
</style>
