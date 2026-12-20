<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertTriangle,
  ArrowRight,
  Bot,
  CheckCircle2,
  ChevronDown,
  Clock,
  Inbox,
  Kanban,
  Layers,
  MessageSquare,
  Play,
  Plus,
  RefreshCw,
  ShieldCheck,
  Sparkles,
} from '@lucide/vue'
import type {
  CreateWorkItemRequest,
  InteractionGateDto,
  WorkItemDto,
  WorkItemStatus,
  WorkThreadDto,
} from '@denv/ui-core/generated/contracts.gen'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { useShellLayout } from '../composables/useShellLayout'
import { adapter, channelBearer } from '../lib/client'
import { formatWorkPriorityLabel } from '../lib/labels'
import { loadWorkViews, patchWorkItem, workError, workItems } from '../lib/work'
import {
  allWorkThreads,
  catalogNodes,
  decideInteractionGate,
  formatExecutorBadge,
  interactionGates,
  loadConversationWorkThreads,
  threadRuntimeById,
} from '../lib/workThreads'
import { useWorkspaceStore } from '../stores/workspace'

const props = withDefaults(
  defineProps<{
    conversationId?: string | null
    standalone?: boolean
  }>(),
  {
    conversationId: null,
    standalone: false,
  },
)

const emit = defineEmits<{
  (event: 'open-thread', payload: { conversationId: string; threadId: string }): void
  (event: 'switch-to-chat'): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const shell = useShellLayout()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

type BoardScope = 'conversation' | 'channel'
type MobileColumnKey = 'running' | 'review' | 'queue' | 'done'

const scope = ref<BoardScope>(props.conversationId && !props.standalone ? 'conversation' : 'channel')
const mobileActiveCol = ref<MobileColumnKey>('running')
const quickTitle = ref('')
const creating = ref(false)
const refreshing = ref(false)
const decidingGateId = ref<string | null>(null)
const boardNotice = ref('')

const activeSpace = computed(
  () => workspace.spaces.find((s) => s.id === workspace.activeSpaceId) ?? null,
)

const activeConv = computed(() => {
  const id = props.conversationId || workspace.activeConvId
  return id ? workspace.conversations.find((c) => c.id === id) ?? null : null
})

watch(
  () => [props.conversationId, props.standalone] as const,
  ([convId, standalone]) => {
    if (standalone || !convId) {
      scope.value = 'channel'
    }
  },
)

const channelConversationIds = computed(() => {
  const set = new Set<string>()
  for (const conv of workspace.visibleConversations) {
    set.add(conv.id)
  }
  if (props.conversationId) set.add(props.conversationId)
  return set
})

function matchesScopeConv(convId?: string | null): boolean {
  if (scope.value === 'conversation' && props.conversationId) {
    return convId === props.conversationId
  }
  if (!convId) return true
  if (channelConversationIds.value.size === 0) return true
  return channelConversationIds.value.has(convId)
}

const scopedWorkItems = computed<WorkItemDto[]>(() => {
  const list = workItems.value.filter((item) => {
    if (scope.value === 'conversation' && props.conversationId) {
      return item.source_conversation_id === props.conversationId
    }
    return true
  })
  return list.slice().sort((a, b) => a.board_order - b.board_order || b.updated_at - a.updated_at)
})

const scopedThreads = computed<WorkThreadDto[]>(() =>
  allWorkThreads.value.filter((t) => !t.archived && matchesScopeConv(t.parent_conversation_id)),
)

const pendingGates = computed(() =>
  interactionGates.value.filter(
    (g) => g.decision === 'pending' && matchesScopeConv(g.conversation_id),
  ),
)

const queueItems = computed(() =>
  scopedWorkItems.value.filter((i) => i.status === 'backlog' || i.status === 'todo'),
)

const runningItems = computed(() =>
  scopedWorkItems.value.filter((i) => i.status === 'in_progress'),
)

const activeAgentThreads = computed(() =>
  scopedThreads.value.filter(
    (t) => t.status === 'running' || t.status === 'active' || t.status === 'awaiting_gate',
  ),
)

const reviewItems = computed(() =>
  scopedWorkItems.value.filter((i) => i.status === 'in_review'),
)

const doneItems = computed(() =>
  scopedWorkItems.value.filter((i) => i.status === 'done' || i.status === 'cancelled'),
)

const completedThreads = computed(() =>
  scopedThreads.value.filter((t) => t.status === 'completed' || t.status === 'failed').slice(0, 6),
)

const runningCount = computed(() => runningItems.value.length + activeAgentThreads.value.length)
const reviewCount = computed(() => reviewItems.value.length + pendingGates.value.length)
const queueCount = computed(() => queueItems.value.length)
const doneCount = computed(() => doneItems.value.length + completedThreads.value.length)

const mobileColumns = computed<Array<{ key: MobileColumnKey; label: string; count: number }>>(() => [
  { key: 'running', label: copy('执行中', 'Running'), count: runningCount.value },
  { key: 'review', label: copy('待确认', 'Review'), count: reviewCount.value },
  { key: 'queue', label: copy('待派发', 'Queue'), count: queueCount.value },
  { key: 'done', label: copy('已完成', 'Done'), count: doneCount.value },
])

function threadNodeName(nodeId: string): string {
  return catalogNodes.value.find((n) => n.node_id === nodeId)?.node_name || nodeId
}

function threadLiveSummary(thread: WorkThreadDto): string {
  const rt = threadRuntimeById.value[thread.thread_id]
  if (rt?.streamText?.trim()) {
    const clean = rt.streamText.trim()
    return clean.length > 96 ? `${clean.slice(-96)}` : clean
  }
  if (rt?.subTasks?.length) {
    const runningSub = rt.subTasks.find((s) => s.status === 'running')
    if (runningSub) return runningSub.title
    const doneSub = rt.subTasks.filter((s) => s.status === 'completed').length
    return copy(`子步骤进度 ${doneSub}/${rt.subTasks.length}`, `Sub-steps ${doneSub}/${rt.subTasks.length}`)
  }
  return thread.status === 'awaiting_gate'
    ? copy('等待人工确认后继续', 'Waiting for human approval')
    : copy('Agent 正在执行任务', 'Agent executing task')
}

function conversationTitle(convId?: string | null): string {
  if (!convId) return ''
  return workspace.conversations.find((c) => c.id === convId)?.title ?? ''
}

async function refreshBoard(): Promise<void> {
  if (refreshing.value) return
  refreshing.value = true
  try {
    const convId = props.conversationId || workspace.activeConvId
    await Promise.all([
      loadWorkViews(),
      convId ? loadConversationWorkThreads(convId) : Promise.resolve(),
    ])
  } finally {
    refreshing.value = false
  }
}

async function createQuickTask(): Promise<void> {
  const title = quickTitle.value.trim()
  if (!title || creating.value) return
  creating.value = true
  boardNotice.value = ''
  try {
    const sourceConvId = props.conversationId || workspace.activeConvId || undefined
    if (channelBearer.value) {
      const created = await adapter.rest.call<WorkItemDto, CreateWorkItemRequest>('WorkItemsCreate', {
        body: {
          title,
          status: 'todo',
          priority: 'medium',
          source_conversation_id: sourceConvId,
        },
      })
      workItems.value = [created, ...workItems.value]
    } else {
      const now = Date.now()
      workItems.value = [
        {
          id: `wi_local_${now}`,
          channel_id: workspace.activeChannelId || 'default',
          title,
          status: 'todo',
          priority: 'medium',
          board_order: 0,
          source_conversation_id: sourceConvId ?? null,
          created_by: workspace.selfUserId || 'me',
          created_at: now,
          updated_at: now,
        } as WorkItemDto,
        ...workItems.value,
      ]
    }
    quickTitle.value = ''
    if (shell.isMobileViewport.value) {
      mobileActiveCol.value = 'queue'
    }
  } catch (err: unknown) {
    boardNotice.value = err instanceof Error ? err.message : copy('创建任务失败', 'Failed to create task')
  } finally {
    creating.value = false
  }
}

async function advanceItemStatus(item: WorkItemDto, nextStatus: WorkItemStatus): Promise<void> {
  await patchWorkItem(item.id, { status: nextStatus })
}

async function handleGateDecision(gate: InteractionGateDto, decision: 'approved' | 'rejected'): Promise<void> {
  if (decidingGateId.value) return
  decidingGateId.value = gate.gate_id
  try {
    await decideInteractionGate(gate.gate_id, { decision, nonce: gate.nonce })
  } finally {
    decidingGateId.value = null
  }
}

function openThread(thread: WorkThreadDto): void {
  emit('open-thread', {
    conversationId: thread.parent_conversation_id,
    threadId: thread.thread_id,
  })
}

onMounted(() => {
  // Default mobile tab to review if there are pending human gates, else running, else queue
  if (reviewCount.value > 0 && runningCount.value === 0) {
    mobileActiveCol.value = 'review'
  } else if (runningCount.value === 0 && queueCount.value > 0) {
    mobileActiveCol.value = 'queue'
  }
  void refreshBoard()
})
</script>

<template>
  <section class="agent-board-shell" data-testid="channel-agent-board">
    <header class="agent-board-header">
      <div class="agent-board-header-left">
        <button
          v-if="standalone && shell.isMobileViewport.value"
          type="button"
          class="agent-board-channel-trigger ui-pressable"
          data-testid="mobile-board-channel-trigger"
          @click="shell.openMobileChannelSheet"
        >
          <Kanban :size="15" aria-hidden="true" />
          <span class="agent-board-title">
            {{ activeSpace?.name || copy('任务看板', 'Agent Board') }}
          </span>
          <ChevronDown :size="14" aria-hidden="true" />
        </button>
        <div v-else class="agent-board-heading">
          <Kanban :size="15" aria-hidden="true" />
          <strong class="agent-board-title">
            {{
              scope === 'conversation' && activeConv
                ? copy(`${activeConv.title} 任务看板`, `${activeConv.title} Board`)
                : copy(`${activeSpace?.name || '频道'} Agent 看板`, `${activeSpace?.name || 'Channel'} Agent Board`)
            }}
          </strong>
        </div>

        <div v-if="conversationId && !standalone" class="agent-board-scope-pills" role="tablist">
          <button
            type="button"
            role="tab"
            class="agent-scope-pill"
            :class="{ 'is-active': scope === 'conversation' }"
            :aria-selected="scope === 'conversation'"
            data-testid="board-scope-conversation"
            @click="scope = 'conversation'"
          >
            {{ copy('当前会话', 'This chat') }}
          </button>
          <button
            type="button"
            role="tab"
            class="agent-scope-pill"
            :class="{ 'is-active': scope === 'channel' }"
            :aria-selected="scope === 'channel'"
            data-testid="board-scope-channel"
            @click="scope = 'channel'"
          >
            {{ copy('整个频道', 'Channel') }}
          </button>
        </div>
      </div>

      <div class="agent-board-header-actions">
        <button
          v-if="standalone"
          type="button"
          class="agent-board-action-btn ui-pressable"
          data-testid="board-open-inbox-btn"
          @click="workspace.openActionInbox"
        >
          <Inbox :size="13" aria-hidden="true" />
          <span>{{ copy('待我处理', 'Inbox') }}</span>
        </button>
        <button
          type="button"
          class="agent-board-action-btn ui-pressable"
          data-testid="board-open-workcenter-btn"
          @click="workspace.openWorkCenter"
        >
          <Layers :size="13" aria-hidden="true" />
          <span>{{ copy('完整项目中心', 'Full Projects') }}</span>
        </button>
        <button
          type="button"
          class="agent-board-icon-btn ui-pressable"
          data-testid="board-refresh-btn"
          :title="copy('刷新看板', 'Refresh board')"
          :aria-label="copy('刷新看板', 'Refresh board')"
          :disabled="refreshing"
          @click="refreshBoard"
        >
          <RefreshCw :size="14" :class="{ 'is-spinning': refreshing }" aria-hidden="true" />
        </button>
      </div>
    </header>

    <form class="agent-board-create-bar" @submit.prevent="createQuickTask">
      <UiInput
        v-model="quickTitle"
        class="agent-board-create-input"
        data-testid="board-quick-create-input"
        :placeholder="copy('输入新任务或要派发给 Agent 的目标，回车创建…', 'Add a task or goal for an Agent, press Enter…')"
      />
      <UiButton
        type="submit"
        variant="default"
        size="sm"
        class="agent-board-create-btn"
        data-testid="board-quick-create-btn"
        :disabled="!quickTitle.trim() || creating"
      >
        <Plus :size="14" aria-hidden="true" />
        <span>{{ copy('新建任务', 'New Task') }}</span>
      </UiButton>
    </form>

    <div v-if="boardNotice || workError" class="agent-board-error" role="alert">
      <AlertTriangle :size="13" aria-hidden="true" />
      <span>{{ boardNotice || workError }}</span>
    </div>

    <!-- Mobile status segmented switcher (<= 768px) -->
    <div class="agent-board-mobile-tabs" role="tablist" data-testid="board-mobile-status-tabs">
      <button
        v-for="col in mobileColumns"
        :key="col.key"
        type="button"
        role="tab"
        class="agent-mobile-tab"
        :class="{ 'is-active': mobileActiveCol === col.key }"
        :aria-selected="mobileActiveCol === col.key"
        :data-testid="`board-mobile-tab-${col.key}`"
        @click="mobileActiveCol = col.key"
      >
        <span>{{ col.label }}</span>
        <span class="agent-col-count">{{ col.count }}</span>
      </button>
    </div>

    <!-- 4-Column Agent Kanban Grid (Desktop 4-col, Mobile active-tab stack) -->
    <div class="agent-board-columns" data-testid="board-columns-grid">
      <!-- Column 1: Queue / Backlog -->
      <section
        class="agent-board-col"
        :class="{ 'is-mobile-visible': mobileActiveCol === 'queue' }"
        data-testid="board-col-queue"
      >
        <div class="agent-col-head">
          <span class="agent-col-dot agent-col-dot--queue" aria-hidden="true" />
          <h3 class="agent-col-title">{{ copy('待派发', 'Queue') }}</h3>
          <span class="agent-col-count">{{ queueCount }}</span>
        </div>
        <div class="agent-col-body">
          <article
            v-for="item in queueItems"
            :key="item.id"
            class="agent-task-card"
            :data-testid="`board-item-${item.id}`"
          >
            <button type="button" class="agent-card-main" @click="workspace.openWorkItemDetail(item.id)">
              <strong class="agent-card-title">{{ item.title }}</strong>
              <div class="agent-card-meta">
                <span class="agent-card-chip">{{ formatWorkPriorityLabel(item.priority, isZh) }}</span>
                <span v-if="conversationTitle(item.source_conversation_id)" class="agent-card-source">
                  {{ conversationTitle(item.source_conversation_id) }}
                </span>
              </div>
            </button>
            <div class="agent-card-foot">
              <button
                type="button"
                class="agent-card-action"
                @click="advanceItemStatus(item, 'in_progress')"
              >
                <Play :size="11" aria-hidden="true" />
                <span>{{ copy('开始执行', 'Start') }}</span>
              </button>
            </div>
          </article>

          <p v-if="queueItems.length === 0" class="agent-col-empty">
            {{ copy('暂无待派发任务', 'No queued tasks') }}
          </p>
        </div>
      </section>

      <!-- Column 2: Agent Running -->
      <section
        class="agent-board-col"
        :class="{ 'is-mobile-visible': mobileActiveCol === 'running' }"
        data-testid="board-col-running"
      >
        <div class="agent-col-head">
          <span class="agent-col-dot agent-col-dot--running" aria-hidden="true" />
          <h3 class="agent-col-title">{{ copy('Agent 执行中', 'Agent Running') }}</h3>
          <span class="agent-col-count">{{ runningCount }}</span>
        </div>
        <div class="agent-col-body">
          <!-- Live Agent Work Threads -->
          <article
            v-for="thread in activeAgentThreads"
            :key="thread.thread_id"
            class="agent-task-card agent-task-card--live"
            :data-testid="`board-thread-${thread.thread_id}`"
          >
            <button type="button" class="agent-card-main" @click="openThread(thread)">
              <div class="agent-live-badge-row">
                <span class="agent-live-pill">
                  <Bot :size="11" aria-hidden="true" />
                  <span>{{ formatExecutorBadge(thread) }}</span>
                </span>
                <span v-if="thread.node_id" class="agent-card-source">{{ threadNodeName(thread.node_id) }}</span>
              </div>
              <strong class="agent-card-title">{{ thread.title }}</strong>
              <p class="agent-card-excerpt">{{ threadLiveSummary(thread) }}</p>
            </button>
            <div class="agent-card-foot">
              <button type="button" class="agent-card-action" @click="openThread(thread)">
                <MessageSquare :size="11" aria-hidden="true" />
                <span>{{ copy('进入执行流', 'Open stream') }}</span>
              </button>
            </div>
          </article>

          <!-- In-progress Work Items -->
          <article
            v-for="item in runningItems"
            :key="item.id"
            class="agent-task-card"
            :data-testid="`board-item-${item.id}`"
          >
            <button type="button" class="agent-card-main" @click="workspace.openWorkItemDetail(item.id)">
              <strong class="agent-card-title">{{ item.title }}</strong>
              <div class="agent-card-meta">
                <span class="agent-card-chip">{{ formatWorkPriorityLabel(item.priority, isZh) }}</span>
                <span v-if="conversationTitle(item.source_conversation_id)" class="agent-card-source">
                  {{ conversationTitle(item.source_conversation_id) }}
                </span>
              </div>
            </button>
            <div class="agent-card-foot">
              <button
                type="button"
                class="agent-card-action"
                @click="advanceItemStatus(item, 'in_review')"
              >
                <ArrowRight :size="11" aria-hidden="true" />
                <span>{{ copy('送人工确认', 'To Review') }}</span>
              </button>
              <button
                type="button"
                class="agent-card-action agent-card-action--ok"
                @click="advanceItemStatus(item, 'done')"
              >
                <CheckCircle2 :size="11" aria-hidden="true" />
                <span>{{ copy('完成', 'Done') }}</span>
              </button>
            </div>
          </article>

          <p v-if="runningCount === 0" class="agent-col-empty">
            {{ copy('当前没有运行中的 Agent 任务，可在对话中 @伙伴 派发', 'No active Agent tasks right now') }}
          </p>
        </div>
      </section>

      <!-- Column 3: Needs Human Review / Approval Gates -->
      <section
        class="agent-board-col"
        :class="{ 'is-mobile-visible': mobileActiveCol === 'review' }"
        data-testid="board-col-review"
      >
        <div class="agent-col-head">
          <span class="agent-col-dot agent-col-dot--review" aria-hidden="true" />
          <h3 class="agent-col-title">{{ copy('待人确认', 'Needs Review') }}</h3>
          <span class="agent-col-count">{{ reviewCount }}</span>
        </div>
        <div class="agent-col-body">
          <!-- Pending Interaction Gates -->
          <article
            v-for="gate in pendingGates"
            :key="gate.gate_id"
            class="agent-task-card agent-task-card--gate"
            :data-testid="`board-gate-${gate.gate_id}`"
          >
            <div class="agent-card-main">
              <div class="agent-live-badge-row">
                <span class="agent-gate-pill">
                  <ShieldCheck :size="11" aria-hidden="true" />
                  <span>{{ copy('审批门禁', 'Approval Gate') }}</span>
                </span>
              </div>
              <strong class="agent-card-title">{{ gate.title }}</strong>
              <p v-if="gate.summary" class="agent-card-excerpt">{{ gate.summary }}</p>
            </div>
            <div class="agent-card-foot">
              <button
                type="button"
                class="agent-card-action agent-card-action--ok"
                :disabled="decidingGateId === gate.gate_id"
                @click="handleGateDecision(gate, 'approved')"
              >
                <CheckCircle2 :size="11" aria-hidden="true" />
                <span>{{ copy('批准', 'Approve') }}</span>
              </button>
              <button
                type="button"
                class="agent-card-action"
                :disabled="decidingGateId === gate.gate_id"
                @click="handleGateDecision(gate, 'rejected')"
              >
                <span>{{ copy('驳回', 'Reject') }}</span>
              </button>
            </div>
          </article>

          <!-- In-review / Blocked Work Items -->
          <article
            v-for="item in reviewItems"
            :key="item.id"
            class="agent-task-card"
            :data-testid="`board-item-${item.id}`"
          >
            <button type="button" class="agent-card-main" @click="workspace.openWorkItemDetail(item.id)">
              <strong class="agent-card-title">{{ item.title }}</strong>
              <div class="agent-card-meta">
                <span class="agent-card-chip">
                  {{ copy('待验收', 'In review') }}
                </span>
                <span v-if="conversationTitle(item.source_conversation_id)" class="agent-card-source">
                  {{ conversationTitle(item.source_conversation_id) }}
                </span>
              </div>
            </button>
            <div class="agent-card-foot">
              <button
                type="button"
                class="agent-card-action agent-card-action--ok"
                @click="advanceItemStatus(item, 'done')"
              >
                <CheckCircle2 :size="11" aria-hidden="true" />
                <span>{{ copy('确认完成', 'Mark Done') }}</span>
              </button>
            </div>
          </article>

          <p v-if="reviewCount === 0" class="agent-col-empty">
            {{ copy('暂无待确认或审批项', 'Nothing waiting for review') }}
          </p>
        </div>
      </section>

      <!-- Column 4: Done -->
      <section
        class="agent-board-col"
        :class="{ 'is-mobile-visible': mobileActiveCol === 'done' }"
        data-testid="board-col-done"
      >
        <div class="agent-col-head">
          <span class="agent-col-dot agent-col-dot--done" aria-hidden="true" />
          <h3 class="agent-col-title">{{ copy('已完成', 'Done') }}</h3>
          <span class="agent-col-count">{{ doneCount }}</span>
        </div>
        <div class="agent-col-body">
          <article
            v-for="item in doneItems"
            :key="item.id"
            class="agent-task-card agent-task-card--done"
            :data-testid="`board-item-${item.id}`"
          >
            <button type="button" class="agent-card-main" @click="workspace.openWorkItemDetail(item.id)">
              <strong class="agent-card-title">{{ item.title }}</strong>
              <div class="agent-card-meta">
                <span class="agent-card-chip">
                  <Sparkles :size="10" aria-hidden="true" />
                  <span>{{ copy('已交付', 'Done') }}</span>
                </span>
              </div>
            </button>
          </article>

          <article
            v-for="thread in completedThreads"
            :key="thread.thread_id"
            class="agent-task-card agent-task-card--done"
            :data-testid="`board-thread-done-${thread.thread_id}`"
          >
            <button type="button" class="agent-card-main" @click="openThread(thread)">
              <div class="agent-live-badge-row">
                <span class="agent-card-chip">
                  <Clock :size="10" aria-hidden="true" />
                  <span>{{ formatExecutorBadge(thread) }}</span>
                </span>
              </div>
              <strong class="agent-card-title">{{ thread.title }}</strong>
            </button>
          </article>

          <p v-if="doneCount === 0" class="agent-col-empty">
            {{ copy('暂无已完成任务', 'No completed tasks yet') }}
          </p>
        </div>
      </section>
    </div>
  </section>
</template>

<style scoped>
.agent-board-shell {
  display: flex;
  flex-direction: column;
  gap: 10px;
  height: 100%;
  min-height: 0;
  padding: 10px 14px 14px;
  overflow: hidden;
  color: var(--text-primary);
}

.agent-board-header {
  flex: none;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.agent-board-header-left {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px;
  min-width: 0;
}

.agent-board-heading,
.agent-board-channel-trigger {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  color: var(--text-primary);
}

.agent-board-channel-trigger {
  border: 0;
  background: transparent;
  padding: 4px 6px;
  border-radius: 8px;
  font: inherit;
  cursor: pointer;
}

.agent-board-channel-trigger:hover {
  background: var(--surface-hover);
}

.agent-board-title {
  font-size: 14px;
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.agent-board-scope-pills {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.agent-scope-pill {
  border: 0;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  padding: 4px 9px;
  border-radius: 6px;
  cursor: pointer;
}

.agent-scope-pill.is-active {
  background: var(--bg-primary);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: var(--shadow-card-subtle);
}

.agent-board-header-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.agent-board-action-btn,
.agent-board-icon-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 30px;
  padding: 0 9px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}

.agent-board-icon-btn {
  width: 30px;
  padding: 0;
  justify-content: center;
}

.agent-board-action-btn:hover,
.agent-board-icon-btn:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}

.is-spinning {
  animation: board-spin 0.9s linear infinite;
}

@keyframes board-spin {
  to {
    transform: rotate(360deg);
  }
}

.agent-board-create-bar {
  flex: none;
  display: flex;
  align-items: center;
  gap: 8px;
}

.agent-board-create-input {
  flex: 1 1 auto;
  min-width: 0;
}

.agent-board-create-btn {
  flex: none;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.agent-board-error {
  flex: none;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 7px 10px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
  font-size: 12px;
}

.agent-board-mobile-tabs {
  display: none;
}

.agent-board-columns {
  flex: 1 1 auto;
  min-height: 0;
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
  overflow: hidden;
}

.agent-board-col {
  display: flex;
  flex-direction: column;
  min-height: 0;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  overflow: hidden;
}

.agent-col-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 10px 11px 8px;
}

.agent-col-dot {
  width: 8px;
  height: 8px;
  border-radius: 999px;
  flex-shrink: 0;
}

.agent-col-dot--queue {
  background: var(--text-muted);
}

.agent-col-dot--running {
  background: var(--accent-primary);
}

.agent-col-dot--review {
  background: var(--accent-warning);
}

.agent-col-dot--done {
  background: var(--accent-success);
}

.agent-col-title {
  margin: 0;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.agent-col-count {
  margin-left: auto;
  font-size: 11px;
  font-weight: 600;
  padding: 1px 7px;
  border-radius: 999px;
  background: var(--bg-primary);
  color: var(--text-secondary);
}

.agent-col-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 2px 9px 10px;
}

.agent-task-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 9px 10px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--bg-primary);
  transition: border-color 140ms ease;
}

.agent-task-card:hover {
  border-color: var(--border-default);
}

.agent-task-card--live {
  border-color: color-mix(in srgb, var(--accent-primary) 42%, var(--border-card));
}

.agent-task-card--gate {
  border-color: color-mix(in srgb, var(--accent-warning) 50%, var(--border-card));
}

.agent-task-card--done {
  opacity: 0.82;
}

.agent-card-main {
  display: flex;
  flex-direction: column;
  gap: 5px;
  width: 100%;
  border: 0;
  padding: 0;
  background: transparent;
  text-align: left;
  color: inherit;
  font: inherit;
  cursor: pointer;
}

.agent-card-title {
  font-size: 12.5px;
  font-weight: 600;
  line-height: 1.4;
  color: var(--text-primary);
  word-break: break-word;
}

.agent-card-excerpt {
  margin: 0;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text-secondary);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.agent-live-badge-row,
.agent-card-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.agent-live-pill,
.agent-gate-pill,
.agent-card-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 10.5px;
  font-weight: 600;
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--surface-section);
  color: var(--text-secondary);
}

.agent-live-pill {
  background: color-mix(in srgb, var(--accent-primary) 14%, transparent);
  color: var(--text-primary);
}

.agent-gate-pill {
  background: color-mix(in srgb, var(--accent-warning) 16%, transparent);
  color: var(--text-primary);
}

.agent-card-source {
  font-size: 11px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 140px;
}

.agent-card-foot {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.agent-card-action {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 8px;
  border-radius: 7px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  font-weight: 500;
  cursor: pointer;
}

.agent-card-action:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}

.agent-card-action--ok {
  border-color: color-mix(in srgb, var(--accent-success) 40%, var(--border-card));
  color: var(--text-primary);
}

.agent-col-empty {
  margin: 14px 4px;
  font-size: 12px;
  line-height: 1.5;
  text-align: center;
  color: var(--text-muted);
}

@media (max-width: 1040px) and (min-width: 769px) {
  .agent-board-columns {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    overflow-y: auto;
  }
}

@media (max-width: 768px) {
  .agent-board-shell {
    padding: 8px 10px 10px;
    gap: 8px;
  }

  .agent-board-action-btn span {
    display: none;
  }

  .agent-board-action-btn,
  .agent-board-icon-btn {
    min-width: 38px;
    min-height: 38px;
    justify-content: center;
  }

  .agent-board-mobile-tabs {
    flex: none;
    display: flex;
    align-items: center;
    gap: 6px;
    overflow-x: auto;
    padding-bottom: 2px;
    scrollbar-width: none;
  }

  .agent-board-mobile-tabs::-webkit-scrollbar {
    display: none;
  }

  .agent-mobile-tab {
    flex: none;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-height: 36px;
    padding: 0 12px;
    border-radius: 999px;
    border: 1px solid var(--border-card);
    background: var(--surface-section);
    color: var(--text-secondary);
    font: inherit;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
  }

  .agent-mobile-tab.is-active {
    background: var(--text-primary);
    border-color: var(--text-primary);
    color: var(--bg-primary);
    font-weight: 600;
  }

  .agent-mobile-tab.is-active .agent-col-count {
    background: color-mix(in srgb, var(--bg-primary) 22%, transparent);
    color: var(--bg-primary);
  }

  .agent-board-columns {
    display: flex;
    flex-direction: column;
    overflow-y: auto;
  }

  .agent-board-col {
    display: none;
    flex: 1 1 auto;
    border: 0;
    background: transparent;
  }

  .agent-board-col.is-mobile-visible {
    display: flex;
  }

  .agent-col-head {
    display: none;
  }

  .agent-col-body {
    padding: 2px 0 12px;
  }

  .agent-task-card {
    padding: 12px;
    border-radius: 12px;
  }

  .agent-card-action {
    min-height: 34px;
    padding: 0 12px;
    font-size: 12px;
  }
}
</style>
