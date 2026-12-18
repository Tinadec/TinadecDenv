import { describe, expect, it, vi } from 'vitest'
import boardVueSrc from './components/SpatialCanvasBoard.vue?raw'
import {
  CanvasObjectKindValues,
  type BoardDocument,
  type CanvasOp,
  type CanvasOpsResponse,
} from '@denv/ui-core/generated/contracts.gen'
import {
  applyCanvasOp,
  buildPromoteToWorkItemDraft,
  compareLwwTimestamp,
  createBoardDocument,
  FORBIDDEN_BOARD_PROP_KEYS,
  isProposalObject,
  PROPOSAL_FLAG_KEY,
  PROPOSAL_PATCH_KEY,
  PROPOSAL_TARGET_ID_KEY,
  wouldCreateCycle,
} from './lww'
import { createSpatialCanvasStore } from './store'

describe('@denv/spatial-canvas LWW engine & collaborative store', () => {
  it('supports all 8 object kinds keyed by first-class board_id', async () => {
    const store = createSpatialCanvasStore({ clientId: 'usr_alice', displayName: 'Alice' })
    store.ensureBoard('brd_proj_alpha', { title: 'Alpha Architecture', owner_kind: 'project', project_id: 'prj_alpha' })

    expect(CanvasObjectKindValues).toEqual([
      'work',
      'section',
      'sticky',
      'text',
      'drawing',
      'media',
      'connector',
      'board',
    ])

    for (const kind of CanvasObjectKindValues) {
      const created = await store.createObject(kind, {
        props: { title: `Node ${kind}` },
      })
      expect(created).not.toBeNull()
      expect(created?.kind).toBe(kind)
    }

    expect(store.visibleObjects.value).toHaveLength(8)
    expect(store.activeBoard.value?.board_id).toBe('brd_proj_alpha')
  })

  it('resolves property-level LWW conflicts deterministically by (lamport, writer_id)', () => {
    expect(compareLwwTimestamp({ lamport: 3, writer_id: 'a' }, { lamport: 2, writer_id: 'z' })).toBeGreaterThan(0)
    expect(compareLwwTimestamp({ lamport: 3, writer_id: 'b' }, { lamport: 3, writer_id: 'a' })).toBeGreaterThan(0)
    expect(compareLwwTimestamp({ lamport: 3, writer_id: 'a' }, { lamport: 3, writer_id: 'a' })).toBe(0)

    let doc = createBoardDocument('brd_lww')
    const op1: CanvasOp = {
      board_id: 'brd_lww',
      client_op_id: 'op_1',
      object_id: 'obj_1',
      kind: 'sticky',
      x: 100,
      y: 200,
      props: { text: 'Initial' },
      timestamps: {
        x: { lamport: 5, writer_id: 'usr_b' },
        y: { lamport: 5, writer_id: 'usr_b' },
        'props.text': { lamport: 5, writer_id: 'usr_b' },
      },
    }
    doc = applyCanvasOp(doc, op1).doc

    // Stale lamport for x is ignored, newer lamport for y wins
    const op2: CanvasOp = {
      board_id: 'brd_lww',
      client_op_id: 'op_2',
      object_id: 'obj_1',
      x: 999,
      y: 350,
      timestamps: {
        x: { lamport: 4, writer_id: 'usr_z' },
        y: { lamport: 6, writer_id: 'usr_a' },
      },
    }
    doc = applyCanvasOp(doc, op2).doc
    expect(doc.objects.obj_1?.x).toBe(100)
    expect(doc.objects.obj_1?.y).toBe(350)
  })

  it('rejects forbidden task-copy keys and DAG parent_id cycles', () => {
    let doc = createBoardDocument('brd_guard')
    for (const forbiddenKey of FORBIDDEN_BOARD_PROP_KEYS) {
      const res = applyCanvasOp(doc, {
        board_id: 'brd_guard',
        client_op_id: `op_forbid_${forbiddenKey}`,
        object_id: 'obj_w1',
        kind: 'work',
        props: { [forbiddenKey]: { copied: true } },
      })
      expect(res.accepted).toBe(false)
      expect(res.rejected?.code).toBe('forbidden_prop_key')
    }

    doc = applyCanvasOp(doc, {
      board_id: 'brd_guard',
      client_op_id: 'op_a',
      object_id: 'sec_a',
      kind: 'section',
    }).doc
    doc = applyCanvasOp(doc, {
      board_id: 'brd_guard',
      client_op_id: 'op_b',
      object_id: 'sec_b',
      kind: 'section',
      has_parent_id: true,
      parent_id: 'sec_a',
    }).doc

    expect(wouldCreateCycle(doc.objects, 'sec_a', 'sec_b')).toBe(true)
    const cycleRes = applyCanvasOp(doc, {
      board_id: 'brd_guard',
      client_op_id: 'op_cycle',
      object_id: 'sec_a',
      has_parent_id: true,
      parent_id: 'sec_b',
    })
    expect(cycleRes.accepted).toBe(false)
    expect(cycleRes.rejected?.code).toBe('parent_cycle')
  })

  it('enforces human drag-lock protection and AI polite proposal layer Accept / Dismiss', async () => {
    const store = createSpatialCanvasStore({ clientId: 'usr_alice', displayName: 'Alice' })
    store.ensureBoard('brd_collab')

    const sticky = await store.createObject('sticky', {
      id: 'obj_sticky_1',
      x: 50,
      y: 60,
      props: { text: 'User note' },
    })
    expect(sticky).not.toBeNull()

    // Human Bob starts dragging obj_sticky_1
    store.ingestPresence({
      board_id: 'brd_collab',
      collaborator: {
        client_id: 'usr_bob',
        display_name: 'Bob',
        color: '#2563eb',
        role: 'human',
        cursor_x: 90,
        cursor_y: 80,
        selection: ['obj_sticky_1'],
        dragging_object_ids: ['obj_sticky_1'],
        updated_at_unix_ms: Date.now(),
      },
    })
    expect(store.humanDragLocksByObjectId.value['obj_sticky_1']?.display_name).toBe('Bob')

    // AI attempts to move human-dragged object -> rejected with human_drag_lock
    const moved = await store.moveObject('obj_sticky_1', 400, 400, { actorRole: 'ai' })
    expect(moved).toBe(false)
    expect(store.lastRejectedOps.value[0]?.code).toBe('human_drag_lock')
    expect(store.activeBoard.value?.objects['obj_sticky_1']?.x).toBe(50)

    // AI proposes two objects politely into proposal layer
    const propA = await store.proposeAiObject('sticky', {
      authorName: 'Architect AI',
      summary: 'Cluster auth tasks',
      props: { text: 'Auth edge cases' },
    })
    const propB = await store.proposeAiObject('work', {
      authorName: 'Architect AI',
      summary: 'Suggested test card',
      props: { title: 'Add race test' },
    })
    expect(propA && isProposalObject(propA)).toBe(true)
    expect(propB && isProposalObject(propB)).toBe(true)
    expect(store.pendingProposals.value).toHaveLength(2)

    // Accept propA -> promotes to committed object; Dismiss propB -> tombstoned
    expect(await store.acceptProposal(propA!.id)).toBe(true)
    expect(isProposalObject(store.activeBoard.value?.objects[propA!.id])).toBe(false)

    expect(await store.dismissProposal(propB!.id)).toBe(true)
    expect(store.activeBoard.value?.objects[propB!.id]?.deleted).toBe(true)
    expect(store.pendingProposals.value).toHaveLength(0)

    // Patch-style proposal targeting an existing object merges cleanly on Accept
    const patchProp = await store.createObject('sticky', {
      actor_role: 'ai',
      proposal_only: true,
      props: {
        [PROPOSAL_FLAG_KEY]: true,
        [PROPOSAL_TARGET_ID_KEY]: 'obj_sticky_1',
        [PROPOSAL_PATCH_KEY]: { text: 'Refined user note' },
      },
    })
    expect(patchProp).not.toBeNull()
    expect(await store.acceptProposal(patchProp!.id)).toBe(true)
    expect(store.activeBoard.value?.objects['obj_sticky_1']?.props.text).toBe('Refined user note')
    expect(store.activeBoard.value?.objects[patchProp!.id]?.deleted).toBe(true)
  })

  it('builds structured Promote-to-WorkItem draft from selected canvas objects and syncs over REST transport', async () => {
    const fetchBoard = vi.fn(async (boardId: string): Promise<BoardDocument> =>
      createBoardDocument(boardId, { title: 'Sprint Board', project_id: 'prj_core' }),
    )
    const applyOps = vi.fn(
      async (boardId: string, req: { ops: CanvasOp[] }): Promise<CanvasOpsResponse> => ({
        board_id: boardId,
        seq: 10,
        accepted_op_ids: req.ops.map((o) => o.client_op_id),
        rejected_ops: [],
        objects: {},
      }),
    )

    const store = createSpatialCanvasStore({
      clientId: 'usr_me',
      displayName: 'Me',
      transport: { fetchBoard, applyOps },
    })

    await store.loadBoard('brd_sprint_1')
    expect(fetchBoard).toHaveBeenCalledWith('brd_sprint_1')

    const o1 = await store.createObject('sticky', { props: { text: 'Fix CNB webhook signature' } })
    const o2 = await store.createObject('text', { props: { text: 'Verify .cnb.yml events' } })
    expect(applyOps).toHaveBeenCalled()

    store.selectOnly(o1!.id)
    store.toggleSelect(o2!.id)

    const draft = store.buildPromoteDraft() ?? buildPromoteToWorkItemDraft(store.activeBoard.value!, store.selectedIds.value)
    expect(draft).not.toBeNull()
    expect(draft?.board_id).toBe('brd_sprint_1')
    expect(draft?.project_id).toBe('prj_core')
    expect(draft?.title).toContain('Fix CNB webhook signature')
    expect(draft?.object_ids).toEqual([o1!.id, o2!.id])
    expect(draft?.labels).toContain('from-canvas')
  })

  it('SpatialCanvasBoard.vue preserves required testids and monochrome/no-native-select invariants', () => {
    const vueSrc = boardVueSrc
    expect(vueSrc).toContain('data-testid="spatial-canvas-board"')
    expect(vueSrc).toContain('data-testid="canvas-promote-workitem-btn"')
    expect(vueSrc).toContain('data-testid="canvas-drag-lock-badge"')
    expect(vueSrc).toContain('data-testid="canvas-proposal-badge"')
    expect(vueSrc).toContain('canvas-proposal-accept-')
    expect(vueSrc).toContain('canvas-proposal-dismiss-')
    expect(vueSrc).toContain('canvas-presence-cursor-')
    expect(vueSrc).not.toMatch(/<select[\s>]/i)
    expect(vueSrc).not.toContain('--text-success')
  })
})
