<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  Bot,
  Briefcase,
  Check,
  ExternalLink,
  RotateCcw,
  Sparkles,
  UserPlus,
  X,
} from '@lucide/vue'
import {
  AgentToolTraceCard,
  DenvAvatar,
  InlineDiffApprovalCard,
  MarkdownRender,
} from '@denv/chat-kit'
import { UiButton } from '@denv/tinadec-ui/ui'
import { openBusinessCard } from '../lib/businessCard'
import { loadToday } from '../lib/home'
import { formatRecruitmentStatusLabel } from '../lib/labels'
import {
  activeCompanionStreams,
  cancelCompanionDispatch,
  decideDiffApproval,
  decideRecruitmentEvent,
  diffApprovalCards,
  dismissCompanionStream,
  recruitmentCards,
  syncedCompanions,
  workSessionBackflows,
  type CompanionStreamState,
  type OfficeDiffApprovalDto,
  type RecruitmentCardDto,
} from '../lib/officeBridge'
import { useWorkspaceStore } from '../stores/workspace'

const props = defineProps<{
  conversationId: string
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const decisionBusy = ref<Record<string, boolean>>({})
const decisionError = ref<Record<string, string>>({})
const cancelBusy = ref<Record<string, boolean>>({})
const diffBusy = ref<Record<string, boolean>>({})

const streamsForConv = computed(() =>
  Object.values(activeCompanionStreams.value).filter(
    (s) => s.conversationId === props.conversationId,
  ),
)

const diffApprovalsForConv = computed(() =>
  diffApprovalCards.value.filter((d) => d.conversationId === props.conversationId),
)

async function handleCancelStream(stream: CompanionStreamState): Promise<void> {
  if (!stream.dispatchId || cancelBusy.value[stream.dispatchId]) return
  const spaceId = stream.spaceId || workspace.activeBackendSpaceId || workspace.activeChannelId || ''
  if (!spaceId) return
  cancelBusy.value = { ...cancelBusy.value, [stream.dispatchId]: true }
  try {
    await cancelCompanionDispatch(spaceId, stream.dispatchId)
  } catch {
    // Non-fatal
  } finally {
    cancelBusy.value = { ...cancelBusy.value, [stream.dispatchId]: false }
  }
}

async function handleDiffDecision(card: OfficeDiffApprovalDto, action: 'approve' | 'reject'): Promise<void> {
  if (diffBusy.value[card.approvalId]) return
  const spaceId = card.spaceId || workspace.activeBackendSpaceId || workspace.activeChannelId || ''
  if (!spaceId) return
  diffBusy.value = { ...diffBusy.value, [card.approvalId]: true }
  decisionError.value = { ...decisionError.value, [card.approvalId]: '' }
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
    decisionError.value = {
      ...decisionError.value,
      [card.approvalId]: err instanceof Error ? err.message : String(err),
    }
  } finally {
    diffBusy.value = { ...diffBusy.value, [card.approvalId]: false }
  }
}

const backflowsForConv = computed(() =>
  workSessionBackflows.value.filter((w) => w.conversationId === props.conversationId),
)

const recruitmentsForConv = computed(() =>
  recruitmentCards.value.filter((r) => r.conversation_id === props.conversationId),
)

async function handleDecision(card: RecruitmentCardDto, action: 'approve' | 'reject' | 'undo'): Promise<void> {
  if (decisionBusy.value[card.event_id]) return
  decisionBusy.value = { ...decisionBusy.value, [card.event_id]: true }
  decisionError.value = { ...decisionError.value, [card.event_id]: '' }
  try {
    await decideRecruitmentEvent(card.event_id, {
      node_id: card.node_id,
      companion_id: card.target_companion_id,
      conversation_id: card.conversation_id,
      action,
    })
  } catch (err: unknown) {
    decisionError.value = {
      ...decisionError.value,
      [card.event_id]: err instanceof Error ? err.message : String(err),
    }
  } finally {
    decisionBusy.value = { ...decisionBusy.value, [card.event_id]: false }
  }
}

function openTargetCard(card: RecruitmentCardDto, event: MouseEvent): void {
  const synced = syncedCompanions.value.find(
    (c) => c.companion_id === card.target_companion_id || c.name === card.target_name,
  )
  openBusinessCard(
    {
      id: card.target_companion_id || card.event_id,
      kind: 'companion',
      name: card.target_name,
      avatar: card.target_avatar || synced?.avatar || null,
      roleSummary: card.role_summary || synced?.role_summary,
      online: synced ? Boolean(synced.online && !synced.paused) : true,
      capabilities: synced?.capabilities,
      nodeName: synced?.node_name,
      hostLabel: synced?.host_label,
      nodeId: card.node_id,
    },
    event.currentTarget as HTMLElement | null,
  )
}
</script>

<template>
  <div
    v-if="streamsForConv.length > 0 || backflowsForConv.length > 0 || recruitmentsForConv.length > 0 || diffApprovalsForConv.length > 0"
    class="companion-live-dock"
    data-testid="companion-live-dock"
  >
    <!-- Live Thinking / Streaming Deltas -->
    <article
      v-for="stream in streamsForConv"
      :key="`${stream.conversationId}:${stream.companionId}`"
      class="live-card live-stream-card"
      :class="{ 'is-error': stream.status === 'error' }"
      data-testid="companion-stream-card"
      :data-stream-status="stream.status"
    >
      <header class="live-card-head">
        <DenvAvatar
          :id="stream.companionId"
          :name="stream.companionName"
          :avatar="stream.companionAvatar || null"
          kind="agent"
          rounded="rounded"
          :size="24"
        />
        <strong class="live-card-name">{{ stream.companionName }}</strong>
        <span v-if="stream.status === 'thinking'" class="live-status-chip">
          <Sparkles :size="11" class="live-pulse" aria-hidden="true" />
          <span>{{ copy('思考中…', 'Thinking…') }}</span>
        </span>
        <span v-else-if="stream.status === 'streaming'" class="live-status-chip">
          <Bot :size="11" aria-hidden="true" />
          <span>{{ copy('正在输出…', 'Streaming…') }}</span>
        </span>
        <span v-else class="live-status-chip live-status-chip--error">
          <AlertCircle :size="11" aria-hidden="true" />
          <span>{{ copy('节点异常', 'Node error') }}</span>
        </span>
        <button
          v-if="stream.status === 'error'"
          type="button"
          class="live-dismiss-btn"
          :aria-label="copy('关闭', 'Dismiss')"
          @click="dismissCompanionStream(stream.conversationId, stream.companionId)"
        >
          <X :size="12" aria-hidden="true" />
        </button>
      </header>

      <p v-if="stream.thinkingText" class="live-thinking-text" data-testid="companion-thinking-text">
        {{ stream.thinkingText }}
      </p>

      <AgentToolTraceCard
        v-if="stream.toolSteps && stream.toolSteps.length > 0"
        :steps="stream.toolSteps"
        :running="stream.status === 'thinking' || stream.status === 'streaming'"
        :cancellable="Boolean(stream.dispatchId) && (stream.status === 'thinking' || stream.status === 'streaming')"
        :cancelling="Boolean(stream.dispatchId && cancelBusy[stream.dispatchId])"
        :dispatch-id="stream.dispatchId"
        :locale="locale"
        data-testid="companion-live-tool-trace"
        @cancel="handleCancelStream(stream)"
      />

      <div v-if="stream.deltaText" class="live-delta-body" data-testid="companion-delta-body">
        <MarkdownRender :content="stream.deltaText" />
      </div>

      <div
        v-if="stream.dispatchId && (stream.status === 'thinking' || stream.status === 'streaming') && !(stream.toolSteps && stream.toolSteps.length > 0)"
        class="live-card-actions"
      >
        <UiButton
          variant="outline"
          size="xs"
          class="live-inline-btn"
          :disabled="Boolean(cancelBusy[stream.dispatchId])"
          data-testid="companion-stop-generation-btn"
          @click="handleCancelStream(stream)"
        >
          <X :size="12" aria-hidden="true" />
          <span>{{ copy('停止生成', 'Stop generating') }}</span>
        </UiButton>
      </div>

      <p v-if="stream.status === 'error'" class="live-error-msg" data-testid="companion-stream-error">
        {{ stream.errorText || copy('绑定的 TinadecOffice 节点离线或已暂停。', 'Bound TinadecOffice node is offline or paused.') }}
      </p>
    </article>

    <!-- Live Anti-TOCTOU Inline Diff Approval Cards -->
    <div
      v-for="diffCard in diffApprovalsForConv"
      :key="diffCard.approvalId"
      class="live-diff-wrap"
    >
      <InlineDiffApprovalCard
        :approval="diffCard"
        :can-decide="diffCard.decision === 'pending'"
        :submitting="Boolean(diffBusy[diffCard.approvalId])"
        :locale="locale"
        :data-testid="`live-diff-approval-${diffCard.approvalId}`"
        @approve="handleDiffDecision(diffCard, 'approve')"
        @reject="handleDiffDecision(diffCard, 'reject')"
      />
      <p v-if="decisionError[diffCard.approvalId]" class="live-error-msg" role="alert">
        {{ decisionError[diffCard.approvalId] }}
      </p>
    </div>

    <!-- Live Work Session Backflow Cards -->
    <article
      v-for="item in backflowsForConv"
      :key="item.id"
      class="live-card live-backflow-card"
      data-testid="companion-work-session-card"
    >
      <header class="live-card-head">
        <Briefcase :size="14" aria-hidden="true" />
        <strong class="live-card-name">{{ item.title }}</strong>
        <span class="live-status-chip">{{ formatRecruitmentStatusLabel(item.status, isZh) }}</span>
      </header>
      <p v-if="item.summary" class="live-card-copy">{{ item.summary }}</p>
      <footer v-if="item.sessionUrl" class="live-card-actions">
        <a :href="item.sessionUrl" target="_blank" rel="noopener noreferrer" class="live-link-btn">
          <span>{{ copy('查看 Office 工作会话', 'Open Office session') }}</span>
          <ExternalLink :size="11" aria-hidden="true" />
        </a>
      </footer>
    </article>

    <!-- Live Autonomous Recruitment / Pull-in Cards -->
    <article
      v-for="card in recruitmentsForConv"
      :key="card.event_id"
      class="live-card live-recruitment-card"
      data-testid="companion-recruitment-card"
      :data-recruitment-status="card.status"
    >
      <header class="live-card-head">
        <UserPlus :size="14" aria-hidden="true" />
        <strong class="live-card-name">
          {{
            card.kind === 'recruit'
              ? copy(`招募伙伴：${card.target_name}`, `Recruit companion: ${card.target_name}`)
              : copy(`拉入伙伴：${card.target_name}`, `Pull in companion: ${card.target_name}`)
          }}
        </strong>
        <span class="live-status-chip">{{ formatRecruitmentStatusLabel(card.status, isZh) }}</span>
      </header>

      <p v-if="card.role_summary" class="live-card-copy">{{ card.role_summary }}</p>
      <p v-if="decisionError[card.event_id]" class="live-error-msg">
        {{ decisionError[card.event_id] }}
      </p>

      <footer class="live-card-actions">
        <template v-if="card.status === 'pending_approval'">
          <UiButton
            variant="default"
            size="xs"
            class="live-inline-btn"
            :data-testid="`recruitment-approve-${card.event_id}`"
            :disabled="decisionBusy[card.event_id]"
            @click="handleDecision(card, 'approve')"
          >
            <Check :size="12" aria-hidden="true" />
            <span>{{ copy('同意', 'Approve') }}</span>
          </UiButton>
          <UiButton
            variant="outline"
            size="xs"
            class="live-inline-btn"
            :data-testid="`recruitment-reject-${card.event_id}`"
            :disabled="decisionBusy[card.event_id]"
            @click="handleDecision(card, 'reject')"
          >
            <X :size="12" aria-hidden="true" />
            <span>{{ copy('拒绝', 'Reject') }}</span>
          </UiButton>
        </template>

        <template v-else-if="(card.status === 'applied' || card.status === 'approved') && card.can_undo !== false">
          <UiButton
            variant="outline"
            size="xs"
            class="live-inline-btn"
            :data-testid="`recruitment-profile-${card.event_id}`"
            @click="openTargetCard(card, $event)"
          >
            <Bot :size="12" aria-hidden="true" />
            <span>{{ copy('查看名片', 'View profile') }}</span>
          </UiButton>
          <UiButton
            variant="ghost"
            size="xs"
            class="live-inline-btn"
            :data-testid="`recruitment-undo-${card.event_id}`"
            :disabled="decisionBusy[card.event_id]"
            @click="handleDecision(card, 'undo')"
          >
            <RotateCcw :size="12" aria-hidden="true" />
            <span>{{ copy('撤销/移出', 'Undo') }}</span>
          </UiButton>
        </template>
      </footer>
    </article>
  </div>
</template>

<style scoped>
.companion-live-dock {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 6px 14px 4px;
}

.live-diff-wrap {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.live-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  box-shadow: var(--shadow-card-subtle);
}

.live-card.is-error {
  border-color: color-mix(in srgb, var(--accent-danger) 40%, var(--border-card));
}

.live-card-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
}

.live-card-head > svg {
  flex-shrink: 0;
  color: var(--text-primary);
}

.live-card-name {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.live-status-chip {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  padding: 1px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 10.5px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.live-status-chip svg {
  flex-shrink: 0;
}

.live-status-chip--error {
  color: var(--text-error);
}

.live-pulse {
  animation: livePulse 1.3s ease-in-out infinite;
}

@keyframes livePulse {
  0%,
  100% {
    opacity: 0.45;
  }
  50% {
    opacity: 1;
  }
}

.live-dismiss-btn {
  margin-left: auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.live-thinking-text {
  margin: 0;
  padding: 6px 8px;
  border-left: 2px solid var(--border-default);
  background: var(--surface-section);
  border-radius: 4px;
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: pre-wrap;
}

.live-delta-body {
  font-size: 13px;
  color: var(--text-primary);
}

.live-card-copy {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
  line-height: 1.45;
}

.live-error-msg {
  margin: 0;
  font-size: 12px;
  color: var(--text-error);
}

.live-card-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.live-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  white-space: nowrap;
}

.live-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.live-link-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  color: var(--text-primary);
  text-decoration: underline;
  white-space: nowrap;
}

.live-link-btn svg {
  flex-shrink: 0;
}
</style>
