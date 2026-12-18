<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { LayoutDashboard, Plus } from '@lucide/vue'
import {
  SpatialCanvasBoard,
  createBoardId,
  type PromoteToWorkItemDraft,
} from '@denv/spatial-canvas'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import type {
  BoardDocument,
  CanvasOpsRequest,
  CanvasOpsResponse,
  CreateWorkItemRequest,
  WorkItemDto,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, channelBearer, session } from '../lib/client'
import { projects } from '../lib/projects'
import { workItems } from '../lib/work'
import { useWorkspaceStore } from '../stores/workspace'

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

interface BoardEntry {
  boardId: string
  title: string
  ownerKind: 'space' | 'project' | 'channel'
  projectId?: string
}

const customBoards = ref<BoardEntry[]>([])
const newBoardTitle = ref('')
const creating = ref(false)
const promotedNotice = ref('')

const boardEntries = computed<BoardEntry[]>(() => {
  const sp = workspace.activeBackendSpaceId || workspace.activeChannelId || 'default'
  const base: BoardEntry[] = [
    {
      boardId: `brd_${sp}`,
      title: copy('空间主画布', 'Space Primary Board'),
      ownerKind: 'space',
    },
  ]
  for (const prj of projects.value) {
    base.push({
      boardId: `brd_${prj.id}`,
      title: `${prj.name}`,
      ownerKind: 'project',
      projectId: prj.id,
    })
  }
  for (const b of customBoards.value) {
    if (!base.some((e) => e.boardId === b.boardId)) base.push(b)
  }
  return base
})

const currentBoard = computed<BoardEntry>(() => {
  const found = boardEntries.value.find((b) => b.boardId === workspace.activeCanvasBoardId)
  return found ?? boardEntries.value[0]!
})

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

function createNewBoard(): void {
  const title = newBoardTitle.value.trim()
  if (!title) return
  const boardId = createBoardId()
  customBoards.value = [
    ...customBoards.value,
    { boardId, title, ownerKind: 'space' },
  ]
  workspace.activeCanvasBoardId = boardId
  newBoardTitle.value = ''
  creating.value = false
}

async function handlePromote(draft: PromoteToWorkItemDraft): Promise<void> {
  if (!channelBearer.value && !session.accessToken) {
    const now = Date.now()
    const item: WorkItemDto = {
      id: `wrk_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      channel_id: workspace.activeChannelId || 'chn_local',
      project_id: draft.project_id,
      title: draft.title,
      description_md: draft.description_md,
      status: 'todo',
      priority: 'medium',
      progress_pct: 0,
      labels: draft.labels,
      board_order: workItems.value.length,
      created_by: workspace.selfUserId || 'usr_self',
      created_at: now,
      updated_at: now,
    }
    workItems.value = [item, ...workItems.value]
  } else {
    const created = await adapter.rest.call<WorkItemDto, CreateWorkItemRequest>('WorkItemsCreate', {
      body: {
        title: draft.title,
        description_md: draft.description_md,
        project_id: draft.project_id,
        labels: draft.labels,
      },
    })
    workItems.value = [created, ...workItems.value]
  }
  promotedNotice.value = isZh.value
    ? `已将选区转为工作项：${draft.title}`
    : `Promoted selection to WorkItem: ${draft.title}`
  setTimeout(() => {
    promotedNotice.value = ''
  }, 3000)
}
</script>

<template>
  <section class="canvas-workspace" data-testid="canvas-workspace-view">
    <header class="cw-header">
      <div class="cw-boards-strip" role="tablist">
        <button
          v-for="b in boardEntries"
          :key="b.boardId"
          type="button"
          class="cw-board-tab"
          :class="{ 'is-active': currentBoard.boardId === b.boardId }"
          :data-testid="`canvas-board-tab-${b.boardId}`"
          @click="workspace.activeCanvasBoardId = b.boardId"
        >
          <LayoutDashboard :size="13" aria-hidden="true" />
          <span>{{ b.title }}</span>
        </button>

        <UiButton
          variant="outline"
          size="xs"
          data-testid="canvas-new-board-toggle"
          @click="creating = !creating"
        >
          <Plus :size="12" aria-hidden="true" />
          <span>{{ copy('新建画布', 'New board') }}</span>
        </UiButton>
      </div>

      <form v-if="creating" class="cw-new-form" @submit.prevent="createNewBoard">
        <UiInput
          v-model="newBoardTitle"
          data-testid="canvas-new-board-input"
          :placeholder="copy('输入画布名称…', 'Board title…')"
        />
        <UiButton
          type="submit"
          variant="default"
          size="xs"
          data-testid="canvas-new-board-submit"
          :disabled="!newBoardTitle.trim()"
        >
          {{ copy('创建', 'Create') }}
        </UiButton>
      </form>

      <span v-if="promotedNotice" class="cw-notice" role="status" data-testid="canvas-promoted-notice">
        {{ promotedNotice }}
      </span>
    </header>

    <div class="cw-stage">
      <SpatialCanvasBoard
        :board-id="currentBoard.boardId"
        :title="currentBoard.title"
        :owner-kind="currentBoard.ownerKind"
        :space-id="workspace.activeBackendSpaceId"
        :project-id="currentBoard.projectId"
        :channel-id="workspace.activeChannelId"
        :client-id="workspace.selfUserId || 'usr_local'"
        :display-name="workspace.principalName(workspace.selfUserId) || 'You'"
        :locale="locale"
        :transport="canvasTransport"
        @promote-to-work-item="handlePromote"
        @open-work-item="workspace.openWorkItemDetail"
        @open-sub-board="(id) => (workspace.activeCanvasBoardId = id)"
      />
    </div>
  </section>
</template>

<style scoped>
.canvas-workspace {
  display: flex;
  flex-direction: column;
  gap: 10px;
  height: 100%;
  min-height: 0;
  padding: 12px;
}

.cw-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.cw-boards-strip,
.cw-new-form {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.cw-board-tab {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  color: var(--text-secondary);
  font-size: 12px;
  cursor: pointer;
}

.cw-board-tab.is-active {
  background: var(--bg-primary-button);
  color: var(--text-on-primary, #ffffff);
  border-color: transparent;
}

.cw-notice {
  font-size: 12px;
  color: var(--accent-success);
  font-weight: 500;
}

.cw-stage {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
}
</style>
