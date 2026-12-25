<script setup lang="ts">
/**
 * Plain-text Inline Diff Approval Card (`@denv/chat-kit`, Phase 2 Pillar 5.2).
 *
 * Security invariants:
 * - Renders ALL untrusted `filePath`, `summary`, and `unifiedDiff` lines strictly as
 *   plain text via Vue interpolation (`{{ ... }}`) — NEVER `v-html`.
 * - Displays risk badge, SHA-256 baseline fingerprint, expiration state, and approver lock
 *   once decided to prevent accidental double-clicks.
 */
import { computed } from 'vue'
import {
  Check,
  FileDiff,
  LoaderCircle,
  Lock,
  ShieldAlert,
  X,
} from '@lucide/vue'

export interface InlineDiffApproval {
  approvalId: string
  filePath: string
  unifiedDiff: string
  riskLevel?: 'low' | 'medium' | 'high' | 'critical'
  summary?: string | null
  baseSha256?: string | null
  diffSha256?: string | null
  expiresAt?: number | null
  decision: 'pending' | 'approved' | 'rejected' | 'expired'
  decidedBy?: string | null
  decidedByName?: string | null
  decidedAt?: number | null
  applyStatus?: 'applied' | 'hash_mismatch' | 'expired' | 'rejected' | 'error' | null
  applyError?: string | null
}

interface ParsedDiffLine {
  index: number
  kind: 'header' | 'hunk' | 'add' | 'del' | 'ctx'
  text: string
}

const MAX_DISPLAY_LINES = 400

const props = withDefaults(defineProps<{
  approval: InlineDiffApproval
  canDecide?: boolean
  submitting?: boolean
  locale?: string
}>(), {
  canDecide: true,
  submitting: false,
  locale: 'zh-CN',
})

const emit = defineEmits<{
  approve: [approvalId: string]
  reject: [approvalId: string]
}>()

const isZh = computed(() => props.locale.startsWith('zh'))

const isExpired = computed(() => {
  if (props.approval.decision === 'expired') return true
  if (props.approval.decision !== 'pending') return false
  if (typeof props.approval.expiresAt === 'number' && props.approval.expiresAt > 0) {
    return Date.now() >= props.approval.expiresAt
  }
  return false
})

const effectiveDecision = computed<'pending' | 'approved' | 'rejected' | 'expired'>(() =>
  isExpired.value && props.approval.decision === 'pending' ? 'expired' : props.approval.decision,
)

const isLocked = computed(() => effectiveDecision.value !== 'pending')

const riskBadgeLabel = computed(() => {
  const level = props.approval.riskLevel
  if (!level) return ''
  if (isZh.value) {
    if (level === 'critical') return '极高风险'
    if (level === 'high') return '高风险'
    if (level === 'low') return '低风险'
    return '中风险'
  }
  return `${level.toUpperCase()} RISK`
})

const filePathTitle = computed(() =>
  props.approval.baseSha256
    ? `${props.approval.filePath} (sha256:${props.approval.baseSha256.slice(0, 8)})`
    : props.approval.filePath,
)

const applyStatusLabel = computed(() => {
  const st = props.approval.applyStatus
  if (!st) return ''
  if (isZh.value) {
    switch (st) {
      case 'applied': return '已应用'
      case 'hash_mismatch': return '文件已变更'
      case 'expired': return '已过期'
      case 'rejected': return '已拒绝'
      case 'error': return '应用失败'
    }
  }
  return st.replace(/_/g, ' ')
})

const diffStats = computed(() => {
  const rawLines = (props.approval.unifiedDiff ?? '').replace(/\r\n?/g, '\n').split('\n')
  const truncated = rawLines.length > MAX_DISPLAY_LINES
  const slice = truncated ? rawLines.slice(0, MAX_DISPLAY_LINES) : rawLines
  let added = 0
  let removed = 0
  const lines: ParsedDiffLine[] = slice.map((text, index) => {
    let kind: ParsedDiffLine['kind'] = 'ctx'
    if (text.startsWith('+++') || text.startsWith('---') || text.startsWith('diff ')) {
      kind = 'header'
    } else if (text.startsWith('@@')) {
      kind = 'hunk'
    } else if (text.startsWith('+')) {
      kind = 'add'
      added += 1
    } else if (text.startsWith('-')) {
      kind = 'del'
      removed += 1
    }
    return { index, kind, text }
  })
  return { lines, added, removed, truncated, totalLines: rawLines.length }
})

const lockedSummary = computed(() => {
  const actor = props.approval.decidedByName || props.approval.decidedBy || ''
  if (effectiveDecision.value === 'approved') {
    return isZh.value
      ? (actor ? `已由 ${actor} 批准` : '已批准')
      : (actor ? `Approved by ${actor}` : 'Approved')
  }
  if (effectiveDecision.value === 'rejected') {
    return isZh.value
      ? (actor ? `已由 ${actor} 拒绝` : '已拒绝')
      : (actor ? `Rejected by ${actor}` : 'Rejected')
  }
  return isZh.value ? '审批已过期' : 'Approval expired'
})
</script>

<template>
  <section
    class="denv-diff-approval-card"
    :class="[`is-${effectiveDecision}`, approval.riskLevel ? `risk-${approval.riskLevel}` : '']"
    data-testid="inline-diff-approval-card"
  >
    <header class="diff-card-header">
      <div class="diff-file-group">
        <FileDiff :size="14" class="diff-file-icon" aria-hidden="true" />
        <code class="diff-file-path" :title="filePathTitle" data-testid="diff-file-path">
          {{ approval.filePath }}
        </code>
      </div>

      <div class="diff-badges">
        <span class="diff-stat-add">+{{ diffStats.added }}</span>
        <span class="diff-stat-del">-{{ diffStats.removed }}</span>
        <span
          v-if="approval.riskLevel"
          class="diff-risk-badge"
          :class="`is-${approval.riskLevel}`"
          data-testid="diff-risk-badge"
        >
          <ShieldAlert :size="11" aria-hidden="true" />
          <span>{{ riskBadgeLabel }}</span>
        </span>
      </div>
    </header>

    <p v-if="approval.summary" class="diff-summary" data-testid="diff-summary">
      {{ approval.summary }}
    </p>

    <div class="diff-viewer" role="region" :aria-label="approval.filePath" data-testid="diff-lines">
      <div
        v-for="line in diffStats.lines"
        :key="line.index"
        class="diff-line"
        :class="`is-${line.kind}`"
      >{{ line.text }}</div>
      <div v-if="diffStats.truncated" class="diff-truncated-note">
        {{
          isZh
            ? `已截断显示前 ${MAX_DISPLAY_LINES} / ${diffStats.totalLines} 行`
            : `Truncated to first ${MAX_DISPLAY_LINES} of ${diffStats.totalLines} lines`
        }}
      </div>
    </div>

    <footer class="diff-card-footer">
      <div v-if="isLocked" class="diff-lock-status" :class="`is-${effectiveDecision}`" data-testid="diff-lock-status">
        <Lock :size="12" aria-hidden="true" />
        <span>{{ lockedSummary }}</span>
        <span v-if="applyStatusLabel" class="diff-apply-tag">
          {{ applyStatusLabel }}
        </span>
      </div>

      <div v-else-if="canDecide" class="diff-actions">
        <button
          type="button"
          class="diff-btn is-reject"
          :disabled="submitting"
          data-testid="diff-reject-btn"
          @click.stop="emit('reject', approval.approvalId)"
        >
          <X :size="13" aria-hidden="true" />
          <span>{{ isZh ? '拒绝' : 'Reject' }}</span>
        </button>

        <button
          type="button"
          class="diff-btn is-approve"
          :disabled="submitting"
          data-testid="diff-approve-btn"
          @click.stop="emit('approve', approval.approvalId)"
        >
          <LoaderCircle v-if="submitting" :size="13" class="is-spin" aria-hidden="true" />
          <Check v-else :size="13" aria-hidden="true" />
          <span>{{ submitting ? (isZh ? '提交中…' : 'Applying...') : (isZh ? '批准修改' : 'Approve') }}</span>
        </button>
      </div>
    </footer>

    <p v-if="approval.applyError" class="diff-apply-error" role="alert">
      {{ approval.applyError }}
    </p>
  </section>
</template>

<style scoped>
.denv-diff-approval-card {
  display: flex;
  flex-direction: column;
  width: min(100%, 600px);
  border-radius: 10px;
  border: 1px solid var(--border-card, var(--border-muted, #d4d4d8));
  background: var(--surface-section, #f4f4f5);
  color: var(--text-primary, #18181b);
  overflow: hidden;
  box-sizing: border-box;
}

.diff-card-header {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border-bottom: 1px solid var(--border-muted, #e4e4e7);
  background: color-mix(in srgb, var(--surface-raised, #fafafa) 82%, transparent);
  min-width: 0;
}

.diff-file-group {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1 1 auto;
}

.diff-file-icon {
  color: var(--text-secondary);
  flex-shrink: 0;
}

.diff-file-path {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  min-width: 0;
}

.diff-badges {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.diff-stat-add,
.diff-stat-del {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 11px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.diff-stat-add {
  color: var(--accent-success, #16a34a);
}

.diff-stat-del {
  color: var(--accent-danger, #dc2626);
}

.diff-risk-badge {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  height: 20px;
  padding: 0 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #fafafa);
  color: var(--text-secondary);
  font-size: 10.5px;
  font-weight: 600;
  white-space: nowrap;
  flex-shrink: 0;
}

.diff-risk-badge svg {
  flex-shrink: 0;
}

.diff-risk-badge.is-high,
.diff-risk-badge.is-critical {
  border-color: color-mix(in srgb, var(--accent-danger, #dc2626) 40%, transparent);
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 10%, transparent);
  color: var(--accent-danger, #dc2626);
}

.diff-risk-badge.is-medium {
  border-color: color-mix(in srgb, var(--accent-warning, #b45309) 35%, transparent);
  background: color-mix(in srgb, var(--accent-warning, #b45309) 10%, transparent);
  color: var(--accent-warning, #b45309);
}

.diff-summary {
  margin: 0;
  padding: 6px 10px;
  font-size: 12px;
  color: var(--text-secondary);
  border-bottom: 1px solid var(--border-muted, #e4e4e7);
}

.diff-viewer {
  max-height: 280px;
  overflow: auto;
  padding: 6px 0;
  background: var(--surface-raised, #fafafa);
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 11.5px;
  line-height: 1.5;
}

.diff-line {
  padding: 0 10px;
  white-space: pre;
  color: var(--text-primary);
}

.diff-line.is-header {
  color: var(--text-muted);
  font-weight: 600;
}

.diff-line.is-hunk {
  color: var(--text-secondary);
  background: color-mix(in srgb, var(--surface-hover, #e4e4e7) 65%, transparent);
}

.diff-line.is-add {
  background: color-mix(in srgb, var(--accent-success, #1a7f37) 12%, transparent);
  color: var(--text-approve, #1a7f37);
}

.diff-line.is-del {
  background: color-mix(in srgb, var(--accent-danger, #cf222e) 11%, transparent);
  color: var(--text-reject, #8f2525);
}

.diff-truncated-note {
  padding: 6px 10px 2px;
  font-size: 11px;
  color: var(--text-muted);
  font-style: italic;
}

.diff-card-footer {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border-top: 1px solid var(--border-muted, #e4e4e7);
  background: color-mix(in srgb, var(--surface-section) 88%, transparent);
}

.diff-hash-pill {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 10.5px;
  color: var(--text-muted);
  white-space: nowrap;
}

.diff-lock-status {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  margin-left: auto;
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
}

.diff-lock-status svg {
  flex-shrink: 0;
}

.diff-lock-status.is-approved {
  color: var(--accent-success, #16a34a);
}

.diff-lock-status.is-rejected,
.diff-lock-status.is-expired {
  color: var(--accent-danger, #dc2626);
}

.diff-apply-tag {
  font-family: var(--font-mono, 'JetBrains Mono Variable', ui-monospace, monospace);
  font-size: 10.5px;
  padding: 1px 6px;
  border-radius: 999px;
  background: color-mix(in srgb, currentColor 12%, transparent);
  opacity: 0.92;
}

.diff-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  margin-left: auto;
}

.diff-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 26px;
  padding: 0 10px;
  border-radius: 7px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #fafafa);
  color: var(--text-primary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  white-space: nowrap;
  flex-shrink: 0;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.diff-btn svg {
  flex-shrink: 0;
}

.diff-btn.is-reject:hover:not(:disabled) {
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 10%, var(--surface-raised));
  color: var(--accent-danger, #dc2626);
}

.diff-btn.is-approve {
  border-color: transparent;
  background: var(--bg-primary-button, var(--accent-primary, #18181b));
  color: var(--text-on-primary, #ffffff);
}

.diff-btn.is-approve:hover:not(:disabled) {
  background: var(--bg-primary-button-hover, #27272a);
}

.diff-btn:disabled {
  opacity: 0.5;
  cursor: wait;
}

.diff-apply-error {
  margin: 0;
  padding: 6px 10px;
  font-size: 11.5px;
  color: var(--accent-danger, #dc2626);
  border-top: 1px solid color-mix(in srgb, var(--accent-danger, #dc2626) 24%, transparent);
  background: color-mix(in srgb, var(--accent-danger, #dc2626) 8%, transparent);
}

.is-spin {
  animation: denv-diff-spin 0.8s linear infinite;
}

@keyframes denv-diff-spin {
  to { transform: rotate(360deg); }
}

@media (prefers-reduced-motion: reduce) {
  .diff-btn,
  .is-spin {
    animation: none;
    transition: none;
  }
}

:global(:root[data-reduced-motion='true']) .diff-btn,
:global(:root[data-reduced-motion='true']) .is-spin {
  animation: none;
  transition: none;
}
</style>
