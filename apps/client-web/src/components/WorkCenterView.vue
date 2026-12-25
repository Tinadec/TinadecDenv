<script setup lang="ts">
import { computed, defineAsyncComponent, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  BookOpen,
  Building2,
  ChartGantt,
  Funnel,
  GitPullRequest,
  Kanban,
  LayoutDashboard,
  Plus,
  Table,
  UserCheck,
} from '@lucide/vue'
import { SpatialCanvasBoard, type PromoteToWorkItemDraft } from '@denv/spatial-canvas'
import { UiSelectField } from '@denv/tinadec-ui/ui'
import {
  WorkItemPriorityValues,
  WorkItemStatusValues,
  type BoardDocument,
  type CanvasOpsRequest,
  type CanvasOpsResponse,
  type CreateWorkItemRequest,
  type WorkItemDto,
  type WorkItemPriority,
  type WorkItemStatus,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, channelBearer, session } from '../lib/client'
import { formatWorkPriorityLabel, formatWorkStatusLabel } from '../lib/labels'
import { activeProject, activeProjectId, loadProjects } from '../lib/projects'
import {
  columnItems,
  itemRange,
  loadWorkViews,
  moveItem,
  patchWorkItem,
  workDependencies,
  workError,
  workItems,
  workMilestones,
  workScmLinks,
  workSpan,
} from '../lib/work'
import { allWorkThreads, loadSpaceCatalog } from '../lib/workThreads'
import { useWorkspaceStore } from '../stores/workspace'
import ProjectSidebarPanel from './ProjectSidebarPanel.vue'

const OrgGovernanceView = defineAsyncComponent(() => import('./OrgGovernanceView.vue'))
const ProjectKnowledgeAssetsView = defineAsyncComponent(() => import('./ProjectKnowledgeAssetsView.vue'))
const ProjectPrCiFlowView = defineAsyncComponent(() => import('./ProjectPrCiFlowView.vue'))

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))

const statusOptions = computed(() =>
  WorkItemStatusValues.map((status) => ({
    value: status,
    label: formatWorkStatusLabel(status, isZh.value),
  })),
)

const priorityOptions = computed(() =>
  WorkItemPriorityValues.map((priority) => ({
    value: priority,
    label: formatWorkPriorityLabel(priority, isZh.value),
  })),
)

type WorkTab = 'kanban' | 'table' | 'gantt' | 'pr_ci' | 'canvas' | 'knowledge' | 'org'
const tab = ref<WorkTab>('kanban')
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const activeProjectBoardId = computed(() =>
  activeProject.value ? `brd_${activeProject.value.id}` : 'brd_space_projects',
)

const canvasTransport = computed(() =>
  channelBearer.value || session.accessToken
    ? {
        fetchBoard: (boardId: string) =>
          adapter.rest.call<BoardDocument>('CanvasBoardGet', { path: { boardId } }),
        applyOps: (boardId: string, body: CanvasOpsRequest) =>
          adapter.rest.call<CanvasOpsResponse, CanvasOpsRequest>('CanvasBoardApplyOps', {
            path: { boardId },
            body,
          }),
      }
    : undefined,
)

const filter = ref('')
const newTitle = ref('')
const selected = ref<Set<string>>(new Set())
const batchAssignee = ref('')

const KANBAN_COLUMNS: readonly WorkItemStatus[] = WorkItemStatusValues

// The bar filters the already-loaded view so typing narrows the board without a
// round trip; the server's status/assignee_id/milestone_id/label params cannot
// express a multi-key or free-text query.
const projectScopedItems = computed<WorkItemDto[]>(() => {
  if (activeProjectId.value === 'all') return workItems.value
  return workItems.value.filter(
    (item) => !item.project_id || item.project_id === activeProjectId.value,
  )
})

const filtered = computed<WorkItemDto[]>(() => {
  const tokens = filter.value.split(/\s+/).filter((token) => token !== '')
  return projectScopedItems.value.filter((item) =>
    tokens.every((token) => {
      const separator = token.indexOf(':')
      if (separator < 0) {
        const needle = token.toLowerCase()
        return item.title.toLowerCase().includes(needle) || item.description_md.toLowerCase().includes(needle)
      }
      const key = token.slice(0, separator).toLowerCase()
      const value = token.slice(separator + 1).toLowerCase()
      switch (key) {
        case 'status':
          return item.status.toLowerCase() === value
        case 'priority':
          return item.priority.toLowerCase() === value
        case 'assignee':
          return (item.assignee_id ?? '').toLowerCase() === value
        case 'milestone':
          return (item.milestone_id ?? '').toLowerCase() === value
        case 'label':
          return item.labels.some((label) => label.toLowerCase() === value)
        case 'kind':
          return (item.issue_kind ?? 'task').toLowerCase() === value
        default:
          return item.title.toLowerCase().includes(token.toLowerCase())
      }
    }),
  )
})

function column(status: WorkItemStatus): WorkItemDto[] {
  return columnItems(status).filter((item) => filtered.value.some((row) => row.id === item.id))
}

const ROW_H = 34
const BAR_H = 18
const PAD_X = 16
const PLOT_W = 720
const LABEL_W = 160

const svgWidth = LABEL_W + PLOT_W + PAD_X * 2
const svgHeight = computed(() => Math.max(80, filtered.value.length * ROW_H + 24))

function timeX(ts: number): number {
  const { from, to } = workSpan.value
  return LABEL_W + PAD_X + ((ts - from) / (to - from)) * PLOT_W
}

function barX(item: WorkItemDto): number {
  return timeX(itemRange(item).start)
}

function barW(item: WorkItemDto): number {
  const { start, end } = itemRange(item)
  return Math.max(8, timeX(end) - timeX(start))
}

function barY(index: number): number {
  return 12 + index * ROW_H
}

function rowIndex(id: string): number {
  return filtered.value.findIndex((item) => item.id === id)
}

const edges = computed(() => {
  const paths: Array<{ id: string; d: string }> = []
  for (const dep of workDependencies.value) {
    const fromIndex = rowIndex(dep.predecessor_id)
    const toIndex = rowIndex(dep.successor_id)
    if (fromIndex < 0 || toIndex < 0) continue
    const from = filtered.value[fromIndex]
    const to = filtered.value[toIndex]
    const x1 = timeX(itemRange(from).end)
    const y1 = barY(fromIndex) + BAR_H / 2
    const x2 = timeX(itemRange(to).start)
    const y2 = barY(toIndex) + BAR_H / 2
    const bend = Math.max(24, Math.abs(x2 - x1) / 2)
    paths.push({
      id: dep.id,
      d: `M ${x1} ${y1} C ${x1 + bend} ${y1}, ${x2 - bend} ${y2}, ${x2} ${y2}`,
    })
  }
  return paths
})

const milestoneMarkers = computed(() =>
  workMilestones.value.map((milestone) => ({
    id: milestone.id,
    title: milestone.title,
    x: timeX(milestone.target_date),
  })),
)

function scmBadge(itemId: string): string | null {
  const link = workScmLinks.value.find((row) => row.work_item_id === itemId)
  if (link === undefined) return null
  const ci = link.ci_status === undefined || link.ci_status === '' ? '' : ` CI:${link.ci_status}`
  return `${link.provider} #${link.external_number}${ci}`
}

const draggingId = ref<string | null>(null)

function onDragStart(itemId: string, event: DragEvent): void {
  draggingId.value = itemId
  event.dataTransfer?.setData('text/plain', itemId)
}

function onDrop(status: WorkItemStatus, beforeId: string | null): void {
  const id = draggingId.value
  draggingId.value = null
  if (id === null || id === beforeId) return
  void moveItem(id, status, beforeId)
}

function toggleSelected(id: string): void {
  const next = new Set(selected.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selected.value = next
}

async function applyBatchAssign(): Promise<void> {
  const assignee = batchAssignee.value.trim()
  if (assignee === '' || selected.value.size === 0) return
  const kind = assignee.startsWith('agt_') ? 'agent' : 'user'
  for (const id of selected.value) {
    await patchWorkItem(id, { assignee_kind: kind, assignee_id: assignee })
  }
  selected.value = new Set()
}

function patchTitle(item: WorkItemDto, event: Event): void {
  const value = (event.target as HTMLInputElement).value.trim()
  if (value === '' || value === item.title) return
  void patchWorkItem(item.id, { title: value })
}

function patchStatus(item: WorkItemDto, value: string): void {
  void patchWorkItem(item.id, { status: value as WorkItemStatus })
}

function patchPriority(item: WorkItemDto, value: string): void {
  void patchWorkItem(item.id, { priority: value as WorkItemPriority })
}

function patchAssignee(item: WorkItemDto, event: Event): void {
  const value = (event.target as HTMLInputElement).value.trim()
  if (value === '') {
    void patchWorkItem(item.id, { assignee_kind: null, assignee_id: null })
    return
  }
  void patchWorkItem(item.id, {
    assignee_kind: value.startsWith('agt_') ? 'agent' : 'user',
    assignee_id: value,
  })
}

async function createItem(custom?: {
  title: string
  description_md?: string
  labels?: string[]
}): Promise<void> {
  const title = (custom?.title ?? newTitle.value).trim()
  if (title === '') return
  if (!custom) newTitle.value = ''
  const projectId = activeProjectId.value !== 'all' ? activeProjectId.value : undefined
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const localItem: WorkItemDto = {
      id: `wrk_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      channel_id: workspace.activeChannelId || 'chn_local',
      project_id: projectId,
      title,
      description_md: custom?.description_md ?? '',
      status: 'todo',
      priority: 'medium',
      progress_pct: 0,
      labels: custom?.labels ?? [],
      board_order: workItems.value.length,
      created_by: workspace.selfUserId || 'usr_self',
      created_at: now,
      updated_at: now,
    }
    workItems.value = [...workItems.value, localItem]
    workError.value = null
    return
  }
  try {
    const created = await adapter.rest.call<WorkItemDto, CreateWorkItemRequest>('WorkItemsCreate', {
      body: {
        title,
        project_id: projectId,
        description_md: custom?.description_md,
        labels: custom?.labels,
      },
    })
    workItems.value = [...workItems.value, created]
    workError.value = null
  } catch (err: unknown) {
    workError.value = err instanceof Error ? err.message : String(err)
  }
}

async function handlePromoteCanvasSelection(draft: PromoteToWorkItemDraft): Promise<void> {
  await createItem({
    title: draft.title,
    description_md: draft.description_md,
    labels: draft.labels,
  })
  tab.value = 'kanban'
}

function handleJumpToWorkThread(threadId: string): void {
  const found = allWorkThreads.value.find((t) => t.thread_id === threadId)
  if (found) {
    workspace.openWorkThreadInChat(found.parent_conversation_id, found.thread_id)
  }
}

onMounted(async () => {
  await Promise.all([
    loadWorkViews(),
    loadProjects(workspace.activeBackendSpaceId),
    workspace.activeBackendSpaceId ? loadSpaceCatalog(workspace.activeBackendSpaceId) : Promise.resolve(),
  ])
})

// A view mounted while signed out has nothing to show; reload it once a bearer
// lands so the board does not stay empty until the next mount.
watch(channelBearer, async (hasBearer) => {
  if (hasBearer) {
    await Promise.all([
      loadWorkViews(),
      loadProjects(workspace.activeBackendSpaceId),
    ])
  }
})
</script>

<template>
  <section class="work-center" data-testid="work-center">
    <div class="work-workbench-shell">
      <ProjectSidebarPanel
        v-show="tab !== 'org'"
        :locale="locale"
        @open-automation="workspace.openAutomationView"
        @open-knowledge="tab = 'knowledge'"
        @open-org="tab = 'org'"
      />

      <div class="work-workbench-main">
        <header class="work-header" :class="{ 'is-org-mode': tab === 'org' }">
          <label v-if="tab !== 'org' && tab !== 'knowledge' && tab !== 'canvas'" class="work-filter" :title="t('work.filterHint')">
            <Funnel class="ui-icon-sm" />
            <input
              v-model="filter"
              class="shell-control work-filter-input"
              data-testid="work-filter-input"
              :placeholder="t('work.filterPlaceholder')"
            />
          </label>

          <nav class="work-tabs" role="tablist" data-testid="work-5-view-tabs">
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-tab-kanban"
              :aria-pressed="tab === 'kanban'"
              @click="tab = 'kanban'"
            >
              <Kanban class="ui-icon" />
              {{ t('work.kanban') }}
            </button>
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-tab-table"
              :aria-pressed="tab === 'table'"
              @click="tab = 'table'"
            >
              <Table class="ui-icon" />
              {{ t('work.table') }}
            </button>
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-tab-gantt"
              :aria-pressed="tab === 'gantt'"
              @click="tab = 'gantt'"
            >
              <ChartGantt class="ui-icon" />
              {{ t('work.gantt') }}
            </button>
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-tab-pr-ci"
              :aria-pressed="tab === 'pr_ci'"
              @click="tab = 'pr_ci'"
            >
              <GitPullRequest class="ui-icon" />
              {{ copy('PR 与 CI 流', 'PR & CI Flow') }}
            </button>
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-tab-canvas"
              :aria-pressed="tab === 'canvas'"
              @click="tab = 'canvas'"
            >
              <LayoutDashboard class="ui-icon" />
              {{ copy('项目画布', 'Project Canvas') }}
            </button>
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-tab-knowledge"
              :aria-pressed="tab === 'knowledge'"
              @click="tab = 'knowledge'"
            >
              <BookOpen class="ui-icon" />
              {{ copy('知识与资产', 'Wiki & Assets') }}
            </button>
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-tab-org"
              :aria-pressed="tab === 'org'"
              @click="tab = 'org'"
            >
              <Building2 class="ui-icon" />
              {{ copy('组织与分权', 'Org & Roles') }}
            </button>
          </nav>

          <div v-if="tab !== 'org' && tab !== 'knowledge' && tab !== 'canvas'" class="work-new">
            <input
              v-model="newTitle"
              class="shell-control work-new-input"
              data-testid="work-new-input"
              :placeholder="t('work.newPlaceholder')"
              @keydown.enter.prevent="createItem()"
            />
            <button type="button" class="shell-button ui-pressable" data-testid="work-new-btn" @click="createItem()">
              <Plus class="ui-icon-sm" />
              {{ t('work.create') }}
            </button>
          </div>
        </header>

        <p v-if="workError" class="work-error" data-testid="work-error">{{ workError }}</p>

        <div v-if="tab === 'kanban'" class="kanban-board" data-testid="kanban-board">
          <div
            v-for="status in KANBAN_COLUMNS"
            :key="status"
            class="kanban-col"
            :data-testid="`kanban-col-${status}`"
            @dragover.prevent
            @drop.prevent="onDrop(status, null)"
          >
            <h3 class="kanban-col-title">{{ formatWorkStatusLabel(status, isZh) }}</h3>
            <div
              v-for="item in column(status)"
              :key="item.id"
              class="kanban-card"
              :data-testid="`work-card-${item.id}`"
              draggable="true"
              @click="workspace.openWorkItemDetail(item.id)"
              @dragstart="onDragStart(item.id, $event)"
              @dragover.prevent
              @drop.stop.prevent="onDrop(status, item.id)"
            >
              <strong class="kanban-card-title">{{ item.title }}</strong>
              <span class="kanban-card-meta">
                {{ formatWorkPriorityLabel(item.priority, isZh) }}{{ item.assignee_id ? `${isZh ? '，' : ', '}${workspace.principalName(item.assignee_id)}` : '' }}
              </span>
              <div v-if="item.issue_kind || item.preview_url || item.git_branch || item.ci_status || item.acceptance_status || scmBadge(item.id)" class="kanban-card-badges">
                <span v-if="item.issue_kind" class="kanban-pill" data-testid="kanban-issue-kind">{{ item.issue_kind }}</span>
                <span v-if="item.preview_url" class="kanban-pill" data-testid="kanban-preview-pill">{{ copy('预览就绪', 'Preview') }}</span>
                <span v-if="item.git_branch" class="kanban-pill">{{ item.git_branch }}</span>
                <span v-if="item.ci_status" class="kanban-pill" :data-ci="item.ci_status">CI {{ item.ci_status }}</span>
                <span v-if="item.acceptance_status" class="kanban-pill">{{ item.acceptance_status }}</span>
                <span v-if="scmBadge(item.id)" class="kanban-card-scm">{{ scmBadge(item.id) }}</span>
              </div>
            </div>
            <div v-if="column(status).length === 0" class="kanban-col-empty" aria-hidden="true" />
          </div>
        </div>

        <div v-else-if="tab === 'gantt'" class="gantt-scroll">
          <svg
            class="gantt-svg"
            data-testid="gantt-svg"
            :width="svgWidth"
            :height="svgHeight"
            :viewBox="`0 0 ${svgWidth} ${svgHeight}`"
          >
            <g v-for="marker in milestoneMarkers" :key="marker.id">
              <line
                :data-testid="`gantt-milestone-${marker.id}`"
                :x1="marker.x"
                :x2="marker.x"
                y1="0"
                :y2="svgHeight"
                class="gantt-milestone-line"
              />
              <text :x="marker.x + 4" y="10" class="gantt-milestone-text">{{ marker.title }}</text>
            </g>

            <g v-for="(item, index) in filtered" :key="item.id">
              <text :x="PAD_X" :y="barY(index) + BAR_H - 4" class="gantt-label">{{ item.title }}</text>
              <rect
                :data-testid="`gantt-bar-${item.id}`"
                :x="barX(item)"
                :y="barY(index)"
                :width="barW(item)"
                :height="BAR_H"
                rx="4"
                class="gantt-bar"
                @click="workspace.openWorkItemDetail(item.id)"
              />
            </g>

            <path
              v-for="edge in edges"
              :key="edge.id"
              :data-testid="`gantt-dep-edge-${edge.id}`"
              class="gantt-edge"
              :d="edge.d"
              data-kind="dependency"
            />
          </svg>
          <p v-if="edges.length === 0" class="work-empty" data-testid="gantt-no-edges">
            {{ t('work.noDependencies') }}
          </p>
        </div>

        <ProjectPrCiFlowView
          v-else-if="tab === 'pr_ci'"
          :items="filtered"
          :scm-links="workScmLinks"
          :locale="locale"
          @open-item="workspace.openWorkItemDetail"
          @open-thread="handleJumpToWorkThread"
        />

        <div v-else-if="tab === 'canvas'" class="project-canvas-wrap" data-testid="project-canvas-view">
          <SpatialCanvasBoard
            :board-id="activeProjectBoardId"
            :title="activeProject ? `${activeProject.name} Canvas` : copy('项目空间画布', 'Project Spatial Canvas')"
            owner-kind="project"
            :space-id="workspace.activeBackendSpaceId"
            :project-id="activeProject?.id"
            :channel-id="workspace.activeChannelId"
            :client-id="workspace.selfUserId || 'usr_local'"
            :display-name="workspace.principalName(workspace.selfUserId) || 'You'"
            :locale="locale"
            :transport="canvasTransport"
            @promote-to-work-item="handlePromoteCanvasSelection"
            @open-work-item="workspace.openWorkItemDetail"
          />
        </div>

        <ProjectKnowledgeAssetsView
          v-else-if="tab === 'knowledge'"
          :locale="locale"
        />

        <OrgGovernanceView
          v-else-if="tab === 'org'"
          :locale="locale"
        />

        <div v-else class="work-table-wrap">
          <div v-if="selected.size > 0" class="batch-bar">
            <span class="batch-count">{{ selected.size }}</span>
            <input
              v-model="batchAssignee"
              class="shell-control"
              data-testid="work-batch-assign-input"
              :placeholder="t('work.assigneePlaceholder')"
            />
            <button
              type="button"
              class="shell-button ui-pressable"
              data-testid="work-batch-apply-btn"
              @click="applyBatchAssign"
            >
              <UserCheck class="ui-icon" />
              {{ t('work.batchAssign') }}
            </button>
          </div>
          <table class="work-table" data-testid="work-table">
            <thead>
              <tr>
                <th class="col-check" />
                <th>{{ t('work.colTitle') }}</th>
                <th>{{ t('work.colStatus') }}</th>
                <th>{{ t('work.colPriority') }}</th>
                <th>{{ t('work.colAssignee') }}</th>
                <th>{{ copy('CI / 验收', 'CI / Acceptance') }}</th>
                <th>{{ t('work.colMilestone') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in filtered" :key="item.id" :data-testid="`work-row-${item.id}`">
                <td class="col-check">
                  <input
                    type="checkbox"
                    :data-testid="`work-select-${item.id}`"
                    :checked="selected.has(item.id)"
                    @change="toggleSelected(item.id)"
                  />
                </td>
                <td>
                  <input
                    class="shell-control cell-input"
                    :data-testid="`work-title-${item.id}`"
                    :value="item.title"
                    @change="patchTitle(item, $event)"
                  />
                </td>
                <td>
                  <UiSelectField
                    class="cell-input"
                    :data-testid="`work-status-${item.id}`"
                    :value="item.status"
                    :options="statusOptions"
                    :aria-label="t('work.colStatus')"
                    @change="patchStatus(item, $event)"
                  />
                </td>
                <td>
                  <UiSelectField
                    class="cell-input"
                    :data-testid="`work-priority-${item.id}`"
                    :value="item.priority"
                    :options="priorityOptions"
                    :aria-label="t('work.colPriority')"
                    @change="patchPriority(item, $event)"
                  />
                </td>
                <td>
                  <input
                    class="shell-control cell-input"
                    :data-testid="`work-assignee-${item.id}`"
                    :value="item.assignee_id ?? ''"
                    :placeholder="t('work.assigneePlaceholder')"
                    @change="patchAssignee(item, $event)"
                  />
                </td>
                <td class="col-ci-accept">
                  <span v-if="item.ci_status" class="kanban-pill" :data-ci="item.ci_status">{{ item.ci_status }}</span>
                  <span v-if="item.acceptance_status" class="kanban-pill">{{ item.acceptance_status }}</span>
                  <span v-if="!item.ci_status && !item.acceptance_status">—</span>
                </td>
                <td class="col-milestone">{{ item.milestone_id ?? '—' }}</td>
              </tr>
            </tbody>
          </table>
          <p v-if="filtered.length === 0" class="work-empty" data-testid="work-empty">{{ t('work.empty') }}</p>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.work-center {
  display: flex;
  flex-direction: column;
  gap: 12px;
  height: 100%;
  min-height: 0;
  padding: 12px;
  overflow-y: auto;
}

/* One toolbar row: filter · view switch · new item. It wraps instead of
   squeezing the filter into an unreadable sliver on narrow stages. */
.work-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.work-tabs {
  display: inline-flex;
  flex: none;
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: none;
  gap: 2px;
  padding: 2px;
  border-radius: var(--radius-control-md);
  background: var(--surface-button);
}

.work-tabs::-webkit-scrollbar {
  display: none;
}

.work-tabs .shell-button {
  white-space: nowrap;
  flex-shrink: 0;
  height: 26px;
  padding: 0 9px;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
}

.work-tabs .shell-button[aria-pressed='true'] {
  background: var(--surface-canvas);
  color: var(--text-primary);
  box-shadow: var(--shadow-subtle);
}

.work-new {
  display: flex;
  flex: 1 1 260px;
  justify-content: flex-end;
  gap: 6px;
  min-width: 0;
}

.work-new-input {
  flex: 1 1 200px;
  min-width: 120px;
  max-width: 320px;
}

.work-filter {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  flex: 1 1 180px;
  min-width: 160px;
  max-width: 320px;
  color: var(--text-muted);
}

.work-filter svg {
  flex-shrink: 0;
}

.work-filter-input {
  flex: 1 1 auto;
  min-width: 0;
}

.work-error {
  margin: 0;
  font-size: 12px;
  color: var(--text-error);
}

.work-empty {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}

.kanban-board {
  flex: 1 1 auto;
  display: flex;
  align-items: stretch;
  gap: 10px;
  min-height: 240px;
  overflow-x: auto;
  padding-bottom: 4px;
  scroll-snap-type: x proximity;
}

.kanban-col {
  display: flex;
  flex-direction: column;
  gap: 8px;
  flex: 0 0 232px;
  padding: 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-island);
  background: var(--surface-section);
  scroll-snap-align: start;
}

/* An empty column is a drop target, not a blank slab. */
.kanban-col-empty {
  flex: none;
  height: 72px;
  border: 1px dashed var(--border-dashed);
  border-radius: var(--radius-card);
  opacity: 0.7;
}

.kanban-col-title {
  margin: 0;
  font-size: 12px;
  font-weight: 600;
  text-transform: capitalize;
  color: var(--text-secondary);
}

.kanban-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 8px 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card);
  background: var(--surface-raised);
  box-shadow: var(--shadow-card-subtle);
  cursor: grab;
}

.kanban-card-title {
  font-size: 12px;
  color: var(--text-primary);
}

.kanban-card-meta,
.kanban-card-scm {
  font-size: 11px;
  color: var(--text-muted);
}

.gantt-scroll {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-height: 0;
  overflow-x: auto;
}

.gantt-svg {
  flex: none;
}

.gantt-bar {
  fill: var(--accent-primary);
}

.gantt-edge {
  fill: none;
  stroke: var(--text-muted);
  stroke-width: 1.5;
}

.gantt-milestone-line {
  stroke: var(--border-card-active);
  stroke-dasharray: 4 4;
}

.gantt-milestone-text,
.gantt-label {
  font-size: 10px;
  fill: var(--text-muted);
}

.work-table-wrap {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-height: 0;
  overflow-x: auto;
}

.batch-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card);
  background: var(--surface-raised);
}

.batch-count {
  font-size: 12px;
  color: var(--text-secondary);
}

.work-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 12px;
}

.work-table th,
.work-table td {
  padding: 6px 8px;
  text-align: left;
  color: var(--text-secondary);
}

.work-table th {
  font-size: 11px;
  font-weight: 600;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--text-muted);
}

.col-check {
  width: 28px;
}

.col-milestone {
  color: var(--text-muted);
}

.cell-input {
  width: 100%;
  min-width: 96px;
}

.work-workbench-shell {
  display: flex;
  gap: 12px;
  flex: 1 1 auto;
  min-height: 0;
}

.work-workbench-main {
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.kanban-card-badges {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px;
  margin-top: 2px;
}

.kanban-pill {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 10px;
  color: var(--text-secondary);
}

.kanban-pill[data-ci='passed'] {
  color: var(--accent-success);
}

.kanban-pill[data-ci='failed'] {
  color: var(--accent-danger);
}

.col-ci-accept {
  display: flex;
  align-items: center;
  gap: 4px;
}

.project-canvas-wrap {
  flex: 1 1 auto;
  min-height: 460px;
  display: flex;
}

@media (max-width: 920px) {
  .work-center {
    overflow-y: auto;
    -webkit-overflow-scrolling: touch;
  }

  .work-workbench-shell {
    flex-direction: column;
    flex: 0 0 auto;
    min-height: auto;
  }

  .work-workbench-main {
    flex: 0 0 auto;
    min-height: auto;
  }
}
</style>
