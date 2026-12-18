<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  Archive,
  ArchiveRestore,
  CheckCircle2,
  Circle,
  Cpu,
  FileCode2,
  GitBranch,
  Loader2,
  Send,
  Terminal,
  X,
  XCircle,
} from '@lucide/vue'
import { AgentToolTraceCard, MarkdownRender } from '@denv/chat-kit'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { NodeBusFrame, WireChannel } from '@denv/ui-core/generated/contracts.gen'
import { sendWireFrame } from '../lib/wireClient'
import {
  activeWorkThread,
  activeWorkThreadId,
  archiveConversationWorkThread,
  formatExecutorBadge,
  gatesForConversation,
  threadRuntimeById,
  unarchiveConversationWorkThread,
} from '../lib/workThreads'

import InteractionGateCard from './InteractionGateCard.vue'

const props = withDefaults(
  defineProps<{
    conversationId: string
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const steerInput = ref('')
const busyArchive = ref(false)

const thread = computed(() => {
  const current = activeWorkThread.value
  if (!current || current.parent_conversation_id !== props.conversationId) return null
  return current
})

const runtime = computed(() => (thread.value ? threadRuntimeById.value[thread.value.thread_id] ?? null : null))

const gates = computed(() =>
  gatesForConversation(props.conversationId, thread.value?.thread_id ?? null),
)

const hasContent = computed(() => Boolean(thread.value || gates.value.length > 0))

function statusText(status: string): string {
  switch (status) {
    case 'running':
      return copy('运行中', 'Running')
    case 'awaiting_gate':
      return copy('等待门控确认', 'Awaiting gate')
    case 'completed':
      return copy('已完成', 'Completed')
    case 'failed':
      return copy('执行失败', 'Failed')
    default:
      return copy('活跃', 'Active')
  }
}

async function handleArchiveToggle(): Promise<void> {
  if (!thread.value || busyArchive.value) return
  busyArchive.value = true
  try {
    if (thread.value.archived) {
      await unarchiveConversationWorkThread(thread.value.parent_conversation_id, thread.value.thread_id)
    } else {
      await archiveConversationWorkThread(thread.value.parent_conversation_id, thread.value.thread_id)
    }
  } finally {
    busyArchive.value = false
  }
}

async function handleSendSteer(): Promise<void> {
  const guidance = steerInput.value.trim()
  if (!thread.value || !guidance) return
  steerInput.value = ''
  await sendWireFrame(WireChannel.Exec, NodeBusFrame.SessionSteer, {
    dispatch_id: runtime.value?.dispatchId ?? '',
    thread_id: thread.value.thread_id,
    office_session_id: thread.value.office_session_id ?? '',
    guidance,
  })
}

async function handleCancelThread(): Promise<void> {
  if (!thread.value) return
  await sendWireFrame(WireChannel.Exec, NodeBusFrame.SessionCancel, {
    dispatch_id: runtime.value?.dispatchId ?? '',
    thread_id: thread.value.thread_id,
    office_session_id: thread.value.office_session_id ?? '',
    reason: 'user_cancelled',
  })
}

function closeThreadView(): void {
  activeWorkThreadId.value = null
}
</script>

<template>
  <section
    v-if="hasContent"
    class="work-thread-live-panel"
    data-testid="work-thread-live-panel"
  >
    <!-- Active Collapsible Work Thread Header & Progress Tree -->
    <div v-if="thread" class="wt-card" :data-testid="`active-work-thread-${thread.thread_id}`">
      <header class="wt-head">
        <div class="wt-head-left">
          <span class="wt-status-dot" :data-status="thread.status" />
          <span class="wt-mode-badge">
            <Terminal v-if="thread.executor_kind === 'external_cli'" :size="11" aria-hidden="true" />
            <Cpu v-else :size="11" aria-hidden="true" />
            <span>{{ formatExecutorBadge(thread) }}</span>
          </span>
          <strong class="wt-title">{{ thread.title }}</strong>
          <span class="wt-meta-pill">{{ statusText(thread.status) }}</span>
          <span v-if="thread.project_id" class="wt-meta-pill">{{ thread.project_id }}</span>
        </div>

        <div class="wt-head-actions">
          <UiButton
            variant="outline"
            size="xs"
            :disabled="busyArchive"
            :data-testid="`active-thread-archive-btn-${thread.thread_id}`"
            @click="handleArchiveToggle"
          >
            <ArchiveRestore v-if="thread.archived" :size="12" aria-hidden="true" />
            <Archive v-else :size="12" aria-hidden="true" />
            <span>{{ thread.archived ? copy('取消归档', 'Unarchive') : copy('归档', 'Archive') }}</span>
          </UiButton>
          <UiButton
            v-if="thread.status === 'running'"
            variant="ghost"
            size="xs"
            data-testid="active-thread-cancel-btn"
            @click="handleCancelThread"
          >
            <XCircle :size="12" aria-hidden="true" />
            <span>{{ copy('停止', 'Stop') }}</span>
          </UiButton>
          <button
            type="button"
            class="wt-close-btn"
            data-testid="active-thread-close-btn"
            :aria-label="copy('收起工作会话', 'Collapse work thread')"
            @click="closeThreadView"
          >
            <X :size="13" aria-hidden="true" />
          </button>
        </div>
      </header>

      <!-- Real-Time Sub-Task Progress Tree -->
      <div
        v-if="runtime && runtime.subTasks.length > 0"
        class="wt-subtasks"
        data-testid="work-thread-subtask-tree"
      >
        <div class="wt-subtasks-label">{{ copy('子任务进度树', 'Sub-task progress tree') }}</div>
        <ul class="wt-subtasks-list">
          <li
            v-for="task in runtime.subTasks"
            :key="task.id"
            class="wt-subtask-row"
            :data-status="task.status"
          >
            <CheckCircle2 v-if="task.status === 'completed'" :size="12" class="wt-icon-done" aria-hidden="true" />
            <Loader2 v-else-if="task.status === 'running'" :size="12" class="wt-icon-spin" aria-hidden="true" />
            <XCircle v-else-if="task.status === 'failed'" :size="12" class="wt-icon-fail" aria-hidden="true" />
            <Circle v-else :size="12" aria-hidden="true" />
            <span class="wt-subtask-title">{{ task.title }}</span>
            <span v-if="task.workerName" class="wt-subtask-worker">{{ task.workerName }}</span>
          </li>
        </ul>
      </div>

      <!-- Tool Trace -->
      <AgentToolTraceCard
        v-if="runtime && runtime.toolSteps.length > 0"
        :steps="runtime.toolSteps"
        :running="thread.status === 'running'"
        :cancellable="thread.status === 'running'"
        :dispatch-id="runtime.dispatchId"
        :locale="locale"
        data-testid="work-thread-tool-trace"
        @cancel="handleCancelThread"
      />

      <!-- Streaming Delta Preview -->
      <div v-if="runtime && runtime.streamText" class="wt-stream-body" data-testid="work-thread-stream-body">
        <MarkdownRender :content="runtime.streamText" />
      </div>

      <!-- Artifacts List -->
      <div v-if="runtime && runtime.artifacts.length > 0" class="wt-artifacts" data-testid="work-thread-artifacts">
        <span
          v-for="art in runtime.artifacts"
          :key="art.artifact_id"
          class="wt-artifact-chip"
        >
          <GitBranch v-if="art.kind === 'pr'" :size="11" aria-hidden="true" />
          <FileCode2 v-else :size="11" aria-hidden="true" />
          <span>{{ art.title }}</span>
        </span>
      </div>

      <p v-if="runtime?.lastError" class="wt-error" role="alert">{{ runtime.lastError }}</p>

      <!-- Lossless Mid-Run Steer Input -->
      <form
        v-if="thread.status === 'running' || thread.status === 'active'"
        class="wt-steer-form"
        @submit.prevent="handleSendSteer"
      >
        <UiInput
          v-model="steerInput"
          class="wt-steer-input"
          data-testid="work-thread-steer-input"
          :placeholder="copy('运行中无损插话纠偏…', 'Steer active run without restarting…')"
        />
        <UiButton
          type="submit"
          variant="outline"
          size="xs"
          :disabled="!steerInput.trim()"
          data-testid="work-thread-steer-btn"
        >
          <Send :size="12" aria-hidden="true" />
          <span>{{ copy('插话', 'Steer') }}</span>
        </UiButton>
      </form>
    </div>

    <!-- Unified Interaction Gate Cards (all 7 kinds) -->
    <div v-if="gates.length > 0" class="wt-gates-stack" data-testid="interaction-gates-stack">
      <InteractionGateCard
        v-for="gate in gates"
        :key="gate.gate_id"
        :gate="gate"
        :locale="locale"
      />
    </div>
  </section>
</template>

<style scoped>
.work-thread-live-panel {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 6px 14px 4px;
}

.wt-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  box-shadow: var(--shadow-card-subtle);
}

.wt-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.wt-head-left,
.wt-head-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.wt-status-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--text-muted);
}

.wt-status-dot[data-status='running'] {
  background: var(--accent-success);
}

.wt-status-dot[data-status='awaiting_gate'] {
  background: var(--accent-warning, #d97706);
}

.wt-status-dot[data-status='failed'] {
  background: var(--accent-danger);
}

.wt-mode-badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  font-size: 11px;
  font-weight: 600;
}

.wt-title {
  font-size: 12.5px;
  font-weight: 600;
}

.wt-meta-pill {
  font-size: 11px;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--surface-section);
  color: var(--text-secondary);
}

.wt-close-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.wt-close-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.wt-subtasks {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 6px 8px;
  border-radius: 8px;
  background: var(--surface-section);
}

.wt-subtasks-label {
  font-size: 11px;
  font-weight: 600;
  color: var(--text-muted);
}

.wt-subtasks-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.wt-subtask-row {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
}

.wt-icon-done {
  color: var(--accent-success);
}

.wt-icon-fail {
  color: var(--accent-danger);
}

.wt-icon-spin {
  animation: wtSpin 1.1s linear infinite;
}

@keyframes wtSpin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

.wt-subtask-worker {
  margin-left: auto;
  font-size: 10.5px;
  color: var(--text-muted);
}

.wt-stream-body {
  font-size: 12.5px;
  color: var(--text-primary);
}

.wt-artifacts {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.wt-artifact-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 11px;
}

.wt-error {
  margin: 0;
  font-size: 12px;
  color: var(--text-error);
}

.wt-steer-form {
  display: flex;
  align-items: center;
  gap: 6px;
}

.wt-steer-input {
  flex: 1 1 auto;
}

.wt-gates-stack {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
</style>
