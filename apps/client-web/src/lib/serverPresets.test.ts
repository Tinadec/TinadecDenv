import { readFileSync } from 'node:fs'
import path from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { activeChannelEntryId, joinedChannels } from './channelRegistry'
import { session } from './client'
import {
  DEFAULT_LOCAL_DEBUG_URL,
  DEFAULT_OFFICIAL_HUB_URL,
  PRESET_SERVER_STORAGE_KEY,
  buildCorsFixCommand,
  buildServerPresetEntries,
  clearSavedPresetServerUrl,
  detectHostingPlatform,
  hostingPlatformLabel,
  probeServerEndpoint,
  resolvePresetDefaultServerUrl,
  savePresetServerUrl,
} from './serverPresets'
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

const mockWindow: Record<string, unknown> = {
  localStorage: storageMock,
  location: {
    origin: 'https://my-denv.vercel.app',
    hostname: 'my-denv.vercel.app',
    protocol: 'https:',
    host: 'my-denv.vercel.app',
    search: '',
    hash: '',
    href: 'https://my-denv.vercel.app/',
  },
}

Object.defineProperty(globalThis, 'localStorage', { value: storageMock, configurable: true })
Object.defineProperty(globalThis, 'window', { value: mockWindow, configurable: true, writable: true })

describe('Static Hosting Presets & Guided First-Run Onboarding', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    memoryStorage.clear()
    delete mockWindow.denvDesktop
    delete mockWindow.__DENV_CONFIG__
    ;(mockWindow.location as Record<string, string>).search = ''
    ;(mockWindow.location as Record<string, string>).origin = 'https://my-denv.vercel.app'
    ;(mockWindow.location as Record<string, string>).hostname = 'my-denv.vercel.app'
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
    delete mockWindow.__DENV_CONFIG__
    globalThis.fetch = originalFetch
  })

  it('resolves preset default server URL in strict priority order: ?server= > localStorage > __DENV_CONFIG__ > empty', () => {
    expect(resolvePresetDefaultServerUrl()).toBe('')

    mockWindow.__DENV_CONFIG__ = { defaultServerUrl: 'https://runtime.example.com/' }
    expect(resolvePresetDefaultServerUrl()).toBe('https://runtime.example.com')

    savePresetServerUrl('https://saved.example.com/')
    expect(memoryStorage.get(PRESET_SERVER_STORAGE_KEY)).toBe('https://saved.example.com')
    expect(resolvePresetDefaultServerUrl()).toBe('https://saved.example.com')

    ;(mockWindow.location as Record<string, string>).search = '?server=https%3A%2F%2Fquery.example.com%2F'
    expect(resolvePresetDefaultServerUrl()).toBe('https://query.example.com')

    ;(mockWindow.location as Record<string, string>).search = ''
    clearSavedPresetServerUrl()
    expect(resolvePresetDefaultServerUrl()).toBe('https://runtime.example.com')
  })

  it('detects Vercel, Netlify, Tencent EdgeOne Pages, Cloudflare Pages, and Localhost', () => {
    expect(detectHostingPlatform('demo.vercel.app')).toBe('vercel')
    expect(hostingPlatformLabel('vercel')).toBe('Vercel')

    expect(detectHostingPlatform('demo.netlify.app')).toBe('netlify')
    expect(hostingPlatformLabel('netlify')).toBe('Netlify')

    expect(detectHostingPlatform('demo.edgeone.app')).toBe('edgeone')
    expect(detectHostingPlatform('demo.edgeone.cool')).toBe('edgeone')
    expect(hostingPlatformLabel('edgeone')).toBe('Tencent EdgeOne Pages')

    expect(detectHostingPlatform('demo.pages.dev')).toBe('cloudflare')
    expect(detectHostingPlatform('127.0.0.1')).toBe('local')
    expect(detectHostingPlatform('chat.company.org')).toBe('custom')
  })

  it('builds deduplicated preset entries including Official Cloud, Local Debug, and saved custom server', () => {
    const baseEntries = buildServerPresetEntries()
    expect(baseEntries.map((e) => e.id)).toEqual(['official', 'local'])
    expect(baseEntries[0]?.url).toBe(DEFAULT_OFFICIAL_HUB_URL)
    expect(baseEntries[1]?.url).toBe(DEFAULT_LOCAL_DEBUG_URL)

    savePresetServerUrl('https://team-denv.example.com')
    const withSaved = buildServerPresetEntries()
    expect(withSaved.map((e) => e.id)).toEqual(['saved', 'official', 'local'])
    expect(withSaved[0]?.url).toBe('https://team-denv.example.com')

    expect(buildCorsFixCommand('https://my-denv.vercel.app/')).toBe(
      'DENV_CORS_ORIGINS=https://my-denv.vercel.app',
    )
  })

  it('probeServerEndpoint classifies healthy JSON, 200 HTML SPA fallback, network/CORS errors, and invalid URLs', async () => {
    const badUrl = await probeServerEndpoint('not-a-valid-url')
    expect(badUrl.ok).toBe(false)
    expect(badUrl.errorKind).toBe('invalid_url')

    globalThis.fetch = vi.fn(async () =>
      new Response(
        JSON.stringify({
          initialized: true,
          workspace_name: 'Demo Hub',
          host_mode: 'selfhost',
          registration_policy: 'open',
          allow_local_auth: true,
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    ) as typeof fetch
    const okRes = await probeServerEndpoint('https://selfhost.example.com/')
    expect(okRes.ok).toBe(true)
    expect(okRes.normalizedUrl).toBe('https://selfhost.example.com')
    expect(okRes.status?.workspace_name).toBe('Demo Hub')

    globalThis.fetch = vi.fn(async () =>
      new Response('<!doctype html><html><body>Static SPA</body></html>', {
        status: 200,
        headers: { 'Content-Type': 'text/html' },
      }),
    ) as typeof fetch
    const htmlRes = await probeServerEndpoint('https://wrong-host.vercel.app')
    expect(htmlRes.ok).toBe(false)
    expect(htmlRes.errorKind).toBe('not_denv_backend')

    globalThis.fetch = vi.fn(async () => {
      throw new TypeError('Failed to fetch')
    }) as typeof fetch
    const corsRes = await probeServerEndpoint('https://blocked-cors.example.com')
    expect(corsRes.ok).toBe(false)
    expect(corsRes.errorKind).toBe('cors_or_network')
    expect(corsRes.corsHintOrigin).toBe('https://my-denv.vercel.app')
  })

  it('bootstrapSession auto-connects using browser-saved preset on static web hosts and preserves external error when offline', async () => {
    savePresetServerUrl('https://team-denv.example.com')
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === 'https://team-denv.example.com/api/v1/setup/status') {
        return new Response(
          JSON.stringify({
            initialized: false,
            workspace_name: 'Fresh Selfhost',
            host_mode: 'selfhost',
            registration_policy: 'open',
            allow_local_auth: true,
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response('<html>404</html>', { status: 404 })
    })
    globalThis.fetch = fetchMock as typeof fetch

    const gate = await bootstrapSession()
    expect(gate).toBe('setup')
    expect(pendingConnectServerUrl.value).toBe('https://team-denv.example.com')

    // Now simulate external backend unreachable while static origin returns 200 HTML
    pendingConnectServerUrl.value = ''
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.startsWith('https://team-denv.example.com')) {
        throw new TypeError('Backend connection refused')
      }
      return new Response('<!doctype html><html><body>Vercel SPA</body></html>', {
        status: 200,
        headers: { 'Content-Type': 'text/html' },
      })
    }) as typeof fetch

    const offlineGate = await bootstrapSession()
    expect(offlineGate).toBe('offline')
    expect(bootError.value).toContain('Backend connection refused')
  })

  it('AuthGateView exposes guided first-run onboarding controls and deployment manifests exist', () => {
    const authGateSrc = readFileSync(
      path.resolve(import.meta.dirname, '../components/AuthGateView.vue'),
      'utf8',
    )
    for (const testId of [
      'offline-platform-badge',
      'offline-preset-list',
      'offline-server-input',
      'offline-probe-btn',
      'offline-connect-btn',
      'offline-deploy-hints-toggle',
      'copy-cors-env-btn',
      'copy-vite-env-btn',
      'connect-official-preset-btn',
      'connect-probe-btn',
    ]) {
      expect(authGateSrc, `Missing data-testid="${testId}"`).toContain(testId)
    }

    const repoRoot = path.resolve(import.meta.dirname, '../../../..')
    expect(readFileSync(path.join(repoRoot, 'vercel.json'), 'utf8')).toContain('bun run build:web')
    expect(readFileSync(path.join(repoRoot, 'netlify.toml'), 'utf8')).toContain('services/server/internal/webui/dist')
    expect(readFileSync(path.join(repoRoot, 'edgeone.json'), 'utf8')).toContain('services/server/internal/webui/dist')
  })
})
