import { computed, ref, watch } from 'vue'
import type {
  CreateWorkItemRequest,
  PatchWorkItemRequest,
  ScmWorkLinkDto,
  WorkItemDependencyDto,
  WorkItemDto,
  WorkItemStatus,
  WorkMilestoneDto,
  WorkViewsQueryResponse,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, channelBearer } from './client'
import { activeChannelEntryId, getActiveBaseUrl } from './channelRegistry'
import { recordError } from './probe'

export const workItems = ref<WorkItemDto[]>([])
export const workMilestones = ref<WorkMilestoneDto[]>([])
export const workDependencies = ref<WorkItemDependencyDto[]>([])
export const workScmLinks = ref<ScmWorkLinkDto[]>([])
export const workError = ref<string | null>(null)

let workLoadGeneration = 0

function resetWorkWorkspaceState(): void {
  workLoadGeneration += 1
  workItems.value = []
  workMilestones.value = []
  workDependencies.value = []
  workScmLinks.value = []
  workError.value = null
}

watch([activeChannelEntryId, () => getActiveBaseUrl()], resetWorkWorkspaceState, { flush: 'sync' })

/** Items with no dates still need a bar, so the Gantt anchors them on created_at. */
export function itemRange(item: WorkItemDto): { start: number; end: number } {
  const start = item.start_at ?? item.created_at
  const end = item.due_at ?? start
  return { start, end: end > start ? end : start }
}

export const workSpan = computed(() => {
  if (workItems.value.length === 0) return { from: 0, to: 1 }
  let from = Number.POSITIVE_INFINITY
  let to = Number.NEGATIVE_INFINITY
  for (const item of workItems.value) {
    const { start, end } = itemRange(item)
    if (start < from) from = start
    if (end > to) to = end
  }
  return { from, to: to > from ? to : from + 1 }
})

function describe(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export async function loadWorkViews(): Promise<void> {
  const generation = ++workLoadGeneration
  if (!channelBearer.value) {
    workItems.value = []
    workMilestones.value = []
    workDependencies.value = []
    workScmLinks.value = []
    workError.value = null
    return
  }
  try {
    const data = await adapter.rest.call<WorkViewsQueryResponse>('WorkViewsQuery')
    if (generation !== workLoadGeneration) return
    workItems.value = data.items ?? []
    workMilestones.value = data.milestones ?? []
    workDependencies.value = data.dependencies ?? []
    workScmLinks.value = data.scm_links ?? []
    workError.value = null
  } catch (err: unknown) {
    if (generation !== workLoadGeneration) return
    workItems.value = []
    workMilestones.value = []
    workDependencies.value = []
    workScmLinks.value = []
    workError.value = describe(err)
    recordError('work_views_failed', workError.value)
  }
}

/**
 * The card moves on the board before the server answers, and a rejected patch
 * puts the previous snapshot back so the board never claims a move that did
 * not land.
 */
export async function patchWorkItem(id: string, patch: PatchWorkItemRequest): Promise<void> {
  const index = workItems.value.findIndex((item) => item.id === id)
  if (index < 0) return
  const previous = workItems.value[index]!
  const nextLocal: WorkItemDto = {
    ...previous,
    ...patch,
    updated_at: Date.now(),
  }
  workItems.value[index] = nextLocal
  if (!channelBearer.value) {
    workError.value = null
    return
  }
  const generation = workLoadGeneration
  try {
    const updated = await adapter.rest.call<WorkItemDto, PatchWorkItemRequest>('WorkItemsPatch', {
      path: { id },
      body: patch,
    })
    if (generation !== workLoadGeneration) return
    const currentIndex = workItems.value.findIndex((item) => item.id === id)
    if (currentIndex >= 0) workItems.value[currentIndex] = updated
    workError.value = null
  } catch (err: unknown) {
    if (generation !== workLoadGeneration) return
    const currentIndex = workItems.value.findIndex((item) => item.id === id)
    if (currentIndex >= 0) workItems.value[currentIndex] = previous
    workError.value = describe(err)
    recordError('work_patch_failed', workError.value)
  }
}

export async function createWorkItem(req: CreateWorkItemRequest): Promise<WorkItemDto | null> {
  if (!channelBearer.value) {
    workError.value = null
    return null
  }
  const generation = workLoadGeneration
  try {
    const created = await adapter.rest.call<WorkItemDto, CreateWorkItemRequest>('WorkItemsCreate', {
      body: req,
    })
    if (generation === workLoadGeneration) {
      workItems.value = [created, ...workItems.value.filter((i) => i.id !== created.id)]
      workError.value = null
    }
    return created
  } catch (err: unknown) {
    if (generation === workLoadGeneration) {
      workError.value = describe(err)
      recordError('work_create_failed', workError.value)
    }
    return null
  }
}

export function columnItems(status: WorkItemStatus): WorkItemDto[] {
  return workItems.value
    .filter((item) => item.status === status)
    .slice()
    .sort((a, b) => a.board_order - b.board_order || a.created_at - b.created_at)
}

/**
 * Dropping between two cards takes the midpoint of their board_order values so
 * only the moved row has to be patched; the end of a column appends.
 */
export function dropOrder(status: WorkItemStatus, beforeId: string | null): number {
  const column = columnItems(status)
  if (beforeId === null) {
    const last = column[column.length - 1]
    return last === undefined ? 0 : last.board_order + 1
  }
  const index = column.findIndex((item) => item.id === beforeId)
  if (index < 0) return column.length === 0 ? 0 : column[column.length - 1]!.board_order + 1
  const next = column[index]!
  const previous = column[index - 1]
  return previous === undefined ? next.board_order - 1 : (previous.board_order + next.board_order) / 2
}

export async function moveItem(id: string, status: WorkItemStatus, beforeId: string | null): Promise<void> {
  await patchWorkItem(id, { status, board_order: dropOrder(status, beforeId) })
}
