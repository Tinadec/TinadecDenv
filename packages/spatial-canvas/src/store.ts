import { computed, ref } from 'vue'
import type {
  BoardDocument,
  CanvasCollaboratorPresence,
  CanvasCommentPin,
  CanvasObjectDto,
  CanvasObjectKind,
  CanvasOp,
  CanvasOpBroadcastPayload,
  CanvasOpsRequest,
  CanvasOpsResponse,
  CanvasOwnerKind,
  CanvasPresencePayload,
  CanvasRejectedOp,
  CanvasViewport,
} from '@denv/ui-core/generated/contracts.gen'
import {
  applyCanvasOp,
  buildAcceptProposalOp,
  buildDismissProposalOp,
  buildPromoteToWorkItemDraft,
  createBoardDocument,
  createClientOpId,
  createObjectId,
  defaultGeometryForKind,
  findHumanDragLock,
  generateSortKey,
  isProposalObject,
  nextLamport,
  PROPOSAL_AUTHOR_KEY,
  PROPOSAL_FLAG_KEY,
  PROPOSAL_SUMMARY_KEY,
  type PromoteToWorkItemDraft,
} from './lww'

export interface SpatialCanvasTransport {
  fetchBoard?: (boardId: string) => Promise<BoardDocument>
  applyOps?: (boardId: string, request: CanvasOpsRequest) => Promise<CanvasOpsResponse>
  sendPresence?: (payload: CanvasPresencePayload) => Promise<void> | void
}

export interface SpatialCanvasStoreOptions {
  clientId?: string
  displayName?: string
  color?: string
  role?: 'human' | 'ai'
  transport?: SpatialCanvasTransport
}

const DEFAULT_PRESENCE_COLORS = ['#18181b', '#2563eb', '#059669', '#d97706', '#7c3aed', '#e11d48']

function pickColor(seed: string): string {
  let hash = 0
  for (let i = 0; i < seed.length; i += 1) {
    hash = (hash * 31 + seed.charCodeAt(i)) >>> 0
  }
  return DEFAULT_PRESENCE_COLORS[hash % DEFAULT_PRESENCE_COLORS.length]!
}

export function createSpatialCanvasStore(options: SpatialCanvasStoreOptions = {}) {
  const localClientId = ref(options.clientId ?? `cli_${Math.random().toString(36).slice(2, 9)}`)
  const localDisplayName = ref(options.displayName ?? 'You')
  const localColor = ref(options.color ?? pickColor(localClientId.value))
  const localRole = ref<'human' | 'ai'>(options.role ?? 'human')

  const boards = ref<Record<string, BoardDocument>>({})
  const activeBoardId = ref<string>('')
  const selectedIds = ref<string[]>([])
  const viewport = ref<CanvasViewport>({ x: 0, y: 0, zoom: 1 })
  const loading = ref(false)
  const syncError = ref<string | null>(null)
  const lastRejectedOps = ref<CanvasRejectedOp[]>([])
  const transport = options.transport ?? {}

  const activeBoard = computed<BoardDocument | null>(() => {
    const id = activeBoardId.value
    return id ? boards.value[id] ?? null : null
  })

  const visibleObjects = computed<CanvasObjectDto[]>(() => {
    const doc = activeBoard.value
    if (!doc) return []
    return Object.values(doc.objects)
      .filter((obj) => !obj.deleted)
      .sort((a, b) => (a.sort_key < b.sort_key ? -1 : a.sort_key > b.sort_key ? 1 : a.id.localeCompare(b.id)))
  })

  const committedObjects = computed<CanvasObjectDto[]>(() =>
    visibleObjects.value.filter((obj) => !isProposalObject(obj)),
  )

  const pendingProposals = computed<CanvasObjectDto[]>(() =>
    visibleObjects.value.filter((obj) => isProposalObject(obj)),
  )

  const activeCollaborators = computed<CanvasCollaboratorPresence[]>(() => {
    const doc = activeBoard.value
    if (!doc) return []
    return doc.collaborators ?? []
  })

  const humanDragLocksByObjectId = computed<Record<string, CanvasCollaboratorPresence>>(() => {
    const locks: Record<string, CanvasCollaboratorPresence> = {}
    for (const collab of activeCollaborators.value) {
      if (collab.role !== 'human' || !collab.dragging_object_ids?.length) continue
      for (const objId of collab.dragging_object_ids) {
        if (!locks[objId]) locks[objId] = collab
      }
    }
    return locks
  })

  function ensureBoard(
    boardId: string,
    meta: {
      title?: string
      owner_kind?: CanvasOwnerKind
      space_id?: string
      project_id?: string
      channel_id?: string
    } = {},
  ): BoardDocument {
    const existing = boards.value[boardId]
    if (existing) {
      activeBoardId.value = boardId
      return existing
    }
    const created = createBoardDocument(boardId, meta)
    boards.value = { ...boards.value, [boardId]: created }
    activeBoardId.value = boardId
    return created
  }

  async function loadBoard(
    boardId: string,
    meta: {
      title?: string
      owner_kind?: CanvasOwnerKind
      space_id?: string
      project_id?: string
      channel_id?: string
    } = {},
  ): Promise<BoardDocument> {
    activeBoardId.value = boardId
    selectedIds.value = []
    if (!transport.fetchBoard) {
      return ensureBoard(boardId, meta)
    }
    loading.value = true
    syncError.value = null
    try {
      const fetched = await transport.fetchBoard(boardId)
      boards.value = { ...boards.value, [boardId]: fetched }
      return fetched
    } catch (err: unknown) {
      syncError.value = err instanceof Error ? err.message : String(err)
      return ensureBoard(boardId, meta)
    } finally {
      loading.value = false
    }
  }

  async function commitOps(boardId: string, ops: CanvasOp[]): Promise<{
    acceptedIds: string[]
    rejected: CanvasRejectedOp[]
  }> {
    if (ops.length === 0) return { acceptedIds: [], rejected: [] }
    let doc = ensureBoard(boardId)
    const baseSeq = doc.seq
    const acceptedIds: string[] = []
    const rejected: CanvasRejectedOp[] = []

    for (const op of ops) {
      const res = applyCanvasOp(doc, op, {
        collaborators: doc.collaborators,
        writerId: op.actor_role === 'ai' ? 'ai_agent' : localClientId.value,
      })
      doc = res.doc
      if (res.accepted) {
        acceptedIds.push(op.client_op_id)
      } else if (res.rejected) {
        rejected.push(res.rejected)
      }
    }

    boards.value = { ...boards.value, [boardId]: doc }
    lastRejectedOps.value = rejected

    if (transport.applyOps && acceptedIds.length > 0) {
      try {
        const remote = await transport.applyOps(boardId, {
          board_id: boardId,
          client_id: localClientId.value,
          base_seq: baseSeq,
          ops: ops.filter((o) => acceptedIds.includes(o.client_op_id)),
        })
        const current = boards.value[boardId] ?? doc
        boards.value = {
          ...boards.value,
          [boardId]: {
            ...current,
            seq: Math.max(current.seq, remote.seq),
            objects: { ...current.objects, ...remote.objects },
            updated_at_unix_ms: Date.now(),
          },
        }
        if (remote.rejected_ops?.length) {
          lastRejectedOps.value = [...rejected, ...remote.rejected_ops]
        }
        syncError.value = null
      } catch (err: unknown) {
        syncError.value = err instanceof Error ? err.message : String(err)
      }
    }

    return { acceptedIds, rejected }
  }

  async function createObject(
    kind: CanvasObjectKind,
    input: {
      id?: string
      x?: number
      y?: number
      width?: number
      height?: number
      parent_id?: string | null
      props?: Record<string, unknown>
      actor_role?: 'human' | 'ai'
      proposal_only?: boolean
      boardId?: string
    } = {},
  ): Promise<CanvasObjectDto | null> {
    const boardId = input.boardId ?? activeBoardId.value
    if (!boardId) return null
    const doc = ensureBoard(boardId)
    const defaults = defaultGeometryForKind(kind)
    const existingList = Object.values(doc.objects)
      .filter((o) => !o.deleted)
      .sort((a, b) => (a.sort_key < b.sort_key ? -1 : 1))
    const lastSort = existingList[existingList.length - 1]?.sort_key ?? null
    const lamport = nextLamport(doc)
    const writer = input.actor_role === 'ai' ? 'ai_agent' : localClientId.value
    const ts = { lamport, writer_id: writer }
    const objectId = input.id ?? createObjectId(kind)
    const mergedProps = { ...defaults.props, ...(input.props ?? {}) }
    const timestamps: Record<string, { lamport: number; writer_id: string }> = {
      '*': ts,
    }
    for (const key of Object.keys(mergedProps)) {
      timestamps[`props.${key}`] = ts
    }

    const op: CanvasOp = {
      board_id: boardId,
      client_op_id: createClientOpId(),
      object_id: objectId,
      kind,
      parent_id: input.parent_id ?? null,
      has_parent_id: input.parent_id !== undefined,
      sort_key: generateSortKey(lastSort, null),
      x: input.x ?? 120 + (existingList.length % 5) * 36,
      y: input.y ?? 100 + (existingList.length % 4) * 36,
      width: input.width ?? defaults.width,
      height: input.height ?? defaults.height,
      rotation: 0,
      props: mergedProps,
      timestamps,
      actor_role: input.actor_role ?? localRole.value,
      proposal_only: input.proposal_only,
    }
    const { acceptedIds } = await commitOps(boardId, [op])
    if (acceptedIds.length === 0) return null
    return boards.value[boardId]?.objects[objectId] ?? null
  }

  async function proposeAiObject(
    kind: CanvasObjectKind,
    input: {
      authorName?: string
      summary?: string
      x?: number
      y?: number
      width?: number
      height?: number
      props?: Record<string, unknown>
      boardId?: string
    } = {},
  ): Promise<CanvasObjectDto | null> {
    return createObject(kind, {
      ...input,
      actor_role: 'ai',
      proposal_only: true,
      props: {
        ...(input.props ?? {}),
        [PROPOSAL_FLAG_KEY]: true,
        [PROPOSAL_AUTHOR_KEY]: input.authorName ?? 'AI Companion',
        [PROPOSAL_SUMMARY_KEY]: input.summary ?? 'Suggested layout item',
      },
    })
  }

  async function moveObject(
    objectId: string,
    x: number,
    y: number,
    options: { boardId?: string; actorRole?: 'human' | 'ai' } = {},
  ): Promise<boolean> {
    const boardId = options.boardId ?? activeBoardId.value
    const doc = boards.value[boardId]
    if (!doc || !doc.objects[objectId]) return false
    const lamport = nextLamport(doc)
    const writer = options.actorRole === 'ai' ? 'ai_agent' : localClientId.value
    const ts = { lamport, writer_id: writer }
    const { acceptedIds } = await commitOps(boardId, [
      {
        board_id: boardId,
        client_op_id: createClientOpId(),
        object_id: objectId,
        x: Math.round(x),
        y: Math.round(y),
        timestamps: { x: ts, y: ts },
        actor_role: options.actorRole ?? localRole.value,
        proposal_only: options.actorRole === 'ai',
      },
    ])
    return acceptedIds.length > 0
  }

  async function updateObjectProps(
    objectId: string,
    propsPatch: Record<string, unknown>,
    options: { boardId?: string; actorRole?: 'human' | 'ai'; proposalOnly?: boolean } = {},
  ): Promise<boolean> {
    const boardId = options.boardId ?? activeBoardId.value
    const doc = boards.value[boardId]
    if (!doc || !doc.objects[objectId]) return false
    const lamport = nextLamport(doc)
    const writer = options.actorRole === 'ai' ? 'ai_agent' : localClientId.value
    const ts = { lamport, writer_id: writer }
    const timestamps: Record<string, { lamport: number; writer_id: string }> = {}
    for (const key of Object.keys(propsPatch)) {
      timestamps[`props.${key}`] = ts
    }
    const { acceptedIds } = await commitOps(boardId, [
      {
        board_id: boardId,
        client_op_id: createClientOpId(),
        object_id: objectId,
        props: propsPatch,
        timestamps,
        actor_role: options.actorRole ?? localRole.value,
        proposal_only: options.proposalOnly ?? options.actorRole === 'ai',
      },
    ])
    return acceptedIds.length > 0
  }

  async function deleteObject(objectId: string, boardId = activeBoardId.value): Promise<boolean> {
    const doc = boards.value[boardId]
    if (!doc || !doc.objects[objectId]) return false
    const lamport = nextLamport(doc)
    const { acceptedIds } = await commitOps(boardId, [
      {
        board_id: boardId,
        client_op_id: createClientOpId(),
        object_id: objectId,
        deleted: true,
        deleted_ts: { lamport, writer_id: localClientId.value },
        actor_role: localRole.value,
        proposal_only: false,
      },
    ])
    if (acceptedIds.length > 0) {
      selectedIds.value = selectedIds.value.filter((id) => id !== objectId)
    }
    return acceptedIds.length > 0
  }

  async function acceptProposal(objectId: string, boardId = activeBoardId.value): Promise<boolean> {
    const doc = boards.value[boardId]
    if (!doc) return false
    const ops = buildAcceptProposalOp(doc, objectId, localClientId.value)
    if (ops.length === 0) return false
    const { acceptedIds } = await commitOps(boardId, ops)
    return acceptedIds.length > 0
  }

  async function dismissProposal(objectId: string, boardId = activeBoardId.value): Promise<boolean> {
    const doc = boards.value[boardId]
    if (!doc) return false
    const op = buildDismissProposalOp(doc, objectId, localClientId.value)
    if (!op) return false
    const { acceptedIds } = await commitOps(boardId, [op])
    if (acceptedIds.length > 0) {
      selectedIds.value = selectedIds.value.filter((id) => id !== objectId)
    }
    return acceptedIds.length > 0
  }

  async function acceptAllProposals(boardId = activeBoardId.value): Promise<number> {
    const doc = boards.value[boardId]
    if (!doc) return 0
    const ids = Object.values(doc.objects)
      .filter((o) => isProposalObject(o))
      .map((o) => o.id)
    let count = 0
    for (const id of ids) {
      if (await acceptProposal(id, boardId)) count += 1
    }
    return count
  }

  async function dismissAllProposals(boardId = activeBoardId.value): Promise<number> {
    const doc = boards.value[boardId]
    if (!doc) return 0
    const ids = Object.values(doc.objects)
      .filter((o) => isProposalObject(o))
      .map((o) => o.id)
    let count = 0
    for (const id of ids) {
      if (await dismissProposal(id, boardId)) count += 1
    }
    return count
  }

  function ingestRemoteOpBroadcast(payload: CanvasOpBroadcastPayload): void {
    let doc = ensureBoard(payload.board_id)
    for (const op of payload.ops) {
      const res = applyCanvasOp(doc, op, {
        collaborators: doc.collaborators,
        writerId: payload.client_id,
      })
      doc = res.doc
    }
    doc = { ...doc, seq: Math.max(doc.seq, payload.seq) }
    boards.value = { ...boards.value, [payload.board_id]: doc }
  }

  function ingestPresence(payload: CanvasPresencePayload): void {
    const doc = ensureBoard(payload.board_id)
    const others = (doc.collaborators ?? []).filter(
      (c) => c.client_id !== payload.collaborator.client_id,
    )
    const nextDoc: BoardDocument = {
      ...doc,
      collaborators: [...others, payload.collaborator],
    }
    boards.value = { ...boards.value, [payload.board_id]: nextDoc }
  }

  function updateLocalPresence(patch: Partial<CanvasCollaboratorPresence>): void {
    const boardId = activeBoardId.value
    if (!boardId) return
    const presence: CanvasCollaboratorPresence = {
      client_id: localClientId.value,
      display_name: localDisplayName.value,
      color: localColor.value,
      role: localRole.value,
      selection: selectedIds.value,
      viewport: viewport.value,
      updated_at_unix_ms: Date.now(),
      ...patch,
    }
    const payload: CanvasPresencePayload = {
      board_id: boardId,
      collaborator: presence,
    }
    ingestPresence(payload)
    void transport.sendPresence?.(payload)
  }

  function setDraggingObjects(objectIds: string[]): void {
    updateLocalPresence({ dragging_object_ids: objectIds })
  }

  function addCommentPin(input: { x: number; y: number; body: string; objectId?: string | null }): CanvasCommentPin | null {
    const doc = activeBoard.value
    if (!doc || !input.body.trim()) return null
    const now = Date.now()
    const pin: CanvasCommentPin = {
      pin_id: `pin_${now.toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
      board_id: doc.board_id,
      object_id: input.objectId ?? null,
      x: Math.round(input.x),
      y: Math.round(input.y),
      author_id: localClientId.value,
      author_name: localDisplayName.value,
      author_kind: localRole.value,
      body: input.body.trim(),
      mentions: [],
      replies: [],
      resolved: false,
      created_at_unix_ms: now,
      updated_at_unix_ms: now,
    }
    boards.value = {
      ...boards.value,
      [doc.board_id]: {
        ...doc,
        comments: [...doc.comments, pin],
        updated_at_unix_ms: now,
      },
    }
    return pin
  }

  function resolveCommentPin(pinId: string, resolved = true): void {
    const doc = activeBoard.value
    if (!doc) return
    boards.value = {
      ...boards.value,
      [doc.board_id]: {
        ...doc,
        comments: doc.comments.map((c) => (c.pin_id === pinId ? { ...c, resolved } : c)),
      },
    }
  }

  function selectOnly(objectId: string): void {
    selectedIds.value = [objectId]
    updateLocalPresence({ selection: [objectId] })
  }

  function toggleSelect(objectId: string): void {
    if (selectedIds.value.includes(objectId)) {
      selectedIds.value = selectedIds.value.filter((id) => id !== objectId)
    } else {
      selectedIds.value = [...selectedIds.value, objectId]
    }
    updateLocalPresence({ selection: selectedIds.value })
  }

  function clearSelection(): void {
    selectedIds.value = []
    updateLocalPresence({ selection: [] })
  }

  function isLockedByOtherHuman(objectId: string): CanvasCollaboratorPresence | null {
    return findHumanDragLock(activeCollaborators.value, objectId, localClientId.value)
  }

  function buildPromoteDraft(): PromoteToWorkItemDraft | null {
    const doc = activeBoard.value
    if (!doc) return null
    return buildPromoteToWorkItemDraft(doc, selectedIds.value)
  }

  return {
    localClientId,
    localDisplayName,
    localColor,
    localRole,
    boards,
    activeBoardId,
    activeBoard,
    visibleObjects,
    committedObjects,
    pendingProposals,
    activeCollaborators,
    humanDragLocksByObjectId,
    selectedIds,
    viewport,
    loading,
    syncError,
    lastRejectedOps,
    ensureBoard,
    loadBoard,
    commitOps,
    createObject,
    proposeAiObject,
    moveObject,
    updateObjectProps,
    deleteObject,
    acceptProposal,
    dismissProposal,
    acceptAllProposals,
    dismissAllProposals,
    ingestRemoteOpBroadcast,
    ingestPresence,
    updateLocalPresence,
    setDraggingObjects,
    addCommentPin,
    resolveCommentPin,
    selectOnly,
    toggleSelect,
    clearSelection,
    isLockedByOtherHuman,
    buildPromoteDraft,
  }
}

export type SpatialCanvasStore = ReturnType<typeof createSpatialCanvasStore>
