<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import {
  ArrowRight,
  Bot,
  Check,
  CheckCheck,
  Frame,
  Hand,
  Image as ImageIcon,
  LayoutDashboard,
  ListTodo,
  Lock,
  MessageSquarePlus,
  MousePointer2,
  PenTool,
  Plus,
  Sparkles,
  StickyNote,
  Trash2,
  Type,
  X,
  ZoomIn,
  ZoomOut,
} from '@lucide/vue'
import type {
  CanvasObjectDto,
  CanvasObjectKind,
  CanvasOwnerKind,
} from '@denv/ui-core/generated/contracts.gen'
import {
  isProposalObject,
  PROPOSAL_AUTHOR_KEY,
  PROPOSAL_SUMMARY_KEY,
  type PromoteToWorkItemDraft,
} from '../lww'
import {
  createSpatialCanvasStore,
  type SpatialCanvasStore,
  type SpatialCanvasTransport,
} from '../store'

const props = withDefaults(
  defineProps<{
    boardId: string
    title?: string
    ownerKind?: CanvasOwnerKind
    spaceId?: string
    projectId?: string
    channelId?: string
    clientId?: string
    displayName?: string
    locale?: string
    readonly?: boolean
    store?: SpatialCanvasStore
    transport?: SpatialCanvasTransport
  }>(),
  {
    title: 'Spatial Canvas',
    ownerKind: 'project',
    locale: 'zh-CN',
    readonly: false,
  },
)

const emit = defineEmits<{
  'promote-to-work-item': [draft: PromoteToWorkItemDraft]
  'open-work-item': [workItemId: string]
  'open-sub-board': [boardId: string]
  'proposal-accepted': [objectId: string]
  'proposal-dismissed': [objectId: string]
}>()

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

const canvasStore: SpatialCanvasStore =
  props.store ??
  createSpatialCanvasStore({
    clientId: props.clientId,
    displayName: props.displayName,
    transport: props.transport,
  })

type ActiveTool = 'select' | 'pan' | CanvasObjectKind
const activeTool = ref<ActiveTool>('select')
const stageRef = ref<HTMLElement | null>(null)
const editingText = ref('')
const editingTitle = ref('')
const commentDraft = ref('')
const showCommentComposer = ref(false)

watch(
  () => props.boardId,
  (nextId) => {
    if (!nextId) return
    void canvasStore.loadBoard(nextId, {
      title: props.title,
      owner_kind: props.ownerKind,
      space_id: props.spaceId,
      project_id: props.projectId,
      channel_id: props.channelId,
    })
  },
  { immediate: true },
)

const objects = computed(() => canvasStore.visibleObjects.value)
const proposals = computed(() => canvasStore.pendingProposals.value)
const collaborators = computed(() => canvasStore.activeCollaborators.value)
const remoteCollaborators = computed(() =>
  collaborators.value.filter((c) => c.client_id !== canvasStore.localClientId.value),
)
const dragLocks = computed(() => canvasStore.humanDragLocksByObjectId.value)
const selectedIds = computed(() => canvasStore.selectedIds.value)
const primarySelected = computed<CanvasObjectDto | null>(() => {
  const id = selectedIds.value[0]
  if (!id) return null
  return objects.value.find((o) => o.id === id) ?? null
})

watch(primarySelected, (obj) => {
  if (!obj) {
    editingTitle.value = ''
    editingText.value = ''
    return
  }
  editingTitle.value = String(obj.props.title ?? obj.props.label ?? '')
  editingText.value = String(obj.props.text ?? obj.props.caption ?? '')
})

const OBJECT_TOOLS = computed<
  Array<{ kind: CanvasObjectKind; label: string; icon: unknown }>
>(() => [
  { kind: 'section', label: copy('分区', 'Section'), icon: Frame },
  { kind: 'work', label: copy('任务卡', 'Work'), icon: ListTodo },
  { kind: 'sticky', label: copy('便利贴', 'Sticky'), icon: StickyNote },
  { kind: 'text', label: copy('文本', 'Text'), icon: Type },
  { kind: 'drawing', label: copy('手绘', 'Draw'), icon: PenTool },
  { kind: 'media', label: copy('媒体', 'Media'), icon: ImageIcon },
  { kind: 'connector', label: copy('连线', 'Connect'), icon: ArrowRight },
  { kind: 'board', label: copy('子画布', 'Board'), icon: LayoutDashboard },
])

// ---- Pan / Zoom / Drag Interactions ----
const draggingState = ref<{
  mode: 'pan' | 'move'
  objectId?: string
  startClientX: number
  startClientY: number
  originX: number
  originY: number
} | null>(null)

function zoomBy(delta: number): void {
  const next = Math.max(0.35, Math.min(2.2, Number((canvasStore.viewport.value.zoom + delta).toFixed(2))))
  canvasStore.viewport.value = { ...canvasStore.viewport.value, zoom: next }
}

function resetViewport(): void {
  canvasStore.viewport.value = { x: 0, y: 0, zoom: 1 }
}

function stagePointFromEvent(event: PointerEvent | MouseEvent): { x: number; y: number } {
  const rect = stageRef.value?.getBoundingClientRect()
  if (!rect) return { x: 120, y: 120 }
  const vp = canvasStore.viewport.value
  return {
    x: Math.round((event.clientX - rect.left - vp.x) / vp.zoom),
    y: Math.round((event.clientY - rect.top - vp.y) / vp.zoom),
  }
}

function onStagePointerDown(event: PointerEvent): void {
  if (event.button !== 0) return
  const target = event.target as HTMLElement | null
  if (target?.closest('[data-canvas-object]')) return

  if (activeTool.value === 'pan') {
    draggingState.value = {
      mode: 'pan',
      startClientX: event.clientX,
      startClientY: event.clientY,
      originX: canvasStore.viewport.value.x,
      originY: canvasStore.viewport.value.y,
    }
    return
  }

  if (activeTool.value !== 'select' && !props.readonly) {
    const pt = stagePointFromEvent(event)
    const kind = activeTool.value
    void canvasStore.createObject(kind, { x: pt.x, y: pt.y }).then((created) => {
      if (created) {
        canvasStore.selectOnly(created.id)
      }
      activeTool.value = 'select'
    })
    return
  }

  canvasStore.clearSelection()
}

function onObjectPointerDown(obj: CanvasObjectDto, event: PointerEvent): void {
  if (event.button !== 0) return
  event.stopPropagation()
  if (event.shiftKey || event.metaKey || event.ctrlKey) {
    canvasStore.toggleSelect(obj.id)
  } else {
    canvasStore.selectOnly(obj.id)
  }
  if (props.readonly) return
  if (canvasStore.isLockedByOtherHuman(obj.id)) return
  canvasStore.setDraggingObjects([obj.id])
  draggingState.value = {
    mode: 'move',
    objectId: obj.id,
    startClientX: event.clientX,
    startClientY: event.clientY,
    originX: obj.x,
    originY: obj.y,
  }
}

function onStagePointerMove(event: PointerEvent): void {
  const pt = stagePointFromEvent(event)
  if (!draggingState.value) {
    canvasStore.updateLocalPresence({ cursor_x: pt.x, cursor_y: pt.y, active_tool: activeTool.value })
    return
  }
  const st = draggingState.value
  const dx = event.clientX - st.startClientX
  const dy = event.clientY - st.startClientY
  if (st.mode === 'pan') {
    canvasStore.viewport.value = {
      ...canvasStore.viewport.value,
      x: Math.round(st.originX + dx),
      y: Math.round(st.originY + dy),
    }
    return
  }
  if (st.mode === 'move' && st.objectId) {
    const zoom = canvasStore.viewport.value.zoom || 1
    const nextX = Math.round(st.originX + dx / zoom)
    const nextY = Math.round(st.originY + dy / zoom)
    const doc = canvasStore.activeBoard.value
    const current = doc?.objects[st.objectId]
    if (doc && current) {
      doc.objects[st.objectId] = { ...current, x: nextX, y: nextY }
    }
  }
}

function onStagePointerUp(): void {
  const st = draggingState.value
  draggingState.value = null
  if (!st) return
  if (st.mode === 'move' && st.objectId) {
    const obj = canvasStore.activeBoard.value?.objects[st.objectId]
    canvasStore.setDraggingObjects([])
    if (obj) {
      void canvasStore.moveObject(obj.id, obj.x, obj.y)
    }
  }
}

function onStageWheel(event: WheelEvent): void {
  if (event.ctrlKey || event.metaKey) {
    event.preventDefault()
    zoomBy(event.deltaY < 0 ? 0.1 : -0.1)
  }
}

async function handleQuickAdd(kind: CanvasObjectKind): Promise<void> {
  if (props.readonly) return
  const created = await canvasStore.createObject(kind)
  if (created) {
    canvasStore.selectOnly(created.id)
  }
}

async function handleAcceptProposal(objectId: string): Promise<void> {
  const ok = await canvasStore.acceptProposal(objectId)
  if (ok) emit('proposal-accepted', objectId)
}

async function handleDismissProposal(objectId: string): Promise<void> {
  const ok = await canvasStore.dismissProposal(objectId)
  if (ok) emit('proposal-dismissed', objectId)
}

function handlePromoteSelection(): void {
  const draft = canvasStore.buildPromoteDraft()
  if (!draft) return
  emit('promote-to-work-item', draft)
}

function handleSaveSelectedProps(): void {
  const obj = primarySelected.value
  if (!obj || props.readonly) return
  const patch: Record<string, unknown> = {}
  if (editingTitle.value.trim()) {
    if (obj.kind === 'connector') patch.label = editingTitle.value.trim()
    else patch.title = editingTitle.value.trim()
  }
  if (editingText.value.trim() || obj.kind === 'sticky' || obj.kind === 'text') {
    patch.text = editingText.value
  }
  void canvasStore.updateObjectProps(obj.id, patch)
}

function handleDeleteSelected(): void {
  if (props.readonly) return
  for (const id of [...selectedIds.value]) {
    void canvasStore.deleteObject(id)
  }
}

function handleSubmitComment(): void {
  if (!commentDraft.value.trim()) return
  const target = primarySelected.value
  canvasStore.addCommentPin({
    x: target ? target.x + target.width + 16 : 160,
    y: target ? target.y : 140,
    body: commentDraft.value,
    objectId: target?.id ?? null,
  })
  commentDraft.value = ''
  showCommentComposer.value = false
}

function objectKindLabel(kind: CanvasObjectKind): string {
  const found = OBJECT_TOOLS.value.find((t) => t.kind === kind)
  return found?.label ?? kind
}

function proposalAuthor(obj: CanvasObjectDto): string {
  return String(obj.props[PROPOSAL_AUTHOR_KEY] ?? 'AI')
}

function proposalSummary(obj: CanvasObjectDto): string {
  return String(obj.props[PROPOSAL_SUMMARY_KEY] ?? copy('AI 建议提案', 'AI proposal'))
}

onBeforeUnmount(() => {
  if (draggingState.value?.mode === 'move') {
    canvasStore.setDraggingObjects([])
  }
})
</script>

<template>
  <section
    class="spatial-canvas-root"
    data-testid="spatial-canvas-board"
    :data-board-id="boardId"
  >
    <!-- Top Floating Toolbar -->
    <header class="spatial-toolbar" data-testid="spatial-canvas-toolbar">
      <div class="spatial-toolbar-group">
        <strong class="spatial-board-title" :title="boardId">
          {{ canvasStore.activeBoard.value?.title || title }}
        </strong>
        <span class="spatial-board-id">{{ boardId }}</span>
      </div>

      <div class="spatial-toolbar-tools" role="toolbar" :aria-label="copy('画布工具', 'Canvas tools')">
        <button
          type="button"
          class="spatial-tool-btn"
          :class="{ 'is-active': activeTool === 'select' }"
          data-testid="canvas-tool-select"
          :title="copy('选择', 'Select')"
          @click="activeTool = 'select'"
        >
          <MousePointer2 :size="14" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="spatial-tool-btn"
          :class="{ 'is-active': activeTool === 'pan' }"
          data-testid="canvas-tool-pan"
          :title="copy('平移画布', 'Pan canvas')"
          @click="activeTool = 'pan'"
        >
          <Hand :size="14" aria-hidden="true" />
        </button>

        <span class="spatial-tool-divider" aria-hidden="true" />

        <button
          v-for="tool in OBJECT_TOOLS"
          :key="tool.kind"
          type="button"
          class="spatial-tool-btn"
          :class="{ 'is-active': activeTool === tool.kind }"
          :data-testid="`canvas-tool-${tool.kind}`"
          :title="tool.label"
          :disabled="readonly"
          @click="handleQuickAdd(tool.kind)"
        >
          <component :is="tool.icon" :size="14" aria-hidden="true" />
          <span class="spatial-tool-label">{{ tool.label }}</span>
        </button>
      </div>

      <div class="spatial-toolbar-right">
        <button
          type="button"
          class="spatial-action-btn spatial-action-btn--primary"
          data-testid="canvas-promote-workitem-btn"
          :disabled="selectedIds.length === 0"
          @click="handlePromoteSelection"
        >
          <ListTodo :size="13" aria-hidden="true" />
          <span>{{ copy('选区转任务', 'Promote to WorkItem') }}</span>
        </button>

        <button
          type="button"
          class="spatial-action-btn"
          data-testid="canvas-comment-toggle-btn"
          :disabled="readonly"
          @click="showCommentComposer = !showCommentComposer"
        >
          <MessageSquarePlus :size="13" aria-hidden="true" />
        </button>

        <div class="spatial-zoom-group">
          <button
            type="button"
            class="spatial-tool-btn"
            data-testid="canvas-zoom-out"
            :aria-label="copy('缩小', 'Zoom out')"
            @click="zoomBy(-0.15)"
          >
            <ZoomOut :size="13" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="spatial-zoom-readout"
            data-testid="canvas-zoom-reset"
            @click="resetViewport"
          >
            {{ Math.round(canvasStore.viewport.value.zoom * 100) }}%
          </button>
          <button
            type="button"
            class="spatial-tool-btn"
            data-testid="canvas-zoom-in"
            :aria-label="copy('放大', 'Zoom in')"
            @click="zoomBy(0.15)"
          >
            <ZoomIn :size="13" aria-hidden="true" />
          </button>
        </div>

        <div
          v-if="collaborators.length > 0"
          class="spatial-presence-strip"
          data-testid="canvas-presence-strip"
        >
          <span
            v-for="collab in collaborators"
            :key="collab.client_id"
            class="spatial-presence-pill"
            :style="{ borderColor: collab.color }"
            :title="collab.display_name"
          >
            <Bot v-if="collab.role === 'ai'" :size="11" aria-hidden="true" />
            <span>{{ collab.display_name }}</span>
          </span>
        </div>
      </div>
    </header>

    <!-- AI Polite Proposal Layer Banner -->
    <div
      v-if="proposals.length > 0"
      class="spatial-proposal-bar"
      data-testid="canvas-proposal-bar"
      role="status"
    >
      <div class="spatial-proposal-bar-left">
        <Sparkles :size="14" aria-hidden="true" />
        <span>
          {{
            isZh
              ? `AI 提案层有 ${proposals.length} 项待确认建议，未直接覆盖你的内容`
              : `${proposals.length} AI proposal(s) waiting for review without overwriting your canvas`
          }}
        </span>
      </div>
      <div class="spatial-proposal-bar-actions">
        <button
          type="button"
          class="spatial-action-btn spatial-action-btn--primary"
          data-testid="canvas-proposal-accept-all"
          @click="canvasStore.acceptAllProposals()"
        >
          <CheckCheck :size="13" aria-hidden="true" />
          <span>{{ copy('全部采纳', 'Accept all') }}</span>
        </button>
        <button
          type="button"
          class="spatial-action-btn"
          data-testid="canvas-proposal-dismiss-all"
          @click="canvasStore.dismissAllProposals()"
        >
          <X :size="13" aria-hidden="true" />
          <span>{{ copy('全部忽略', 'Dismiss all') }}</span>
        </button>
      </div>
    </div>

    <!-- Interactive Pan/Zoom Stage -->
    <div
      ref="stageRef"
      class="spatial-stage"
      :class="{ 'is-panning': activeTool === 'pan' }"
      data-testid="spatial-canvas-stage"
      @pointerdown="onStagePointerDown"
      @pointermove="onStagePointerMove"
      @pointerup="onStagePointerUp"
      @pointerleave="onStagePointerUp"
      @wheel="onStageWheel"
    >
      <div
        class="spatial-world"
        :style="{
          transform: `translate(${canvasStore.viewport.value.x}px, ${canvasStore.viewport.value.y}px) scale(${canvasStore.viewport.value.zoom})`,
        }"
      >
        <!-- Canvas Objects (all 8 kinds) -->
        <article
          v-for="obj in objects"
          :key="obj.id"
          data-canvas-object="true"
          class="spatial-node"
          :class="[
            `spatial-node--${obj.kind}`,
            {
              'is-selected': selectedIds.includes(obj.id),
              'is-proposal': isProposalObject(obj),
              'is-drag-locked': Boolean(dragLocks[obj.id] && dragLocks[obj.id]?.client_id !== canvasStore.localClientId.value),
            },
          ]"
          :data-testid="`canvas-object-${obj.id}`"
          :data-object-kind="obj.kind"
          :style="{
            left: `${obj.x}px`,
            top: `${obj.y}px`,
            width: `${obj.width}px`,
            minHeight: `${obj.height}px`,
          }"
          @pointerdown="onObjectPointerDown(obj, $event)"
        >
          <!-- Human Drag-Lock Badge -->
          <div
            v-if="dragLocks[obj.id]"
            class="spatial-lock-badge"
            data-testid="canvas-drag-lock-badge"
          >
            <Lock :size="10" aria-hidden="true" />
            <span>
              {{
                isZh
                  ? `${dragLocks[obj.id]?.display_name} 正在拖拽`
                  : `${dragLocks[obj.id]?.display_name} dragging`
              }}
            </span>
          </div>

          <!-- AI Proposal Layer Badge + Inline Accept/Dismiss -->
          <div
            v-if="isProposalObject(obj)"
            class="spatial-proposal-badge"
            data-testid="canvas-proposal-badge"
          >
            <span class="spatial-proposal-tag">
              <Sparkles :size="11" aria-hidden="true" />
              <span>{{ proposalAuthor(obj) }}</span>
            </span>
            <div class="spatial-proposal-controls" @pointerdown.stop>
              <button
                type="button"
                class="spatial-mini-btn spatial-mini-btn--accept"
                :data-testid="`canvas-proposal-accept-${obj.id}`"
                @click="handleAcceptProposal(obj.id)"
              >
                <Check :size="11" aria-hidden="true" />
                <span>{{ copy('采纳', 'Accept') }}</span>
              </button>
              <button
                type="button"
                class="spatial-mini-btn"
                :data-testid="`canvas-proposal-dismiss-${obj.id}`"
                @click="handleDismissProposal(obj.id)"
              >
                <X :size="11" aria-hidden="true" />
                <span>{{ copy('忽略', 'Dismiss') }}</span>
              </button>
            </div>
          </div>

          <!-- Object Kind Content Renderers -->
          <header class="spatial-node-head">
            <span class="spatial-node-kind">{{ objectKindLabel(obj.kind) }}</span>
            <strong v-if="obj.props.title || obj.props.label" class="spatial-node-title">
              {{ String(obj.props.title ?? obj.props.label) }}
            </strong>
          </header>

          <template v-if="obj.kind === 'work'">
            <p class="spatial-node-copy">
              {{ String(obj.props.text ?? copy('关联真实工作项卡片', 'Linked WorkItem card')) }}
            </p>
            <footer class="spatial-node-foot">
              <span class="spatial-node-pill">{{ String(obj.props.status ?? 'todo') }}</span>
              <button
                v-if="obj.props.work_item_id"
                type="button"
                class="spatial-link-btn"
                @pointerdown.stop
                @click="emit('open-work-item', String(obj.props.work_item_id))"
              >
                {{ copy('打开任务', 'Open WorkItem') }}
              </button>
            </footer>
          </template>

          <template v-else-if="obj.kind === 'section'">
            <p class="spatial-node-sub">{{ String(obj.props.summary ?? copy('拖拽元素到此分区聚类', 'Group objects in this section')) }}</p>
          </template>

          <template v-else-if="obj.kind === 'sticky' || obj.kind === 'text'">
            <p class="spatial-node-copy">{{ String(obj.props.text ?? '') }}</p>
          </template>

          <template v-else-if="obj.kind === 'drawing'">
            <svg class="spatial-drawing-svg" viewBox="0 0 200 100" aria-hidden="true">
              <path
                :d="String(obj.props.path ?? 'M 14 78 Q 56 18, 108 62 T 186 38')"
                fill="none"
                stroke="currentColor"
                :stroke-width="Number(obj.props.strokeWidth ?? 2.5)"
                stroke-linecap="round"
              />
            </svg>
          </template>

          <template v-else-if="obj.kind === 'media'">
            <img
              v-if="obj.props.url"
              :src="String(obj.props.url)"
              :alt="String(obj.props.title ?? 'Media')"
              class="spatial-media-img"
            />
            <div v-else class="spatial-media-placeholder">
              <ImageIcon :size="20" aria-hidden="true" />
              <span>{{ String(obj.props.caption ?? copy('媒体预览区', 'Media preview')) }}</span>
            </div>
          </template>

          <template v-else-if="obj.kind === 'connector'">
            <div class="spatial-connector-line">
              <span class="spatial-connector-end" />
              <span class="spatial-connector-bar" />
              <ArrowRight :size="14" aria-hidden="true" />
            </div>
          </template>

          <template v-else-if="obj.kind === 'board'">
            <p class="spatial-node-copy">
              {{ String(obj.props.target_board_id || copy('嵌套子画布入口', 'Nested sub-board portal')) }}
            </p>
            <button
              v-if="obj.props.target_board_id"
              type="button"
              class="spatial-link-btn"
              @pointerdown.stop
              @click="emit('open-sub-board', String(obj.props.target_board_id))"
            >
              {{ copy('进入子画布', 'Open board') }}
            </button>
          </template>

          <p v-if="isProposalObject(obj)" class="spatial-proposal-summary">
            {{ proposalSummary(obj) }}
          </p>
        </article>

        <!-- Comment Pins -->
        <div
          v-for="pin in (canvasStore.activeBoard.value?.comments ?? []).filter((c) => !c.resolved)"
          :key="pin.pin_id"
          class="spatial-comment-pin"
          :data-testid="`canvas-comment-pin-${pin.pin_id}`"
          :style="{ left: `${pin.x}px`, top: `${pin.y}px` }"
        >
          <strong class="spatial-comment-author">{{ pin.author_name }}</strong>
          <p class="spatial-comment-body">{{ pin.body }}</p>
          <button
            type="button"
            class="spatial-mini-btn"
            @click="canvasStore.resolveCommentPin(pin.pin_id, true)"
          >
            {{ copy('解决', 'Resolve') }}
          </button>
        </div>

        <!-- Remote Human + AI Live Presence Cursors -->
        <div
          v-for="collab in remoteCollaborators"
          :key="`cursor-${collab.client_id}`"
          class="spatial-cursor"
          :data-testid="`canvas-presence-cursor-${collab.client_id}`"
          :data-collaborator-role="collab.role"
          :style="{
            left: `${collab.cursor_x ?? 80}px`,
            top: `${collab.cursor_y ?? 80}px`,
            '--cursor-color': collab.color,
          }"
        >
          <span class="spatial-cursor-dot" />
          <span class="spatial-cursor-label">
            <Bot v-if="collab.role === 'ai'" :size="10" aria-hidden="true" />
            <span>{{ collab.display_name }}</span>
          </span>
        </div>
      </div>

      <!-- Empty State Guide -->
      <div v-if="objects.length === 0" class="spatial-empty" data-testid="spatial-canvas-empty">
        <p>{{ copy('点击上方工具栏添加任务卡、分区、便利贴或连线，与团队及 AI 同屏协作。', 'Add work cards, sections, stickies, or connectors from the toolbar to collaborate with humans and AI.') }}</p>
        <div class="spatial-empty-actions">
          <button type="button" class="spatial-action-btn" @click="handleQuickAdd('section')">
            <Plus :size="13" aria-hidden="true" />
            <span>{{ copy('新建分区', 'Add section') }}</span>
          </button>
          <button type="button" class="spatial-action-btn" @click="handleQuickAdd('sticky')">
            <Plus :size="13" aria-hidden="true" />
            <span>{{ copy('新建便利贴', 'Add sticky') }}</span>
          </button>
          <button type="button" class="spatial-action-btn" @click="handleQuickAdd('work')">
            <Plus :size="13" aria-hidden="true" />
            <span>{{ copy('新建任务卡', 'Add work card') }}</span>
          </button>
        </div>
      </div>

      <!-- Selected Object Quick Property Dock -->
      <aside
        v-if="primarySelected && !readonly"
        class="spatial-inspector-dock"
        data-testid="spatial-canvas-inspector"
        @pointerdown.stop
      >
        <span class="spatial-inspector-kind">{{ objectKindLabel(primarySelected.kind) }}</span>
        <input
          v-model="editingTitle"
          type="text"
          class="spatial-inspector-input"
          data-testid="canvas-inspector-title"
          :placeholder="copy('标题', 'Title')"
          @change="handleSaveSelectedProps"
        />
        <input
          v-model="editingText"
          type="text"
          class="spatial-inspector-input spatial-inspector-input--wide"
          data-testid="canvas-inspector-text"
          :placeholder="copy('内容摘要', 'Content')"
          @change="handleSaveSelectedProps"
        />
        <button
          type="button"
          class="spatial-action-btn"
          data-testid="canvas-inspector-save"
          @click="handleSaveSelectedProps"
        >
          {{ copy('更新', 'Update') }}
        </button>
        <button
          type="button"
          class="spatial-action-btn spatial-action-btn--danger"
          data-testid="canvas-inspector-delete"
          @click="handleDeleteSelected"
        >
          <Trash2 :size="13" aria-hidden="true" />
        </button>
      </aside>

      <!-- Inline Comment Pin Composer -->
      <form
        v-if="showCommentComposer"
        class="spatial-comment-composer"
        data-testid="canvas-comment-composer"
        @submit.prevent="handleSubmitComment"
        @pointerdown.stop
      >
        <input
          v-model="commentDraft"
          type="text"
          class="spatial-inspector-input spatial-inspector-input--wide"
          data-testid="canvas-comment-input"
          :placeholder="copy('添加画布批注，支持 @伙伴 协作', 'Add canvas comment pin')"
        />
        <button type="submit" class="spatial-action-btn spatial-action-btn--primary" data-testid="canvas-comment-submit">
          {{ copy('发布批注', 'Pin') }}
        </button>
      </form>
    </div>
  </section>
</template>

<style scoped>
.spatial-canvas-root {
  display: flex;
  flex-direction: column;
  width: 100%;
  height: 100%;
  min-height: 420px;
  border-radius: var(--radius-island, 12px);
  border: 1px solid var(--border-card, #e4e4e7);
  background: var(--surface-section, #fafafa);
  color: var(--text-primary, #18181b);
  overflow: hidden;
  position: relative;
}

.spatial-toolbar {
  flex: none;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 12px;
  border-bottom: 1px solid var(--border-card, #e4e4e7);
  background: var(--surface-raised, #ffffff);
}

.spatial-toolbar-group,
.spatial-toolbar-tools,
.spatial-toolbar-right,
.spatial-zoom-group,
.spatial-presence-strip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.spatial-board-title {
  font-size: 13px;
  font-weight: 600;
}

.spatial-board-id {
  font-family: var(--font-mono, monospace);
  font-size: 11px;
  color: var(--text-muted, #71717a);
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border-card, #e4e4e7);
}

.spatial-tool-divider {
  width: 1px;
  height: 18px;
  background: var(--border-card, #e4e4e7);
}

.spatial-tool-btn,
.spatial-action-btn,
.spatial-zoom-readout {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 28px;
  padding: 0 8px;
  border-radius: 7px;
  border: 1px solid var(--border-card, #e4e4e7);
  background: var(--surface-raised, #ffffff);
  color: var(--text-primary, #18181b);
  font-size: 12px;
  cursor: pointer;
  white-space: nowrap;
}

.spatial-tool-btn:hover:not(:disabled),
.spatial-action-btn:hover:not(:disabled) {
  background: var(--surface-hover, #f4f4f5);
}

.spatial-tool-btn.is-active {
  background: var(--bg-primary-button, #18181b);
  color: var(--text-on-primary, #ffffff);
  border-color: transparent;
}

.spatial-action-btn--primary {
  background: var(--bg-primary-button, #18181b);
  color: var(--text-on-primary, #ffffff);
  border-color: transparent;
}

.spatial-action-btn--danger {
  color: var(--accent-danger, #dc2626);
}

.spatial-tool-btn:disabled,
.spatial-action-btn:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.spatial-tool-label {
  font-size: 11.5px;
}

.spatial-presence-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border-radius: 999px;
  border: 1.5px solid var(--border-card, #e4e4e7);
  font-size: 11px;
  background: var(--surface-section, #fafafa);
}

.spatial-proposal-bar {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 7px 12px;
  border-bottom: 1px solid var(--border-card, #e4e4e7);
  background: color-mix(in srgb, var(--accent-primary, #18181b) 7%, var(--surface-raised, #ffffff));
  font-size: 12px;
}

.spatial-proposal-bar-left,
.spatial-proposal-bar-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.spatial-stage {
  position: relative;
  flex: 1 1 auto;
  min-height: 340px;
  overflow: hidden;
  background-image: radial-gradient(circle, var(--border-card, #d4d4d8) 1px, transparent 1px);
  background-size: 20px 20px;
  user-select: none;
}

.spatial-stage.is-panning {
  cursor: grab;
}

.spatial-world {
  position: absolute;
  inset: 0;
  transform-origin: 0 0;
}

.spatial-node {
  position: absolute;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #ffffff);
  box-shadow: 0 4px 14px rgba(0, 0, 0, 0.06);
  cursor: move;
}

.spatial-node--section {
  background: color-mix(in srgb, var(--surface-section, #f4f4f5) 72%, transparent);
  border-style: dashed;
}

.spatial-node--sticky {
  background: color-mix(in srgb, #f59e0b 14%, var(--surface-raised, #ffffff));
}

.spatial-node.is-selected {
  outline: 2px solid var(--accent-primary, #18181b);
  outline-offset: 2px;
}

.spatial-node.is-proposal {
  border: 1.5px dashed var(--accent-primary, #18181b);
  background: color-mix(in srgb, var(--accent-primary, #18181b) 5%, var(--surface-raised, #ffffff));
}

.spatial-node.is-drag-locked {
  cursor: not-allowed;
  opacity: 0.9;
}

.spatial-lock-badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  align-self: flex-start;
  padding: 2px 6px;
  border-radius: 999px;
  background: var(--accent-warning, #d97706);
  color: #ffffff;
  font-size: 10.5px;
  font-weight: 600;
}

.spatial-proposal-badge {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding-bottom: 4px;
  border-bottom: 1px dashed var(--border-card, #d4d4d8);
}

.spatial-proposal-tag {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  font-weight: 600;
}

.spatial-proposal-controls {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.spatial-mini-btn {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 2px 6px;
  border-radius: 6px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #ffffff);
  color: var(--text-primary, #18181b);
  font-size: 11px;
  cursor: pointer;
}

.spatial-mini-btn--accept {
  background: var(--accent-success, #16a34a);
  border-color: var(--accent-success, #16a34a);
  color: #ffffff;
}

.spatial-node-head {
  display: flex;
  align-items: center;
  gap: 6px;
}

.spatial-node-kind {
  font-size: 10px;
  font-weight: 600;
  text-transform: uppercase;
  padding: 1px 5px;
  border-radius: 5px;
  background: var(--surface-section, #f4f4f5);
  color: var(--text-muted, #71717a);
}

.spatial-node-title {
  font-size: 12.5px;
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.spatial-node-copy,
.spatial-node-sub,
.spatial-proposal-summary {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary, #52525b);
  line-height: 1.4;
}

.spatial-proposal-summary {
  font-size: 11px;
  color: var(--text-muted, #71717a);
}

.spatial-node-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  margin-top: auto;
}

.spatial-node-pill {
  font-size: 10.5px;
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border-card, #e4e4e7);
  color: var(--text-secondary, #52525b);
}

.spatial-link-btn {
  border: 0;
  background: transparent;
  color: var(--text-primary, #18181b);
  text-decoration: underline;
  font-size: 11px;
  cursor: pointer;
  padding: 0;
}

.spatial-drawing-svg {
  width: 100%;
  height: 76px;
  color: var(--text-primary, #18181b);
}

.spatial-media-img {
  width: 100%;
  height: 110px;
  object-fit: cover;
  border-radius: 6px;
}

.spatial-media-placeholder {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 92px;
  border-radius: 6px;
  background: var(--surface-section, #f4f4f5);
  color: var(--text-muted, #71717a);
  font-size: 11px;
}

.spatial-connector-line {
  display: flex;
  align-items: center;
  gap: 4px;
  color: var(--text-secondary, #52525b);
}

.spatial-connector-end {
  width: 6px;
  height: 6px;
  border-radius: 999px;
  background: currentColor;
}

.spatial-connector-bar {
  flex: 1;
  height: 2px;
  background: currentColor;
}

.spatial-comment-pin {
  position: absolute;
  max-width: 210px;
  padding: 7px 9px;
  border-radius: 10px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #ffffff);
  box-shadow: 0 6px 18px rgba(0, 0, 0, 0.12);
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 11.5px;
}

.spatial-comment-author {
  font-size: 11px;
}

.spatial-comment-body {
  margin: 0;
  color: var(--text-secondary, #52525b);
}

.spatial-cursor {
  position: absolute;
  pointer-events: none;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  transform: translate(-3px, -3px);
  z-index: 20;
}

.spatial-cursor-dot {
  width: 8px;
  height: 8px;
  border-radius: 999px;
  background: var(--cursor-color, #18181b);
  border: 1.5px solid #ffffff;
}

.spatial-cursor-label {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--cursor-color, #18181b);
  color: #ffffff;
  font-size: 10.5px;
  font-weight: 600;
  white-space: nowrap;
}

.spatial-empty {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  color: var(--text-muted, #71717a);
  font-size: 12.5px;
  pointer-events: none;
}

.spatial-empty-actions {
  display: inline-flex;
  gap: 8px;
  pointer-events: auto;
}

.spatial-inspector-dock,
.spatial-comment-composer {
  position: absolute;
  left: 12px;
  bottom: 12px;
  z-index: 25;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 7px 10px;
  border-radius: 10px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-raised, #ffffff);
  box-shadow: 0 10px 26px rgba(0, 0, 0, 0.14);
}

.spatial-comment-composer {
  left: auto;
  right: 12px;
}

.spatial-inspector-kind {
  font-size: 11px;
  font-weight: 600;
  color: var(--text-muted, #71717a);
}

.spatial-inspector-input {
  height: 28px;
  width: 130px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid var(--border-card, #d4d4d8);
  background: var(--surface-section, #fafafa);
  color: var(--text-primary, #18181b);
  font-size: 12px;
}

.spatial-inspector-input--wide {
  width: 210px;
}
</style>
