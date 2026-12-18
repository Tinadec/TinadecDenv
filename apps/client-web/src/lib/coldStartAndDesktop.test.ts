import { readFileSync } from 'node:fs'
import path from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  activeChannelEntryId,
  joinedChannels,
} from './channelRegistry'
import {
  createAdapterForRuntime,
  resolveRuntimeMode,
  session,
} from './client'
import { ApiRequestError, getSetupStatus } from './realApi'
import {
  appGateState,
  bootError,
  bootstrapSession,
  pendingConnectServerUrl,
  pendingInviteCode,
  pendingInviteServerUrl,
} from './sessionBoot'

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

class DesktopTestWebSocket {
  static readonly OPEN = 1
  static instances: DesktopTestWebSocket[] = []
  readonly url: string
  readyState = 0
  onopen: (() => void) | null = null
  onclose: (() => void) | null = null
  onerror: (() => void) | null = null
  onmessage: ((message: MessageEvent) => void) | null = null
  readonly close = vi.fn(() => { this.readyState = 3 })
  readonly send = vi.fn()

  constructor(url: string) {
    this.url = url
    DesktopTestWebSocket.instances.push(this)
  }

  open(): void {
    this.readyState = DesktopTestWebSocket.OPEN
    this.onopen?.()
  }

  disconnect(): void {
    this.readyState = 3
    this.onclose?.()
  }
}

const mockWindow: Record<string, unknown> = {
  localStorage: storageMock,
  location: {
    origin: 'http://127.0.0.1:51999',
    protocol: 'http:',
    host: '127.0.0.1:51999',
    search: '',
    hash: '',
    href: 'http://127.0.0.1:51999/',
  },
}

Object.defineProperty(globalThis, 'localStorage', { value: storageMock, configurable: true })
Object.defineProperty(globalThis, 'window', { value: mockWindow, configurable: true, writable: true })

describe('#385 B1 Dual-Mode Cold Start, Strict JSON Contract & 3-State Desktop Runtime', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    memoryStorage.clear()
    delete mockWindow.denvDesktop
    joinedChannels.value = []
    activeChannelEntryId.value = ''
    pendingConnectServerUrl.value = ''
    pendingInviteCode.value = null
    pendingInviteServerUrl.value = ''
    bootError.value = null
    appGateState.value = 'booting'
    session.clear()
  })

  afterEach(() => {
    delete mockWindow.denvDesktop
    globalThis.fetch = originalFetch
  })

  it('realApi requestJson throws invalid_json_response on 200 HTML, empty body, or malformed JSON (never returns null)', async () => {
    // 1. 200 HTML (e.g. SPA fallback index.html)
    globalThis.fetch = vi.fn(async () =>
      new Response('<!doctype html><html><body>Denv</body></html>', {
        status: 200,
        headers: { 'Content-Type': 'text/html; charset=utf-8' },
      }),
    ) as typeof fetch
    await expect(getSetupStatus()).rejects.toMatchObject({
      name: 'ApiRequestError',
      code: 'invalid_json_response',
    })

    // 2. 200 empty body
    globalThis.fetch = vi.fn(async () =>
      new Response('', {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    ) as typeof fetch
    await expect(getSetupStatus()).rejects.toMatchObject({
      code: 'invalid_json_response',
    })

    // 3. 200 broken JSON
    globalThis.fetch = vi.fn(async () =>
      new Response('{not-json', {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    ) as typeof fetch
    try {
      await getSetupStatus()
      expect.unreachable('should throw ApiRequestError')
    } catch (err) {
      expect(err).toBeInstanceOf(ApiRequestError)
      expect((err as ApiRequestError).code).toBe('invalid_json_response')
    }
  })

  it('client.ts explicitly resolves 3 runtime modes and chooses pwa-wasm when desktop has no healthy daemon', () => {
    // 1. Plain browser -> web_hosted -> pwa-wasm
    expect(resolveRuntimeMode(null)).toBe('web_hosted')
    expect(createAdapterForRuntime(null).kind).toBe('pwa-wasm')

    // 2. Desktop with NO healthy daemon -> desktop_wasm -> pwa-wasm (NEVER broken daemon path!)
    const desktopNoDaemon = {
      isDesktopClient: true,
      daemonAvailable: false,
      daemonUrl: '',
      localToken: '',
      platform: 'win32',
    }
    expect(resolveRuntimeMode(desktopNoDaemon)).toBe('desktop_wasm')
    expect(createAdapterForRuntime(desktopNoDaemon).kind).toBe('pwa-wasm')

    // 3. Desktop with healthy daemon -> desktop_daemon -> desktop-daemon
    const desktopWithDaemon = {
      isDesktopClient: true,
      daemonAvailable: true,
      daemonUrl: 'http://127.0.0.1:48740',
      localToken: 'tok_daemon',
      platform: 'win32',
    }
    expect(resolveRuntimeMode(desktopWithDaemon)).toBe('desktop_daemon')
    expect(createAdapterForRuntime(desktopWithDaemon).kind).toBe('desktop-daemon')
  })

  it('desktop cold start with empty channelRegistry enters connect_server directly with ZERO fetch probes to location.origin', async () => {
    mockWindow.denvDesktop = {
      isDesktopClient: true,
      daemonAvailable: false,
      platform: 'win32',
    }
    const fetchSpy = vi.fn()
    globalThis.fetch = fetchSpy as unknown as typeof fetch

    const state = await bootstrapSession()
    expect(state).toBe('connect_server')
    expect(appGateState.value).toBe('connect_server')
    expect(fetchSpy).not.toHaveBeenCalled()
  })

  it('web-hosted boot receiving 200 HTML recovers cleanly to offline (never stuck in booting)', async () => {
    globalThis.fetch = vi.fn(async () =>
      new Response('<!doctype html><html><body>SPA</body></html>', {
        status: 200,
        headers: { 'Content-Type': 'text/html' },
      }),
    ) as typeof fetch

    const state = await bootstrapSession()
    expect(state).toBe('offline')
    expect(appGateState.value).toBe('offline')
    expect(bootError.value).toBeTruthy()
  })

  it('desktop boot with explicit pendingConnectServerUrl probes target server and enters setup/auth cleanly', async () => {
    mockWindow.denvDesktop = {
      isDesktopClient: true,
      daemonAvailable: false,
      platform: 'darwin',
    }
    pendingConnectServerUrl.value = 'http://127.0.0.1:8090'

    const seenUrls: string[] = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      seenUrls.push(String(input))
      return new Response(
        JSON.stringify({ initialized: false, host_mode: 'selfhost' }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }) as typeof fetch

    const state = await bootstrapSession()
    expect(state).toBe('setup')
    expect(seenUrls).toEqual(['http://127.0.0.1:8090/api/v1/setup/status'])
  })

  it('desktop startAdapter deduplicates reconnects and never retries a previous channel/user credential', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('WebSocket', DesktopTestWebSocket)
    DesktopTestWebSocket.instances = []
    const desktop = {
      isDesktopClient: true,
      daemonAvailable: true,
      daemonUrl: 'http://127.0.0.1:48740',
      officialUrl: 'https://hub.test',
      localToken: 'local-a',
    }
    mockWindow.denvDesktop = desktop
    const calls: Array<{ url: string; token: string | null }> = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), token: new Headers(init?.headers).get('Authorization') })
      return new Response('{}', { status: 200 })
    }) as typeof fetch
    // Runtime mode and the singleton adapter capture the preload bridge at module load.
    vi.resetModules()
    const client = await import('./client')
    try {
      client.session.saveAuth('session-a', 'refresh-a', 'usr_a')
      client.session.saveChannelTicket('chn_a', 'ticket-a', Date.now() + 60000)
      await Promise.all([client.startAdapter(), client.startAdapter()])
      expect(DesktopTestWebSocket.instances).toHaveLength(1)
      const old = DesktopTestWebSocket.instances[0]!
      expect(new URL(old.url).searchParams.get('token')).toBe('local-a')
      old.open()
      expect(client.adapterStatus.value).toBe('ready')
      old.disconnect()
      await client.startAdapter()
      vi.advanceTimersByTime(500)
      expect(DesktopTestWebSocket.instances).toHaveLength(2)
      const reconnecting = DesktopTestWebSocket.instances[1]!
      reconnecting.disconnect()

      desktop.localToken = 'local-b'
      client.session.saveAuth('session-b', 'refresh-b', 'usr_b')
      client.session.saveChannelTicket('chn_b', 'ticket-b', Date.now() + 60000)
      await client.startAdapter({ token: 'ticket-b' })
      expect(DesktopTestWebSocket.instances).toHaveLength(3)
      const current = DesktopTestWebSocket.instances[2]!
      expect(new URL(current.url).searchParams.get('token')).toBe('local-b')
      current.open()
      old.open()
      old.onerror?.()
      reconnecting.onclose?.()
      vi.advanceTimersByTime(60000)
      expect(DesktopTestWebSocket.instances).toHaveLength(3)
      expect(client.adapterStatus.value).toBe('ready')

      await client.adapter.rest.call('WorkViewsQuery', { body: {} })
      await client.adapter.rest.call('AuthMe')
      expect(calls).toEqual([
        { url: 'http://127.0.0.1:48740/api/v1/channels/chn_b/work/views/query', token: 'Bearer local-b' },
        { url: 'https://hub.test/api/v1/auth/me', token: 'Bearer session-b' },
      ])

      // The daemon token can be process-wide; a different user still invalidates old callbacks/retries.
      current.disconnect()
      client.session.saveAuth('session-c', 'refresh-c', 'usr_c')
      await client.startAdapter()
      expect(DesktopTestWebSocket.instances).toHaveLength(4)
      DesktopTestWebSocket.instances[3]!.open()
      vi.advanceTimersByTime(60000)
      expect(DesktopTestWebSocket.instances).toHaveLength(4)
      await client.stopAdapter()
      current.open()
      current.onerror?.()
      vi.advanceTimersByTime(60000)
      expect(DesktopTestWebSocket.instances).toHaveLength(4)
      expect(client.adapterStatus.value).toBe('idle')
      await client.startAdapter()
      expect(DesktopTestWebSocket.instances).toHaveLength(5)
    } finally {
      await client.stopAdapter()
      client.session.clear()
      vi.unstubAllGlobals()
      vi.useRealTimers()
      vi.resetModules()
    }
  })

  it('desktop startup without a local credential never substitutes a channel ticket or session token', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('WebSocket', DesktopTestWebSocket)
    DesktopTestWebSocket.instances = []
    mockWindow.denvDesktop = {
      isDesktopClient: true,
      daemonAvailable: true,
      daemonUrl: 'http://127.0.0.1:48740',
      officialUrl: 'https://hub.test',
    }
    // Runtime mode and the singleton adapter capture the preload bridge at module load.
    vi.resetModules()
    const client = await import('./client')
    try {
      client.session.saveAuth('session-secret', 'refresh-secret', 'usr_a')
      client.session.saveChannelTicket('chn_a', 'ticket-secret', Date.now() + 60000)
      await client.startAdapter({ token: 'explicit-ticket-secret' })
      expect(new URL(DesktopTestWebSocket.instances[0]!.url).searchParams.get('token')).toBe('')
      expect(client.channelBearer.value).toBe(false)
    } finally {
      await client.stopAdapter()
      client.session.clear()
      vi.unstubAllGlobals()
      vi.useRealTimers()
      vi.resetModules()
    }
  })

  it('a superseded client restart cannot resurrect an old user/channel after stop or a newer start', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('WebSocket', DesktopTestWebSocket)
    DesktopTestWebSocket.instances = []
    mockWindow.denvDesktop = {
      isDesktopClient: true,
      daemonAvailable: true,
      daemonUrl: 'http://127.0.0.1:48740',
      localToken: 'local-token',
    }
    // Runtime mode and the singleton adapter capture the preload bridge at module load.
    vi.resetModules()
    const client = await import('./client')
    try {
      client.session.saveAuth('session-a', 'refresh-a', 'usr_a')
      await client.startAdapter({ channelId: 'chn_a' })
      const superseded = client.startAdapter({ channelId: 'chn_b' })
      await client.stopAdapter()
      await superseded
      vi.advanceTimersByTime(60000)
      expect(DesktopTestWebSocket.instances).toHaveLength(1)
      expect(client.adapterStatus.value).toBe('idle')

      await client.startAdapter({ channelId: 'chn_a' })
      const startB = client.startAdapter({ channelId: 'chn_b' })
      client.session.saveAuth('session-c', 'refresh-c', 'usr_c')
      const startC = client.startAdapter({ channelId: 'chn_c' })
      await Promise.all([startB, startC])
      expect(DesktopTestWebSocket.instances).toHaveLength(3)
      const fetchSpy = vi.fn(async () => new Response('{}', { status: 200 }))
      globalThis.fetch = fetchSpy as typeof fetch
      await client.adapter.rest.call('WorkViewsQuery', { body: {} })
      expect(fetchSpy).toHaveBeenCalledWith(
        'http://127.0.0.1:48740/api/v1/channels/chn_c/work/views/query',
        expect.objectContaining({ method: 'GET' }),
      )
    } finally {
      await client.stopAdapter()
      client.session.clear()
      vi.unstubAllGlobals()
      vi.useRealTimers()
      vi.resetModules()
    }
  })

  it('AuthGateView and TopBar implement connect_server, code distinction, local quick-fill, and immersive desktop drag regions', () => {
    const componentsDir = path.resolve(import.meta.dirname, '../components')
    const authSrc = readFileSync(path.join(componentsDir, 'AuthGateView.vue'), 'utf8')
    const topBarSrc = readFileSync(path.join(componentsDir, 'TopBar.vue'), 'utf8')

    expect(authSrc).toContain('gate-connect-server')
    expect(authSrc).toContain('connect-server-input')
    expect(authSrc).toContain('connect-local-debug-btn')
    expect(authSrc).toContain('http://127.0.0.1:8090')
    expect(authSrc).toContain('TND-')
    expect(authSrc).toContain('-webkit-app-region: drag')
    expect(authSrc).toContain('-webkit-app-region: no-drag')

    expect(topBarSrc).toContain('-webkit-app-region: drag')
    expect(topBarSrc).toContain('-webkit-app-region: no-drag')
    expect(topBarSrc).toContain('is-desktop-mac')
    expect(topBarSrc).toContain('is-desktop-win')
  })
})
