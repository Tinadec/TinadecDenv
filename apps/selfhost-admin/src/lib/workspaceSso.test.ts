import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import AdminLoginGate from '@/components/AdminLoginGate.vue'
import {
  SHARED_ACCESS_TOKEN_KEY,
  SHARED_REFRESH_TOKEN_KEY,
  SHARED_REGISTRY_KEY,
  SHARED_USER_ID_KEY,
  readSameOriginWorkspaceTokens,
} from '@/lib/workspaceSso'
import { useAdminSessionStore } from '@/stores/adminSession'

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function createMemoryStorage(): Storage {
  const map = new Map<string, string>()
  return {
    get length() {
      return map.size
    },
    clear: () => map.clear(),
    getItem: (k: string) => map.get(k) ?? null,
    key: (idx: number) => Array.from(map.keys())[idx] ?? null,
    removeItem: (k: string) => {
      map.delete(k)
    },
    setItem: (k: string, v: string) => {
      map.set(k, v)
    },
  }
}

const SAMPLE_POLICY = {
  channel_id: 'chn_01',
  state: 'active',
  source: 'free_default',
  plan_tier: 'free',
  singleton_lock: true,
  max_members: 10,
  max_worker_devices: 3,
  current_members: 2,
  current_workers: 0,
  relay_enabled: false,
  allow_local_auth: true,
}

describe('selfhost-admin same-origin seamless workspace SSO', () => {
  const prevWindow = (globalThis as { window?: unknown }).window
  const prevFetch = globalThis.fetch

  let localStorageMock: Storage
  let sessionStorageMock: Storage

  beforeEach(() => {
    localStorageMock = createMemoryStorage()
    sessionStorageMock = createMemoryStorage()
    Object.defineProperty(globalThis, 'window', {
      configurable: true,
      value: {
        location: {
          origin: 'http://127.0.0.1:8090',
          pathname: '/admin/members',
        },
        history: {
          replaceState: vi.fn(),
        },
        localStorage: localStorageMock,
        sessionStorage: sessionStorageMock,
      },
    })
  })

  afterEach(() => {
    globalThis.fetch = prevFetch
    if (prevWindow === undefined) {
      delete (globalThis as { window?: unknown }).window
    } else {
      Object.defineProperty(globalThis, 'window', {
        configurable: true,
        value: prevWindow,
      })
    }
    vi.restoreAllMocks()
  })

  it('reuses same-origin localStorage workspace token directly as shared_workspace without AdminLoginGate or duplicate login', async () => {
    localStorageMock.setItem(SHARED_ACCESS_TOKEN_KEY, 'ws_tok_owner')
    localStorageMock.setItem(SHARED_REFRESH_TOKEN_KEY, 'ws_ref_owner')

    const calls: Array<{ url: string; method: string; auth: string | null }> = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const auth = new Headers(init?.headers).get('Authorization')
      calls.push({ url, method, auth })

      if (url.endsWith('/api/v1/health')) {
        return jsonResp({
          status: 'ok',
          service: 'denv-selfhost',
          mode: 'selfhost',
          time: 1700000000000,
          server_version: '0.1.0-dev',
          protocol_version: 1,
        })
      }
      if (url.endsWith('/api/v1/setup/status')) {
        return jsonResp({
          initialized: true,
          host_mode: 'selfhost',
          channel_id: 'chn_01',
          instance_pubkey_hex: 'pub_01',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.endsWith('/api/v1/auth/me')) {
        return jsonResp({
          user: { id: 'usr_alice', handle: 'alice', display_name: 'Alice Owner' },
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
          user_id: 'usr_alice',
          handle: 'alice',
          display_name: 'Alice Owner',
          base_role: 'owner',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.includes('/api/v1/admin/admissions')) {
        return jsonResp({ items: [] })
      }
      return jsonResp({})
    }) as unknown as typeof fetch

    setActivePinia(createPinia())
    const store = useAdminSessionStore()
    await store.bootstrap()

    expect(store.isAuthenticated).toBe(true)
    expect(store.sessionSource).toBe('shared_workspace')
    expect(store.session?.handle).toBe('alice')
    expect(store.nonAdminWorkspaceUser).toBeNull()
    expect(sessionStorageMock.getItem('denv.admin.access_token')).toBeNull()
    expect(calls.some((c) => c.url.includes('/api/v1/auth/login'))).toBe(false)
    expect(calls.find((c) => c.url.endsWith('/api/v1/auth/me'))?.auth).toBe('Bearer ws_tok_owner')
  })

  it('ignores cross-origin registry entries and reads same-origin baseUrl="" entry when denv_access_token is absent', () => {
    localStorageMock.setItem(
      SHARED_REGISTRY_KEY,
      JSON.stringify([
        {
          id: 'selfhost::http://remote.example:8090',
          baseUrl: 'http://remote.example:8090',
          accessToken: 'remote_tok',
          refreshToken: 'remote_ref',
          handle: 'remote_admin',
        },
        {
          id: 'selfhost::',
          baseUrl: '',
          accessToken: 'same_origin_tok',
          refreshToken: 'same_origin_ref',
          handle: 'alice',
          displayName: 'Alice',
        },
      ]),
    )

    const tokens = readSameOriginWorkspaceTokens()
    expect(tokens.accessToken).toBe('same_origin_tok')
    expect(tokens.refreshToken).toBe('same_origin_ref')
    expect(tokens.handle).toBe('alice')
  })

  it('refreshes expired 401 workspace token once, writes refreshed tokens back to localStorage & registry, and enters console', async () => {
    localStorageMock.setItem(SHARED_ACCESS_TOKEN_KEY, 'expired_tok')
    localStorageMock.setItem(SHARED_REFRESH_TOKEN_KEY, 'valid_ref_1')
    localStorageMock.setItem(
      SHARED_REGISTRY_KEY,
      JSON.stringify([
        {
          id: 'selfhost::http://remote.example:8090',
          baseUrl: 'http://remote.example:8090',
          accessToken: 'keep_remote',
          refreshToken: 'keep_remote_ref',
        },
        {
          id: 'selfhost::',
          baseUrl: '',
          accessToken: 'expired_tok',
          refreshToken: 'valid_ref_1',
          handle: 'alice',
        },
      ]),
    )

    let refreshCalls = 0
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const auth = new Headers(init?.headers).get('Authorization')

      if (url.endsWith('/api/v1/health')) {
        return jsonResp({ status: 'ok', service: 'denv-selfhost', mode: 'selfhost', time: 1 })
      }
      if (url.endsWith('/api/v1/setup/status')) {
        return jsonResp({
          initialized: true,
          host_mode: 'selfhost',
          channel_id: 'chn_01',
          instance_pubkey_hex: 'pub_01',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.endsWith('/api/v1/auth/refresh')) {
        refreshCalls++
        const body = JSON.parse(String(init?.body ?? '{}')) as { refresh_token?: string }
        expect(body.refresh_token).toBe('valid_ref_1')
        return jsonResp({
          access_token: 'fresh_tok_2',
          refresh_token: 'fresh_ref_2',
          expires_in: 3600,
          user: { id: 'usr_alice', handle: 'alice', display_name: 'Alice' },
        })
      }
      if (url.endsWith('/api/v1/auth/me')) {
        if (auth === 'Bearer expired_tok') {
          return jsonResp({ code: 'unauthorized', message: 'token expired' }, 401)
        }
        if (auth === 'Bearer fresh_tok_2') {
          return jsonResp({
            user: { id: 'usr_alice', handle: 'alice', display_name: 'Alice' },
            channel_id: 'chn_01',
            base_role: 'admin',
            role_tag_ids: [],
            status: 'active',
          })
        }
      }
      if (url.endsWith('/api/v1/admin/session') && auth === 'Bearer fresh_tok_2') {
        return jsonResp({
          authenticated: true,
          service: 'denv-selfhost',
          mode: 'selfhost',
          channel_id: 'chn_01',
          user_id: 'usr_alice',
          handle: 'alice',
          display_name: 'Alice',
          base_role: 'admin',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.includes('/api/v1/admin/admissions')) {
        return jsonResp({ items: [] })
      }
      return jsonResp({ code: 'unexpected' }, 500)
    }) as unknown as typeof fetch

    setActivePinia(createPinia())
    const store = useAdminSessionStore()
    await store.bootstrap()

    expect(refreshCalls).toBe(1)
    expect(store.isAuthenticated).toBe(true)
    expect(store.sessionSource).toBe('shared_workspace')
    expect(localStorageMock.getItem(SHARED_ACCESS_TOKEN_KEY)).toBe('fresh_tok_2')
    expect(localStorageMock.getItem(SHARED_REFRESH_TOKEN_KEY)).toBe('fresh_ref_2')

    const updatedRegistry = JSON.parse(localStorageMock.getItem(SHARED_REGISTRY_KEY) ?? '[]') as Array<{
      baseUrl: string
      accessToken: string
      refreshToken: string
    }>
    expect(updatedRegistry[0].accessToken).toBe('keep_remote')
    expect(updatedRegistry[1].accessToken).toBe('fresh_tok_2')
    expect(updatedRegistry[1].refreshToken).toBe('fresh_ref_2')
  })

  it('does not apply an old workspace refresh after local workspace tokens switch', async () => {
    localStorageMock.setItem(SHARED_ACCESS_TOKEN_KEY, 'expired_workspace_a')
    localStorageMock.setItem(SHARED_REFRESH_TOKEN_KEY, 'refresh_workspace_a')

    let releaseRefresh!: (response: Response) => void
    let markRefreshStarted!: () => void
    const refreshStarted = new Promise<void>((resolve) => {
      markRefreshStarted = resolve
    })
    const refreshPending = new Promise<Response>((resolve) => {
      releaseRefresh = resolve
    })

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const auth = new Headers(init?.headers).get('Authorization')
      if (url.endsWith('/api/v1/health')) {
        return jsonResp({ status: 'ok', service: 'denv-selfhost', mode: 'selfhost', time: 1 })
      }
      if (url.endsWith('/api/v1/setup/status')) {
        return jsonResp({
          initialized: true,
          host_mode: 'selfhost',
          channel_id: 'chn_01',
          instance_pubkey_hex: 'pub_01',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.endsWith('/api/v1/auth/me') && auth === 'Bearer expired_workspace_a') {
        return jsonResp({ code: 'expired', message: 'expired' }, 401)
      }
      if (url.endsWith('/api/v1/auth/refresh')) {
        markRefreshStarted()
        return refreshPending
      }
      return jsonResp({ code: 'unexpected' }, 500)
    }) as unknown as typeof fetch

    setActivePinia(createPinia())
    const store = useAdminSessionStore()
    const bootstrap = store.bootstrap()
    await refreshStarted

    localStorageMock.setItem(SHARED_ACCESS_TOKEN_KEY, 'workspace_b_access')
    localStorageMock.setItem(SHARED_REFRESH_TOKEN_KEY, 'workspace_b_refresh')
    releaseRefresh(
      jsonResp({
        access_token: 'stale_workspace_a_access',
        refresh_token: 'stale_workspace_a_refresh',
        expires_in: 3600,
        user: { id: 'usr_a', handle: 'a', display_name: 'A' },
      }),
    )
    await bootstrap

    expect(store.sessionSource).toBeNull()
    expect(localStorageMock.getItem(SHARED_ACCESS_TOKEN_KEY)).toBe('workspace_b_access')
    expect(localStorageMock.getItem(SHARED_REFRESH_TOKEN_KEY)).toBe('workspace_b_refresh')
  })

  it('shows clear non-admin notice with @handle on 403 member account without wiping workspace localStorage', async () => {
    localStorageMock.setItem(SHARED_ACCESS_TOKEN_KEY, 'ws_tok_bob')
    localStorageMock.setItem(SHARED_REFRESH_TOKEN_KEY, 'ws_ref_bob')

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/api/v1/health')) {
        return jsonResp({ status: 'ok', service: 'denv-selfhost', mode: 'selfhost', time: 1 })
      }
      if (url.endsWith('/api/v1/setup/status')) {
        return jsonResp({
          initialized: true,
          host_mode: 'selfhost',
          channel_id: 'chn_01',
          instance_pubkey_hex: 'pub_01',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.endsWith('/api/v1/auth/me')) {
        return jsonResp({
          user: { id: 'usr_bob', handle: 'bob', display_name: 'Bob Member' },
          channel_id: 'chn_01',
          base_role: 'member',
          role_tag_ids: [],
          status: 'active',
        })
      }
      return jsonResp({ code: 'forbidden' }, 403)
    }) as unknown as typeof fetch

    const pinia = createPinia()
    setActivePinia(pinia)
    const store = useAdminSessionStore()
    await store.bootstrap()

    expect(store.isAuthenticated).toBe(false)
    expect(store.nonAdminWorkspaceUser).toEqual({
      handle: 'bob',
      displayName: 'Bob Member',
      baseRole: 'member',
    })
    expect(store.authError).toBe('当前登录账号 (@bob) 不是 Owner/Admin，无权访问管理后台')
    // Workspace tokens preserved so Bob can click "返回工作区 /" without being logged out
    expect(localStorageMock.getItem(SHARED_ACCESS_TOKEN_KEY)).toBe('ws_tok_bob')

    const app = createSSRApp({ render: () => h(AdminLoginGate) })
    app.use(pinia)
    const html = await renderToString(app)
    expect(html).toContain('admin-non-admin-notice')
    expect(html).toContain('当前登录账号 (@bob) 不是 Owner/Admin，无权访问管理后台')
    expect(html).toContain('切换管理员账号登录')
  })

  it('calls POST /api/v1/auth/logout and clears shared localStorage tokens on signOut when sessionSource is shared_workspace', async () => {
    localStorageMock.setItem(SHARED_ACCESS_TOKEN_KEY, 'ws_tok_owner')
    localStorageMock.setItem(SHARED_REFRESH_TOKEN_KEY, 'ws_ref_owner')
    localStorageMock.setItem(SHARED_USER_ID_KEY, 'usr_alice')
    localStorageMock.setItem(
      SHARED_REGISTRY_KEY,
      JSON.stringify([
        {
          id: 'selfhost::http://remote.example:8090',
          baseUrl: 'http://remote.example:8090',
          accessToken: 'keep_remote',
          refreshToken: 'keep_remote_ref',
        },
        {
          id: 'selfhost::',
          baseUrl: '',
          accessToken: 'ws_tok_owner',
          refreshToken: 'ws_ref_owner',
        },
      ]),
    )

    let logoutCalledWith: { auth: string | null; body: unknown } | null = null
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/v1/health')) {
        return jsonResp({ status: 'ok', service: 'denv-selfhost', mode: 'selfhost', time: 1 })
      }
      if (url.endsWith('/api/v1/setup/status')) {
        return jsonResp({
          initialized: true,
          host_mode: 'selfhost',
          channel_id: 'chn_01',
          instance_pubkey_hex: 'pub_01',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.endsWith('/api/v1/auth/me')) {
        return jsonResp({
          user: { id: 'usr_alice', handle: 'alice', display_name: 'Alice' },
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
          user_id: 'usr_alice',
          handle: 'alice',
          display_name: 'Alice',
          base_role: 'owner',
          policy: SAMPLE_POLICY,
        })
      }
      if (url.endsWith('/api/v1/auth/logout')) {
        logoutCalledWith = {
          auth: new Headers(init?.headers).get('Authorization'),
          body: JSON.parse(String(init?.body ?? '{}')),
        }
        return jsonResp({ revoked: true })
      }
      return jsonResp({ items: [] })
    }) as unknown as typeof fetch

    setActivePinia(createPinia())
    const store = useAdminSessionStore()
    await store.bootstrap()
    expect(store.sessionSource).toBe('shared_workspace')

    await store.signOut()

    expect(logoutCalledWith).toEqual({
      auth: 'Bearer ws_tok_owner',
      body: { refresh_token: 'ws_ref_owner' },
    })
    expect(store.isAuthenticated).toBe(false)
    expect(store.sessionSource).toBeNull()
    expect(localStorageMock.getItem(SHARED_ACCESS_TOKEN_KEY)).toBeNull()
    expect(localStorageMock.getItem(SHARED_REFRESH_TOKEN_KEY)).toBeNull()
    expect(localStorageMock.getItem(SHARED_USER_ID_KEY)).toBeNull()

    const regAfter = JSON.parse(localStorageMock.getItem(SHARED_REGISTRY_KEY) ?? '[]') as Array<{
      baseUrl: string
      accessToken: string
      refreshToken: string
    }>
    expect(regAfter[0].accessToken).toBe('keep_remote')
    expect(regAfter[1].accessToken).toBe('')
    expect(regAfter[1].refreshToken).toBe('')
  })
})
