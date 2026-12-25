<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Briefcase, Check, ExternalLink, NotebookPen, RotateCcw, UserPlus, X } from '@lucide/vue'
import type {
  ApprovalDecisionValue,
  ApprovalScopeValue,
  MessageDto,
} from '@denv/ui-core/generated/contracts.gen'
import {
  AgentToolTraceCard,
  InlineDiffApprovalCard,
  LinkPreviewCard,
  type AgentToolTraceStep,
  type DenvLinkPreview,
  type InlineDiffApproval,
} from '@denv/chat-kit'
import { UiButton, UiSelectField } from '@denv/tinadec-ui/ui'
import { approvalStates, decideApproval, newIdempotencyKey } from '../lib/exec'
import { loadToday } from '../lib/home'
import {
  formatApprovalDecisionLabel,
  formatCardKindLabel,
  formatRecruitmentStatusLabel,
  formatRiskLevelLabel,
  formatWorkStatusLabel,
} from '../lib/labels'
import { decideDiffApproval, decideRecruitmentEvent, diffApprovalCards, expiredDiffApprovalIds } from '../lib/officeBridge'
import { usePrefs } from '../lib/prefs'
import { resolveMediaAssetUrl } from '../lib/realApi'
import { useWorkspaceStore } from '../stores/workspace'

const props = defineProps<{ message: MessageDto }>()

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const { prefs } = usePrefs()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const payload = computed(() => (props.message.payload_json ?? {}) as Record<string, unknown>)

function text(key: string): string | null {
  const value = payload.value[key]
  return typeof value === 'string' && value !== '' ? value : null
}

const isWorkSessionCard = computed(() => {
  const kind = String(props.message.kind)
  return (
    kind === 'work_session_card' ||
    kind === 'work_session' ||
    payload.value.card_type === 'work_session' ||
    Boolean(text('session_id') && text('session_url'))
  )
})

const isRecruitmentCard = computed(() => {
  const kind = String(props.message.kind)
  return (
    kind === 'recruitment_card' ||
    kind === 'companion_recruitment' ||
    payload.value.card_type === 'recruitment' ||
    Boolean(text('event_id') && (text('target_name') || text('target_companion_id')))
  )
})

interface MeetingNoteCardPayload {
  title?: string
  summary?: string
  generator_tier?: string
  decisions?: string[]
  action_items?: Array<{ title: string; assignee_name?: string; work_item_id?: string }>
}

const isAiMeetingNotesCard = computed(() => {
  return (
    payload.value.card_type === 'ai_meeting_notes' ||
    (typeof payload.value.meeting_note === 'object' && payload.value.meeting_note !== null)
  )
})

const meetingNoteData = computed<MeetingNoteCardPayload | null>(() => {
  const raw = payload.value.meeting_note
  if (!raw || typeof raw !== 'object') return null
  return raw as MeetingNoteCardPayload
})

const meetingLinkedWorkItems = computed<Array<{ id: string; title: string; status?: string }>>(() => {
  const raw = payload.value.work_items
  if (!Array.isArray(raw)) return []
  return raw
    .filter((item): item is Record<string, unknown> => typeof item === 'object' && item !== null && typeof (item as Record<string, unknown>).id === 'string')
    .map((item) => ({
      id: String(item.id),
      title: String(item.title || item.id),
      status: typeof item.status === 'string' ? item.status : undefined,
    }))
})

const persistedToolSteps = computed<AgentToolTraceStep[]>(() => {
  const raw = payload.value.tool_trace
  if (!Array.isArray(raw)) return []
  return raw
    .filter((item): item is Record<string, unknown> => typeof item === 'object' && item !== null)
    .map((item, idx) => {
      const st = String(item.status ?? 'completed').toLowerCase()
      const status: AgentToolTraceStep['status'] =
        st === 'running'
          ? 'running'
          : st === 'error' || st === 'failed'
            ? 'failed'
            : st === 'cancelled'
              ? 'cancelled'
              : 'completed'
      return {
        id: String(item.tool_call_id ?? item.id ?? `step_${idx}`),
        toolName: String(item.tool_name ?? item.toolName ?? 'tool'),
        status,
        argsPreview: typeof item.args_preview === 'string' ? item.args_preview : null,
        outputPreview: typeof item.output_preview === 'string' ? item.output_preview : null,
        durationMs: typeof item.duration_ms === 'number' ? item.duration_ms : null,
      }
    })
})

const persistedDiffApprovals = computed<Array<InlineDiffApproval & { spaceId?: string; nonce?: string | null }>>(() => {
  const raw = payload.value.diff_approvals
  const list = Array.isArray(raw) ? raw : payload.value.diff_approval ? [payload.value.diff_approval] : []
  return list
    .filter((item): item is Record<string, unknown> => typeof item === 'object' && item !== null && Boolean(item.approval_id || item.approvalId))
    .map((item) => {
      const approvalId = String(item.approval_id ?? item.approvalId)
      const live = diffApprovalCards.value.find((card) => card.approvalId === approvalId && card.conversationId === props.message.conversation_id)
      const rawDec = expiredDiffApprovalIds.value.has(approvalId) ? 'expired'
        : String(live && live.decision !== 'pending' ? live.decision : item.decision ?? 'pending').toLowerCase()
      const decision: InlineDiffApproval['decision'] =
        rawDec === 'approved' || rawDec === 'rejected' || rawDec === 'expired' ? rawDec : 'pending'
      return {
        approvalId,
        spaceId: typeof item.space_id === 'string' ? item.space_id : undefined,
        filePath: String(item.file_path ?? item.filePath ?? ''),
        unifiedDiff: String(item.unified_diff ?? item.unifiedDiff ?? ''),
        riskLevel:
          typeof item.risk_level === 'string'
            ? (item.risk_level as InlineDiffApproval['riskLevel'])
            : undefined,
        summary: typeof item.summary === 'string' ? item.summary : null,
        baseSha256: typeof item.base_sha256 === 'string' ? item.base_sha256 : null,
        diffSha256: typeof item.diff_sha256 === 'string' ? item.diff_sha256 : null,
        nonce: typeof item.nonce === 'string' ? item.nonce : null,
        expiresAt: typeof item.expires_at === 'number' ? item.expires_at : null,
        decision,
        decidedBy: typeof item.decided_by === 'string' ? item.decided_by : null,
        decidedAt: typeof item.decided_at === 'number' ? item.decided_at : null,
      }
    })
})

const persistedLinkPreview = computed<DenvLinkPreview | null>(() => {
  if (!prefs.value.linkPreviewEnabled) return null
  const raw = payload.value.link_preview
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  if (typeof r.url !== 'string' || !r.url.trim()) return null
  return {
    url: r.url,
    title: typeof r.title === 'string' ? r.title : null,
    description: typeof r.description === 'string' ? r.description : null,
    siteName: typeof r.site_name === 'string' ? r.site_name : null,
    imageUrl: typeof r.image_url === 'string' ? resolveMediaAssetUrl(r.image_url) : null,
    domain: typeof r.domain === 'string' ? r.domain : null,
  }
})

const diffSubmitting = ref<Record<string, boolean>>({})
const diffError = ref<Record<string, string>>({})

const scopeOptions = computed(() => [
  { value: 'once', label: t('card.scopeOnce') },
  { value: 'run', label: t('card.scopeRun') },
])

async function handlePersistedDiffDecision(
  card: InlineDiffApproval & { spaceId?: string; nonce?: string | null },
  action: 'approve' | 'reject',
): Promise<void> {
  if (diffSubmitting.value[card.approvalId]) return
  const spaceId = card.spaceId || workspace.activeBackendSpaceId || workspace.activeChannelId || ''
  if (!spaceId) return
  diffSubmitting.value = { ...diffSubmitting.value, [card.approvalId]: true }
  diffError.value = { ...diffError.value, [card.approvalId]: '' }
  try {
    await decideDiffApproval(spaceId, card.approvalId, {
      action,
      expected_base_sha256: card.baseSha256,
      expected_diff_sha256: card.diffSha256,
      nonce: card.nonce,
    })
    void loadToday(true)
  } catch (err: unknown) {
    if (err instanceof DOMException && err.name === 'AbortError') return
    diffError.value = {
      ...diffError.value,
      [card.approvalId]: err instanceof Error ? err.message : String(err),
    }
  } finally {
    diffSubmitting.value = { ...diffSubmitting.value, [card.approvalId]: false }
  }
}

const paramsSummary = computed(() => {
  const value = payload.value.params_summary
  if (typeof value !== 'object' || value === null) return []
  return Object.entries(value as Record<string, unknown>).map(([key, entry]) => ({
    key,
    value: typeof entry === 'string' ? entry : JSON.stringify(entry),
  }))
})

const canDecide = computed(() => {
  const eligible = payload.value.eligible_approver_ids
  return Boolean(text('approval_id') && text('execution_id') &&
    (!Array.isArray(eligible) || eligible.includes(workspace.selfUserId)))
})

const scope = ref<ApprovalScopeValue>('once')
const approvalState = computed(() => approvalStates.get(text('approval_id') ?? ''))
const pending = computed(() => approvalState.value === 'submitting')
const decided = computed(() => pending.value ? null : approvalState.value ?? null)
const approvalError = ref('')

const recruitmentStatus = ref<string>(text('status') ?? 'applied')
const recruitmentBusy = ref(false)
const recruitmentError = ref('')

async function decide(decision: ApprovalDecisionValue): Promise<void> {
  if (!canDecide.value || approvalState.value) return
  approvalError.value = ''
  try {
    await decideApproval({
      approval_id: text('approval_id') ?? '',
      execution_id: text('execution_id') ?? '',
      core_permission_req_id: text('core_permission_req_id') ?? '',
      decision,
      scope: scope.value,
      idempotency_key: newIdempotencyKey(),
    })
    void loadToday(true)
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') return
    approvalError.value = err instanceof Error ? err.message : String(err)
  }
}

async function handleRecruitmentAction(action: 'approve' | 'reject' | 'undo'): Promise<void> {
  const eventId = text('event_id')
  const nodeId = text('node_id') ?? ''
  if (!eventId || recruitmentBusy.value) return
  recruitmentBusy.value = true
  recruitmentError.value = ''
  try {
    const res = await decideRecruitmentEvent(eventId, {
      node_id: nodeId,
      companion_id: text('target_companion_id') ?? undefined,
      conversation_id: props.message.conversation_id,
      action,
    })
    recruitmentStatus.value =
      res.event?.status ?? (action === 'approve' ? 'approved' : action === 'reject' ? 'rejected' : 'undone')
  } catch (err: unknown) {
    recruitmentError.value = err instanceof Error ? err.message : String(err)
  } finally {
    recruitmentBusy.value = false
  }
}
</script>

<template>
  <section
    class="semantic-card"
    :data-testid="`msg-card-${props.message.kind}`"
    :data-kind="props.message.kind"
  >
    <header class="semantic-card-head">
      <NotebookPen v-if="isAiMeetingNotesCard" :size="13" aria-hidden="true" />
      <Briefcase v-else-if="isWorkSessionCard" :size="13" aria-hidden="true" />
      <UserPlus v-else-if="isRecruitmentCard" :size="13" aria-hidden="true" />
      <span class="semantic-card-kind">
        {{ isAiMeetingNotesCard ? copy('AI 会议纪要', 'AI Meeting Notes') : formatCardKindLabel(props.message.kind, isZh) }}
      </span>
      <strong class="semantic-card-title">
        {{ isAiMeetingNotesCard ? (meetingNoteData?.title || props.message.body_text) : props.message.body_text }}
      </strong>
    </header>

    <dl v-if="props.message.kind === 'approval_card'" class="semantic-card-fields">
      <div v-if="text('tool_name')" class="semantic-card-field">
        <dt>{{ t('card.tool') }}</dt>
        <dd>{{ text('tool_name') }}</dd>
      </div>
      <div v-if="text('risk_level')" class="semantic-card-field">
        <dt>{{ t('card.risk') }}</dt>
        <dd>{{ formatRiskLevelLabel(text('risk_level'), isZh) }}</dd>
      </div>
      <div v-if="text('approval_id')" class="semantic-card-field">
        <dt>{{ t('card.approvalId') }}</dt>
        <dd>{{ text('approval_id') }}</dd>
      </div>
      <div v-for="entry in paramsSummary" :key="entry.key" class="semantic-card-field">
        <dt>{{ entry.key }}</dt>
        <dd>{{ entry.value }}</dd>
      </div>
    </dl>

    <dl v-else-if="props.message.kind === 'work_card'" class="semantic-card-fields">
      <div v-if="text('title')" class="semantic-card-field">
        <dt>{{ t('card.workItem') }}</dt>
        <dd>{{ text('title') }}</dd>
      </div>
      <div v-if="text('status')" class="semantic-card-field">
        <dt>{{ t('card.status') }}</dt>
        <dd>{{ formatWorkStatusLabel(text('status'), isZh) }}</dd>
      </div>
      <div v-if="text('work_item_id')" class="semantic-card-field">
        <dt>{{ t('card.workItemId') }}</dt>
        <dd>{{ text('work_item_id') }}</dd>
      </div>
    </dl>

    <!-- Office Bridge Work Session Backflow Card -->
    <dl v-else-if="isWorkSessionCard" class="semantic-card-fields">
      <div v-if="text('title')" class="semantic-card-field">
        <dt>{{ copy('工作会话', 'Session') }}</dt>
        <dd>{{ text('title') }}</dd>
      </div>
      <div v-if="text('summary')" class="semantic-card-field">
        <dt>{{ copy('摘要', 'Summary') }}</dt>
        <dd>{{ text('summary') }}</dd>
      </div>
      <div v-if="text('status')" class="semantic-card-field">
        <dt>{{ t('card.status') }}</dt>
        <dd>{{ formatRecruitmentStatusLabel(text('status'), isZh) }}</dd>
      </div>
    </dl>

    <!-- AI Meeting Notes Card -->
    <div v-else-if="isAiMeetingNotesCard && meetingNoteData" class="semantic-meeting-body" data-testid="card-ai-meeting-notes">
      <p v-if="meetingNoteData.summary" class="semantic-meeting-summary">{{ meetingNoteData.summary }}</p>
      <div v-if="meetingNoteData.decisions?.length" class="semantic-meeting-section">
        <span class="semantic-meeting-label">{{ copy('关键决议', 'Decisions') }}</span>
        <ul class="semantic-meeting-list">
          <li v-for="(d, i) in meetingNoteData.decisions" :key="i">{{ d }}</li>
        </ul>
      </div>
      <div v-if="meetingNoteData.action_items?.length" class="semantic-meeting-section">
        <span class="semantic-meeting-label">{{ copy('待办事项', 'Action Items') }}</span>
        <ul class="semantic-meeting-list">
          <li v-for="(item, i) in meetingNoteData.action_items" :key="i">
            {{ item.title }}<span v-if="item.assignee_name"> ({{ item.assignee_name }})</span>
          </li>
        </ul>
      </div>
      <div v-if="meetingLinkedWorkItems.length > 0" class="semantic-card-actions">
        <button
          v-for="wi in meetingLinkedWorkItems"
          :key="wi.id"
          type="button"
          class="shell-button ui-pressable"
          :data-testid="`meeting-work-item-${wi.id}`"
          @click="workspace.openWorkItemDetail(wi.id)"
        >
          <span>{{ wi.title }}</span>
        </button>
      </div>
    </div>

    <!-- Office Bridge Autonomous Recruitment Card -->
    <dl v-else-if="isRecruitmentCard" class="semantic-card-fields">
      <div v-if="text('target_name')" class="semantic-card-field">
        <dt>{{ copy('目标伙伴', 'Companion') }}</dt>
        <dd>{{ text('target_name') }}</dd>
      </div>
      <div v-if="text('role_summary')" class="semantic-card-field">
        <dt>{{ copy('定位', 'Role') }}</dt>
        <dd>{{ text('role_summary') }}</dd>
      </div>
      <div class="semantic-card-field">
        <dt>{{ t('card.status') }}</dt>
        <dd>{{ formatRecruitmentStatusLabel(recruitmentStatus, isZh) }}</dd>
      </div>
    </dl>

    <div v-if="isWorkSessionCard && text('session_url')" class="semantic-card-actions">
      <a
        :href="text('session_url')!"
        target="_blank"
        rel="noopener noreferrer"
        class="shell-button ui-pressable"
      >
        <span>{{ copy('打开工作会话', 'Open session') }}</span>
        <ExternalLink :size="12" aria-hidden="true" />
      </a>
    </div>

    <div v-if="isRecruitmentCard" class="semantic-card-actions">
      <p v-if="recruitmentError" class="semantic-card-error">{{ recruitmentError }}</p>
      <template v-if="recruitmentStatus === 'pending_approval'">
        <UiButton
          type="button"
          variant="default"
          size="xs"
          class="semantic-inline-btn"
          data-testid="card-recruitment-approve"
          :disabled="recruitmentBusy"
          @click="handleRecruitmentAction('approve')"
        >
          <Check :size="12" aria-hidden="true" />
          <span>{{ copy('同意', 'Approve') }}</span>
        </UiButton>
        <UiButton
          type="button"
          variant="outline"
          size="xs"
          class="semantic-inline-btn"
          data-testid="card-recruitment-reject"
          :disabled="recruitmentBusy"
          @click="handleRecruitmentAction('reject')"
        >
          <X :size="12" aria-hidden="true" />
          <span>{{ copy('拒绝', 'Reject') }}</span>
        </UiButton>
      </template>
      <UiButton
        v-else-if="recruitmentStatus === 'applied' || recruitmentStatus === 'approved'"
        type="button"
        variant="outline"
        size="xs"
        class="semantic-inline-btn"
        data-testid="card-recruitment-undo"
        :disabled="recruitmentBusy"
        @click="handleRecruitmentAction('undo')"
      >
        <RotateCcw :size="12" aria-hidden="true" />
        <span>{{ copy('撤销/移出', 'Undo') }}</span>
      </UiButton>
    </div>

    <div v-if="props.message.kind === 'work_card' && text('work_item_id')" class="semantic-card-actions">
      <button
        type="button"
        class="shell-button ui-pressable"
        :data-testid="`work-card-open-${text('work_item_id')}`"
        @click="workspace.openWorkItemDetail(text('work_item_id')!)"
      >
        {{ t('shell.inspector') }}
      </button>
    </div>

    <div v-if="props.message.kind === 'approval_card'" class="semantic-card-actions">
      <template v-if="decided === null">
        <div class="semantic-card-scope">
          <span>{{ t('card.scope') }}</span>
          <UiSelectField
            v-model="scope"
            :options="scopeOptions"
            class="semantic-scope-select"
            data-testid="approval-scope-select"
            :aria-label="t('card.scope')"
          />
        </div>
        <UiButton
          type="button"
          variant="default"
          size="xs"
          class="semantic-inline-btn"
          data-testid="approval-approve"
          :disabled="!canDecide || pending"
          @click="decide('approved')"
        >
          <Check :size="12" aria-hidden="true" />
          <span>{{ t('card.approve') }}</span>
        </UiButton>
        <UiButton
          type="button"
          variant="outline"
          size="xs"
          class="semantic-inline-btn"
          data-testid="approval-reject"
          :disabled="!canDecide || pending"
          @click="decide('rejected')"
        >
          <X :size="12" aria-hidden="true" />
          <span>{{ t('card.reject') }}</span>
        </UiButton>
      </template>
      <span v-else class="semantic-card-decided" data-testid="approval-decided">
        {{ decided === 'resolved' ? copy('此申请已处理', 'Already decided') : formatApprovalDecisionLabel(decided, isZh) }}
      </span>
      <p v-if="approvalError" role="alert">{{ approvalError }}</p>
    </div>
    <AgentToolTraceCard
      v-if="persistedToolSteps.length > 0"
      :steps="persistedToolSteps"
      :running="false"
      :cancellable="false"
      :default-expanded="false"
      :locale="locale"
      data-testid="card-tool-trace"
    />

    <div
      v-for="diffCard in persistedDiffApprovals"
      :key="diffCard.approvalId"
      class="semantic-diff-wrap"
    >
      <InlineDiffApprovalCard
        :approval="diffCard"
        :can-decide="diffCard.decision === 'pending'"
        :submitting="Boolean(diffSubmitting[diffCard.approvalId])"
        :locale="locale"
        :data-testid="`card-diff-approval-${diffCard.approvalId}`"
        @approve="handlePersistedDiffDecision(diffCard, 'approve')"
        @reject="handlePersistedDiffDecision(diffCard, 'reject')"
      />
      <p v-if="diffError[diffCard.approvalId]" class="semantic-card-error" role="alert">
        {{ diffError[diffCard.approvalId] }}
      </p>
    </div>

    <LinkPreviewCard
      v-if="persistedLinkPreview"
      :preview="persistedLinkPreview"
      :locale="locale"
      data-testid="card-link-preview"
    />
  </section>
</template>

<style scoped>
.semantic-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card);
  background: var(--surface-raised);
  box-shadow: var(--shadow-card-subtle);
}

.semantic-card-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
}

.semantic-card-head svg {
  flex-shrink: 0;
}

.semantic-card-kind {
  flex: none;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 10px;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--text-muted);
  background: var(--surface-hover);
  white-space: nowrap;
}

.semantic-card-title {
  flex: 1 1 auto;
  min-width: 0;
  font-size: 13px;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.semantic-card-fields {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin: 0;
}

.semantic-card-field {
  display: flex;
  gap: 8px;
  font-size: 12px;
}

.semantic-card-field dt {
  flex: none;
  min-width: 96px;
  color: var(--text-muted);
}

.semantic-card-field dd {
  margin: 0;
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}

.semantic-card-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.semantic-card-error {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-error);
  width: 100%;
}

.semantic-card-scope {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  white-space: nowrap;
  color: var(--text-secondary);
}

.semantic-scope-select {
  width: auto;
  min-width: 112px;
}

.semantic-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.semantic-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.semantic-diff-wrap {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.semantic-card-decided {
  font-size: 12px;
  color: var(--text-secondary);
}

.semantic-meeting-body {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
}

.semantic-meeting-summary {
  margin: 0;
  line-height: 1.5;
  color: var(--text-secondary);
}

.semantic-meeting-section {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.semantic-meeting-label {
  font-size: 11px;
  font-weight: 600;
  color: var(--text-muted);
}

.semantic-meeting-list {
  margin: 0;
  padding-left: 16px;
  display: flex;
  flex-direction: column;
  gap: 2px;
  color: var(--text-primary);
}
</style>
