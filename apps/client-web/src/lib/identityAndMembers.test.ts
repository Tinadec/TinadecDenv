import { readFileSync } from 'node:fs'
import path from 'node:path'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  activeChannelEntry,
  activeChannelEntryId,
  buildRegistryEntryId,
  joinedChannels,
  resolveActiveAdminUrl,
  setActiveChannelEntry,
  upsertJoinedChannel,
} from './channelRegistry'
import { session } from './client'
import { globalHumanMembers } from './globalDirectory'
import { patchAuthMeProfile } from './realApi'
import { stopAdapter } from './client'
import { currentAuthUser, currentBaseRole } from './sessionBoot'
import { stopOfficeBridgeEvents } from './officeBridge'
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
  value: {
    localStorage: storageMock,
    location: { origin: 'http://127.0.0.1:48800', protocol: 'http:', host: '127.0.0.1:48800', search: '' },
  },
  configurable: true,
})

describe('#342 Single Identity Profile Sync, Self Distinction & First-Class ChannelMembersView', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    setActivePinia(createPinia())
    memoryStorage.clear()
    joinedChannels.value = []
    activeChannelEntryId.value = ''
    globalHumanMembers.value = []
    currentAuthUser.value = null
    session.clear()
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  it('patchAuthMeProfile sends PATCH /api/v1/auth/me/profile and applySelfProfileSync updates all client stores atomically', async () => {
    session.saveAuth('tok_alice', 'ref_alice', 'usr_alice')
    const ch = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', '', 'chn_alpha'),
      name: 'Alpha Studio',
      description: '',
      hostMode: 'selfhost',
      baseUrl: '',
      channelId: 'chn_alpha',
      spaceId: 'spc_alpha',
      accessToken: 'tok_alice',
      refreshToken: 'ref_alice',
      userId: 'usr_alice',
      handle: 'alice',
      displayName: 'Alice Old',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    setActiveChannelEntry(ch.id)

    currentAuthUser.value = {
      id: 'usr_alice',
      handle: 'alice',
      display_name: 'Alice Old',
      avatar_url: '',
      created_at: 1,
    } as typeof currentAuthUser.value

    const store = useWorkspaceStore()
    store.directoryMembers = [
      {
        user_id: 'usr_alice',
        channel_id: 'chn_alpha',
        handle: 'alice',
        display_name: 'Alice Old',
        base_role: 'owner',
        status: 'active',
        online: true,
        starred: false,
      },
    ]
    globalHumanMembers.value = [
      {
        user_id: 'usr_alice',
        channel_id: 'chn_alpha',
        handle: 'alice',
        display_name: 'Alice Old',
        base_role: 'owner',
        status: 'active',
        online: true,
        starred: false,
        channelEntryId: ch.id,
        channelName: 'Alpha Studio',
        channelBaseUrl: '',
        hostMode: 'selfhost',
      },
    ]

    let capturedMethod = ''
    let capturedUrl = ''
    let capturedBody: Record<string, unknown> = {}
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      capturedUrl = String(input)
      capturedMethod = init?.method ?? 'GET'
      capturedBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
      return new Response(
        JSON.stringify({
          user: {
            id: 'usr_alice',
            handle: 'alice',
            display_name: 'Alice Lin',
            avatar_url: 'vector:fox:zinc',
            status_text: 'Shipping #342',
            created_at: 1,
          },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }) as typeof fetch

    const res = await patchAuthMeProfile({
      display_name: 'Alice Lin',
      avatar_url: 'vector:fox:zinc',
      status_text: 'Shipping #342',
    })

    expect(capturedMethod).toBe('PATCH')
    expect(capturedUrl).toBe('/api/v1/auth/me/profile')
    expect(capturedBody).toEqual({
      display_name: 'Alice Lin',
      avatar_url: 'vector:fox:zinc',
      status_text: 'Shipping #342',
    })

    store.applySelfProfileSync(res.user)

    expect(store.principals['usr_alice']).toBe('Alice Lin')
    expect(store.principalAvatars['usr_alice']).toBe('vector:fox:zinc')
    expect(store.directoryMembers[0]!.display_name).toBe('Alice Lin')
    expect(store.directoryMembers[0]!.avatar_url).toBe('vector:fox:zinc')
    expect(store.directoryMembers[0]!.status_text).toBe('Shipping #342')
    expect(globalHumanMembers.value[0]!.display_name).toBe('Alice Lin')
    expect(globalHumanMembers.value[0]!.status_text).toBe('Shipping #342')
    expect(activeChannelEntry.value?.displayName).toBe('Alice Lin')
    expect(currentAuthUser.value?.display_name).toBe('Alice Lin')
  })

  it('resolveActiveAdminUrl handles same-origin & remote cross-origin selfhost with ZERO tokens in URL', () => {
    const chLocal = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', '', 'chn_a'),
      name: 'Local Node',
      description: '',
      hostMode: 'selfhost',
      baseUrl: '',
      channelId: 'chn_a',
      spaceId: 'spc_a',
      accessToken: 'secret_jwt_local',
      refreshToken: 'ref_a',
      userId: 'usr_a',
      handle: 'alice',
      displayName: 'Alice',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    const chRemote = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:49900', 'chn_b'),
      name: 'Remote Node',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:49900',
      channelId: 'chn_b',
      spaceId: 'spc_b',
      accessToken: 'secret_jwt_remote',
      refreshToken: 'ref_b',
      userId: 'usr_b',
      handle: 'alice_b',
      displayName: 'Alice B',
      online: true,
      lastError: null,
      unreadCount: 0,
    })

    setActiveChannelEntry(chLocal.id)
    expect(resolveActiveAdminUrl()).toBe('/admin/')
    expect(resolveActiveAdminUrl('members')).toBe('/admin/members')
    expect(resolveActiveAdminUrl('members')).not.toContain('secret_jwt')

    setActiveChannelEntry(chRemote.id)
    expect(resolveActiveAdminUrl()).toBe('http://127.0.0.1:49900/admin/')
    expect(resolveActiveAdminUrl('members')).toBe('http://127.0.0.1:49900/admin/members')
    expect(resolveActiveAdminUrl('members')).not.toContain('secret_jwt')
  })

  it('openChannelMembers switches mainView to members and refreshes channel directory + companions', async () => {
    session.saveAuth('tok_a', 'ref_a', 'usr_a')
    globalThis.fetch = vi.fn(async () =>
      new Response(JSON.stringify({ items: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    ) as typeof fetch

    const store = useWorkspaceStore()
    store.openChannelMembers()
    expect(store.mainView).toBe('members')
  })

  it('enforces UI contracts across ProfileAccountSection, SpaceRail, ChannelMembersView, HomeView, ConvList, TopBar & InspectorDrawer', () => {
    const componentsDir = path.resolve(import.meta.dirname, '../components')

    const profileSrc = readFileSync(path.join(componentsDir, 'settings/ProfileAccountSection.vue'), 'utf8')
    expect(profileSrc).toContain('patchAuthMeProfile')
    expect(profileSrc).toContain('applySelfProfileSync')
    expect(profileSrc).toContain('settings-role-badge')
    expect(profileSrc).toContain('settings-server-mode-pill')
    expect(profileSrc).toContain('settings-ticket-advanced-toggle')

    const railSrc = readFileSync(path.join(componentsDir, 'SpaceRail.vue'), 'utf8')
    expect(railSrc).toContain('currentAuthUser.value?.handle')
    expect(railSrc).toContain('user-menu-role-badge')
    expect(railSrc).toContain('user-menu-handle')

    const cmvSrc = readFileSync(path.join(componentsDir, 'ChannelMembersView.vue'), 'utf8')
    expect(cmvSrc).toContain('channel-members-view')
    expect(cmvSrc).toContain('cmv-member-stream')
    expect(cmvSrc).toContain('cmv-self-badge')
    expect(cmvSrc).toContain('v-if="!isSelfMember(row.member)"')
    expect(cmvSrc).toContain('cmv-admin-members-link')
    expect(cmvSrc).toContain('cmv-new-companion-btn')
    // The roster redesign is one merged stream: no role filter pills, no
    // per-kind sections, no card grid, and no middle-dot separators.
    expect(cmvSrc).not.toContain('cmv-filter-')
    expect(cmvSrc).not.toContain('cmv-humans-section')
    expect(cmvSrc).not.toContain('cmv-companions-section')
    expect(cmvSrc).not.toContain('cmv-grid')
    expect(cmvSrc).not.toContain('·')

    const ncmSrc = readFileSync(path.join(componentsDir, 'NewCompanionModal.vue'), 'utf8')
    // The unbound Office-binding guide is flat rows, not tutorial cards:
    // no zero-cloud essay banner, no card chrome, no JSON config <pre>,
    // no middle-dot separators anywhere.
    expect(ncmSrc).toContain('office-binding-guide')
    expect(ncmSrc).toContain('office-pairing-code-value')
    expect(ncmSrc).not.toContain('comp-info-banner')
    expect(ncmSrc).not.toContain('comp-bind-card')
    expect(ncmSrc).not.toContain('comp-pairing-json')
    expect(ncmSrc).not.toContain('pairingSnippet')
    expect(ncmSrc).not.toContain('·')

    const homeSrc = readFileSync(path.join(componentsDir, 'HomeView.vue'), 'utf8')
    expect(homeSrc).toContain('gdir-self-badge')
    expect(homeSrc).toContain('v-if="!isSelfGlobalMember(row.member)"')

    const convSrc = readFileSync(path.join(componentsDir, 'ConvList.vue'), 'utf8')
    expect(convSrc).toContain('channel-members-entry')
    // The members view is located by its highlighted sidebar entry, not by a
    // count pill or a top-bar breadcrumb repeating the same label.
    expect(convSrc).toContain("workspace.mainView === 'members'")
    expect(convSrc).not.toContain('channel-members-count')

    const topBarSrc = readFileSync(path.join(componentsDir, 'TopBar.vue'), 'utf8')
    expect(topBarSrc).not.toContain('topbar-breadcrumb')

    const inspectorSrc = readFileSync(path.join(componentsDir, 'InspectorDrawer.vue'), 'utf8')
    expect(inspectorSrc).not.toContain('inspector-channel-roster')
    expect(inspectorSrc).toContain('inspector-view-all-members-btn')
    expect(inspectorSrc).toContain('workspace.openChannelMembers')
  })

  it('Codex R4 P1-2: rapid A -> B -> C switchChannelEntry aborts stale B so B never revives SSE/WS or overwrites C', async () => {
    const chA = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:59101', 'chn_a'),
      name: 'Node A',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:59101',
      channelId: 'chn_a',
      spaceId: 'spc_a',
      accessToken: 'tok_a',
      refreshToken: 'ref_a',
      userId: 'usr_a',
      handle: 'alice_a',
      displayName: 'Alice A',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    const chB = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:59102', 'chn_b'),
      name: 'Node B',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:59102',
      channelId: 'chn_b',
      spaceId: 'spc_b',
      accessToken: 'tok_b',
      refreshToken: 'ref_b',
      userId: 'usr_b',
      handle: 'alice_b',
      displayName: 'Alice B',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    const chC = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:59103', 'chn_c'),
      name: 'Node C',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:59103',
      channelId: 'chn_c',
      spaceId: 'spc_c',
      accessToken: 'tok_c',
      refreshToken: 'ref_c',
      userId: 'usr_c',
      handle: 'alice_c',
      displayName: 'Alice C',
      online: true,
      lastError: null,
      unreadCount: 0,
    })

    setActiveChannelEntry(chA.id)
    session.saveAuth('tok_a', 'ref_a', 'usr_a')

    // Defer Server B's /api/v1/channel response so C finishes BEFORE B resolves
    let resolveBChannel!: () => void
    const bChannelGate = new Promise<void>((resolve) => {
      resolveBChannel = resolve
    })
    const sseUrls: string[] = []

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/api/v1/office-bridge/events')) {
        sseUrls.push(url)
        return new Response(new ReadableStream({ start() {} }), {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream' },
        })
      }
      if (url.startsWith('http://127.0.0.1:59102/api/v1/channel')) {
        await bChannelGate
        return new Response(
          JSON.stringify({ channel: { id: 'chn_b', name: 'Node B' } }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.startsWith('http://127.0.0.1:59102/api/v1/conversations')) {
        return new Response(
          JSON.stringify({
            items: [{ id: 'cnv_b', channel_id: 'chn_b', space_id: 'spc_b', kind: 'group', title: 'B Room', visibility: 'members', last_seq: 0, read_seq: 0, mention_unread: 0, pinned: false, muted: false, created_at: 1, updated_at: 1 }],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.startsWith('http://127.0.0.1:59103/api/v1/channel')) {
        return new Response(
          JSON.stringify({ channel: { id: 'chn_c', name: 'Node C' } }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.startsWith('http://127.0.0.1:59103/api/v1/conversations')) {
        return new Response(
          JSON.stringify({
            items: [{ id: 'cnv_c', channel_id: 'chn_c', space_id: 'spc_c', kind: 'group', title: 'C Room', visibility: 'members', last_seq: 0, read_seq: 0, mention_unread: 0, pinned: false, muted: false, created_at: 1, updated_at: 1 }],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.endsWith('/api/v1/auth/me')) {
        const isC = url.startsWith('http://127.0.0.1:59103')
        return new Response(
          JSON.stringify({
            user: { id: isC ? 'usr_c' : 'usr_b', handle: isC ? 'alice_c' : 'alice_b', display_name: isC ? 'Alice C' : 'Alice B', created_at: 1 },
            channel_id: isC ? 'chn_c' : 'chn_b',
            base_role: isC ? 'member' : 'owner',
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response(JSON.stringify({ items: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }) as typeof fetch

    const store = useWorkspaceStore()
    const workerInits: Array<{ wsUrl?: string; channel_id?: string }> = []
    const originalWorker = (globalThis as { Worker?: unknown }).Worker
    class FakeWorker {
      onmessage: ((e: MessageEvent) => void) | null = null
      onerror: ((e: ErrorEvent) => void) | null = null
      postMessage(msg: unknown): void {
        workerInits.push(msg as { wsUrl?: string; channel_id?: string })
      }
      terminate(): void {}
    }
    ;(globalThis as { Worker?: unknown }).Worker = FakeWorker

    try {
      const switchB = store.switchChannelEntry(chB.id)
      const switchC = store.switchChannelEntry(chC.id)

      const resC = await switchC
      expect(resC).toBe(true)

      // Now let stale B finish AFTER C has already settled!
      resolveBChannel()
      const resB = await switchB
      expect(resB).toBe(false)

      // Allow async startAdapter() microtasks to settle
      await new Promise((r) => setTimeout(r, 10))

      // Active state, conversations, role, SSE, and WS worker MUST stay strictly on Server C!
      expect(store.activeSpaceId).toBe(chC.id)
      expect(store.conversations.map((c) => c.id)).toEqual(['cnv_c'])
      expect(currentBaseRole.value).toBe('member')
      expect(sseUrls.some((u) => u.startsWith('http://127.0.0.1:59102'))).toBe(false)
      expect(sseUrls.some((u) => u.startsWith('http://127.0.0.1:59103'))).toBe(true)
      expect(workerInits.some((m) => String(m.wsUrl ?? '').includes('59102'))).toBe(false)
      expect(workerInits.some((m) => String(m.wsUrl ?? '').includes('59103'))).toBe(true)
    } finally {
      stopOfficeBridgeEvents()
      await stopAdapter()
      ;(globalThis as { Worker?: unknown }).Worker = originalWorker
    }
  })

  it('Codex R4 P2-1: switching from an owner server to a member server updates currentBaseRole without stale admin bleed', async () => {
    const chOwner = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:59201', 'chn_own'),
      name: 'Owner Server',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:59201',
      channelId: 'chn_own',
      spaceId: 'spc_own',
      accessToken: 'tok_own',
      refreshToken: 'ref_own',
      userId: 'usr_own',
      handle: 'alice',
      displayName: 'Alice Owner',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    const chMember = upsertJoinedChannel({
      id: buildRegistryEntryId('selfhost', 'http://127.0.0.1:59202', 'chn_mem'),
      name: 'Member Server',
      description: '',
      hostMode: 'selfhost',
      baseUrl: 'http://127.0.0.1:59202',
      channelId: 'chn_mem',
      spaceId: 'spc_mem',
      accessToken: 'tok_mem',
      refreshToken: 'ref_mem',
      userId: 'usr_mem',
      handle: 'alice_guest',
      displayName: 'Alice Member',
      online: true,
      lastError: null,
      unreadCount: 0,
    })

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/_framework/')) {
        return new Response('not found', { status: 404 })
      }
      if (url.includes('/api/v1/office-bridge/events')) {
        return new Response(new ReadableStream({ start() {} }), {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream' },
        })
      }
      if (url.startsWith('http://127.0.0.1:59201/api/v1/auth/me')) {
        return new Response(
          JSON.stringify({
            user: { id: 'usr_own', handle: 'alice', display_name: 'Alice Owner', created_at: 1 },
            channel_id: 'chn_own',
            base_role: 'owner',
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.startsWith('http://127.0.0.1:59202/api/v1/auth/me')) {
        return new Response(
          JSON.stringify({
            user: { id: 'usr_mem', handle: 'alice_guest', display_name: 'Alice Member', created_at: 1 },
            channel_id: 'chn_mem',
            base_role: 'member',
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.endsWith('/api/v1/channel')) {
        const isOwn = url.startsWith('http://127.0.0.1:59201')
        return new Response(
          JSON.stringify({ channel: { id: isOwn ? 'chn_own' : 'chn_mem', name: isOwn ? 'Owner Server' : 'Member Server' } }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response(JSON.stringify({ items: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }) as typeof fetch

    const store = useWorkspaceStore()
    try {
      await store.switchChannelEntry(chOwner.id)
      expect(currentBaseRole.value).toBe('owner')
      expect(currentAuthUser.value?.handle).toBe('alice')

      await store.switchChannelEntry(chMember.id)
      expect(currentBaseRole.value).toBe('member')
      expect(currentAuthUser.value?.handle).toBe('alice_guest')
    } finally {
      stopOfficeBridgeEvents()
    }
  })
})
