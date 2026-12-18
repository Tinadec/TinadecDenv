<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  ArrowLeft,
  Bot,
  Calendar,
  Check,
  CheckCircle2,
  Circle,
  Clock,
  ExternalLink,
  GitBranch,
  GitPullRequest,
  ListTodo,
  Maximize2,
  MessageSquare,
  PanelRight,
  RotateCcw,
  Send,
  ShieldCheck,
  Tag,
  UserRound,
  X,
  XCircle,
} from '@lucide/vue'
import {
  WorkItemStatusValues,
  type WorkItemAcceptanceStatus,
  type WorkItemDto,
  type WorkItemStatus,
} from '@denv/ui-core/generated/contracts.gen'
import { MarkdownRender } from '@denv/chat-kit'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { addWorkItemComment, commentsByWorkItemId } from '../lib/projects'
import { patchWorkItem, workScmLinks } from '../lib/work'
import {
  allWorkThreads,
  catalogNodes,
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
const comments = computed(() => commentsByWorkItemId.value[props.item.id] ?? [])

const linkedThread = computed(() => {
  if (!props.item.linked_thread_id) return null
  return allWorkThreads.value.find((t) => t.thread_id === props.item.linked_thread_id) ?? null
})

function jumpToLinkedThread(): void {
  if (!props.item.linked_thread_id) return
  if (linkedThread.value) {
    workspace.openWorkThreadInChat(linkedThread.value.parent_conversation_id, linkedThread.value.thread_id)
    emit('close')
  } else if (workspace.activeConvId) {
    workspace.openWorkThreadInChat(workspace.activeConvId, props.item.linked_thread_id)
    emit('close')
  }
}

async function spawnWorkThreadForIssue(): Promise<void> {
  const convId = workspace.activeConvId || workspace.conversations[0]?.id || 'cnv_default'
  const nodeId = catalogNodes.value[0]?.node_id || 'node_local'
  const res = await createConversationWorkThread(convId, {
    title: props.item.title,
    node_id: nodeId,
    project_id: props.item.project_id || 'prj_default',
    executor_kind: 'tinadec_mode',
    mode_slug: 'team',
    text: `Work on issue ${props.item.id}: ${props.item.title}`,
  })
  await patchWorkItem(props.item.id, {
    linked_thread_id: res.thread.thread_id,
    status: props.item.status === 'todo' || props.item.status === 'backlog' ? 'in_progress' : props.item.status,
  })
}

async function setAcceptance(decision: WorkItemAcceptanceStatus): Promise<void> {
  await patchWorkItem(props.item.id, {
    acceptance_status: decision,
    ...(decision === 'approved' ? { status: 'done', progress_pct: 100 } : {}),
    ...(decision === 'changes_requested' ? { status: 'in_progress' } : {}),
  })
}

async function submitComment(): Promise<void> {
  const text = commentDraft.value.trim()
  if (!text) return
  commentDraft.value = ''
  const mentionMatch = /@([\w.-]+)/.exec(text)
  const dispatchedTarget = mentionMatch ? `@${mentionMatch[1]}` : undefined
  addWorkItemComment(props.item.id, {
    authorId: workspace.selfUserId || 'usr_self',
    authorName: workspace.principalName(workspace.selfUserId) || 'You',
    authorKind: 'human',
    body: text,
    dispatchedTarget,
  })
  if (mentionMatch) {
    const convId = workspace.activeConvId || workspace.conversations[0]?.id || 'cnv_default'
    const nodeId = catalogNodes.value[0]?.node_id || 'node_local'
    await createConversationWorkThread(convId, {
      title: `${props.item.title} (${dispatchedTarget})`,
      node_id: nodeId,
      project_id: props.item.project_id || 'prj_default',
      executor_kind: 'tinadec_mode',
      mode_slug: 'team',
      text,
    })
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

          <div class="work-thread-link-row" data-testid="work-detail-linked-thread">
            <UiButton
              v-if="item.linked_thread_id"
              variant="outline"
              size="xs"
              data-testid="work-detail-jump-thread-btn"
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
              @click="spawnWorkThreadForIssue"
            >
              <Bot :size="12" aria-hidden="true" />
              <span>{{ isZh ? '派发新工作子会话' : 'Dispatch Work Thread' }}</span>
            </UiButton>
          </div>
        </section>

        <!-- Human Acceptance Gate Controls -->
        <section class="work-detail-section" data-testid="work-detail-acceptance-gate">
          <h3 class="work-detail-section-title">
            <ShieldCheck :size="12" aria-hidden="true" />
            <span>{{ isZh ? '人工验收门控' : 'Human Acceptance Gate' }}</span>
          </h3>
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
              <span>{{ isZh ? '退回修改' : 'Request Changes' }}</span>
            </UiButton>
          </div>
        </section>

        <!-- Human + AI Comment Stream with @ Dispatch -->
        <section class="work-detail-section" data-testid="work-detail-comment-stream">
          <h3 class="work-detail-section-title">
            <MessageSquare :size="12" aria-hidden="true" />
            <span>{{ isZh ? '人机协作评论流 (@直接派活)' : 'Human & AI Comment Stream (@ Dispatch)' }}</span>
          </h3>

          <div v-if="comments.length > 0" class="work-comments-list">
            <div
              v-for="cmt in comments"
              :key="cmt.id"
              class="work-comment-item"
              :data-testid="`work-comment-${cmt.id}`"
            >
              <div class="work-comment-head">
                <strong>{{ cmt.author_name }}</strong>
                <span v-if="cmt.dispatched_target" class="work-meta-pill">
                  {{ isZh ? `已派发 ${cmt.dispatched_target}` : `Dispatched ${cmt.dispatched_target}` }}
                </span>
              </div>
              <p class="work-comment-body">{{ cmt.body }}</p>
            </div>
          </div>
          <p v-else class="work-detail-empty">
            {{ isZh ? '暂无评论，输入 @伙伴 或反馈即可直接派发执行。' : 'No comments yet. Mention @companion to dispatch directly.' }}
          </p>

          <form class="work-comment-form" @submit.prevent="submitComment">
            <UiInput
              v-model="commentDraft"
              class="work-comment-input"
              data-testid="work-detail-comment-input"
              :placeholder="isZh ? '输入评论，支持 @伙伴 直接派活…' : 'Write a comment or @companion to dispatch…'"
            />
            <UiButton
              type="submit"
              variant="default"
              size="xs"
              :disabled="!commentDraft.trim()"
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
</style>
