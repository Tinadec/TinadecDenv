import {
  CanvasObjectKindValues,
  IdPrefix,
  type BoardDocument,
  type CanvasCollaboratorPresence,
  type CanvasLwwTimestamp,
  type CanvasObjectDto,
  type CanvasObjectKind,
  type CanvasOp,
  type CanvasOwnerKind,
  type CanvasRejectedOp,
} from '@denv/ui-core/generated/contracts.gen'

/**
 * Forbidden property keys matching SpatialBoardCoordinator's reference-only invariant:
 * canvas objects MUST reference WorkItems/Sessions by ID (`work_item_id`, `session_id`, `thread_id`)
 * and never duplicate authoritative mutable task/session copies inside `props`.
 */
export const FORBIDDEN_BOARD_PROP_KEYS = new Set<string>([
  'work_item_snapshot',
  'work_item_copy',
  'task_copy',
  'session_messages',
  'session_transcript',
  'authoritative_status_copy',
])

export const PROPOSAL_FLAG_KEY = '__proposal'
export const PROPOSAL_AUTHOR_KEY = '__proposal_author'
export const PROPOSAL_SUMMARY_KEY = '__proposal_summary'
export const PROPOSAL_TARGET_ID_KEY = '__proposal_target_id'
export const PROPOSAL_PATCH_KEY = '__proposal_patch'

export const CANVAS_OBJECT_KINDS: readonly CanvasObjectKind[] = CanvasObjectKindValues

export interface ApplyCanvasOpResult {
  doc: BoardDocument
  accepted: boolean
  rejected?: CanvasRejectedOp
  object?: CanvasObjectDto
}

export interface PromoteToWorkItemDraft {
  board_id: string
  project_id?: string
  title: string
  description_md: string
  object_ids: string[]
  labels: string[]
}

export function createBoardId(suffix?: string): string {
  const token = suffix ?? `${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 8)}`
  return `${IdPrefix.CanvasBoard}${token}`
}

export function createObjectId(kind: CanvasObjectKind): string {
  return `obj_${kind}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`
}

export function createClientOpId(): string {
  return `op_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 8)}`
}

export function createBoardDocument(
  boardId: string,
  options: {
    title?: string
    owner_kind?: CanvasOwnerKind
    space_id?: string
    project_id?: string
    channel_id?: string
    now?: number
  } = {},
): BoardDocument {
  const now = options.now ?? Date.now()
  return {
    board_id: boardId,
    title: options.title ?? 'Untitled Canvas',
    owner_kind: options.owner_kind ?? 'project',
    space_id: options.space_id,
    project_id: options.project_id,
    channel_id: options.channel_id,
    seq: 0,
    objects: {},
    comments: [],
    collaborators: [],
    created_at_unix_ms: now,
    updated_at_unix_ms: now,
  }
}

/**
 * Total order on logical LWW timestamps `(lamport, writer_id)`.
 * Returns > 0 if `a` wins over `b`, < 0 if `b` wins, 0 if identical.
 */
export function compareLwwTimestamp(
  a?: CanvasLwwTimestamp | null,
  b?: CanvasLwwTimestamp | null,
): number {
  if (!a && !b) return 0
  if (a && !b) return 1
  if (!a && b) return -1
  if (a!.lamport !== b!.lamport) return a!.lamport - b!.lamport
  if (a!.writer_id === b!.writer_id) return 0
  return a!.writer_id > b!.writer_id ? 1 : -1
}

export function nextLamport(doc: BoardDocument, localFloor = 0): number {
  let max = Math.max(localFloor, doc.seq)
  for (const obj of Object.values(doc.objects)) {
    for (const ts of Object.values(obj.prop_timestamps ?? {})) {
      if (ts.lamport > max) max = ts.lamport
    }
    if (obj.deleted_ts && obj.deleted_ts.lamport > max) {
      max = obj.deleted_ts.lamport
    }
  }
  return max + 1
}

/**
 * Lexicographic fractional sort key generator between `prev` and `next`.
 */
export function generateSortKey(prev?: string | null, next?: string | null): string {
  const alphabet = '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz'
  const a = prev ?? ''
  const b = next ?? ''
  if (!a && !b) return 'a0'
  if (a && !b) return `${a}V`
  if (!a && b) return `0${b}`
  let i = 0
  while (i < a.length || i < b.length) {
    const ca = i < a.length ? alphabet.indexOf(a[i]!) : 0
    const cb = i < b.length ? alphabet.indexOf(b[i]!) : alphabet.length - 1
    if (cb - ca > 1) {
      const mid = Math.floor((ca + cb) / 2)
      return a.slice(0, i) + alphabet[mid]!
    }
    i += 1
  }
  return `${a}V`
}

/**
 * DAG parent_id cycle detection: returns true if setting `objectId.parent_id = candidateParentId`
 * would introduce a cycle.
 */
export function wouldCreateCycle(
  objects: Record<string, CanvasObjectDto>,
  objectId: string,
  candidateParentId: string | null | undefined,
): boolean {
  if (!candidateParentId) return false
  if (candidateParentId === objectId) return true
  const visited = new Set<string>([objectId])
  let cursor: string | null | undefined = candidateParentId
  while (cursor) {
    if (visited.has(cursor)) return true
    visited.add(cursor)
    cursor = objects[cursor]?.parent_id ?? null
  }
  return false
}

export function findForbiddenPropKey(props?: Record<string, unknown>): string | null {
  if (!props) return null
  for (const key of Object.keys(props)) {
    if (FORBIDDEN_BOARD_PROP_KEYS.has(key)) {
      return key
    }
  }
  return null
}

/**
 * Returns the human collaborator holding a drag lock on `objectId`, if any.
 */
export function findHumanDragLock(
  collaborators: readonly CanvasCollaboratorPresence[],
  objectId: string,
  excludeClientId?: string,
): CanvasCollaboratorPresence | null {
  for (const collab of collaborators) {
    if (collab.role !== 'human') continue
    if (excludeClientId && collab.client_id === excludeClientId) continue
    if (collab.dragging_object_ids?.includes(objectId)) {
      return collab
    }
  }
  return null
}

export function isProposalObject(obj: CanvasObjectDto | null | undefined): boolean {
  if (!obj || obj.deleted) return false
  return obj.props?.[PROPOSAL_FLAG_KEY] === true
}

export function defaultGeometryForKind(kind: CanvasObjectKind): {
  width: number
  height: number
  props: Record<string, unknown>
} {
  switch (kind) {
    case 'section':
      return { width: 420, height: 280, props: { title: 'Section', color: 'zinc' } }
    case 'work':
      return { width: 250, height: 124, props: { title: 'Work Card', status: 'todo', priority: 'medium' } }
    case 'sticky':
      return { width: 210, height: 150, props: { text: 'New sticky note', tone: 'amber' } }
    case 'text':
      return { width: 240, height: 72, props: { text: 'Heading or note' } }
    case 'drawing':
      return {
        width: 200,
        height: 120,
        props: { path: 'M 14 78 Q 56 18, 108 62 T 186 38', strokeWidth: 2.5 },
      }
    case 'media':
      return { width: 260, height: 168, props: { title: 'Media Frame', url: '', caption: 'Attach image or diagram' } }
    case 'connector':
      return { width: 160, height: 60, props: { label: 'links to', from_id: '', to_id: '' } }
    case 'board':
      return { width: 240, height: 132, props: { title: 'Linked Sub-Board', target_board_id: '' } }
  }
}

function getOpTimestamp(
  op: CanvasOp,
  field: string,
  fallbackLamport: number,
  fallbackWriter: string,
): CanvasLwwTimestamp {
  const exact = op.timestamps?.[field]
  if (exact) return exact
  const globalTs = op.timestamps?.['*']
  if (globalTs) return globalTs
  return { lamport: fallbackLamport, writer_id: fallbackWriter }
}

/**
 * Applies a single property-level LWW `CanvasOp` to a `BoardDocument`.
 * Enforces:
 * - board_id match
 * - ForbiddenBoardPropKeys rejection
 * - DAG parent_id cycle rejection
 * - AI polite iron law: AI ops cannot overwrite a human-dragged object and default to proposal layer
 */
export function applyCanvasOp(
  doc: BoardDocument,
  op: CanvasOp,
  options: {
    collaborators?: readonly CanvasCollaboratorPresence[]
    writerId?: string
    now?: number
  } = {},
): ApplyCanvasOpResult {
  const now = options.now ?? Date.now()
  if (op.board_id !== doc.board_id) {
    return {
      doc,
      accepted: false,
      rejected: {
        client_op_id: op.client_op_id,
        object_id: op.object_id,
        code: 'board_mismatch',
        message: `Op board_id "${op.board_id}" does not match "${doc.board_id}"`,
      },
    }
  }

  const forbidden = findForbiddenPropKey(op.props)
  if (forbidden) {
    return {
      doc,
      accepted: false,
      rejected: {
        client_op_id: op.client_op_id,
        object_id: op.object_id,
        code: 'forbidden_prop_key',
        message: `Property "${forbidden}" is forbidden on canvas objects (use references instead of copies)`,
      },
    }
  }

  const collaborators = options.collaborators ?? doc.collaborators ?? []
  const dragLock = findHumanDragLock(collaborators, op.object_id, options.writerId)
  if (op.actor_role === 'ai' && dragLock) {
    return {
      doc,
      accepted: false,
      rejected: {
        client_op_id: op.client_op_id,
        object_id: op.object_id,
        code: 'human_drag_lock',
        message: `Object "${op.object_id}" is currently dragged by ${dragLock.display_name}`,
      },
    }
  }

  if (op.has_parent_id && wouldCreateCycle(doc.objects, op.object_id, op.parent_id)) {
    return {
      doc,
      accepted: false,
      rejected: {
        client_op_id: op.client_op_id,
        object_id: op.object_id,
        code: 'parent_cycle',
        message: `Reparenting "${op.object_id}" under "${op.parent_id}" would create a cycle`,
      },
    }
  }

  const fallbackLamport = nextLamport(doc)
  const fallbackWriter = options.writerId ?? (op.actor_role === 'ai' ? 'ai_agent' : 'local')
  const existing = doc.objects[op.object_id]
  const kind: CanvasObjectKind = op.kind ?? existing?.kind ?? 'sticky'
  const defaults = defaultGeometryForKind(kind)

  const baseObj: CanvasObjectDto = existing
    ? {
        ...existing,
        props: { ...existing.props },
        prop_timestamps: { ...existing.prop_timestamps },
      }
    : {
        id: op.object_id,
        kind,
        parent_id: null,
        sort_key: generateSortKey(),
        x: 120,
        y: 120,
        width: defaults.width,
        height: defaults.height,
        rotation: 0,
        props: { ...defaults.props },
        prop_timestamps: {},
        deleted: false,
        deleted_ts: null,
        updated_at_unix_ms: now,
      }

  const applyScalar = <K extends 'kind' | 'sort_key' | 'x' | 'y' | 'width' | 'height' | 'rotation'>(
    field: K,
    nextValue: CanvasObjectDto[K] | undefined,
  ): void => {
    if (nextValue === undefined) return
    const ts = getOpTimestamp(op, field, fallbackLamport, fallbackWriter)
    const prevTs = baseObj.prop_timestamps[field]
    if (compareLwwTimestamp(ts, prevTs) >= 0) {
      baseObj[field] = nextValue
      baseObj.prop_timestamps[field] = ts
    }
  }

  applyScalar('kind', op.kind)
  applyScalar('sort_key', op.sort_key)
  applyScalar('x', op.x)
  applyScalar('y', op.y)
  applyScalar('width', op.width)
  applyScalar('height', op.height)
  applyScalar('rotation', op.rotation)

  if (op.has_parent_id) {
    const ts = getOpTimestamp(op, 'parent_id', fallbackLamport, fallbackWriter)
    if (compareLwwTimestamp(ts, baseObj.prop_timestamps.parent_id) >= 0) {
      baseObj.parent_id = op.parent_id ?? null
      baseObj.prop_timestamps.parent_id = ts
    }
  }

  if (op.props) {
    for (const [key, val] of Object.entries(op.props)) {
      const propKey = `props.${key}`
      const ts = getOpTimestamp(op, propKey, fallbackLamport, fallbackWriter)
      if (compareLwwTimestamp(ts, baseObj.prop_timestamps[propKey]) >= 0) {
        if (val === undefined) {
          delete baseObj.props[key]
        } else {
          baseObj.props[key] = val
        }
        baseObj.prop_timestamps[propKey] = ts
      }
    }
  }

  // AI polite proposal layer: AI-authored creates/updates land in proposal layer unless explicitly committed
  if (op.actor_role === 'ai' && op.proposal_only !== false) {
    const propKey = `props.${PROPOSAL_FLAG_KEY}`
    const ts = getOpTimestamp(op, propKey, fallbackLamport, fallbackWriter)
    if (compareLwwTimestamp(ts, baseObj.prop_timestamps[propKey]) >= 0) {
      baseObj.props[PROPOSAL_FLAG_KEY] = true
      baseObj.prop_timestamps[propKey] = ts
    }
  }

  if (op.deleted !== undefined) {
    const delTs = op.deleted_ts ?? getOpTimestamp(op, 'deleted', fallbackLamport, fallbackWriter)
    if (compareLwwTimestamp(delTs, baseObj.deleted_ts) >= 0) {
      baseObj.deleted = op.deleted
      baseObj.deleted_ts = delTs
    }
  }

  baseObj.updated_at_unix_ms = now

  const nextDoc: BoardDocument = {
    ...doc,
    seq: doc.seq + 1,
    objects: {
      ...doc.objects,
      [baseObj.id]: baseObj,
    },
    updated_at_unix_ms: now,
  }

  return {
    doc: nextDoc,
    accepted: true,
    object: baseObj,
  }
}

export function buildAcceptProposalOp(
  doc: BoardDocument,
  objectId: string,
  writerId: string,
): CanvasOp[] {
  const obj = doc.objects[objectId]
  if (!obj || !isProposalObject(obj)) return []
  const lamport = nextLamport(doc)
  const ts: CanvasLwwTimestamp = { lamport, writer_id: writerId }
  const ops: CanvasOp[] = []

  const targetId = typeof obj.props[PROPOSAL_TARGET_ID_KEY] === 'string'
    ? obj.props[PROPOSAL_TARGET_ID_KEY]
    : ''

  if (targetId && doc.objects[targetId]) {
    const patch = (obj.props[PROPOSAL_PATCH_KEY] ?? {}) as Record<string, unknown>
    const cleanProps: Record<string, unknown> = {}
    const timestamps: Record<string, CanvasLwwTimestamp> = {}
    for (const [k, v] of Object.entries(patch)) {
      if (!k.startsWith('__proposal') && !FORBIDDEN_BOARD_PROP_KEYS.has(k)) {
        cleanProps[k] = v
        timestamps[`props.${k}`] = ts
      }
    }
    ops.push({
      board_id: doc.board_id,
      client_op_id: createClientOpId(),
      object_id: targetId,
      props: cleanProps,
      timestamps,
      actor_role: 'human',
      proposal_only: false,
    })
    ops.push({
      board_id: doc.board_id,
      client_op_id: createClientOpId(),
      object_id: objectId,
      deleted: true,
      deleted_ts: { lamport: lamport + 1, writer_id: writerId },
      actor_role: 'human',
      proposal_only: false,
    })
    return ops
  }

  ops.push({
    board_id: doc.board_id,
    client_op_id: createClientOpId(),
    object_id: objectId,
    props: {
      [PROPOSAL_FLAG_KEY]: false,
      [PROPOSAL_SUMMARY_KEY]: '',
    },
    timestamps: {
      [`props.${PROPOSAL_FLAG_KEY}`]: ts,
      [`props.${PROPOSAL_SUMMARY_KEY}`]: ts,
    },
    actor_role: 'human',
    proposal_only: false,
  })
  return ops
}

export function buildDismissProposalOp(
  doc: BoardDocument,
  objectId: string,
  writerId: string,
): CanvasOp | null {
  const obj = doc.objects[objectId]
  if (!obj || !isProposalObject(obj)) return null
  const lamport = nextLamport(doc)
  return {
    board_id: doc.board_id,
    client_op_id: createClientOpId(),
    object_id: objectId,
    deleted: true,
    deleted_ts: { lamport, writer_id: writerId },
    actor_role: 'human',
    proposal_only: false,
  }
}

export function buildPromoteToWorkItemDraft(
  doc: BoardDocument,
  selectedIds: readonly string[],
): PromoteToWorkItemDraft | null {
  const selectedObjects = selectedIds
    .map((id) => doc.objects[id])
    .filter((obj): obj is CanvasObjectDto => Boolean(obj && !obj.deleted))
  if (selectedObjects.length === 0) return null

  const first = selectedObjects[0]!
  const primaryTitle =
    String(first.props.title ?? first.props.text ?? first.props.label ?? '').trim() ||
    `Canvas ${first.kind} item`
  const title =
    selectedObjects.length === 1
      ? primaryTitle.slice(0, 120)
      : `${primaryTitle.slice(0, 80)} (+${selectedObjects.length - 1} items)`

  const lines: string[] = [
    `Promoted from Spatial Canvas board \`${doc.board_id}\` (${doc.title}):`,
    '',
  ]
  for (const obj of selectedObjects) {
    const label = String(obj.props.title ?? obj.props.text ?? obj.props.label ?? obj.id).trim()
    lines.push(`- [${obj.kind}] **${label}** (\`${obj.id}\`)`)
  }

  return {
    board_id: doc.board_id,
    project_id: doc.project_id,
    title,
    description_md: lines.join('\n'),
    object_ids: selectedObjects.map((o) => o.id),
    labels: ['from-canvas'],
  }
}
