/// <reference lib="es2024.promise" />
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { buildQrSvgPath, generateQrMatrix } from './qrSvg'
import {
  activeCompanionStreams,
  dismissCompanionStream,
  generateOfficePairingCode,
  handleBridgeSseEvent,
  loadOfficeBridgeState,
  officeBridgeError,
  officeBridgeLoaded,
  officeNodes,
  recruitmentCards,
  startOfficeBridgeEvents,
  stopOfficeBridgeEvents,
  syncedCompanions,
  workSessionBackflows,
} from './officeBridge'
import { confirmedConversationDeletions, createDirectDm, getConversationDetail, getGuestVisibility, putGuestVisibility, listConversationMessages, listConversations, postConversationMessage, postConversationReadAck, redeemInvite } from './realApi'
import { mergeScopedMessages } from './localCacheDb'
import { feeds, homeBadgeCount, loadToday, markActivityRead, markInboxSelection, todayItems } from './home'
import { approvalStates, decideApproval } from './exec'
import {
  activeChannelEntryId,
  buildRegistryEntryId,
  getActiveBaseUrl,
  joinedChannels,
  parseJoinInput,
  setActiveChannelEntry,
  upsertJoinedChannel,
} from './channelRegistry'
import {
  globalCompanions,
  globalDirectoryErrors,
  globalHumanMembers,
  refreshGlobalDirectory,
} from './globalDirectory'
import { createPwaWasmWorkerAdapter } from '@denv/ui-core/adapter'
import { adapter, session, startAdapter, stopAdapter, watchOfficialMessages } from './client'
import { loadPolicy, loadRoles, policy, readonly as channelReadOnly, roles } from './perm'
import { currentBaseRole, currentRoleTagIds } from './sessionBoot'
import { useWorkspaceStore } from '../stores/workspace'

const memoryStorage = new Map<string, string>()
const storageMock = {
  getItem: (key: string) => memoryStorage.get(key) ?? null,
  setItem: (key: string, value: string) => {
    memoryStorage.set(key, String(value))
  },
  removeItem: (key: string) => {
    memoryStorage.delete(key)
  },
  clear: () => {
    memoryStorage.clear()
  },
}

Object.defineProperty(globalThis, 'localStorage', { value: storageMock, configurable: true })
Object.defineProperty(globalThis, 'window', {
  value: { localStorage: storageMock, location: { origin: 'http://127.0.0.1:5174', protocol: 'http:', host: '127.0.0.1:5174', search: '' } },
  configurable: true,
})

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

async function flushMicrotasks(): Promise<void> {
  await Promise.resolve()
  await Promise.resolve()
  await new Promise((r) => setTimeout(r, 0))
}

describe('Zero-mock static audit & local QR generator', () => {
  it('completely removes SEED_SPACES, SEED_CONVERSATIONS, SEED_MESSAGES, SEED_WORK_ITEMS and ?token= SSE leaks', () => {
    const workspaceSrc = readFileSync(
      path.resolve(import.meta.dirname, '../stores/workspace.ts'),
      'utf8',
    )
    const workSrc = readFileSync(path.resolve(import.meta.dirname, './work.ts'), 'utf8')
    const mainSrc = readFileSync(path.resolve(import.meta.dirname, '../main.ts'), 'utf8')
    const bridgeSrc = readFileSync(path.resolve(import.meta.dirname, './officeBridge.ts'), 'utf8')

    expect(workspaceSrc).not.toContain('SEED_SPACES')
    expect(workspaceSrc).not.toContain('SEED_CONVERSATIONS')
    expect(workspaceSrc).not.toContain('SEED_MESSAGES')
    expect(workspaceSrc).not.toContain('SEED_CHANNELS')
    expect(workSrc).not.toContain('SEED_WORK_ITEMS')
    expect(mainSrc).toContain('vaporInteropPlugin')
    // P2-11: Never pass long-lived JWT in SSE URL query string
    expect(bridgeSrc).not.toContain('?token=')
  })

  it('generates valid deterministic local QR SVG matrices for invite links', () => {
    const url = 'http://127.0.0.1:5174/?invite=482910'
    const matrix = generateQrMatrix(url)
    expect(matrix.size).toBeGreaterThanOrEqual(21)
    expect(matrix.modules.length).toBe(matrix.size)
    expect(matrix.modules[0]![0]).toBe(true)
    expect(matrix.modules[6]![6]).toBe(true)
    expect(matrix.modules[3]![3]).toBe(true)

    const svg = buildQrSvgPath(url, 3)
    expect(svg.viewBoxSize).toBe(matrix.size + 6)
    expect(svg.pathD.startsWith('M')).toBe(true)
    expect(svg.pathD.length).toBeGreaterThan(200)
  })
})

describe('Office Bridge SSE streaming, P2-9 error preservation, and P2-11 header auth', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    memoryStorage.clear()
    session.clear()
    officeNodes.value = []
    syncedCompanions.value = []
    officeBridgeLoaded.value = false
    officeBridgeError.value = null
    activeCompanionStreams.value = {}
    workSessionBackflows.value = []
    recruitmentCards.value = []
  })

  afterEach(() => {
    stopOfficeBridgeEvents()
    globalThis.fetch = originalFetch
    vi.restoreAllMocks()
  })

  it('tracks node status, companion roster sync, thinking, streaming deltas, work sessions, recruitment cards, and completion', () => {
    handleBridgeSseEvent('office.node_status', {
      node_id: 'node_1',
      node_name: 'Dev Laptop',
      space_id: 'spc_1',
      online: true,
      paused: false,
      synced_companion_count: 1,
    })
    expect(officeNodes.value).toHaveLength(1)
    expect(officeNodes.value[0]!.online).toBe(true)

    handleBridgeSseEvent('office.roster_sync', {
      node_id: 'node_1',
      companions: [
        {
          companion_id: 'cmp_1',
          node_id: 'node_1',
          node_name: 'Dev Laptop',
          space_id: 'spc_1',
          name: 'Architect Bot',
          avatar: 'vector:whale:indigo',
          role_summary: 'Architecture review',
          capabilities: ['code', 'review'],
          online: true,
          paused: false,
          recruitment_mode: 'auto_notify',
          sync_enabled: true,
          updated_at: Date.now(),
        },
      ],
    })
    expect(syncedCompanions.value).toHaveLength(1)
    expect(syncedCompanions.value[0]!.name).toBe('Architect Bot')

    handleBridgeSseEvent('office.chat_thinking', {
      conversation_id: 'cnv_1',
      companion_id: 'cmp_1',
      thinking: 'Analyzing repository structure…',
    })
    expect(activeCompanionStreams.value['cnv_1:cmp_1']?.status).toBe('thinking')

    handleBridgeSseEvent('office.chat_delta', {
      conversation_id: 'cnv_1',
      companion_id: 'cmp_1',
      delta: 'Here is the review: ',
    })
    handleBridgeSseEvent('office.chat_delta', {
      conversation_id: 'cnv_1',
      companion_id: 'cmp_1',
      delta: 'looks great!',
    })
    expect(activeCompanionStreams.value['cnv_1:cmp_1']?.deltaText).toBe(
      'Here is the review: looks great!',
    )

    handleBridgeSseEvent('office.chat_work_session', {
      id: 'ws_1',
      conversation_id: 'cnv_1',
      companion_id: 'cmp_1',
      title: 'PR Audit Session',
      summary: 'Checked 12 files',
      status: 'completed',
    })
    expect(workSessionBackflows.value).toHaveLength(1)

    handleBridgeSseEvent('office.chat_recruitment', {
      event_id: 'rec_1',
      kind: 'recruit',
      status: 'pending_approval',
      node_id: 'node_1',
      target_name: 'QA Specialist',
      role_summary: 'Automated verification',
      conversation_id: 'cnv_1',
      created_at: Date.now(),
    })
    expect(recruitmentCards.value).toHaveLength(1)
    expect(recruitmentCards.value[0]!.status).toBe('pending_approval')

    handleBridgeSseEvent('office.chat_complete', {
      conversation_id: 'cnv_1',
      companion_id: 'cmp_1',
    })
    expect(activeCompanionStreams.value['cnv_1:cmp_1']).toBeUndefined()

    handleBridgeSseEvent('office.chat_error', {
      conversation_id: 'cnv_1',
      companion_id: 'cmp_1',
      message: 'Office node offline',
    })
    expect(activeCompanionStreams.value['cnv_1:cmp_1']?.status).toBe('error')
    dismissCompanionStream('cnv_1', 'cmp_1')
    expect(activeCompanionStreams.value['cnv_1:cmp_1']).toBeUndefined()
  })

  it('P2-9: never swallows 500/401/network errors into empty lists and preserves previously loaded Office data', async () => {
    session.saveAuth('jwt_test_token', 'ref_tok', 'usr_1')
    const existingNode = {
      node_id: 'node_prev',
      node_name: 'Workstation',
      space_id: 'spc_1',
      online: true,
      paused: false,
      synced_companion_count: 1,
    }
    const existingComp = {
      companion_id: 'cmp_prev',
      node_id: 'node_prev',
      node_name: 'Workstation',
      space_id: 'spc_1',
      name: 'Existing Bot',
      avatar: '',
      role_summary: 'Helper',
      capabilities: [],
      online: true,
      paused: false,
      recruitment_mode: 'auto_notify' as const,
      sync_enabled: true,
      updated_at: 1,
    }
    officeNodes.value = [existingNode]
    syncedCompanions.value = [existingComp]

    // Server returns 500 on companions endpoint
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/office-bridge/nodes')) return jsonResponse({ items: [existingNode] }, 200)
      return jsonResponse({ message: 'bridge unavailable' }, 500)
    }) as typeof fetch

    await loadOfficeBridgeState('spc_1')
    expect(officeBridgeError.value).toContain('bridge unavailable')
    expect(officeNodes.value).toEqual([existingNode])
    expect(syncedCompanions.value).toEqual([existingComp])

    // Genuine empty 200 clears error and updates lists to []
    globalThis.fetch = vi.fn(async () => jsonResponse({ items: [] }, 200)) as typeof fetch
    await loadOfficeBridgeState('spc_1')
    expect(officeBridgeError.value).toBeNull()
    expect(officeBridgeLoaded.value).toBe(true)
    expect(officeNodes.value).toEqual([])
    expect(syncedCompanions.value).toEqual([])
  })

  it('P2-11: subscribes to Office Bridge SSE via fetch Authorization Bearer header (zero ?token= query)', async () => {
    session.saveAuth('secret_jwt_abc', 'ref_tok', 'usr_1')

    const encoder = new TextEncoder()
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(
          encoder.encode(
            'event: office.chat_thinking\ndata: {"conversation_id":"cnv_sse","companion_id":"cmp_sse","thinking":"Working..."}\n\n',
          ),
        )
        controller.close()
      },
    })

    const fetchSpy = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => {
      return new Response(stream, {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    })
    globalThis.fetch = fetchSpy as typeof fetch

    startOfficeBridgeEvents()
    await flushMicrotasks()

    expect(fetchSpy).toHaveBeenCalledTimes(1)
    const [calledUrl, calledInit] = fetchSpy.mock.calls[0]!
    expect(String(calledUrl)).toBe('/api/v1/office-bridge/events')
    expect(String(calledUrl)).not.toContain('token=')
    const headers = calledInit?.headers as Record<string, string>
    expect(headers.Authorization).toBe('Bearer secret_jwt_abc')
    expect(headers.Accept).toBe('text/event-stream')
    expect(activeCompanionStreams.value['cnv_sse:cmp_sse']?.thinkingText).toBe('Working...')
  })
})

function channelWorkspace() {
  const store = useWorkspaceStore()
  store.channels = [{
    id: 'chn_1', name: 'Channel', description: '', default_chat_style: 'compact',
    owner_user_id: 'usr_owner', created_at: 1, updated_at: 1,
  }]
  return store
}

describe('Workspace P2-8 optimistic delivery failure/retry/discard & P2-10 DM fallback scoping', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    memoryStorage.clear()
    session.clear()
    setActivePinia(createPinia())
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
    vi.restoreAllMocks()
  })

  it('P2-8: marks failed optimistic message & thread reply as failed, supports Retry -> persisted and Discard', async () => {
    session.saveAuth('jwt_tok', 'ref_tok', 'usr_1')
    const store = channelWorkspace()
    store.spaces = [
      { id: 'home', name: 'Home', kind: 'home' },
      { id: 'spc_1', name: 'Space 1', kind: 'channel' },
    ]
    store.conversations = [
      {
        id: 'cnv_1',
        channel_id: 'chn_1',
        space_id: 'spc_1',
        kind: 'group',
        title: 'General',
        visibility: 'members',
        last_seq: 0,
        read_seq: 0,
        mention_unread: 0,
        pinned: false,
        muted: false,
        created_at: 1,
        updated_at: 1,
      },
    ]
    store.activeSpaceId = 'spc_1'
    store.activeConvId = 'cnv_1'

    let shouldFail = true
    globalThis.fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (shouldFail) {
        return jsonResponse({ message: 'permission denied' }, 403)
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as { client_msg_id: string; body_text: string; thread_root_id?: string }
      return jsonResponse(
        {
          id: body.thread_root_id ? 'msg_srv_reply' : 'msg_srv_1',
          channel_id: 'chn_1',
          conversation_id: 'cnv_1',
          seq: body.thread_root_id ? 2 : 1,
          sender_kind: 'user',
          sender_id: 'usr_1',
          client_msg_id: body.client_msg_id,
          thread_root_id: body.thread_root_id,
          kind: 'text',
          body_text: body.body_text,
          payload_json: {},
          created_at: 2000,
        },
        201,
      )
    }) as typeof fetch

    // 1. Send fails -> visibly marked failed (NEVER pretends sent!)
    const optimistic = store.sendMessage('Important update')
    expect(optimistic).not.toBeNull()
    await flushMicrotasks()

    expect(store.failedActiveMessages).toHaveLength(1)
    expect(store.failedActiveMessages[0]!.messageId).toBe(optimistic!.id)
    expect(store.failedActiveMessages[0]!.error).toContain('permission denied')
    expect(store.activeMessages[0]!.payload_json?.delivery_status).toBe('failed')

    // 2. Retry succeeds -> replaced by persisted server DTO and cleared from failedActiveMessages
    shouldFail = false
    const retried = await store.retryFailedMessage(optimistic!.id)
    expect(retried).toBe(true)
    expect(store.failedActiveMessages).toHaveLength(0)
    expect(store.activeMessages.some((m) => m.id === 'msg_srv_1')).toBe(true)

    // 3. Thread reply fails -> tracked in failedActiveTopicReplies -> Discard removes it cleanly
    shouldFail = true
    await store.openThread('msg_srv_1')
    const failedReply = store.sendThreadReply('msg_srv_1', 'Will fail')
    expect(failedReply).not.toBeNull()
    await flushMicrotasks()

    expect(store.failedActiveTopicReplies).toHaveLength(1)
    expect(store.failedActiveTopicReplies[0]!.messageId).toBe(failedReply!.id)

    expect(store.discardFailedMessage(failedReply!.id)).toBe(true)
    expect(store.failedActiveTopicReplies).toHaveLength(0)
    expect(store.activeTopicReplies.some((r) => r.id === failedReply!.id)).toBe(false)
  })

  it('never treats a partial, foreign or mismatched guest policy as saved', async () => {
    const policy = { user_id: 'visitor', conversation_ids: ['a', 'b'], work_item_ids: ['task'], milestone_ids: [] }
    globalThis.fetch = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(jsonResponse({ ...policy, work_item_ids: null }))
      .mockResolvedValueOnce(jsonResponse({ ...policy, user_id: 'other' }))
      .mockResolvedValueOnce(jsonResponse({ ...policy, conversation_ids: ['a', 'a'] }))
      .mockResolvedValueOnce(jsonResponse({ ...policy, conversation_ids: ['b', 'a'] }))
    await expect(getGuestVisibility('visitor')).rejects.toThrow(/完整/)
    await expect(getGuestVisibility('visitor')).rejects.toThrow(/身份/)
    await expect(putGuestVisibility('visitor', policy)).rejects.toThrow(/未获确认/)
    const saved = await putGuestVisibility('visitor', policy)
    expect(saved.conversation_ids).toEqual(['b', 'a'])
    expect(saved.work_item_ids).toEqual(['task'])
  })

  it('uses our membership on both DM endpoints and reports the saved acknowledgement, not the request', async () => {
    session.saveAuth('jwt_tok', 'ref_tok', 'usr_1')
    const dm = { id: 'dmc_bob', last_seq: 7, kind: 'direct', members: [
      { user_id: 'usr_2', read_seq: 7, user: { display_name: 'Bob' } },
      { user_id: 'usr_1', read_seq: 3, user: { display_name: 'Me' } },
    ] }
    globalThis.fetch = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(jsonResponse(dm))
      .mockResolvedValueOnce(jsonResponse({ items: [dm] }))
      .mockResolvedValueOnce(jsonResponse({ dm_id: dm.id, read_seq: 7 }))
    const created = await createDirectDm({ member_user_ids: ['usr_2'] })
    expect(created).toMatchObject({ title: 'Bob', kind: 'member_dm', last_seq: 7, read_seq: 3 })
    expect(await getConversationDetail(dm.id)).toEqual(created)
    expect(await postConversationReadAck(dm.id, 999)).toEqual({ conversation_id: dm.id, read_seq: 7 })
  })

  it('does not turn a legacy DM server ID into a client key when merging overlapping pages', async () => {
    session.saveAuth('jwt_tok', 'ref_tok', 'usr_1')
    const legacy = { id: 'legacy', sender_id: 'usr_1', seq: 1, created_at: 1 }
    const mine = { ...legacy, id: 'mine', client_msg_id: legacy.id, seq: 2 }
    const peer = { ...mine, id: 'peer', sender_id: 'usr_2', seq: 3 }
    globalThis.fetch = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(jsonResponse({ items: [mine, peer] }))
      .mockResolvedValueOnce(jsonResponse({ items: [legacy, mine] }))
    const latest = await listConversationMessages('dmc_bob')
    const older = await listConversationMessages('dmc_bob', { before_seq: 3 })
    const merged = mergeScopedMessages(latest.items, older.items)
    expect(merged.map((m) => m.id)).toEqual(['legacy', 'mine', 'peer'])
  })
  it('P2-10: openMemberDm propagates 403/401/500 directly and ONLY falls back to /api/v1/dms on 404 or 501', async () => {
    session.saveAuth('jwt_tok', 'ref_tok', 'usr_1')
    const store = useWorkspaceStore()
    store.spaces = [
      { id: 'home', name: 'Home', kind: 'home' },
      { id: 'spc_1', name: 'Space 1', kind: 'channel' },
    ]
    store.activeSpaceId = 'spc_1'

    // 403 must NOT fall back to /api/v1/dms
    const fetch403 = vi.fn(async (_input: RequestInfo | URL) =>
      jsonResponse({ message: 'dm blocked by policy' }, 403),
    )
    globalThis.fetch = fetch403 as typeof fetch

    await expect(store.openMemberDm('usr_bob', 'Bob')).rejects.toThrow('dm blocked by policy')
    expect(fetch403).toHaveBeenCalledTimes(1)
    expect(String(fetch403.mock.calls[0]![0])).toBe('/api/v1/conversations')

    // 404/501 falls back cleanly to /api/v1/dms
    const fetch404 = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === '/api/v1/conversations') {
        return jsonResponse({ message: 'not found' }, 404)
      }
      if (url === '/api/v1/dms') {
        return jsonResponse(
          {
            id: 'dmc_bob',
            channel_id: 'chn_1',
            kind: 'member_dm',
            title: 'Bob',
            visibility: 'private',
            last_seq: 0,
            read_seq: 0,
            mention_unread: 0,
            pinned: false,
            muted: false,
            created_at: 1,
            updated_at: 1,
          },
          201,
        )
      }
      return jsonResponse({ items: [] }, 200)
    })
    globalThis.fetch = fetch404 as typeof fetch

    const dm = await store.openMemberDm('usr_bob', 'Bob')
    expect(dm?.id).toBe('dmc_bob')
    expect(fetch404.mock.calls.some(([u]) => String(u) === '/api/v1/dms')).toBe(true)
  })

  it('E2E-2 & E2E-3: parses member_id/member_kind on conversation detail and never fetches threads for optimistic local_ root IDs', async () => {
    session.saveAuth('jwt_tok', 'ref_tok', 'usr_alice')
    const store = channelWorkspace()
    store.spaces = [
      { id: 'home', name: 'Home', kind: 'home' },
      { id: 'spc_1', name: 'Space 1', kind: 'channel' },
    ]
    store.conversations = [
      {
        id: 'cnv_grp',
        channel_id: 'chn_1',
        space_id: 'spc_1',
        kind: 'group',
        title: 'Core Launch Squad',
        visibility: 'members',
        last_seq: 0,
        read_seq: 0,
        mention_unread: 0,
        pinned: false,
        muted: false,
        created_at: 1,
        updated_at: 1,
      },
    ]
    store.activeSpaceId = 'spc_1'
    store.activeConvId = 'cnv_grp'

    const fetchSpy = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url === '/api/v1/conversations/cnv_grp') {
        return jsonResponse({
          id: 'cnv_grp',
          channel_id: 'chn_1',
          space_id: 'spc_1',
          kind: 'group',
          title: 'Core Launch Squad',
          visibility: 'members',
          last_seq: 0,
          read_seq: 0,
          mention_unread: 0,
          pinned: false,
          muted: false,
          created_at: 1,
          updated_at: 1,
          members: [
            { member_id: 'usr_alice', member_kind: 'user', display_name: 'Alice' },
            { member_id: 'usr_bob', member_kind: 'user', display_name: 'Bob' },
            { member_id: 'cmp_bot', member_kind: 'companion', display_name: 'Release Bot' },
          ],
        })
      }
      if (url === '/api/v1/conversations/cnv_grp/messages' && init?.method === 'POST') {
        const body = JSON.parse(String(init.body ?? '{}')) as { client_msg_id: string; body_text: string }
        return jsonResponse(
          {
            id: 'msg_real_topic_root',
            channel_id: 'chn_1',
            conversation_id: 'cnv_grp',
            seq: 1,
            sender_kind: 'user',
            sender_id: 'usr_alice',
            client_msg_id: body.client_msg_id,
            kind: 'text',
            body_text: body.body_text,
            payload_json: { topic_title: 'Launch Checklist' },
            created_at: 1234,
          },
          201,
        )
      }
      return jsonResponse({ items: [] }, 200)
    })
    globalThis.fetch = fetchSpy as typeof fetch

    await store.loadConversationDetails('cnv_grp')
    expect(store.activeConversationMembers).toHaveLength(3)
    expect(store.principals['usr_bob']).toBe('Bob')
    expect(store.principals['cmp_bot']).toBe('Release Bot')

    const created = store.startNewTopic('Launch Checklist', 'Opening topic message')
    expect(created).not.toBeNull()
    await flushMicrotasks()

    // Must NEVER call GET /threads/local_...
    const calledUrls = fetchSpy.mock.calls.map(([u]) => String(u))
    expect(calledUrls.some((u) => u.includes('/threads/local_'))).toBe(false)
    // threadRootId must be remapped cleanly to the persisted server message ID
    expect(store.threadRootId).toBe('msg_real_topic_root')
    expect(store.activeTopicRootMessage?.id).toBe('msg_real_topic_root')
  })
})

describe('#302 multi-server channelRegistry, globalDirectory & group notice flow', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    setActivePinia(createPinia())
    memoryStorage.clear()
    joinedChannels.value = []
    activeChannelEntryId.value = ''
    session.clear()
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  it('requires an explicit list, and checks every deletion batch against its own scope', async () => {
    const ids = Array.from({ length: 65 }, (_, i) => 'cnv_' + i)
    const proof = { channel_id: 'chn_a', user_id: 'usr_a', conversation_ids: [ids[0]] }
    const batches: string[][] = []
    const controller = new AbortController()
    const send = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      const params = new URL(String(url), 'https://qa.local').searchParams
      const batch = params.getAll('conversation_id')
      batches.push(batch)
      expect(new Headers(init?.headers).get('X-Channel-Id')).toBe('chn_a')
      expect(init?.signal).toBe(controller.signal)
      return jsonResponse({ ...proof, conversation_ids: [batch.at(-1)] })
    })
    globalThis.fetch = send as typeof fetch
    expect(await confirmedConversationDeletions('usr_a', 'chn_a', [])).toEqual([])
    for (const id of ['  ', 'dmc_dm', 'dm_legacy']) {
      await expect(confirmedConversationDeletions('usr_a', 'chn_a', [id])).rejects.toThrow()
    }
    await expect(confirmedConversationDeletions('', 'chn_a', ['cnv_a'])).rejects.toThrow()
    await expect(confirmedConversationDeletions('usr_a', '', ['cnv_a'])).rejects.toThrow()
    expect(send).not.toHaveBeenCalled()
    expect(await confirmedConversationDeletions('usr_a', 'chn_a', ids, { signal: controller.signal })).toEqual([ids[63], ids[64]])
    expect(batches).toEqual([ids.slice(0, 64), ids.slice(64)])
    for (const invalid of [{ user_id: 'usr_b' }, { channel_id: 'chn_b' }, { conversation_ids: undefined },
      { conversation_ids: null }, { conversation_ids: [ids[64], ids[64]] }, { conversation_ids: [ids[0]] },
      { conversation_ids: ['unknown'] }]) {
      send.mockResolvedValueOnce(jsonResponse(proof)).mockResolvedValueOnce(jsonResponse({ ...proof, conversation_ids: [ids[64]], ...invalid }))
      await expect(confirmedConversationDeletions('usr_a', 'chn_a', ids)).rejects.toThrow()
    }
    for (const invalid of [{}, { items: null }, { items: 'bad' }]) {
      send.mockResolvedValueOnce(jsonResponse(invalid))
      await expect(listConversations()).rejects.toThrow()
    }
    send.mockResolvedValueOnce(jsonResponse({ items: [] }))
    expect(await listConversations()).toEqual({ items: [] })
  })

  it('propagates cancellation and the intended channel to the group send', async () => {
    const controller = new AbortController()
    const request = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => jsonResponse({ id: 'persisted' }))
    globalThis.fetch = request as typeof fetch
    await postConversationMessage('cnv_a', { body_text: 'note' }, { signal: controller.signal, channelId: 'chn_a' })
    const init = request.mock.calls[0]![1]!
    expect(init.signal).toBe(controller.signal)
    expect(new Headers(init.headers).get('X-Channel-Id')).toBe('chn_a')
  })

  it('parseJoinInput accurately classifies invite URLs, 6-digit codes, and direct self-host URLs', () => {
    expect(parseJoinInput('')).toEqual({ kind: 'empty', serverUrl: '', code: '' })
    expect(parseJoinInput('482910')).toEqual({ kind: 'invite_code', code: '482910', serverUrl: '' })
    expect(parseJoinInput('http://127.0.0.1:48902/#/invite/918273')).toEqual({
      kind: 'invite_url',
      code: '918273',
      serverUrl: 'http://127.0.0.1:48902',
    })
    expect(parseJoinInput('http://127.0.0.1:48901/?invite=551122&server=http://127.0.0.1:48902')).toEqual({
      kind: 'invite_url',
      code: '551122',
      serverUrl: 'http://127.0.0.1:48902',
    })
    expect(parseJoinInput('http://127.0.0.1:48902/')).toEqual({
      kind: 'server_url',
      serverUrl: 'http://127.0.0.1:48902',
      code: '',
    })
  })

  it('rotates an expired official session once across the feed and directory without changing the active self-host', async () => {
    session.saveAuth('private', 'private-refresh', 'usr_private', 'https://team.example')
    for (const channelId of ['chn_a', 'chn_b']) {
      upsertJoinedChannel({ name: channelId, description: '', hostMode: 'official', baseUrl: '', channelId,
        userId: 'usr_hub', displayName: 'Lee', handle: 'lee', accessToken: 'expired', refreshToken: 'rotate',
        online: true, unreadCount: 0, lastError: null })
    }
    let exchanges = 0
    const retried = new Set<string>()
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input)
      const headers = new Headers(init?.headers)
      if (path === '/api/v1/auth/refresh') {
        exchanges++
        expect(headers.has('authorization')).toBe(false)
        expect(JSON.parse(String(init?.body)).refresh_token).toBe('rotate')
        return jsonResponse({ user: { id: 'usr_hub' }, access_token: 'current', refresh_token: 'next' })
      }
      if (headers.get('authorization') === 'Bearer expired') return jsonResponse({ message: 'JWT expired' }, 401)
      expect(headers.get('authorization')).toBe('Bearer current')
      const id = headers.get('X-Channel-Id')!
      retried.add(id)
      if (path.endsWith('/conversations')) return jsonResponse({ items: [{ id, title: id, last_seq: 2, read_seq: 1, updated_at: id === 'chn_a' ? 2 : 4 }] })
      return jsonResponse({ items: [], unread_count: 0 })
    }) as typeof fetch
    await Promise.all([loadToday(), refreshGlobalDirectory()])
    expect(exchanges).toBe(1)
    expect(retried).toEqual(new Set(['chn_a', 'chn_b']))
    expect(todayItems.value.map((row) => row.title)).toEqual(['chn_b', 'chn_a'])
    expect(Object.values(feeds.value).some((feed) => feed.error)).toBe(false)
    expect(globalDirectoryErrors.value).toEqual({})
    expect(joinedChannels.value.map((ch) => ch.refreshToken)).toEqual(['next', 'next'])
    expect(session.accessToken).toBe('private')
  })

  it('keeps a confirmed inbox read when an older activity refresh completes later', async () => {
    upsertJoinedChannel({ name: 'Inbox test', description: '', hostMode: 'official', baseUrl: '', channelId: 'chn_inbox',
      userId: 'usr_inbox', displayName: 'Lee', handle: 'lee', accessToken: 'inbox-token', refreshToken: 'rotate',
      online: true, unreadCount: 0, lastError: null })
    const source = {
      item_id: 'mention:msg_1', source_type: 'mention', source_id: 'msg_1', category: 'mentions',
      channel_id: 'chn_inbox', message_id: 'msg_1', message_seq: 1, conversation_id: 'cnv_inbox',
      title: 'Review requested', preview: '@lee', created_at: 1, read: false,
    }
    const conversations = Promise.withResolvers<Response>()
    let waitForConversations = false
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = String(input)
      if (request.endsWith('/api/v1/inbox/read')) {
        expect(new Headers(init?.headers).get('X-Channel-Id')).toBe('chn_inbox')
        expect(JSON.parse(String(init?.body))).toEqual({ item_ids: ['mention:msg_1'] })
        return jsonResponse({ marked_count: 1, unread_count: 0 })
      }
      if (request.endsWith('/conversations')) return waitForConversations ? conversations.promise : jsonResponse({ items: [] })
      return jsonResponse({ items: [source], unread_count: 1 })
    }) as typeof fetch
    await loadToday()
    waitForConversations = true
    const refreshed = loadToday()
    try {
      await markActivityRead(todayItems.value[0]!)
    } finally {
      conversations.resolve(jsonResponse({ items: [] }))
      await refreshed
    }
    expect({ badge: homeBadgeCount.value, item: todayItems.value[0]?.item?.read, unread: todayItems.value[0]?.unread })
      .toEqual({ badge: 0, item: true, unread: 0 })
  })

  it('applies a category read during the first activity load without hiding unrelated unread rows', async () => {
    const entry = upsertJoinedChannel({ name: 'Inbox', description: '', hostMode: 'official', baseUrl: '', channelId: 'chn_read',
      userId: 'usr_read', displayName: 'Lee', handle: 'lee', accessToken: 'read-token', refreshToken: 'rotate',
      online: true, unreadCount: 0, lastError: null })
    const conversations = Promise.withResolvers<Response>()
    const row = { channel_id: entry.channelId, source_id: 'msg', title: 'Message', preview: 'Hi', created_at: 1, read: false }
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith('/conversations')) return conversations.promise
      if (String(input).endsWith('/inbox/read')) {
        expect(JSON.parse(String(init?.body))).toEqual({ mark_all: true, category: 'mentions' })
        return jsonResponse({ marked_count: 1, unread_count: 1 })
      }
      return jsonResponse({ items: [
        { ...row, item_id: 'mention:msg', category: 'mentions', source_type: 'mention' },
        { ...row, item_id: 'reply:other', category: 'replies', source_type: 'reply' },
      ], unread_count: 2 })
    }) as typeof fetch
    const loading = loadToday()
    try {
      await markInboxSelection(entry, 'mentions')
    } finally {
      conversations.resolve(jsonResponse({ items: [] }))
      await loading
    }
    expect(todayItems.value.filter((item) => item.unread).map((item) => item.item?.item_id)).toEqual(['reply:other'])
    expect(homeBadgeCount.value).toBe(1)
  })

  it('does not publish another channel’s inbox response as the requested workspace', async () => {
    const entry = upsertJoinedChannel({ name: 'Inbox', description: '', hostMode: 'official', baseUrl: '', channelId: 'chn_expected',
      userId: 'usr_1', displayName: 'Lee', handle: 'lee', accessToken: 'read-token', refreshToken: 'rotate',
      online: true, unreadCount: 0, lastError: null })
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => String(input).endsWith('/conversations')
      ? jsonResponse({ items: [] })
      : jsonResponse({ items: [{ item_id: 'mention:other', channel_id: 'chn_elsewhere', title: 'Other channel' }], unread_count: 1 })) as typeof fetch
    await loadToday()
    expect(feeds.value[entry.id]?.error).toBe('unavailable')
    expect(todayItems.value).toEqual([])
    expect(homeBadgeCount.value).toBe(0)
  })

  it('keeps a write denial scoped through stale reads, activation changes and renewal', async () => {
    const entry = upsertJoinedChannel({ name: 'Team', description: '', hostMode: 'official', baseUrl: '', channelId: 'team',
      userId: 'usr_1', displayName: 'Lee', handle: 'lee', accessToken: 'read-token', refreshToken: 'rotate',
      online: true, unreadCount: 0, lastError: null })
    session.saveAuth(entry.accessToken, entry.refreshToken, entry.userId)
    setActiveChannelEntry(entry.id)
    const elsewhere = upsertJoinedChannel({ ...entry, id: 'elsewhere', channelId: 'other' })
    const previous = Promise.withResolvers<Response>()
    const staleRead = Promise.withResolvers<Response>()
    const expired = () => jsonResponse({ code: 'readonly_expired' }, 403)
    const response = (state: string) => jsonResponse({ channel: { id: 'team' }, policy: { channel_id: 'team', state } })
    const requests = vi.fn<typeof fetch>()
      .mockReturnValueOnce(previous.promise)
      .mockResolvedValueOnce(jsonResponse({ code: 'forbidden' }, 403))
      .mockResolvedValueOnce(expired())
      .mockResolvedValueOnce(expired())
      .mockReturnValueOnce(staleRead.promise)
      .mockResolvedValueOnce(expired())
      .mockResolvedValueOnce(response('unknown'))
      .mockResolvedValueOnce(response('grace'))
    globalThis.fetch = requests
    const send = (id: string, channelId?: string) => postConversationMessage(id, { body_text: 'test' }, { channelId })
    const old = send('cnv_team')
    setActiveChannelEntry(elsewhere.id)
    setActiveChannelEntry(entry.id)
    previous.resolve(expired())
    await expect(old).rejects.toMatchObject({ status: 403 })
    await expect(send('cnv_team')).rejects.toMatchObject({ code: 'forbidden' })
    await expect(send('cnv_team', 'other')).rejects.toMatchObject({ status: 403 })
    await expect(send('dmc_peer')).rejects.toMatchObject({ status: 403 })
    expect(channelReadOnly.value).toBe(false)
    const stale = loadPolicy()
    await expect(send('cnv_team')).rejects.toMatchObject({ code: 'readonly_expired' })
    expect(channelReadOnly.value).toBe(true)
    staleRead.resolve(response('active'))
    await stale
    expect(channelReadOnly.value).toBe(true)
    setActiveChannelEntry(elsewhere.id)
    expect(channelReadOnly.value).toBe(false)
    setActiveChannelEntry(entry.id)
    expect(channelReadOnly.value).toBe(true)
    await loadPolicy()
    expect(channelReadOnly.value).toBe(true)
    await loadPolicy()
    expect(channelReadOnly.value).toBe(false)
    setActiveChannelEntry(elsewhere.id)
    setActiveChannelEntry(entry.id)
    expect(channelReadOnly.value).toBe(false)
  })

  it('keeps policy and delegated roles scoped even across a return to the same channel', async () => {
    const entry = upsertJoinedChannel({ name: 'Team', description: '', hostMode: 'official', baseUrl: '', channelId: 'team',
      userId: 'me', displayName: 'Me', handle: 'me', accessToken: 'session', refreshToken: 'rotate',
      online: true, unreadCount: 0, lastError: null })
    setActiveChannelEntry(entry.id)
    session.saveAuth(entry.accessToken, entry.refreshToken, entry.userId)
    const active = { channel: { id: 'team' }, policy: { channel_id: 'team', state: 'active' } }
    const expired = { channel: active.channel, policy: { channel_id: 'team', state: 'readonly_expired' } }
    const oldPolicy = Promise.withResolvers<Response>()
    const oldRoles = Promise.withResolvers<Response>()
    const calls = vi.fn<typeof fetch>()
      .mockReturnValueOnce(oldPolicy.promise)
      .mockReturnValueOnce(oldRoles.promise)
      .mockResolvedValueOnce(jsonResponse(expired))
      .mockResolvedValueOnce(jsonResponse({ items: [{ id: 'new', channel_id: 'team' }] }))
      .mockResolvedValueOnce(jsonResponse({ message: 'offline' }, 503))
      .mockResolvedValueOnce(jsonResponse({ ...active, policy: { ...active.policy, channel_id: 'foreign' } }))
      .mockResolvedValueOnce(jsonResponse(active))
    globalThis.fetch = calls
    const stale = Promise.all([loadPolicy(), loadRoles()])
    const elsewhere = upsertJoinedChannel({ ...entry, id: 'elsewhere', channelId: 'other' })
    setActiveChannelEntry(elsewhere.id)
    setActiveChannelEntry(entry.id)
    await Promise.all([loadPolicy(), loadRoles()])
    oldPolicy.resolve(jsonResponse(active))
    oldRoles.resolve(jsonResponse({ items: [{ id: 'old', channel_id: 'team' }] }))
    await stale
    expect(channelReadOnly.value).toBe(true)
    expect(roles.value.map((r) => r.id)).toEqual(['new'])
    await loadPolicy()
    expect(channelReadOnly.value).toBe(true)
    await loadPolicy()
    expect(channelReadOnly.value).toBe(true)
    await loadPolicy()
    expect(channelReadOnly.value).toBe(false)
    session.saveAuth('different', 'different-rotate', 'someone-else')
    expect(policy.value).toBeNull()
    expect(roles.value).toEqual([])
  })

  it('refreshes just our active channel role tags, including removal and suspension', async () => {
    session.saveAuth('session', 'rotate', 'me')
    const store = channelWorkspace()
    const self = { user_id: 'me', channel_id: 'chn_1', base_role: 'member', status: 'active', role_tag_ids: ['assigned'] }
    const load = async (row: typeof self) => {
      globalThis.fetch = vi.fn(async () => jsonResponse({ items: [
        { ...self, user_id: 'other', base_role: 'owner' }, { ...self, channel_id: 'foreign', base_role: 'admin' }, row,
      ] })) as typeof fetch
      await store.refreshDirectory()
    }
    try {
      await load(self)
      expect(currentBaseRole.value).toBe('member')
      expect(currentRoleTagIds.value).toEqual(['assigned'])
      await load({ ...self, role_tag_ids: [] })
      expect(currentRoleTagIds.value).toEqual([])
      await load({ ...self, status: 'suspended', base_role: 'admin' })
      expect(currentBaseRole.value).toBe('member')
      expect(currentRoleTagIds.value).toEqual([])
    } finally {
      store.$dispose()
    }
  })

  it('keeps the actual approval outcome scoped, with conflicts terminal and failures retryable', async () => {
    const entry = upsertJoinedChannel({ name: 'A', description: '', hostMode: 'official', baseUrl: '', channelId: 'chn_A',
      userId: 'usr_1', displayName: 'Lee', handle: 'lee', accessToken: 'token', refreshToken: 'rotate',
      online: true, unreadCount: 0, lastError: null })
    const other = upsertJoinedChannel({ ...entry, id: 'B', channelId: 'chn_B' })
    setActiveChannelEntry(entry.id)
    session.saveAuth('token', 'rotate', entry.userId)
    const payload = { approval_id: 'apr_1', execution_id: 'run_1', core_permission_req_id: 'req_1',
      decision: 'approved', scope: 'once', idempotency_key: 'first' } as const
    const late = Promise.withResolvers<Response>()
    const fetchMock = vi.fn<typeof fetch>()
      .mockReturnValueOnce(late.promise)
      .mockResolvedValueOnce(jsonResponse({ message: 'offline' }, 503))
      .mockResolvedValueOnce(jsonResponse({ code: 'approval_already_decided' }, 409))
      .mockResolvedValueOnce(jsonResponse(payload))
    globalThis.fetch = fetchMock as typeof fetch
    const pending = decideApproval(payload)
    expect(approvalStates.get('apr_1')).toBe('submitting')
    setActiveChannelEntry(other.id)
    late.resolve(jsonResponse(payload))
    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
    expect(approvalStates.has('apr_1')).toBe(false)
    await expect(decideApproval(payload)).rejects.toThrow('offline')
    expect(approvalStates.has('apr_1')).toBe(false)
    await decideApproval({ ...payload, idempotency_key: 'retry' })
    expect(approvalStates.get('apr_1')).toBe('resolved')
    setActiveChannelEntry(entry.id)
    await decideApproval(payload)
    expect(approvalStates.get('apr_1')).toBe('approved')
    expect(new Headers(fetchMock.mock.calls[2]?.[1]?.headers).get('X-Channel-Id')).toBe('chn_B')
  })

  it('keeps the selected conversation loading when a previous request fails and reuses in-flight history', async () => {
    session.saveAuth('active', 'refresh', 'usr_me')
    const store = channelWorkspace()
    const requests = new Map<string, (value: Response) => void>()
    let calls = 0
    globalThis.fetch = vi.fn(async (url: RequestInfo | URL) => {
      const id = String(url).split('/')[4]!
      if (!String(url).includes('/messages')) return jsonResponse({ id, members: [] })
      calls++
      const { promise, resolve } = Promise.withResolvers<Response>()
      requests.set(id, resolve)
      return promise
    }) as typeof fetch
    store.selectConversation('cnv_first')
    const first = store.loadMessagesForConversation('cnv_first')
    store.selectConversation('cnv_other')
    const second = store.loadMessagesForConversation('cnv_other')
    expect(calls).toBe(2)
    requests.get('cnv_first')!(jsonResponse({ message: 'offline' }, 503))
    await first
    expect(store.messagesLoading).toBe(true)
    expect(store.messagesFailed).toBe(false)
    requests.get('cnv_other')!(jsonResponse({ items: [{ id: 'msg_1', channel_id: 'chn_1', conversation_id: 'cnv_other', seq: 1, body_text: 'Visible' }] }))
    await second
    expect(store.messagesLoading).toBe(false)
    expect(store.activeMessages.map((m) => m.body_text)).toEqual(['Visible'])
  })

  it('persists multi-server channel entries and swaps activeBaseUrl when switching channels', () => {
    const chA = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', '', 'chn_a'),
      name: 'Node Alpha',
      description: '',
      hostMode: 'selfhost',
      baseUrl: '',
      channelId: 'chn_a',
      spaceId: 'chn_a',
      accessToken: 'tok_a',
      refreshToken: 'ref_a',
      userId: 'usr_a',
      handle: 'alice',
      displayName: 'Alice',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    const chB = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:48902', 'chn_b'),
      name: 'Node Beta',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:48902',
      channelId: 'chn_b',
      spaceId: 'chn_b',
      accessToken: 'tok_b',
      refreshToken: 'ref_b',
      userId: 'usr_b',
      handle: 'alice_b',
      displayName: 'Alice Beta',
      online: true,
      lastError: null,
      unreadCount: 0,
    })

    expect(joinedChannels.value).toHaveLength(2)
    setActiveChannelEntry(chA.id)
    expect(activeChannelEntryId.value).toBe(chA.id)
    expect(getActiveBaseUrl()).toBe('')

    setActiveChannelEntry(chB.id)
    expect(activeChannelEntryId.value).toBe(chB.id)
    expect(getActiveBaseUrl()).toBe('http://127.0.0.1:48902')
  })

  it('refreshGlobalDirectory aggregates across multiple servers in parallel and isolates per-channel offline errors', async () => {
    const chA = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:48901', 'chn_a'),
      name: 'Alpha Lab',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:48901',
      channelId: 'chn_a',
      spaceId: 'chn_a',
      accessToken: 'tok_a',
      refreshToken: 'ref_a',
      userId: 'usr_self',
      handle: 'owner',
      displayName: 'Owner',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    const chB = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:48902', 'chn_b'),
      name: 'Beta Offline Node',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:48902',
      channelId: 'chn_b',
      spaceId: 'chn_b',
      accessToken: 'tok_b',
      refreshToken: 'ref_b',
      userId: 'usr_self_b',
      handle: 'owner_b',
      displayName: 'Owner B',
      online: true,
      lastError: null,
      unreadCount: 0,
    })

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('http://127.0.0.1:48902')) {
        throw new TypeError('Failed to fetch: ECONNREFUSED')
      }
      if (url.includes('/api/v1/directory/members')) {
        return jsonResponse({
          items: [
            {
              user_id: 'usr_bob',
              handle: 'bob',
              display_name: 'Bob Alpha',
              base_role: 'member',
              online: true,
            },
          ],
        })
      }
      if (url.includes('/api/v1/office-bridge/companions')) {
        return jsonResponse({
          items: [
            {
              companion_id: 'cmp_coder',
              node_id: 'node_1',
              node_name: 'Mac Studio',
              name: 'Coder AI',
              online: true,
              sync_enabled: true,
            },
          ],
        })
      }
      return jsonResponse({ items: [] })
    }) as typeof fetch

    await refreshGlobalDirectory()

    // Healthy channel A succeeds cleanly
    expect(globalHumanMembers.value).toHaveLength(1)
    expect(globalHumanMembers.value[0]!.display_name).toBe('Bob Alpha')
    expect(globalHumanMembers.value[0]!.channelEntryId).toBe(chA.id)
    expect(globalCompanions.value).toHaveLength(1)
    expect(globalCompanions.value[0]!.name).toBe('Coder AI')
    expect(globalDirectoryErrors.value[chA.id]).toBeUndefined()

    // Offline channel B error is isolated without crashing channel A
    expect(globalDirectoryErrors.value[chB.id]).toBeTruthy()
  })

  it('addMembersToConversation sends emit_notice=true and appends returned notice_message into active stream', async () => {
    session.saveAuth('jwt_tok', 'ref_tok', 'usr_alice')
    const store = useWorkspaceStore()
    store.spaces = [
      { id: 'home', name: 'Home', kind: 'home' },
      { id: 'chn_1', name: 'Alpha', kind: 'channel' },
    ]
    store.activeSpaceId = 'chn_1'
    store.conversations = [
      {
        id: 'cnv_grp',
        channel_id: 'chn_1',
        space_id: 'chn_1',
        kind: 'group',
        title: 'Launch Group',
        visibility: 'members',
        last_seq: 0,
        read_seq: 0,
        mention_unread: 0,
        pinned: false,
        muted: false,
        created_at: 1,
        updated_at: 1,
      },
    ]
    store.activeConvId = 'cnv_grp'

    const capturedBodies: Array<Record<string, unknown>> = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/v1/conversations/cnv_grp/members') && init?.method === 'POST') {
        capturedBodies.push(JSON.parse(String(init.body ?? '{}')) as Record<string, unknown>)
        return jsonResponse({
          conversation_id: 'cnv_grp',
          added: 1,
          members: [{ member_kind: 'companion', member_id: 'cmp_coder', display_name: 'Coder' }],
          notice_message: {
            id: 'msg_notice_1',
            channel_id: 'chn_1',
            conversation_id: 'cnv_grp',
            seq: 2,
            sender_kind: 'system',
            sender_id: 'system',
            kind: 'system',
            body_text: 'Alice 邀请了 Coder AI 加入群聊',
            created_at: 2000,
          },
        })
      }
      if (url.endsWith('/api/v1/conversations/cnv_grp')) {
        return jsonResponse({ id: 'cnv_grp', members: [] })
      }
      return jsonResponse({ items: [] })
    }) as typeof fetch

    await store.addMembersToConversation('cnv_grp', [], [{ kind: 'companion', id: 'cmp_coder' }], true)
    expect(capturedBodies[0]?.emit_notice).toBe(true)
    expect(store.activeMessages.some((m) => m.id === 'msg_notice_1')).toBe(true)
  })

  it('IA-1: activeBackendSpaceId resolves backend space_id (never registry entry.id) for createRealConversation & office pairing', async () => {
    session.saveAuth('jwt_a', 'ref_a', 'usr_alice')
    const entry = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:58396', 'chn_alpha'),
      name: 'Alpha Workspace',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:58396',
      channelId: 'chn_alpha',
      spaceId: 'spc_real_alpha',
      accessToken: 'jwt_a',
      refreshToken: 'ref_a',
      userId: 'usr_alice',
      handle: 'alice',
      displayName: 'Alice',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    setActiveChannelEntry(entry.id)

    const store = useWorkspaceStore()
    store.syncSpacesFromRegistry()
    store.activeSpaceId = entry.id

    // activeSpaceId holds the client registry key, while activeBackendSpaceId MUST return backend spc_real_alpha
    expect(store.activeSpaceId).toContain('::')
    expect(store.activeBackendSpaceId).toBe('spc_real_alpha')

    const captured: Array<{ url: string; body: Record<string, unknown> }> = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {}
      captured.push({ url, body })
      if (url.endsWith('/api/v1/conversations')) {
        return jsonResponse(
          {
            id: 'cnv_new_1',
            channel_id: 'chn_alpha',
            space_id: 'spc_real_alpha',
            kind: 'group',
            title: 'Squad',
            visibility: 'members',
            last_seq: 0,
            read_seq: 0,
            mention_unread: 0,
            pinned: false,
            muted: false,
            created_at: 1,
            updated_at: 1,
          },
          201,
        )
      }
      if (url.endsWith('/api/v1/office-bridge/pairing-codes')) {
        return jsonResponse({ code: 'PAIR-1234', space_id: 'spc_real_alpha', expires_at: 999999 })
      }
      return jsonResponse({ items: [] })
    }) as typeof fetch

    await store.createRealConversation({ title: 'Squad', kind: 'group' })
    const convReq = captured.find((c) => c.url.endsWith('/api/v1/conversations'))
    expect(convReq?.body.space_id).toBe('spc_real_alpha')
    expect(String(convReq?.body.space_id)).not.toContain('::')

    // Even if a caller accidentally passes a registry key to generateOfficePairingCode, it is sanitized out
    await generateOfficePairingCode(entry.id)
    const pairReq = captured.find((c) => c.url.endsWith('/api/v1/office-bridge/pairing-codes'))
    expect(pairReq?.body.space_id).toBeUndefined()
  })

  it('IA-2: cross-origin redeemInvite and requestJson NEVER leak Server A Bearer JWT to Server B', async () => {
    // Active session is authenticated on Server A (current origin '')
    session.saveAuth('jwt_server_a_secret', 'ref_a', 'usr_alice_a')
    const chA = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', '', 'chn_a'),
      name: 'Server A',
      description: '',
      hostMode: 'selfhost',
      baseUrl: '',
      channelId: 'chn_a',
      spaceId: 'spc_a',
      accessToken: 'jwt_server_a_secret',
      refreshToken: 'ref_a',
      userId: 'usr_alice_a',
      handle: 'alice',
      displayName: 'Alice',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    setActiveChannelEntry(chA.id)

    const seenHeaders: Array<{ url: string; auth: string | null }> = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers)
      seenHeaders.push({
        url: String(input),
        auth: headers.get('Authorization'),
      })
      if (String(input).endsWith('/api/v1/invites/redeem')) {
        return jsonResponse({
          access_token: 'jwt_server_b',
          refresh_token: 'ref_b',
          user: { id: 'usr_bob_b', handle: 'bob', display_name: 'Bob' },
        })
      }
      return jsonResponse({ items: [] })
    }) as typeof fetch

    // 1. Cross-origin new-account redeemInvite (even without explicit token: null) MUST NOT attach Server A JWT
    await redeemInvite(
      {
        code_or_token: '654321',
        handle: 'bob',
        email: 'bob@beta.local',
        password: 'password123',
        display_name: 'Bob',
      },
      { baseUrl: 'http://127.0.0.1:59002' },
    )
    expect(seenHeaders[0]).toEqual({
      url: 'http://127.0.0.1:59002/api/v1/invites/redeem',
      auth: null,
    })

    // 2. Cross-origin request without explicit token MUST NOT leak Server A JWT
    await listConversations({ baseUrl: 'http://127.0.0.1:59002' })
    expect(seenHeaders[1]).toEqual({
      url: 'http://127.0.0.1:59002/api/v1/conversations',
      auth: null,
    })

    // 3. Cross-origin request WITH explicit Server B token sends Server B's Bearer JWT
    await listConversations({ baseUrl: 'http://127.0.0.1:59002', token: 'jwt_server_b' })
    expect(seenHeaders[2]).toEqual({
      url: 'http://127.0.0.1:59002/api/v1/conversations',
      auth: 'Bearer jwt_server_b',
    })
  })

  it('IA-3: adapter.rest.call dynamically routes to getActiveBaseUrl() after switching channel servers', async () => {
    const chA = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', '', 'chn_a'),
      name: 'Server A',
      description: '',
      hostMode: 'selfhost',
      baseUrl: '',
      channelId: 'chn_a',
      spaceId: 'spc_a',
      accessToken: 'jwt_a',
      refreshToken: 'ref_a',
      userId: 'usr_a',
      handle: 'alice',
      displayName: 'Alice',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    const chB = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:59002', 'chn_b'),
      name: 'Server B',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:59002',
      channelId: 'chn_b',
      spaceId: 'spc_b',
      accessToken: 'jwt_b',
      refreshToken: 'ref_b',
      userId: 'usr_b',
      handle: 'bob',
      displayName: 'Bob',
      online: true,
      lastError: null,
      unreadCount: 0,
    })

    const calls: Array<{ url: string; auth: string | null }> = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers)
      calls.push({ url: String(input), auth: headers.get('Authorization') })
      return jsonResponse({ items: [] })
    }) as typeof fetch

    // Active on Server A -> relative /api/v1/work/views/query with jwt_a
    setActiveChannelEntry(chA.id)
    session.saveAuth('jwt_a', 'ref_a', 'usr_a')
    await adapter.rest.call('WorkViewsQuery', { body: {} as never })
    expect(calls[0]).toEqual({
      url: '/api/v1/work/views/query',
      auth: 'Bearer jwt_a',
    })

    // Switch to Server B -> http://127.0.0.1:59002/api/v1/work/views/query with jwt_b (ZERO calls to Server A!)
    setActiveChannelEntry(chB.id)
    session.saveAuth('jwt_b', 'ref_b', 'usr_b')
    await adapter.rest.call('WorkViewsQuery', { body: {} as never })
    expect(calls[1]).toEqual({
      url: 'http://127.0.0.1:59002/api/v1/work/views/query',
      auth: 'Bearer jwt_b',
    })
  })

  function installWorkers() {
    const createdWorkers: Array<{
      url: string
      terminated: boolean
      messages: unknown[]
      terminate: () => void
      postMessage: (m: unknown) => void
      onmessage: ((e: MessageEvent) => void) | null
      onerror: ((e: ErrorEvent) => void) | null
    }> = []

    const originalWorker = (globalThis as { Worker?: unknown }).Worker
    class FakeWorker {
      url: string
      terminated = false
      messages: unknown[] = []
      onmessage: ((e: MessageEvent) => void) | null = null
      onerror: ((e: ErrorEvent) => void) | null = null
      constructor(url: string) {
        this.url = url
        createdWorkers.push(this)
      }
      postMessage(msg: unknown): void {
        this.messages.push(msg)
      }
      terminate(): void {
        this.terminated = true
      }
    }
    ;(globalThis as { Worker?: unknown }).Worker = FakeWorker

    globalThis.fetch = vi.fn(async () => new Response('ok', { status: 200 })) as typeof fetch
    return { createdWorkers, originalWorker }
  }

  it('delivers official DMs across workspace switches without accepting local or retired events', async () => {
    const { createdWorkers, originalWorker } = installWorkers()
    const inbox: string[] = []
    session.saveAuth('hub-session', 'hub-refresh', 'river', 'https://hub.test')
    session.rememberOfficial({ id: 'river', handle: 'river', display_name: 'River', email: '', email_verified: true,
      avatar_url: '', status_text: '', state: 'active', created_at: 1, updated_at: 1 })
    const connected = vi.fn()
    const stop = watchOfficialMessages(() => true, msg => inbox.push(msg.id), connected)
    const incoming = (id: string, channel = 'official_home', channelId = '') => new MessageEvent('message', {
      data: { type: 'channel.wire_event', channel_id: channel, payload: { op: 'im.event', data: {
        conversation_id: 'dmc_peer', message: { id, channel_id: channelId, conversation_id: 'dmc_peer' },
      } } },
    })
    try {
      await startAdapter({ baseUrl: 'https://hub.test', channelId: 'official_home' })
      const primary = createdWorkers[0]!
      primary.onmessage!(incoming('one'))
      primary.onmessage!(incoming('other-channel', 'chn_other'))
      primary.onmessage!(incoming('workspace', 'official_home', 'chn_a'))
      expect(inbox).toEqual(['one'])

      await stopAdapter()
      session.saveAuth('local-session', 'local-refresh', 'local', 'https://team.test')
      session.saveChannelTicket('chn_a', '', 0)
      await startAdapter({ baseUrl: 'https://team.test', channelId: 'chn_a' })
      await flushMicrotasks()
      const official = createdWorkers.find(w => !w.terminated && (w.messages[0] as { channel_id: string }).channel_id === 'official_home')!
      const local = createdWorkers.find(w => w !== official && !w.terminated)!
      const delayed = official.onmessage!
      local.onmessage!(incoming('local', 'chn_a'))
      delayed(new MessageEvent('message', { data: { type: 'ws.hello_ok', channel_id: 'official_home' } }))
      delayed(incoming('two'))
      session.clear()
      delayed(incoming('late'))
      expect(inbox).toEqual(['one', 'two'])
      expect(connected).toHaveBeenCalledTimes(1)
      expect(official.terminated).toBe(true)
      expect(local.terminated).toBe(false)
    } finally {
      stop()
      await stopAdapter()
      session.clear()
      ;(globalThis as { Worker?: unknown }).Worker = originalWorker
    }
  })

  it('Codex R3 P1-1: switching servers terminates old WS worker and starts a fresh WS worker targeting Server B', async () => {
    const { createdWorkers, originalWorker } = installWorkers()

    try {
      const pwa = createPwaWasmWorkerAdapter({ getAccessToken: () => session.accessToken })

      // 1. Start on Server A
      await pwa.start({
        userId: 'usr_a',
        deviceId: 'dev_1',
        channelId: 'chn_a',
        baseUrl: 'http://127.0.0.1:59001',
        wsUrl: '',
        token: 'jwt_a',
      })
      expect(createdWorkers).toHaveLength(1)
      expect(createdWorkers[0]!.terminated).toBe(false)
      expect(createdWorkers[0]!.messages[0]).toMatchObject({
        type: 'init',
        channel_id: 'chn_a',
        wsUrl: 'ws://127.0.0.1:59001/ws/v1',
        token: 'jwt_a',
      })

      // 2. Switch to Server B -> MUST terminate Server A's worker and spin up a fresh worker for Server B
      await pwa.start({
        userId: 'usr_b',
        deviceId: 'dev_1',
        channelId: 'chn_b',
        baseUrl: 'http://127.0.0.1:59002',
        wsUrl: '',
        token: 'jwt_b',
      })
      expect(createdWorkers).toHaveLength(2)
      expect(createdWorkers[0]!.terminated).toBe(true)
      expect(createdWorkers[1]!.terminated).toBe(false)
      expect(createdWorkers[1]!.messages[0]).toMatchObject({
        type: 'init',
        channel_id: 'chn_b',
        wsUrl: 'ws://127.0.0.1:59002/ws/v1',
        token: 'jwt_b',
      })

      const { promise: probe, resolve: finishProbe } = Promise.withResolvers<Response>()
      vi.mocked(globalThis.fetch).mockReturnValueOnce(probe)
      const late = pwa.start({ userId: 'usr_a', deviceId: 'dev_1', channelId: 'chn_a', token: 'jwt_a', wsUrl: '' })
      await pwa.stop()
      finishProbe(new Response('ok'))
      await late
      expect(pwa.status).toBe('idle')
      expect(createdWorkers).toHaveLength(2)

      // 3. Also confirm client.ts startAdapter/stopAdapter restart cleanly across servers
      await stopAdapter()
      await startAdapter({ baseUrl: 'http://127.0.0.1:59002', channelId: 'chn_b', token: 'jwt_b' })
      expect(createdWorkers[createdWorkers.length - 1]!.messages[0]).toMatchObject({
        wsUrl: 'ws://127.0.0.1:59002/ws/v1',
        token: 'jwt_b',
      })
      await stopAdapter()
      await pwa.stop()
    } finally {
      ;(globalThis as { Worker?: unknown }).Worker = originalWorker
    }
  })

  it('Codex R3 P1-2: Server A SSE disconnect + switch to Server B NEVER leaks Server B token to Server A on reconnect', async () => {
    vi.useFakeTimers()
    const sseCalls: Array<{ url: string; auth: string | null }> = []

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const headers = new Headers(init?.headers)
      sseCalls.push({ url, auth: headers.get('Authorization') })
      if (url.startsWith('http://127.0.0.1:59001')) {
        // Simulate Server A SSE transient disconnect (503) so reconnect timer gets armed
        return new Response('unavailable', { status: 503 })
      }
      // Server B SSE stays open until aborted
      const stream = new ReadableStream<Uint8Array>({
        start() {
          // Keep stream open until aborted
        },
      })
      return new Response(stream, {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    }) as typeof fetch

    try {
      // 1. Start SSE on Server A with jwt_a -> immediately fails with 503 and schedules 4s reconnect timer
      session.saveAuth('jwt_a', 'ref_a', 'usr_a')
      startOfficeBridgeEvents('http://127.0.0.1:59001', 'jwt_a')
      await vi.advanceTimersByTimeAsync(10)
      expect(sseCalls).toEqual([
        { url: 'http://127.0.0.1:59001/api/v1/office-bridge/events', auth: 'Bearer jwt_a' },
      ])

      // 2. Before 4s timer fires, user switches to Server B with jwt_b
      session.saveAuth('jwt_b', 'ref_b', 'usr_b')
      startOfficeBridgeEvents('http://127.0.0.1:59002', 'jwt_b')

      // 3. Advance timers well past Server A's old 4s reconnect timer (10s)
      await vi.advanceTimersByTimeAsync(10_000)

      // Server A must NEVER be called again, and Server B's jwt_b must NEVER be sent to Server A!
      const leakedToA = sseCalls.filter(
        (c) => c.url.startsWith('http://127.0.0.1:59001') && c.auth === 'Bearer jwt_b',
      )
      expect(leakedToA).toHaveLength(0)
      expect(sseCalls.filter((c) => c.url.startsWith('http://127.0.0.1:59001'))).toHaveLength(1)
      expect(sseCalls.some((c) => c.url.startsWith('http://127.0.0.1:59002') && c.auth === 'Bearer jwt_b')).toBe(true)
    } finally {
      stopOfficeBridgeEvents()
      vi.useRealTimers()
    }
  })
})
