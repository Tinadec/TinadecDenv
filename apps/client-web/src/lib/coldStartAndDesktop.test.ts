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

  it('client.ts resolves runtime modes and always uses the pure TS web-worker adapter', () => {
    expect(resolveRuntimeMode(null)).toBe('web_hosted')
    expect(createAdapterForRuntime(null).kind).toBe('web-worker')

    const desktopShell = {
      isDesktopClient: true,
      platform: 'win32',
    }
    expect(resolveRuntimeMode(desktopShell)).toBe('desktop_shell')
    expect(createAdapterForRuntime(desktopShell).kind).toBe('web-worker')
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

  it('startAdapter deduplicates concurrent starts and supersedes stale restarts cleanly', async () => {
    const created: Array<{ messages: unknown[]; terminated: boolean; onmessage: ((e: MessageEvent) => void) | null; onerror: ((e: ErrorEvent) => void) | null; postMessage: (d: unknown) => void; terminate: () => void }> = []
    class FakeWorker {
      messages: unknown[] = []
      terminated = false
      onmessage: ((e: MessageEvent) => void) | null = null
      onerror: ((e: ErrorEvent) => void) | null = null
      constructor() { created.push(this) }
      postMessage(d: unknown) { this.messages.push(d) }
      terminate() { this.terminated = true }
    }
    vi.stubGlobal('Worker', FakeWorker)
    vi.resetModules()
    const client = await import('./client')
    try {
      client.session.saveAuth('session-a', 'refresh-a', 'usr_a')
      await Promise.all([client.startAdapter({ channelId: 'chn_a' }), client.startAdapter({ channelId: 'chn_a' })])
      expect(created).toHaveLength(1)
      await client.startAdapter({ channelId: 'chn_b', token: 'tok_b' })
      expect(created[0]!.terminated).toBe(true)
      expect(created).toHaveLength(2)
      const superseded = client.startAdapter({ channelId: 'chn_c', token: 'tok_c' })
      await client.stopAdapter()
      await superseded
      expect(client.adapterStatus.value).toBe('idle')
      expect(created.every((w) => w.terminated)).toBe(true)
    } finally {
      await client.stopAdapter()
      client.session.clear()
      vi.unstubAllGlobals()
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
