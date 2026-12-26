import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import {
  adminSessionScopeKey,
  buildConnectorDisablePayload,
  changedGroupFields,
  filterAdminManagedConversations,
  guestConversationIdsForSave,
  initialConnectorConversationId,
  planGuestConversationGrants,
  privateGrantBlockMessage,
} from './adminConversationScope'
import { createSelfhostAdminApi, DenvApiError, formatApiError } from './api'
import { createKeyedRequestGate, createLatestRequestGate, createPanelDataGate, settlePanelLoads, shouldShowEmptyState } from './panelLoad'
import { buildQrSvgPath, encodeQrMatrix } from './qr'
import { ADMIN_MODULE_KEYS, parseAdminPath } from '../stores/adminSession'
import {
  ADMIN_LAYOUT_STORAGE_KEY,
  ADMIN_MIN_MAIN_WIDTH,
  ADMIN_NAV_DEFAULT_WIDTH,
  ADMIN_NAV_MAX_WIDTH,
  ADMIN_NAV_MIN_WIDTH,
  ADMIN_SHELL_CHROME,
  clampAdminNavWidth,
  handleAdminViewportResize,
  resetAdminLayoutForTest,
  useAdminLayout,
} from '../composables/useAdminLayout'

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

describe('selfhost-admin latest request gate', () => {
  it('rejects out-of-order responses once a newer request token is issued', () => {
    const gate = createLatestRequestGate()
    const first = gate.begin()
    const second = gate.begin()
    expect(gate.isLatest(first)).toBe(false)
    expect(gate.isLatest(second)).toBe(true)
    const third = gate.begin()
    expect(gate.isLatest(second)).toBe(false)
    expect(gate.isLatest(third)).toBe(true)
  })

  it('keeps per-entity writes independent and drops them after a scope reset', () => {
    const gate = createKeyedRequestGate()
    const group = gate.begin('cnv_group')
    const announcement = gate.begin('cnv_announce')
    expect(gate.isLatest('cnv_group', group)).toBe(true)
    expect(gate.isLatest('cnv_announce', announcement)).toBe(true)
    const retried = gate.begin('cnv_group')
    expect(gate.isLatest('cnv_group', group)).toBe(false)
    expect(gate.isLatest('cnv_group', retried)).toBe(true)
    expect(gate.isLatest('cnv_announce', announcement)).toBe(true)
    gate.invalidateAll()
    expect(gate.isLatest('cnv_group', retried)).toBe(false)
    expect(gate.isLatest('cnv_announce', announcement)).toBe(false)
  })

  it('does not let a stale list load overwrite a later mutation', () => {
    const gate = createPanelDataGate()
    const first = gate.beginLoad()
    expect(gate.canApplyLoad(first)).toBe(true)
    gate.invalidate()
    expect(gate.canApplyLoad(first)).toBe(false)
    expect(gate.isCurrentLoad(first)).toBe(true)
    const second = gate.beginLoad()
    expect(gate.isCurrentLoad(first)).toBe(false)
    expect(gate.canApplyLoad(second)).toBe(true)
  })
})

describe('admin conversation scope', () => {
  const catalog = [
    { id: 'cnv_group', kind: 'group', title: '产品群', archived: false },
    { id: 'cnv_old', kind: 'announcement', title: '旧公告', archived: true },
    { id: 'cnv_dm', kind: 'member_dm', title: '私聊', archived: false },
    { id: 'cnv_agent', kind: 'agent_dm', title: '伙伴私聊' },
  ]

  it('lists archived groups and announcements but never private chats', () => {
    expect(filterAdminManagedConversations(catalog).map((item) => item.id)).toEqual(['cnv_group', 'cnv_old'])
  })

  it('does not roll back a concurrent policy edit when clearing an announcement', () => {
    const base = { title: 'Orchid', topic: 'Old', description: 'Team', companion_policy: 'allowlist' as const, allowed_companion_ids: ['one', 'two'] }
    expect(changedGroupFields(base, { ...base, topic: ' ', allowed_companion_ids: ['two', 'one'] })).toEqual({ topic: '' })
    expect(changedGroupFields(base, { ...base, companion_policy: 'none' })).toEqual({ companion_policy: 'none', allowed_companion_ids: [] })
  })

  it('rejects an archive without confirmation and does not treat an absent topic as a clear', async () => {
    const group = { id: 'cnv_1', channel_id: 'chn_1', kind: 'group', archived: false }
    const fetchImpl = vi.fn().mockResolvedValueOnce(jsonResp(group)).mockResolvedValueOnce(jsonResp(group))
      .mockResolvedValueOnce(jsonResp({ ...group, topic: '' }))
    const api = createSelfhostAdminApi({ getAccessToken: () => null, fetchImpl })
    await expect(api.archiveConversation(group.id, true)).rejects.toThrow()
    await expect(api.patchConversation(group.id, { topic: '' })).rejects.toThrow()
    await expect(api.patchConversation(group.id, { topic: '' })).resolves.toMatchObject({ topic: '' })
  })

  it('keeps old archived grants, blocks private grants, and preserves the caller work items', () => {
    const plan = planGuestConversationGrants(catalog, ['cnv_group', 'cnv_old', 'cnv_dm', 'cnv_missing'])
    expect(plan.grantableActive.map((item) => item.id)).toEqual(['cnv_group'])
    expect(plan.retainedArchived.map((item) => item.id)).toEqual(['cnv_old'])
    expect(plan.privateGrants.map((item) => item.id)).toEqual(['cnv_dm', 'cnv_missing'])

    const blocked = guestConversationIdsForSave({
      selectedIds: ['cnv_group', 'cnv_old', 'cnv_dm'],
      catalog,
      grantedIds: ['cnv_group', 'cnv_old', 'cnv_dm', 'cnv_missing'],
      revokedPrivateIds: [],
    })
    expect(blocked.conversationIds).toEqual([])
    expect(privateGrantBlockMessage(blocked.blockedPrivate)).toContain('请先撤除')
    expect(privateGrantBlockMessage(blocked.blockedPrivate)).toContain('工作项和里程碑会保留')

    const saved = guestConversationIdsForSave({
      selectedIds: ['cnv_group'],
      catalog,
      grantedIds: ['cnv_group', 'cnv_old', 'cnv_dm', 'cnv_missing'],
      revokedPrivateIds: ['cnv_dm', 'cnv_missing'],
    })
    expect(saved.blockedPrivate).toEqual([])
    expect(saved.conversationIds).toEqual(['cnv_group'])
  })

  it('refuses a different guest or a save which lost the guest’s work items', async () => {
    const grant = { user_id: 'guest', conversation_ids: [], work_item_ids: ['work'], milestone_ids: [] }
    const fetchImpl = vi.fn().mockResolvedValueOnce(jsonResp({ ...grant, user_id: 'other' }))
      .mockResolvedValueOnce(jsonResp({ ...grant, work_item_ids: [] }))
    const api = createSelfhostAdminApi({ baseUrl: 'http://127.0.0.1:8090', getAccessToken: () => null, fetchImpl })
    await expect(api.getGuestVisibility('guest')).rejects.toThrow(/身份/)
    await expect(api.putGuestVisibility('guest', grant)).rejects.toThrow(/未获确认/)
  })

  it('does not default a new connector to the first conversation and disables an old binding in place', () => {
    expect(initialConnectorConversationId(null)).toBe('')
    expect(initialConnectorConversationId({ conversation_id: 'cnv_old' })).toBe('cnv_old')
    const payload = buildConnectorDisablePayload({
      id: 'bnd_old',
      conversation_id: 'cnv_dm',
      external_channel_id: 'oc_dm',
      sync_mode: 'inbound_only',
    })
    expect(payload).toEqual({
      id: 'bnd_old',
      conversation_id: 'cnv_dm',
      external_channel_id: 'oc_dm',
      sync_mode: 'inbound_only',
      enabled: false,
    })
    expect(Object.keys(payload).sort()).toEqual([
      'conversation_id',
      'enabled',
      'external_channel_id',
      'id',
      'sync_mode',
    ])
  })

  it('changes scope on account or workspace switch, including a switch back', () => {
    const alice = { authenticated: true, user_id: 'usr_a', channel_id: 'chn_1' }
    const bob = { authenticated: true, user_id: 'usr_b', channel_id: 'chn_1' }
    const otherWorkspace = { authenticated: true, user_id: 'usr_a', channel_id: 'chn_2' }
    expect(adminSessionScopeKey(alice)).not.toBe(adminSessionScopeKey(bob))
    expect(adminSessionScopeKey(alice)).not.toBe(adminSessionScopeKey(otherWorkspace))
    expect(adminSessionScopeKey(null)).toBe('')
    const away = adminSessionScopeKey(bob)
    const back = adminSessionScopeKey(alice)
    expect(away).not.toBe(back)
    expect(back).toBe(adminSessionScopeKey(alice))
  })
})

describe('selfhost-admin path routing', () => {
  it('exposes all 15 Feishu-style, governance, infrastructure & enterprise admin modules', () => {
    expect(ADMIN_MODULE_KEYS).toEqual([
      'members',
      'invites',
      'spaces',
      'rbac',
      'office',
      'guests',
      'audit-logs',
      'storage',
      'rtc',
      'integrations',
      'backups',
      'channel',
      'mail',
      'diagnostics',
      'setup',
    ])
  })

  it('parses /admin/* paths cleanly and ignores unknown routes', () => {
    expect(parseAdminPath('/admin')).toBeNull()
    expect(parseAdminPath('/admin/')).toBeNull()
    expect(parseAdminPath('/admin/members')).toBe('members')
    expect(parseAdminPath('/admin/invites/')).toBe('invites')
    expect(parseAdminPath('/admin/spaces')).toBe('spaces')
    expect(parseAdminPath('/admin/rbac')).toBe('rbac')
    expect(parseAdminPath('/admin/office')).toBe('office')
    expect(parseAdminPath('/admin/audit-logs')).toBe('audit-logs')
    expect(parseAdminPath('/admin/storage')).toBe('storage')
    expect(parseAdminPath('/admin/rtc/')).toBe('rtc')
    expect(parseAdminPath('/admin/integrations')).toBe('integrations')
    expect(parseAdminPath('/admin/backups/')).toBe('backups')
    expect(parseAdminPath('/admin/setup')).toBe('setup')
    expect(parseAdminPath('/admin/channel/')).toBe('channel')
    expect(parseAdminPath('/admin/guests')).toBe('guests')
    expect(parseAdminPath('/admin/mail')).toBe('mail')
    expect(parseAdminPath('/admin/diagnostics')).toBe('diagnostics')
    expect(parseAdminPath('/admin/unknown')).toBeNull()
  })
})

describe('selfhost-admin REST API client', () => {
  it('wires auth, setup, channel, guest visibility, email settings, and diagnostics endpoints with Bearer auth', async () => {
    const calls: Array<{ url: string; method: string; auth: string | null; body: unknown }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const headers = new Headers(init?.headers)
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ url, method, auth: headers.get('Authorization'), body })

      if (url.endsWith('/api/v1/setup/status')) {
        return jsonResp({ initialized: true, host_mode: 'selfhost', instance_pubkey_hex: 'abcd' })
      }
      if (url.endsWith('/api/v1/auth/me')) {
        return jsonResp({
          user: { id: 'usr_owner', handle: 'owner', display_name: 'Owner' },
          channel_id: 'chn_01',
          base_role: 'owner',
          role_tag_ids: [],
          status: 'active',
        })
      }
      if (url.endsWith('/api/v1/admin/session')) {
        return jsonResp({
          authenticated: true,
          service: 'denv-selfhost',
          mode: 'selfhost',
          channel_id: 'chn_01',
          user_id: 'usr_owner',
          handle: 'owner',
          display_name: 'Owner',
          base_role: 'owner',
          policy: {
            channel_id: 'chn_01',
            state: 'active',
            source: 'free_default',
            plan_tier: 'free',
            singleton_lock: true,
            max_members: 10,
            max_worker_devices: 3,
            current_members: 2,
            current_workers: 1,
            relay_enabled: false,
            allow_local_auth: true,
          },
        })
      }
      if (url.endsWith('/api/v1/guests/usr_guest1/visibility') && method === 'PUT') {
        return jsonResp(body)
      }
      if (url.endsWith('/api/v1/settings/email') && method === 'PUT') {
        return jsonResp({ configured: true, test_sent: true })
      }
      if (url.endsWith('/api/v1/admin/diagnostics')) {
        return jsonResp({ status: 'ok', service: 'denv-selfhost' })
      }
      return jsonResp({ ok: true })
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_123',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const status = await api.getSetupStatus()
    expect(status.initialized).toBe(true)

    const me = await api.getAuthMe()
    expect(me.base_role).toBe('owner')

    const sess = await api.getAdminSession()
    expect(sess.base_role).toBe('owner')

    const vis = await api.putGuestVisibility('usr_guest1', {
      user_id: 'usr_guest1',
      conversation_ids: ['cnv_1'],
      work_item_ids: ['wrk_1'],
      milestone_ids: ['mls_1'],
    })
    expect(vis.conversation_ids).toEqual(['cnv_1'])

    const mail = await api.putEmailSettings({
      smtp_host: 'smtp.example.com',
      smtp_port: 587,
      smtp_user: 'bot',
      from_address: 'bot@example.com',
      use_tls: true,
      inbound_mode: 'disabled',
      test_recipient: 'ops@example.com',
    })
    expect(mail.test_sent).toBe(true)

    await api.getDiagnostics()

    expect(calls).toHaveLength(6)
    expect(calls[1].auth).toBe('Bearer tok_admin_123')
    expect(calls[2].auth).toBe('Bearer tok_admin_123')
    expect(calls[3].method).toBe('PUT')
    expect(calls[4].body).toMatchObject({ test_recipient: 'ops@example.com' })
  })

  it('wires all 5 new Feishu-style admin modules (Members/Admissions, Invites, Spaces/Groups, RBAC/NL, Office Bridge)', async () => {
    const calls: Array<{ url: string; method: string; body: unknown }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ url, method, body })

      if (url.endsWith('/api/v1/admin/registration-policy') && method === 'PUT') {
        return jsonResp({ policy: 'approval_required', updated_at: 1700000000000 })
      }
      if (url.endsWith('/api/v1/admin/members/usr_2/kick-devices') && method === 'POST') {
        return jsonResp({ user_id: 'usr_2', revoked_sessions: 3, disconnected_ws: 2 })
      }
      if (url.endsWith('/api/v1/admin/admissions/adm_1/approve') && method === 'POST') {
        return jsonResp({ id: 'adm_1', handle: 'alice', status: 'approved', created_at: 1700000000000 })
      }
      if (url.endsWith('/api/v1/invites') && method === 'POST') {
        return jsonResp({
          id: 'inv_1',
          channel_id: 'chn_1',
          token: 'tok_xyz',
          code: '482913',
          invite_url: '/invite/tok_xyz',
          default_role: 'member',
          uses_count: 0,
          require_approval: true,
          status: 'active',
          created_at: 1700000000000,
          redemptions: [],
        })
      }
      if (url.endsWith('/api/v1/conversations/cnv_group') && method === 'PATCH') {
        return jsonResp({ id: 'cnv_group', channel_id: 'chn_1', kind: 'group', title: '产品群', archived: true })
      }
      if (url.endsWith('/api/v1/admin/spaces/spc_1/transfer') && method === 'POST') {
        return jsonResp({ id: 'spc_1', owner_user_id: 'usr_2', archived: false })
      }
      if (url.endsWith('/api/v1/admin/rbac/matrix') && method === 'PUT') {
        return jsonResp({ roles: [], catalog: [] })
      }
      if (url.endsWith('/api/v1/permissions/compile-nl/apply') && method === 'POST') {
        return jsonResp({ compiled: { proposed_grants: [], diff_summary: [], warnings: [], source_prompt: '' }, applied_grants: [] })
      }
      if (url.endsWith('/api/v1/admin/office-bridge/pairing-codes') && method === 'POST') {
        return jsonResp({
          code: '739201',
          server_url: 'http://127.0.0.1:8090',
          ws_url: 'ws://127.0.0.1:8090/ws/v1/office-bridge',
          expires_at: 1700000600000,
          created_at: 1700000000000,
        })
      }
      if (url.endsWith('/api/v1/admin/office-bridge/nodes/nod_1/pause') && method === 'POST') {
        return jsonResp({ node: { node_id: 'nod_1', node_name: 'Office-1', paused: true, online: true } })
      }
      if (url.endsWith('/api/v1/admin/office-bridge/nodes/nod_1/companions/cmp_1/pause') && method === 'POST') {
        return jsonResp({ companion: { companion_id: 'cmp_1', node_id: 'nod_1', name: 'Coder', paused: true } })
      }
      if (url.endsWith('/api/v1/admin/office-bridge/nodes/nod_1') && method === 'DELETE') {
        return jsonResp({ ok: true, node_id: 'nod_1' })
      }
      return jsonResp({ items: [] })
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'tok_admin_123',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const pol = await api.putRegistrationPolicy('approval_required')
    expect(pol.policy).toBe('approval_required')

    const kick = await api.kickMemberDevices('usr_2')
    expect(kick.revoked_sessions).toBe(3)

    const adm = await api.approveAdmission('adm_1', { role: 'member' })
    expect(adm.status).toBe('approved')

    const inv = await api.createSocialInvite({ default_role: 'member', require_approval: true })
    expect(inv.code).toBe('482913')

    const sp = await api.transferSpaceOwner('spc_1', 'usr_2')
    expect(sp.owner_user_id).toBe('usr_2')

    const archived = await api.archiveConversation('cnv_group', true)
    expect(archived).toMatchObject({ id: 'cnv_group', archived: true })
    const archiveCall = calls.find((call) => call.url.endsWith('/api/v1/conversations/cnv_group'))
    expect(archiveCall).toMatchObject({ method: 'PATCH', body: { archived: true } })

    await api.putRbacMatrix({ roles: [] })
    await api.applyNlPermissions({
      target_type: 'role_tag',
      target_id: 'rol_1',
      instruction: '允许查看代码，严禁 git_push',
    })

    const pair = await api.createOfficePairingCode({ ttl_seconds: 600 })
    expect(pair.code).toBe('739201')

    const pausedNode = await api.pauseOfficeNode('nod_1', true)
    expect(pausedNode.node.paused).toBe(true)

    const pausedComp = await api.pauseOfficeCompanion('nod_1', 'cmp_1', true)
    expect(pausedComp.companion.paused).toBe(true)

    const unbound = await api.unbindOfficeNode('nod_1')
    expect(unbound.ok).toBe(true)

    expect(calls).toHaveLength(12)
  })

  it('invokes onUnauthorized on 401 and throws formatted DenvApiError on 403', async () => {
    const onUnauthorized = vi.fn()
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/api/v1/admin/members')) {
        return jsonResp(
          { code: 'unauthorized', message: 'missing token', request_id: 'req_1' },
          401,
        )
      }
      return jsonResp(
        { code: 'forbidden', message: 'admin or owner role required', request_id: 'req_2' },
        403,
      )
    })

    const api = createSelfhostAdminApi({
      getAccessToken: () => 'tok_member',
      onUnauthorized,
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    await expect(api.listMembers()).rejects.toBeInstanceOf(DenvApiError)
    expect(onUnauthorized).toHaveBeenCalledTimes(1)

    try {
      await api.getDiagnostics()
      expect.unreachable('should have thrown 403')
    } catch (err) {
      expect(err).toBeInstanceOf(DenvApiError)
      expect(formatApiError(err)).toContain('HTTP 403')
    }
  })
})

describe('Codex P2-9 & P2-11 regressions (no error-swallowing & header-authed SSE)', () => {
  it('P2-9: settlePanelLoads preserves last valid data on 403/500/network errors and gates empty state strictly', async () => {
    let nodes = [{ id: 'nod_existing' }]
    let spaces = [{ id: 'spc_existing' }]

    const outcome = await settlePanelLoads([
      {
        label: 'Office 节点列表',
        run: async () => ({ items: [{ id: 'nod_fresh' }] }),
        onSuccess: (res) => {
          nodes = res.items
        },
      },
      {
        label: '协作空间列表',
        run: async () => {
          throw new DenvApiError('forbidden', 403, {
            code: 'forbidden',
            message: 'forbidden',
            request_id: 'req_403',
          })
        },
        onSuccess: (res: { items: Array<{ id: string }> }) => {
          spaces = res.items
        },
      },
    ])

    expect(outcome.allSucceeded).toBe(false)
    expect(outcome.anySucceeded).toBe(true)
    expect(outcome.errors).toHaveLength(1)
    expect(outcome.errorMessage).toContain('协作空间列表')
    expect(outcome.errorMessage).toContain('HTTP 403')
    // Fulfilled request updated; failed request preserved last valid data instead of resetting to []
    expect(nodes).toEqual([{ id: 'nod_fresh' }])
    expect(spaces).toEqual([{ id: 'spc_existing' }])

    // Empty state is ONLY allowed after genuine successful empty fetch
    expect(shouldShowEmptyState({ loading: true, loaded: false, hasError: false, itemCount: 0 })).toBe(false)
    expect(shouldShowEmptyState({ loading: false, loaded: false, hasError: true, itemCount: 0 })).toBe(false)
    expect(shouldShowEmptyState({ loading: false, loaded: true, hasError: true, itemCount: 0 })).toBe(false)
    expect(shouldShowEmptyState({ loading: false, loaded: true, hasError: false, itemCount: 1 })).toBe(false)
    expect(shouldShowEmptyState({ loading: false, loaded: true, hasError: false, itemCount: 0 })).toBe(true)
  })

  it('P2-11: subscribeOfficeEvents uses Authorization header (zero ?token= in URL) and parses SSE frames', async () => {
    const seenUrls: string[] = []
    const seenAuthHeaders: Array<string | null> = []
    const received: Array<{ event: string; data: unknown }> = []
    let opened = false

    const ssePayload =
      'event: office.node_status\n' +
      'data: {"node_id":"nod_1","online":true}\n\n' +
      'event: office.roster_sync\n' +
      'data: {"node_id":"nod_1","count":2}\n\n'

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      seenUrls.push(url)
      seenAuthHeaders.push(new Headers(init?.headers).get('Authorization'))

      if (url.endsWith('/api/v1/office-bridge/events/ticket')) {
        return jsonResp({ ticket: 'tkt_once_123', expires_at: 1700000030000 })
      }

      const stream = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode(ssePayload))
          controller.close()
        },
      })
      return new Response(stream, {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    })

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'jwt_secret_token_abc',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const ticket = await api.createOfficeEventsTicket()
    expect(ticket.ticket).toBe('tkt_once_123')

    await new Promise<void>((resolve, reject) => {
      const unsubscribe = api.subscribeOfficeEvents({
        spaceId: 'spc_1',
        onOpen: () => {
          opened = true
        },
        onEvent: (ev) => {
          received.push(ev)
        },
        onError: (err) => reject(err),
        onClose: () => {
          unsubscribe()
          resolve()
        },
      })
    })

    expect(opened).toBe(true)
    expect(seenUrls[1]).toBe('http://127.0.0.1:8090/api/v1/office-bridge/events?space_id=spc_1')
    expect(seenUrls[1]).not.toContain('token=')
    expect(seenUrls[1]).not.toContain('jwt_secret_token_abc')
    expect(seenAuthHeaders[1]).toBe('Bearer jwt_secret_token_abc')
    expect(received).toEqual([
      { event: 'office.node_status', data: { node_id: 'nod_1', online: true } },
      { event: 'office.roster_sync', data: { node_id: 'nod_1', count: 2 } },
    ])
  })

  it('P2-11: subscribeOfficeEvents surfaces 401/500 errors and triggers onUnauthorized on 401', async () => {
    const onUnauthorized = vi.fn()
    const fetchMock = vi.fn(async () =>
      jsonResp({ code: 'unauthorized', message: 'token expired', request_id: 'req_sse_401' }, 401),
    )

    const api = createSelfhostAdminApi({
      baseUrl: 'http://127.0.0.1:8090',
      getAccessToken: () => 'expired_jwt',
      onUnauthorized,
      fetchImpl: fetchMock as unknown as typeof fetch,
    })

    const err = await new Promise<unknown>((resolve) => {
      api.subscribeOfficeEvents({
        onEvent: () => {},
        onError: (e) => resolve(e),
      })
    })

    expect(err).toBeInstanceOf(DenvApiError)
    expect((err as DenvApiError).status).toBe(401)
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('static guard: zero ?token= SSE URLs and zero .catch(() => ({ items: [] })) error swallowing in src/', () => {
    const srcRoot = path.resolve(import.meta.dirname, '..')
    const files: string[] = []
    function walk(dir: string) {
      for (const entry of readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, entry.name)
        if (entry.isDirectory()) walk(full)
        else if (/\.(vue|ts)$/.test(entry.name) && !entry.name.endsWith('.test.ts')) {
          files.push(full)
        }
      }
    }
    walk(srcRoot)

    for (const file of files) {
      const content = readFileSync(file, 'utf8')
      expect(content, `${path.basename(file)} must not put token in query string`).not.toContain('?token=')
      expect(content, `${path.basename(file)} must not swallow errors into empty items`).not.toMatch(
        /\.catch\(\s*\(\s*\)\s*=>\s*\(\{\s*items:\s*\[\]/,
      )
    }
  })
})

describe('local SVG QR code generator', () => {
  it('encodes short and URL payloads into crisp deterministic QR matrices and SVG paths', () => {
    const m1 = encodeQrMatrix('482913')
    expect(m1.size).toBe(21) // Version 1
    // Top-left finder corners must be dark
    expect(m1.modules[0][0]).toBe(true)
    expect(m1.modules[0][6]).toBe(true)
    expect(m1.modules[6][0]).toBe(true)
    expect(m1.modules[3][3]).toBe(true)

    const m2 = encodeQrMatrix('https://denv.example.com/invite/tok_01JABCDE1234567890')
    expect(m2.size).toBeGreaterThanOrEqual(29)
    const svg = buildQrSvgPath(m2, 3)
    expect(svg.viewBoxSize).toBe(m2.size + 6)
    expect(svg.path.length).toBeGreaterThan(100)
  })
})

describe('selfhost-admin architectural & TinadecUI invariants', () => {
  const srcRoot = path.resolve(import.meta.dirname, '..')
  const appRoot = path.resolve(srcRoot, '..')

  it('installs vaporInteropPlugin in main.ts for Vue 3.6 TinadecUI primitives', () => {
    const mainTs = readFileSync(path.join(srcRoot, 'main.ts'), 'utf8')
    expect(mainTs).toContain('vaporInteropPlugin')
    expect(mainTs).toContain('app.use(vaporInteropPlugin)')
  })

  it('configures Vite base /admin/ and embeds into services/server/internal/adminui/dist', () => {
    const viteCfg = readFileSync(path.join(appRoot, 'vite.config.ts'), 'utf8')
    expect(viteCfg).toContain("base: '/admin/'")
    expect(viteCfg).toContain('../../services/server/internal/adminui/dist')
  })

  it('uses TinadecUI primitives exclusively with zero raw <input>/<select>/<textarea> prototype forms', () => {
    const vueFiles = [
      path.join(srcRoot, 'App.vue'),
      ...readdirSync(path.join(srcRoot, 'components'))
        .filter((f) => f.endsWith('.vue'))
        .map((f) => path.join(srcRoot, 'components', f)),
    ]
    expect(vueFiles.length).toBeGreaterThanOrEqual(12)

    for (const file of vueFiles) {
      const src = readFileSync(file, 'utf8')
      const template = src.match(/<template>([\s\S]*?)<\/template>/)?.[1] ?? ''
      expect(template, `${path.basename(file)} must not use raw <input>`).not.toMatch(/<input[\s>]/i)
      expect(template, `${path.basename(file)} must not use raw <select>`).not.toMatch(/<select[\s>]/i)
      expect(template, `${path.basename(file)} must not use raw <textarea>`).not.toMatch(/<textarea[\s>]/i)
    }
  })

  it('enforces Pure Monochrome Zinc (zero legacy Teal, zero iwb-admin, zero fake seed fallbacks) and opaque frosted modals', () => {
    const allFiles: string[] = []
    function walk(dir: string) {
      for (const entry of readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, entry.name)
        if (entry.isDirectory()) walk(full)
        else if (/\.(vue|ts|css)$/.test(entry.name) && !entry.name.endsWith('.test.ts')) {
          allFiles.push(full)
        }
      }
    }
    walk(srcRoot)

    for (const file of allFiles) {
      const text = readFileSync(file, 'utf8')
      expect(text, `${path.basename(file)} must not contain legacy Teal #1f6f68`).not.toMatch(/#1f6f68/i)
      expect(text, `${path.basename(file)} must not contain legacy Teal #2ec4b6`).not.toMatch(/#2ec4b6/i)
      expect(text, `${path.basename(file)} must not contain iwb-admin`).not.toMatch(/iwb-admin/i)
      expect(text, `${path.basename(file)} must not contain SEED_SPACES`).not.toContain('SEED_SPACES')
      expect(text, `${path.basename(file)} must not contain SEED_CONVERSATIONS`).not.toContain('SEED_CONVERSATIONS')
      expect(text, `${path.basename(file)} must not contain SEED_MESSAGES`).not.toContain('SEED_MESSAGES')
    }

    const consoleCss = readFileSync(path.join(srcRoot, 'styles/console.css'), 'utf8')
    expect(consoleCss).toContain('color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent)')
  })

  it('wires canonical denv-theme motion tokens and smooth console transitions', () => {
    const tokensCss = readFileSync(
      path.resolve(appRoot, '../../packages/denv-theme/src/tokens.css'),
      'utf8',
    )
    for (const token of [
      '--ease-spring-soft',
      '--ease-snappy',
      '--ease-exit',
      '--duration-tap',
      '--duration-pop',
      '--duration-panel',
      '--duration-route',
      'prefers-reduced-motion: reduce',
    ]) {
      expect(tokensCss).toContain(token)
    }

    const appVue = readFileSync(path.join(srcRoot, 'App.vue'), 'utf8')
    expect(appVue).toContain('<Transition name="console-view" mode="out-in">')
    expect(appVue).toContain('<Transition name="console-shell" mode="out-in">')
  })
})

describe('selfhost-admin resizable navigation island layout', () => {
  it('clamps navWidth within 190..360, preserves >= 480px main content, persists, and resets', async () => {
    const store = new Map<string, string>()
    const mockWin = {
      innerWidth: 1440,
      localStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
      },
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }
    const prevWin = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', { value: mockWin, configurable: true })

    try {
      resetAdminLayoutForTest()
      const layout = useAdminLayout()
      expect(layout.navWidth.value).toBe(ADMIN_NAV_DEFAULT_WIDTH)

      layout.setNavWidth(120)
      expect(layout.navWidth.value).toBe(ADMIN_NAV_MIN_WIDTH)
      layout.setNavWidth(500)
      expect(layout.navWidth.value).toBe(ADMIN_NAV_MAX_WIDTH)
      await nextTick()
      expect(JSON.parse(store.get(ADMIN_LAYOUT_STORAGE_KEY) ?? '{}')).toEqual({
        navWidth: ADMIN_NAV_MAX_WIDTH,
      })

      // Viewport shrinks to 870px -> max nav = 870 - 30 - 480 = 360; at 865px -> 355
      mockWin.innerWidth = 865
      handleAdminViewportResize()
      expect(layout.navWidth.value).toBeLessThanOrEqual(865 - ADMIN_SHELL_CHROME - ADMIN_MIN_MAIN_WIDTH)

      // Pure clamp check
      expect(clampAdminNavWidth(360, 865)).toBe(355)

      mockWin.innerWidth = 1440
      layout.resetNavWidth()
      await nextTick()
      expect(layout.navWidth.value).toBe(ADMIN_NAV_DEFAULT_WIDTH)
    } finally {
      if (prevWin === undefined) {
        delete (globalThis as { window?: unknown }).window
      } else {
        Object.defineProperty(globalThis, 'window', { value: prevWin, configurable: true })
      }
    }
  })
})
