<script setup lang="ts">
/**
 * Plain-text Agent Tool Call Trace Card (`@denv/chat-kit`, Phase 2 Pillar 5.2).
 *
 * Security invariant:
 * - Renders ALL untrusted `toolName`, `argsPreview`, and `outputPreview` strictly via
 *   plain-text Vue interpolation (`{{ ... }}`) — NEVER `v-html`.
 * - Collapsible timeline with live running pulse and「停止生成」(`cancel`) button.
 */
import { computed, ref, watch } from 'vue'
import {
  Check,
  ChevronDown,
  ChevronRight,
  LoaderCircle,
  Square,
  Terminal,
  X,
} from '@lucide/vue'

export interface AgentToolTraceStep {
  id: string
  toolName: string
  status: 'running' | 'completed' | 'ok' | 'failed' | 'error' | 'cancelled'
  argsPreview?: string | null
  outputPreview?: string | null
  startedAt?: number | null
  endedAt?: number | null
  durationMs?: number | null
}

const props = withDefaults(defineProps<{
  steps: readonly AgentToolTraceStep[]
  running?: boolean
  cancellable?: boolean
  cancelling?: boolean
  dispatchId?: string | null
  title?: string
  defaultExpanded?: boolean
  locale?: string
}>(), {
  running: false,
  cancellable: true,
  cancelling: false,
  dispatchId: null,
  title: undefined,
  defaultExpanded: false,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  cancel: [dispatchId: string]
}>()

const expanded = ref(props.defaultExpanded || props.running)
const isZh = computed(() => props.locale.startsWith('zh'))

const hasRunningStep = computed(() =>
  props.running || props.steps.some((s) => s.status === 'running'),
)

const resolvedTitle = computed(() => {
  if (props.title?.trim()) return props.title.trim()
  const count = props.steps.length
  if (hasRunningStep.value) {
    return isZh.value ? `正在执行工具 (${count})` : `Running tools (${count})`
  }
  return isZh.value ? `工具执行 (${count})` : `Tools run (${count})`
})

function normalizeStatus(status: AgentToolTraceStep['status']): 'running' | 'completed' | 'failed' | 'cancelled' {
  if (status === 'ok' || status === 'completed') return 'completed'
  if (status === 'error' || status === 'failed') return 'failed'
  if (status === 'cancelled') return 'cancelled'
  return 'running'
}

function formatStepDuration(step: AgentToolTraceStep): string {
  const ms = typeof step.durationMs === 'number' && Number.isFinite(step.durationMs)
    ? step.durationMs
    : (step.startedAt && step.endedAt && step.endedAt >= step.startedAt
        ? step.endedAt - step.startedAt
        : null)
  if (ms === null || ms < 0) return ''
  if (ms < 1000) return `${Math.round(ms)}ms`
  return `${(ms / 1000).toFixed(1)}s`
}

function truncatePreview(text: string | null | undefined, maxLen = 1200): string {
  if (!text) return ''
  if (text.length <= maxLen) return text
  return `${text.slice(0, maxLen)}…`
}

function onCancelClick(): void {
  if (props.cancelling) return
  emit('cancel', props.dispatchId ?? '')
}

watch(
  () => props.running,
  (isRunning) => {
    if (isRunning) expanded.value = true
  },
)
</script>

<template>
  <section
    class="denv-tool-trace-card"
    :class="{ 'is-running': hasRunningStep }"
    data-testid="agent-tool-trace-card"
  >
    <header class="tool-trace-header">
      <button
        type="button"
        class="tool-trace-toggle"
        :aria-expanded="expanded"
        data-testid="tool-trace-toggle"
        @click.stop="expanded = !expanded"
      >
        <ChevronDown v-if="expanded" :size="13" aria-hidden="true" />
        <ChevronRight v-else :size="13" aria-hidden="true" />
        <LoaderCircle v-if="hasRunningStep" :size="13" class="is-spin" aria-hidden="true" />
        <Terminal v-else :size="13" aria-hidden="true" />
        <span class="tool-trace-title">{{ resolvedTitle }}</span>
      </button>

      <button
        v-if="hasRunningStep && cancellable"
        type="button"
        class="tool-cancel-btn"
        :disabled="cancelling"
        data-testid="tool-trace-cancel"
        @click.stop="onCancelClick"
      >
        <LoaderCircle v-if="cancelling" :size="12" class="is-spin" aria-hidden="true" />
        <Square v-else :size="11" aria-hidden="true" />
        <span>{{ cancelling ? (isZh ? '停止中…' : 'Stopping...') : (isZh ? '停止生成' : 'Stop generating') }}</span>
      </button>
    </header>

    <ol v-if="expanded && steps.length > 0" class="tool-trace-list" data-testid="tool-trace-list">
      <li
        v-for="step in steps"
        :key="step.id"
        class="tool-trace-step"
        :class="`is-${normalizeStatus(step.status)}`"
        :data-testid="`tool-step-${step.id}`"
      >
        <div class="tool-step-head">
          <span class="tool-step-icon" aria-hidden="true">
            <LoaderCircle v-if="normalizeStatus(step.status) === 'running'" :size="12" class="is-spin" />
            <Check v-else-if="normalizeStatus(step.status) === 'completed'" :size="12" />
            <X v-else-if="normalizeStatus(step.status) === 'failed'" :size="12" />
            <Square v-else :size="10" />
          </span>

          <code class="tool-step-name">{{ step.toolName }}</code>

          <span v-if="formatStepDuration(step)" class="tool-step-duration">
            {{ formatStepDuration(step) }}
          </span>
        </div>

        <pre
          v-if="step.argsPreview"
          class="tool-step-pre is-args"
          data-testid="tool-step-args"
        >{{ truncatePreview(step.argsPreview) }}</pre>

        <pre
          v-if="step.outputPreview"
          class="tool-step-pre is-output"
          data-testid="tool-step-output"
        >{{ truncatePreview(step.outputPreview) }}</pre>
      </li>
    </ol>
  </section>
</template>

<style scoped>
.denv-tool-trace-card {
  display: flex;
  flex-direction: column;
  width: min(100%, 560px);
  border-radius: 10px;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  background: var(--surface-section, #f4f4f5);
  color: var(--text-primary, #18181b);
  overflow: hidden;
  box-sizing: border-box;
}

.tool-trace-header {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 9px;
  background: color-mix(in srgb, var(--surface-raised, #fafafa) 82%, transparent);
}

.tool-trace-toggle {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  flex: 1 1 auto;
  min-width: 0;
  padding: 2px 4px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12px;
  font-weight: 600;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
}

.tool-trace-toggle svg {
  flex-shrink: 0;
  color: var(--text-secondary);
}

.tool-trace-title {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.tool-cancel-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #ffffff);
  color: var(--accent-danger, #dc2626);
  font: inherit;
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.tool-cancel-btn svg {
  flex-shrink: 0;
}

.tool-cancel-btn:hover:not(:disabled) {
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 10%, var(--surface-raised));
}

.tool-cancel-btn:disabled {
  opacity: 0.55;
  cursor: wait;
}

.tool-trace-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 0;
  padding: 8px 10px;
  list-style: none;
  border-top: 1px solid var(--border-muted, #e4e4e7);
}

.tool-trace-step {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding-left: 8px;
  border-left: 2px solid var(--border-card, #d4d4d8);
}

.tool-trace-step.is-completed {
  border-left-color: var(--accent-success, #16a34a);
}

.tool-trace-step.is-failed {
  border-left-color: var(--accent-danger, #dc2626);
}

.tool-trace-step.is-running {
  border-left-color: var(--accent-primary, #18181b);
}

.tool-step-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.tool-step-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  color: var(--text-secondary);
  flex-shrink: 0;
}

.tool-trace-step.is-completed .tool-step-icon {
  color: var(--accent-success, #16a34a);
}

.tool-trace-step.is-failed .tool-step-icon {
  color: var(--accent-danger, #dc2626);
}

.tool-step-name {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}

.tool-step-duration {
  margin-left: auto;
  font-size: 10.5px;
  font-variant-numeric: tabular-nums;
  color: var(--text-muted);
  white-space: nowrap;
  flex-shrink: 0;
}

.tool-step-pre {
  margin: 0;
  padding: 5px 8px;
  border-radius: 6px;
  border: 1px solid var(--border-muted, #e4e4e7);
  background: var(--surface-raised, #fafafa);
  color: var(--text-secondary);
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 11px;
  line-height: 1.45;
  white-space: pre-wrap;
  word-break: break-word;
  max-height: 140px;
  overflow: auto;
}

.is-spin {
  animation: denv-tool-spin 0.8s linear infinite;
}

@keyframes denv-tool-spin {
  to { transform: rotate(360deg); }
}

@media (prefers-reduced-motion: reduce) {
  .tool-cancel-btn,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .tool-cancel-btn,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
