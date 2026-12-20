<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  ArrowLeft,
  BellRing,
  BookOpen,
  Bot,
  Calendar,
  Check,
  CheckCircle2,
  Circle,
  Clock,
  ExternalLink,
  GitBranch,
  GitPullRequest,
  Globe,
  ListTodo,
  Maximize2,
  MessageSquare,
  PanelRight,
  RotateCcw,
  Send,
  Shield,
  ShieldCheck,
  Tag,
  Trash2,
  UserRound,
  X,
  XCircle,
} from '@lucide/vue'
import {
  WakeupTriggerKindValues,
  WorkItemStatusValues,
  type WakeupTriggerKind,
  type WorkItemAcceptanceStatus,
  type WorkItemDto,
  type WorkItemStatus,
} from '@denv/ui-core/generated/contracts.gen'
import { MarkdownRender } from '@denv/chat-kit'
import { UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import {
  createProjectKnowledgeCard,
  projects,
  loadProjects,
  cancelWorkItemWakeup,
  contextPackByWorkItemId,
  createWorkItemWakeup,
  invokeScopeLabel,
  loadWorkItemContextPack,
  loadWorkItemWakeups,
  submitWorkItemAcceptance,
  wakeupsByWorkItemId,
} from '../lib/projects'
import { patchWorkItem, workError, workItems, workScmLinks } from '../lib/work'
import { requestJson } from '../lib/realApi'
import { activeChannelEntryId } from '../lib/channelRegistry'
import { syncedCompanions } from '../lib/officeBridge'
import ComposerDispatchCapsule, { type DirectDispatchSelection } from './ComposerDispatchCapsule.vue'
import {
  allWorkThreads,
  createConversationWorkThread,
} from '../lib/workThreads'
import { useWorkspaceStore } from '../stores/workspace'

const props = withDefaults(defineProps<{
  item: WorkItemDto
  mode: 'focus' | 'drawer'
  returnLabel?: string
  locale?: string
}>(), {
  returnLabel: '',
  locale: 'zh-CN',
})

const emit = defineEmits<{
  close: []
  'expand-focus': []
  'dock-right': []
}>()

const workspace = useWorkspaceStore()

const isZh = computed(() => props.locale.startsWith('zh'))

const resolvedBackLabel = computed(() => {
  if (props.returnLabel) return props.returnLabel
  return isZh.value ? '返回会话' : 'Back to chat'
})

const assigneeLabel = computed(() => {
  if (!props.item.assignee_id) return isZh.value ? '未指派' : 'Unassigned'
  return workspace.principalName(props.item.assignee_id)
})

const linkedScm = computed(() =>
  workScmLinks.value.filter((link) => link.work_item_id === props.item.id),
)

const progressPct = computed(() =>
  Math.max(0, Math.min(100, Math.round(props.item.progress_pct ?? 0))),
)

function statusLabel(status: WorkItemStatus): string {
  if (!isZh.value) return status.replace(/_/g, ' ')
  switch (status) {
    case 'backlog':
      return '待规划'
    case 'todo':
      return '待处理'
    case 'in_progress':
      return '进行中'
    case 'in_review':
      return '待验收'
    case 'done':
      return '已完成'
    case 'cancelled':
      return '已取消'
    default:
      return status
  }
}

function priorityLabel(priority: string): string {
  if (!isZh.value) return priority
  switch (priority) {
    case 'urgent':
      return '紧急'
    case 'high':
      return '高优先级'
    case 'medium':
      return '中优先级'
    case 'low':
      return '低优先级'
    default:
      return priority
  }
}

function formatDate(ts?: number | null): string {
  if (!ts) return isZh.value ? '未设置' : 'Not set'
  return new Date(ts).toLocaleDateString(isZh.value ? 'zh-CN' : 'en-US', {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
  })
}

async function setStatus(status: WorkItemStatus): Promise<void> {
  if (props.item.status === status) return
  const nextProgress = status === 'done' ? 100 : status === 'in_progress' ? Math.max(progressPct.value, 40) : progressPct.value
  await patchWorkItem(props.item.id, { status, progress_pct: nextProgress })
}

const commentDraft = ref('')
interface TaskComment { id: string; author_name: string; body: string; created_at: number }
const comments = ref<TaskComment[]>([])
const commentsLoading = ref(false)
const commentError = ref('')
const pendingComment = ref<{ client_msg_id: string; body: string }>()
const savingComment = ref(false)
const operation = ref<'dispatch' | 'knowledge' | null>(null)
const notice = ref('')
const targetProject = ref('')
const projectOptions = computed(() => projects.value.map((p) => ({ value: p.id, label: p.name })))
const conversationId = ref('')
const conversationOptions = computed(() => workspace.conversations.filter((c) => !c.id.startsWith('dmc_')).map((c) => ({ value: c.id, label: c.title })))
const worker = ref<DirectDispatchSelection>({ enabled: false, nodeId: '', projectId: '', executorKind: 'tinadec_mode', modeVersionId: '', modeSlug: '', externalAgentId: '' })
const commentsUrl = computed(() => `/api/v1/work/items/${encodeURIComponent(props.item.id)}/comments`)
let revision = 0

async function loadComments(): Promise<void> {
  const current = revision
  commentsLoading.value = true
  commentError.value = ''
  try {
    const result = await requestJson<{items: TaskComment[]}>(commentsUrl.value)
    if (current === revision) comments.value = result.items
  } catch (err) {
    if (current === revision) commentError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (current === revision) commentsLoading.value = false
  }
}

async function saveDecision(comment: TaskComment): Promise<void> {
  if (!targetProject.value || operation.value) return
  const current = revision
  const item = props.item
  operation.value = 'knowledge'
  notice.value = ''
  try {
    await createProjectKnowledgeCard(targetProject.value, {
      kind: 'decision', title: item.title, content_md: comment.body,
      source_ref: `work:${item.id}/comments/${comment.id}`, auto_inject: false,
    })
    if (revision === current) notice.value = isZh.value ? '已保存到项目知识库' : 'Saved to project knowledge'
  } catch (err) {
    if (revision === current) notice.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (revision === current) operation.value = null
  }
}

const linkedThread = computed(() => {
  if (!props.item.linked_thread_id) return null
  return allWorkThreads.value.find((t) => t.thread_id === props.item.linked_thread_id) ?? null
})

function jumpToLinkedThread(): void {
  if (!props.item.linked_thread_id) return
  if (linkedThread.value) {
    workspace.openWorkThreadInChat(linkedThread.value.parent_conversation_id, linkedThread.value.thread_id)
    emit('close')
  } else if (conversationId.value) {
    workspace.openWorkThreadInChat(conversationId.value, props.item.linked_thread_id)
    emit('close')
  }
}

const unlinkedThread = ref('')
async function spawnWorkThreadForIssue(comment?: TaskComment): Promise<void> {
  const target = worker.value
  const convId = conversationId.value
  if (operation.value || !convId || (!target.enabled && !unlinkedThread.value)) return
  const current = revision
  const item = props.item
  const entry = activeChannelEntryId.value
  notice.value = ''
  operation.value = 'dispatch'
  try {
    if (!unlinkedThread.value) {
      const text = comment?.body ?? item.description_md
      const mention = /^@([^\s]+)\s/u.exec(text)?.[1]
      const matches = mention ? syncedCompanions.value.filter((comp) => comp.name === mention && comp.node_id === target.nodeId && comp.online && !comp.paused && comp.sync_enabled) : []
      if (mention && matches.length !== 1) throw new Error(isZh.value ? '请确认所选节点上有唯一同名的在线伙伴' : 'Select a worker with exactly one available companion of this name')
      const res = await createConversationWorkThread(convId, {
        title: item.title, node_id: target.nodeId, project_id: target.projectId,
        root_message_id: convId === item.source_conversation_id ? item.source_message_ids?.[0] : undefined,
        executor_kind: target.executorKind,
        mode_version_id: target.executorKind === 'tinadec_mode' ? target.modeVersionId : undefined,
        mode_slug: target.executorKind === 'tinadec_mode' ? target.modeSlug : undefined,
        external_agent_id: target.executorKind === 'external_cli' ? target.externalAgentId : undefined,
        actor_companion_id: matches[0]?.companion_id,
        text: `${item.id}: ${item.title}\n${text}`.trim(),
      })
      if (entry !== activeChannelEntryId.value) return
      if (current === revision) unlinkedThread.value = res.thread.thread_id
      await linkThread(item, res.thread.thread_id)
    } else await linkThread(item, unlinkedThread.value)
    if (current !== revision) return
    unlinkedThread.value = ''
    notice.value = isZh.value ? '已派发，点击工作子会话查看进度' : 'Dispatched. Open the work thread for progress.'
  } catch (err) {
    if (revision === current) notice.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (revision === current) operation.value = null
  }
}

async function linkThread(item: WorkItemDto, threadId: string): Promise<void> {
  await patchWorkItem(item.id, {
    linked_thread_id: threadId,
    status: item.status === 'todo' || item.status === 'backlog' ? 'in_progress' : item.status,
  })
  if (workItems.value.find((w) => w.id === item.id)?.linked_thread_id !== threadId) {
    throw new Error(workError.value || (isZh.value ? '已派发，但任务关联失败' : 'Dispatched, but linking to the task failed'))
  }
}

const acceptanceNote = ref('')
const autoArchiveOnApprove = ref(true)
const acceptanceNotice = ref('')
const previewUrlDraft = ref('')
const editingPreviewUrl = ref(false)
const previewExpanded = ref(false)

const wakeups = computed(() => wakeupsByWorkItemId.value[props.item.id] ?? [])
const wakeupKind = ref<WakeupTriggerKind>('scheduled_at')
const wakeupPrompt = ref('')
const wakeupMinutes = ref('30')
const wakeupWatchId = ref('')
const wakeupKindOptions = computed(() =>
  WakeupTriggerKindValues.map((k) => ({
    value: k,
    label:
      k === 'scheduled_at'
        ? isZh.value
          ? '定时唤醒'
          : 'Scheduled'
        : k === 'dependency_resolved'
          ? isZh.value
            ? '依赖完成唤醒'
            : 'Dependency Resolved'
          : isZh.value
            ? 'CI 完成唤醒'
            : 'CI Finished',
  })),
)

const contextPackOpen = ref(false)
const contextPack = computed(() => contextPackByWorkItemId.value[props.item.id] ?? null)

watch(
  [() => props.item.id, activeChannelEntryId],
  ([id]) => {
    revision++
    comments.value = []
    commentDraft.value = ''
    pendingComment.value = undefined
    savingComment.value = false
    unlinkedThread.value = ''
    operation.value = null
    notice.value = ''
    worker.value.enabled = false
    targetProject.value = props.item.project_id ?? ''
    conversationId.value = conversationOptions.value.find((c) => c.value === props.item.source_conversation_id)?.value ?? ''
    acceptanceNote.value = ''
    acceptanceNotice.value = ''
    previewExpanded.value = false
    editingPreviewUrl.value = false
    previewUrlDraft.value = props.item.preview_url ?? ''
    if (id) {
      void loadWorkItemWakeups(id)
      void loadComments()
      if (!projects.value.length) void loadProjects(workspace.activeBackendSpaceId)
    }
  },
  { immediate: true },
)

async function savePreviewUrl(): Promise<void> {
  const url = previewUrlDraft.value.trim()
  await patchWorkItem(props.item.id, { preview_url: url || null })
  editingPreviewUrl.value = false
}

async function setAcceptance(decision: WorkItemAcceptanceStatus): Promise<void> {
  const res = await submitWorkItemAcceptance(props.item.id, {
    decision,
    comment_md: acceptanceNote.value.trim() || undefined,
    auto_archive_thread: decision === 'approved' ? autoArchiveOnApprove.value : undefined,
    auto_rerun_on_reject: decision === 'changes_requested' ? true : undefined,
  })
  acceptanceNote.value = ''
  if (res.rerun_dispatch_id) {
    acceptanceNotice.value = isZh.value
      ? `已退回并在同线程入队续跑 (${res.rerun_dispatch_id})`
      : `Changes requested and re-queued on same thread (${res.rerun_dispatch_id})`
  } else if (res.archived_thread_id) {
    acceptanceNotice.value = isZh.value
      ? `验收通过并已归档线程 (${res.archived_thread_id})`
      : `Approved and archived thread (${res.archived_thread_id})`
  } else {
    acceptanceNotice.value = isZh.value ? '验收状态已更新' : 'Acceptance updated'
  }
}

async function submitWakeup(): Promise<void> {
  const prompt = wakeupPrompt.value.trim()
  if (!prompt) return
  const mins = Math.max(1, Number.parseInt(wakeupMinutes.value, 10) || 30)
  await createWorkItemWakeup(props.item.id, {
    trigger_kind: wakeupKind.value,
    trigger_at: wakeupKind.value === 'scheduled_at' ? Date.now() + mins * 60_000 : undefined,
    watch_work_item_id: wakeupKind.value === 'dependency_resolved' ? wakeupWatchId.value.trim() || undefined : undefined,
    prompt_md: prompt,
  })
  wakeupPrompt.value = ''
  wakeupWatchId.value = ''
}

async function removeWakeup(wakeupId: string): Promise<void> {
  await cancelWorkItemWakeup(props.item.id, wakeupId)
}

async function toggleContextPack(): Promise<void> {
  contextPackOpen.value = !contextPackOpen.value
  if (contextPackOpen.value) {
    await loadWorkItemContextPack(props.item.id)
  }
}

async function submitComment(): Promise<void> {
  const body = commentDraft.value.trim()
  if (!body || savingComment.value || commentsLoading.value) return
  if (pendingComment.value?.body !== body) pendingComment.value = { client_msg_id: crypto.randomUUID(), body }
  const current = revision
  savingComment.value = true
  commentError.value = ''
  try {
    const saved = await requestJson<TaskComment>(commentsUrl.value, { method: 'POST', body: pendingComment.value })
    if (current !== revision) return
    if (!comments.value.some((c) => c.id === saved.id)) comments.value.push(saved)
    pendingComment.value = undefined
    if (commentDraft.value.trim() === body) commentDraft.value = ''
  } catch (err) {
    if (current === revision) commentError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (current === revision) savingComment.value = false
  }
}
</script>

<template>
  <article
    class="work-detail-panel"
    :class="[`mode-${mode}`, { 'work-detail-focus-island': mode === 'focus' }]"
    :data-mode="mode"
    :data-work-item-id="item.id"
    :data-testid="mode === 'focus' ? 'work-detail-focus-view' : 'work-detail-drawer-view'"
  >
    <header class="work-detail-header">
      <div class="work-detail-head-left">
        <button
          v-if="mode === 'focus'"
          type="button"
          class="work-detail-back-btn"
          data-testid="work-detail-back-btn"
          @click="emit('close')"
        >
          <ArrowLeft :size="14" aria-hidden="true" />
          <span>{{ resolvedBackLabel }}</span>
        </button>

        <div class="work-detail-title-wrap">
          <ListTodo :size="14" class="work-detail-accent-icon" aria-hidden="true" />
          <span class="work-detail-id">{{ item.id }}</span>
        </div>
      </div>

      <div class="work-detail-head-actions">
        <button
          v-if="mode === 'drawer'"
          type="button"
          class="work-detail-icon-btn"
          :title="isZh ? '切换为层级推进' : 'Switch to focus layer'"
          :aria-label="isZh ? '切换为层级推进' : 'Switch to focus layer'"
          data-testid="work-detail-expand-focus-btn"
          @click="emit('expand-focus')"
        >
          <Maximize2 :size="14" aria-hidden="true" />
        </button>

        <button
          v-else
          type="button"
          class="work-detail-icon-btn"
          :title="isZh ? '切换为侧边分栏' : 'Switch to split drawer'"
          :aria-label="isZh ? '切换为侧边分栏' : 'Switch to split drawer'"
          data-testid="work-detail-dock-right-btn"
          @click="emit('dock-right')"
        >
          <PanelRight :size="14" aria-hidden="true" />
        </button>

        <button
          type="button"
          class="work-detail-icon-btn"
          :title="isZh ? '关闭详情' : 'Close detail'"
          :aria-label="isZh ? '关闭详情' : 'Close detail'"
          data-testid="work-detail-close"
          @click="emit('close')"
        >
          <X :size="14" aria-hidden="true" />
        </button>
      </div>
    </header>

    <div class="work-detail-scroll">
      <div class="work-detail-content">
        <div class="work-detail-hero">
          <div class="work-detail-pills">
            <span class="work-meta-pill work-meta-pill--status" :data-status="item.status">
              <CheckCircle2 v-if="item.status === 'done'" :size="12" aria-hidden="true" />
              <Clock v-else-if="item.status === 'in_progress'" :size="12" aria-hidden="true" />
              <Circle v-else :size="12" aria-hidden="true" />
              <span>{{ statusLabel(item.status) }}</span>
            </span>
            <span class="work-meta-pill">{{ priorityLabel(item.priority) }}</span>
            <span class="work-meta-pill">{{ progressPct }}%</span>
            <span v-if="item.issue_kind" class="work-meta-pill" data-testid="work-detail-issue-kind">
              {{ item.issue_kind }}
            </span>
            <span v-if="item.parent_id" class="work-meta-pill" data-testid="work-detail-parent-id">
              {{ isZh ? '父任务' : 'Parent' }}: {{ item.parent_id }}
            </span>
            <span v-if="item.invoke_scope" class="work-meta-pill" data-testid="work-detail-invoke-scope">
              <Shield :size="11" aria-hidden="true" />
              <span>{{ invokeScopeLabel(item.invoke_scope, isZh) }}</span>
            </span>
          </div>

          <h2 class="work-detail-title" data-testid="work-detail-title">{{ item.title }}</h2>
        </div>

        <!-- Subtle tonal metadata strip (zero nested box-in-box borders) -->
        <dl class="work-detail-meta-strip">
          <div class="work-meta-cell">
            <dt>
              <UserRound :size="12" aria-hidden="true" />
              <span>{{ isZh ? '负责人' : 'Assignee' }}</span>
            </dt>
            <dd>{{ assigneeLabel }}</dd>
          </div>
          <div class="work-meta-cell">
            <dt>
              <Calendar :size="12" aria-hidden="true" />
              <span>{{ isZh ? '更新时间' : 'Updated' }}</span>
            </dt>
            <dd>{{ formatDate(item.updated_at) }}</dd>
          </div>
          <div class="work-meta-cell">
            <dt>
              <Clock :size="12" aria-hidden="true" />
              <span>{{ isZh ? '计划进度' : 'Progress' }}</span>
            </dt>
            <dd>
              <div class="work-progress-track" role="progressbar" :aria-valuenow="progressPct" aria-valuemin="0" aria-valuemax="100">
                <div class="work-progress-fill" :style="{ width: `${progressPct}%` }" />
              </div>
            </dd>
          </div>
        </dl>

        <!-- Quick status segmented strip -->
        <section class="work-detail-section">
          <h3 class="work-detail-section-title">{{ isZh ? '状态流转' : 'Status' }}</h3>
          <div class="work-status-row" role="group" :aria-label="isZh ? '状态流转' : 'Status'">
            <button
              v-for="status in WorkItemStatusValues"
              :key="status"
              type="button"
              class="work-status-chip"
              :class="{ 'is-active': item.status === status }"
              :data-testid="`work-detail-status-${status}`"
              @click="setStatus(status)"
            >
              <span>{{ statusLabel(status) }}</span>
            </button>
          </div>
        </section>

        <!-- Description -->
        <section class="work-detail-section">
          <h3 class="work-detail-section-title">{{ isZh ? '详细说明' : 'Description' }}</h3>
          <div v-if="item.description_md" class="work-detail-body">
            <MarkdownRender :content="item.description_md" />
          </div>
          <p v-else class="work-detail-empty">
            {{ isZh ? '暂无详细描述。' : 'No description provided yet.' }}
          </p>
        </section>

        <!-- Labels -->
        <section v-if="item.labels.length > 0" class="work-detail-section">
          <h3 class="work-detail-section-title">
            <Tag :size="12" aria-hidden="true" />
            <span>{{ isZh ? '标签' : 'Labels' }}</span>
          </h3>
          <div class="work-label-row">
            <span v-for="label in item.labels" :key="label" class="work-label-pill">
              #{{ label }}
            </span>
          </div>
        </section>

        <!-- Linked SCM -->
        <section v-if="linkedScm.length > 0" class="work-detail-section">
          <h3 class="work-detail-section-title">{{ isZh ? '关联代码提交' : 'Linked SCM' }}</h3>
          <ul class="work-scm-list">
            <li v-for="link in linkedScm" :key="link.id" class="work-scm-row">
              <span>{{ link.provider }} #{{ link.external_number }}</span>
              <span v-if="link.ci_status" class="work-meta-pill">CI: {{ link.ci_status }}</span>
            </li>
          </ul>
        </section>

        <!-- Git Branch, PR, CI & Linked Work Thread Delivery Bar -->
        <section class="work-detail-section" data-testid="work-detail-delivery-bar">
          <h3 class="work-detail-section-title">
            <GitBranch :size="12" aria-hidden="true" />
            <span>{{ isZh ? '代码交付与工作线程' : 'Delivery & Work Thread' }}</span>
          </h3>
          <div class="work-delivery-pills">
            <span v-if="item.git_branch" class="work-meta-pill" data-testid="work-detail-git-branch">
              <GitBranch :size="11" aria-hidden="true" />
              <span>{{ item.git_branch }}</span>
            </span>
            <a
              v-if="item.pr_url"
              :href="item.pr_url"
              target="_blank"
              rel="noopener noreferrer"
              class="work-meta-pill work-meta-pill--link"
              data-testid="work-detail-pr-link"
            >
              <GitPullRequest :size="11" aria-hidden="true" />
              <span>{{ isZh ? '查看 Pull Request' : 'Open Pull Request' }}</span>
              <ExternalLink :size="10" aria-hidden="true" />
            </a>
            <a
              v-if="item.preview_url"
              :href="item.preview_url"
              target="_blank"
              rel="noopener noreferrer"
              class="work-meta-pill work-meta-pill--link"
              data-testid="work-detail-preview-link"
            >
              <Globe :size="11" aria-hidden="true" />
              <span>{{ isZh ? '打开在线预览' : 'Open Live Preview' }}</span>
              <ExternalLink :size="10" aria-hidden="true" />
            </a>
            <button
              v-if="item.preview_url"
              type="button"
              class="work-meta-pill"
              data-testid="work-detail-preview-embed-toggle"
              @click="previewExpanded = !previewExpanded"
            >
              <span>{{ previewExpanded ? (isZh ? '收起内嵌预览' : 'Hide Inline Preview') : (isZh ? '内嵌预览验收' : 'Inline Preview') }}</span>
            </button>
            <button
              type="button"
              class="work-meta-pill"
              data-testid="work-detail-preview-edit-btn"
              @click="editingPreviewUrl = !editingPreviewUrl"
            >
              <span>{{ item.preview_url ? (isZh ? '修改预览链接' : 'Edit Preview') : (isZh ? '+ 绑定预览链接' : '+ Live Preview') }}</span>
            </button>
            <span
              v-if="item.ci_status"
              class="work-meta-pill work-meta-pill--ci"
              :data-ci="item.ci_status"
              data-testid="work-detail-ci-badge"
            >
              <CheckCircle2 v-if="item.ci_status === 'passed'" :size="11" aria-hidden="true" />
              <XCircle v-else-if="item.ci_status === 'failed'" :size="11" aria-hidden="true" />
              <Clock v-else :size="11" aria-hidden="true" />
              <span>CI {{ item.ci_status }}</span>
            </span>
          </div>

          <form v-if="editingPreviewUrl" class="work-comment-form" data-testid="work-detail-preview-form" @submit.prevent="savePreviewUrl">
            <UiInput
              v-model="previewUrlDraft"
              class="work-comment-input"
              data-testid="work-detail-preview-input"
              placeholder="https://preview.example.com/pr-12"
            />
            <UiButton type="submit" variant="default" size="xs" data-testid="work-detail-preview-save-btn">
              <span>{{ isZh ? '保存' : 'Save' }}</span>
            </UiButton>
          </form>

          <div v-if="previewExpanded && item.preview_url" class="work-preview-embed" data-testid="work-detail-preview-iframe-wrap">
            <iframe
              :src="item.preview_url"
              :title="`${item.title} Live Preview`"
              class="work-preview-iframe"
              sandbox="allow-scripts allow-same-origin allow-forms"
              referrerpolicy="no-referrer"
            />
          </div>

          <div class="work-targets">
            <UiSelectField v-if="!linkedThread" v-model="conversationId" :options="conversationOptions"
              :disabled="Boolean(operation || unlinkedThread)" :placeholder="isZh ? '选择结果回传会话' : 'Conversation for results'" />
            <ComposerDispatchCapsule v-if="!item.linked_thread_id && !unlinkedThread" v-model="worker" :locale="locale"
              :disabled="Boolean(operation)" @pick-companion="commentDraft = `@${$event} ${commentDraft}`"
              @connect="workspace.openAutomationView()" />
          </div>
          <p v-if="notice" role="status" class="work-detail-empty">{{ notice }}</p>
          <div class="work-thread-link-row" data-testid="work-detail-linked-thread">
            <UiButton
              v-if="item.linked_thread_id"
              variant="outline"
              size="xs"
              data-testid="work-detail-jump-thread-btn"
              :disabled="!linkedThread && !conversationId"
              @click="jumpToLinkedThread"
            >
              <MessageSquare :size="12" aria-hidden="true" />
              <span>{{ isZh ? `跳转工作子会话 (${item.linked_thread_id})` : `Jump to Work Thread (${item.linked_thread_id})` }}</span>
            </UiButton>
            <UiButton
              v-else
              variant="outline"
              size="xs"
              data-testid="work-detail-spawn-thread-btn"
              :disabled="Boolean(operation) || !conversationId || (!worker.enabled && !unlinkedThread)"
              @click="spawnWorkThreadForIssue()"
            >
              <Bot :size="12" aria-hidden="true" />
              <span>{{ unlinkedThread ? (isZh ? '重试关联已派发的会话' : 'Retry linking existing thread') : (isZh ? '派发新工作子会话' : 'Dispatch Work Thread') }}</span>
            </UiButton>
          </div>
        </section>

        <!-- Human Acceptance Gate Controls (HiFox Review Loop) -->
        <section class="work-detail-section" data-testid="work-detail-acceptance-gate">
          <h3 class="work-detail-section-title">
            <ShieldCheck :size="12" aria-hidden="true" />
            <span>{{ isZh ? '人工验收与返工闭环' : 'Human Acceptance & Re-run Loop' }}</span>
          </h3>
          <UiInput
            v-model="acceptanceNote"
            data-testid="work-detail-acceptance-comment"
            :placeholder="isZh ? '填写验收意见或退回修改要求…' : 'Add acceptance feedback or change requests…'"
          />
          <label class="work-detail-check">
            <input v-model="autoArchiveOnApprove" type="checkbox" data-testid="work-detail-auto-archive" />
            <span>{{ isZh ? '验收通过后自动归档关联工作子线程' : 'Auto-archive linked work thread on approve' }}</span>
          </label>
          <div class="work-acceptance-row">
            <span class="work-meta-pill" data-testid="work-detail-acceptance-status">
              {{ item.acceptance_status || (isZh ? '待验收' : 'pending') }}
            </span>
            <UiButton
              variant="default"
              size="xs"
              data-testid="work-detail-accept-approve"
              @click="setAcceptance('approved')"
            >
              <Check :size="12" aria-hidden="true" />
              <span>{{ isZh ? '验收通过并完成' : 'Approve & Complete' }}</span>
            </UiButton>
            <UiButton
              variant="outline"
              size="xs"
              data-testid="work-detail-accept-changes"
              @click="setAcceptance('changes_requested')"
            >
              <RotateCcw :size="12" aria-hidden="true" />
              <span>{{ isZh ? '退回修改并续跑' : 'Request Changes & Re-run' }}</span>
            </UiButton>
          </div>
          <p v-if="acceptanceNotice" class="work-detail-notice" data-testid="work-detail-acceptance-notice">
            {{ acceptanceNotice }}
          </p>
        </section>

        <!-- Per-Issue Wakeups (Multica) -->
        <section class="work-detail-section" data-testid="work-detail-wakeups">
          <h3 class="work-detail-section-title">
            <BellRing :size="12" aria-hidden="true" />
            <span>{{ isZh ? '任务唤醒触发器 (Wakeups)' : 'Issue Wakeups' }}</span>
          </h3>

          <form class="work-wakeup-form" data-testid="work-detail-wakeup-form" @submit.prevent="submitWakeup">
            <UiSelectField
              :value="wakeupKind"
              :options="wakeupKindOptions"
              data-testid="work-detail-wakeup-kind"
              @change="wakeupKind = $event as WakeupTriggerKind"
            />
            <UiInput
              v-if="wakeupKind === 'scheduled_at'"
              v-model="wakeupMinutes"
              data-testid="work-detail-wakeup-mins"
              :placeholder="isZh ? '延迟分钟数 (默认30)' : 'Minutes from now (30)'"
            />
            <UiInput
              v-else-if="wakeupKind === 'dependency_resolved'"
              v-model="wakeupWatchId"
              data-testid="work-detail-wakeup-watch-id"
              :placeholder="isZh ? '监听前置任务 ID (wrk_...)' : 'Watch work item ID (wrk_...)'"
            />
            <UiInput
              v-model="wakeupPrompt"
              data-testid="work-detail-wakeup-prompt"
              :placeholder="isZh ? '唤醒后执行的指示…' : 'Follow-up prompt when woken…'"
            />
            <UiButton type="submit" variant="outline" size="xs" data-testid="work-detail-wakeup-submit" :disabled="!wakeupPrompt.trim()">
              <span>{{ isZh ? '添加唤醒' : 'Add Wakeup' }}</span>
            </UiButton>
          </form>

          <div v-if="wakeups.length > 0" class="work-comments-list">
            <div v-for="w in wakeups" :key="w.id" class="work-comment-item" :data-testid="`work-wakeup-${w.id}`">
              <div class="work-comment-head">
                <span class="work-meta-pill">{{ w.trigger_kind }}</span>
                <span class="work-meta-pill">{{ w.status }}</span>
                <button
                  v-if="w.status === 'pending'"
                  type="button"
                  class="work-detail-icon-btn"
                  :title="isZh ? '取消唤醒' : 'Cancel wakeup'"
                  @click="removeWakeup(w.id)"
                >
                  <Trash2 :size="12" aria-hidden="true" />
                </button>
              </div>
              <p class="work-comment-body">{{ w.prompt_md }}</p>
            </div>
          </div>
        </section>

        <!-- Dispatch Context Pack Preview (Qoder Repo Wiki + Living Memory) -->
        <section class="work-detail-section" data-testid="work-detail-context-pack">
          <div class="work-context-head">
            <h3 class="work-detail-section-title">
              <BookOpen :size="12" aria-hidden="true" />
              <span>{{ isZh ? '派发上下文包 (Context Pack)' : 'Dispatch Context Pack' }}</span>
            </h3>
            <UiButton variant="ghost" size="xs" data-testid="work-detail-context-pack-toggle" @click="toggleContextPack">
              <span>{{ contextPackOpen ? (isZh ? '收起' : 'Hide') : (isZh ? '预览注入上下文' : 'Preview Context Pack') }}</span>
            </UiButton>
          </div>
          <div v-if="contextPackOpen && contextPack" class="work-context-body" data-testid="work-detail-context-pack-body">
            <div class="work-delivery-pills">
              <span class="work-meta-pill">{{ isZh ? '知识卡片' : 'Knowledge' }}: {{ contextPack.knowledge_cards.length }}</span>
              <span class="work-meta-pill">{{ isZh ? '关联资产' : 'Assets' }}: {{ contextPack.recent_assets.length }}</span>
              <span class="work-meta-pill">{{ isZh ? '子任务' : 'Subtasks' }}: {{ contextPack.subtask_titles.length }}</span>
              <span v-if="contextPack.require_spec_review" class="work-meta-pill">Spec Gate</span>
            </div>
            <pre class="work-context-pre">{{ contextPack.assembled_prompt_md }}</pre>
          </div>
        </section>

        <section class="work-detail-section" data-testid="work-detail-comment-stream">
          <h3 class="work-detail-section-title">
            <MessageSquare :size="12" aria-hidden="true" />
            <span>{{ isZh ? '任务讨论' : 'Task discussion' }}</span>
            <UiButton size="xs" variant="ghost" :disabled="commentsLoading || savingComment" @click="loadComments">{{ isZh ? '刷新' : 'Refresh' }}</UiButton>
          </h3>
          <p v-if="commentError" role="alert">{{ commentError }}</p>
          <UiSelectField v-if="projectOptions.length && comments.length" v-model="targetProject" :options="projectOptions"
            :placeholder="isZh ? '选择保存决策的项目' : 'Choose project for decisions'" />

          <div v-if="comments.length > 0" class="work-comments-list">
            <div
              v-for="cmt in comments"
              :key="cmt.id"
              class="work-comment-item"
              :data-testid="`work-comment-${cmt.id}`"
            >
              <div class="work-comment-head">
                <strong>{{ cmt.author_name }}</strong>
                <time>{{ formatDate(cmt.created_at) }}</time>
              </div>
              <p class="work-comment-body">{{ cmt.body }}</p>
              <UiButton v-if="targetProject" variant="ghost" size="xs" :disabled="Boolean(operation)" @click="saveDecision(cmt)">{{ isZh ? '保存为项目决策' : 'Save as decision' }}</UiButton>
              <UiButton v-if="!item.linked_thread_id && worker.enabled && conversationId && !unlinkedThread" variant="ghost" size="xs" :disabled="Boolean(operation)" @click="spawnWorkThreadForIssue(cmt)">{{ isZh ? '按此评论派发' : 'Dispatch this comment' }}</UiButton>
            </div>
          </div>
          <p v-else class="work-detail-empty">
            {{ commentsLoading ? (isZh ? '加载中…' : 'Loading…') : (isZh ? '暂无评论' : 'No comments yet') }}
          </p>

          <form class="work-comment-form" @submit.prevent="submitComment">
            <UiInput
              v-model="commentDraft"
              class="work-comment-input"
              data-testid="work-detail-comment-input"
              :placeholder="isZh ? '添加评论，派发前需单独确认' : 'Add a comment. Dispatch is a separate action.'"
            />
            <UiButton
              type="submit"
              variant="default"
              size="xs"
              :disabled="!commentDraft.trim() || commentsLoading || savingComment"
              data-testid="work-detail-comment-submit"
            >
              <Send :size="12" aria-hidden="true" />
              <span>{{ isZh ? '发送' : 'Send' }}</span>
            </UiButton>
          </form>
        </section>
      </div>
    </div>
  </article>
</template>

<style scoped>
.work-targets { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.work-detail-panel {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  height: 100%;
  overflow: hidden;
}

/* Structured Work-Item Detail Focus: restrained Large Island Card floating
   over the immersive canvas with 12px radius, soft shadow, and breathing margin. */
.work-detail-panel.mode-focus {
  width: 100%;
  max-width: 840px;
  margin: 0 auto;
  border-radius: var(--radius-island, 12px);
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  box-shadow: var(--shadow-card-subtle);
}

.work-detail-header {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 0 10px;
  border-bottom: 1px solid var(--border-muted, var(--border-card));
}

.work-detail-panel.mode-focus .work-detail-header {
  padding: 12px 18px;
}

.work-detail-head-left {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.work-detail-back-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 9px;
  border-radius: var(--radius-control, 6px);
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-primary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  flex-shrink: 0;
  transition: background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.work-detail-back-btn svg {
  flex-shrink: 0;
}

.work-detail-back-btn:hover {
  background: var(--surface-hover);
}

.work-detail-title-wrap {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.work-detail-accent-icon {
  color: var(--accent-primary);
  flex-shrink: 0;
}

.work-detail-id {
  font-family: var(--font-mono);
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.work-detail-head-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.work-detail-icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border: 1px solid transparent;
  border-radius: var(--radius-control, 6px);
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  flex-shrink: 0;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.work-detail-icon-btn svg {
  flex-shrink: 0;
}

.work-detail-icon-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.work-detail-scroll {
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  padding: 14px 2px 16px;
}

.work-detail-panel.mode-focus .work-detail-scroll {
  padding: 22px 26px 28px;
}

.work-detail-content {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.work-detail-hero {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.work-detail-pills {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.work-meta-pill {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--surface-hover) 78%, transparent);
  font-size: 11px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
}

.work-meta-pill svg {
  flex-shrink: 0;
}

.work-meta-pill--status[data-status='done'] {
  color: var(--accent-success, var(--accent-primary));
}

.work-meta-pill--status[data-status='in_progress'] {
  color: var(--accent-primary);
}

.work-detail-title {
  margin: 0;
  font-size: 18px;
  font-weight: 650;
  line-height: 1.35;
  color: var(--text-primary);
}

.work-detail-panel.mode-drawer .work-detail-title {
  font-size: 15px;
}

/* Gentle tonal strip — avoids nested box-in-box borders */
.work-detail-meta-strip {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px;
  margin: 0;
  padding: 12px 14px;
  border-radius: 10px;
  background: color-mix(in srgb, var(--surface-raised) 70%, transparent);
}

.work-detail-panel.mode-drawer .work-detail-meta-strip {
  grid-template-columns: 1fr;
  gap: 10px;
}

.work-meta-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.work-meta-cell dt {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  font-size: 11px;
  font-weight: 500;
  color: var(--text-muted);
  white-space: nowrap;
}

.work-meta-cell dt svg {
  flex-shrink: 0;
}

.work-meta-cell dd {
  margin: 0;
  font-size: 12.5px;
  font-weight: 500;
  color: var(--text-primary);
}

.work-progress-track {
  width: 100%;
  height: 6px;
  margin-top: 4px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--border-card) 80%, transparent);
  overflow: hidden;
}

.work-progress-fill {
  height: 100%;
  border-radius: 999px;
  background: var(--accent-primary);
  transition: width 200ms var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.work-detail-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-top: 14px;
  border-top: 1px solid color-mix(in srgb, var(--border-muted, var(--border-card)) 75%, transparent);
}

.work-detail-section-title {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  margin: 0;
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.03em;
  text-transform: uppercase;
  color: var(--text-muted);
  white-space: nowrap;
}

.work-detail-section-title svg {
  flex-shrink: 0;
}

.work-status-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.work-status-chip {
  display: inline-flex;
  align-items: center;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    border-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.work-status-chip:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.work-status-chip.is-active {
  background: var(--surface-selected);
  border-color: var(--accent-primary);
  color: var(--text-primary);
  font-weight: 600;
}

.work-detail-body {
  font-size: 13.5px;
  line-height: 1.65;
  color: var(--text-primary);
}

.work-detail-empty {
  margin: 0;
  font-size: 12.5px;
  color: var(--text-muted);
}

.work-label-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.work-label-pill {
  padding: 2px 8px;
  border-radius: 6px;
  background: color-mix(in srgb, var(--surface-hover) 72%, transparent);
  font-size: 11.5px;
  color: var(--text-secondary);
}

.work-scm-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.work-scm-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12.5px;
  color: var(--text-primary);
}

.work-delivery-pills,
.work-thread-link-row,
.work-acceptance-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.work-meta-pill--link {
  text-decoration: underline;
  color: var(--text-primary);
}

.work-meta-pill--ci[data-ci='passed'] {
  color: var(--accent-success);
}

.work-meta-pill--ci[data-ci='failed'] {
  color: var(--accent-danger);
}

.work-comments-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.work-comment-item {
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--surface-raised);
  border: 1px solid var(--border-card);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.work-comment-head {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
}

.work-comment-body {
  margin: 0;
  font-size: 12.5px;
  color: var(--text-secondary);
}

.work-comment-form {
  display: flex;
  align-items: center;
  gap: 6px;
}

.work-comment-input {
  flex: 1 1 auto;
}

.work-detail-check {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.work-detail-notice {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.work-wakeup-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.work-context-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.work-context-body {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.work-context-pre {
  margin: 0;
  padding: 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-family: var(--font-mono);
  font-size: 11px;
  line-height: 1.45;
  white-space: pre-wrap;
  max-height: 220px;
  overflow-y: auto;
  color: var(--text-secondary);
}

.work-preview-embed {
  width: 100%;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  overflow: hidden;
  background: var(--surface-raised);
}

.work-preview-iframe {
  display: block;
  width: 100%;
  height: 320px;
  border: 0;
}
</style>
