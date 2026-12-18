import { readFileSync } from 'node:fs'
import path from 'node:path'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import ServerVersionCard from '@/components/ServerVersionCard.vue'
import {
  dismissServerUpdate,
  formatVersionTag,
  resetServerUpdateState,
  resolveLocalServerVersion,
  resolveSafeReleaseNotesUrl,
  resolveSeverityLabel,
  setServerUpdateState,
  useServerUpdateState,
} from '@/lib/serverUpdateState'
import { useAdminSessionStore } from '@/stores/adminSession'

async function renderServerVersionCard(
  health: {
    status: string
    service: string
    mode: 'selfhost' | 'official_cloud'
    time: number
    server_version?: string
    protocol_version?: string | number
  } | null,
  props: { showLocalVersionLine?: boolean } = {},
): Promise<string> {
  const pinia = createPinia()
  setActivePinia(pinia)
  const store = useAdminSessionStore()
  store.health = health

  const app = createSSRApp({
    render: () => h(ServerVersionCard, props),
  })
  app.use(pinia)
  return renderToString(app)
}

describe('selfhost-admin reserved server update state (zero outbound checks)', () => {
  beforeEach(() => {
    resetServerUpdateState()
  })

  afterEach(() => {
    resetServerUpdateState()
    vi.restoreAllMocks()
  })

  it('defaults updateState to null and performs zero outbound network requests', () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch')
    const state = useServerUpdateState()

    expect(state.updateState.value).toBeNull()
    expect(state.visibleUpdate.value).toBeNull()
    expect(state.hasUpdate.value).toBe(false)
    expect(fetchSpy).not.toHaveBeenCalled()
  })

  it('parses local /api/v1/health server_version and protocol_version cleanly', () => {
    expect(formatVersionTag('0.1.0-dev')).toBe('v0.1.0-dev')
    expect(formatVersionTag('v1.2.3')).toBe('v1.2.3')
    expect(formatVersionTag('')).toBeNull()

    const info = resolveLocalServerVersion({
      service: 'denv-selfhost',
      server_version: '0.1.0-dev',
      protocol_version: '1',
    })
    expect(info).toEqual({
      service: 'denv-selfhost',
      serverVersion: 'v0.1.0-dev',
      protocolVersion: 'v1',
    })

    expect(resolveSeverityLabel('normal')).toBe('新版本可用')
    expect(resolveSeverityLabel('recommended')).toBe('建议尽早更新')
    expect(resolveSeverityLabel('protocol_incompatible')).toBe('协议版本需升级')
  })

  it('hides update UI completely when updateState is null (0 fake banners/placeholders)', async () => {
    // 1. Without health.server_version -> renders nothing at all
    const emptyHtml = await renderServerVersionCard({
      status: 'ok',
      service: 'denv-selfhost',
      mode: 'selfhost',
      time: 1700000000000,
    })
    expect(emptyHtml).not.toContain('server-update-card')
    expect(emptyHtml).not.toContain('server-version-quiet-line')
    expect(emptyHtml).not.toContain('服务端版本更新提醒')

    // 2. With local /api/v1/health version -> renders ONLY ultra-restrained single-line version
    const quietHtml = await renderServerVersionCard({
      status: 'ok',
      service: 'denv-selfhost',
      mode: 'selfhost',
      time: 1700000000000,
      server_version: '0.1.0-dev',
      protocol_version: '1',
    })
    expect(quietHtml).not.toContain('server-update-card')
    expect(quietHtml).toContain('server-version-quiet-line')
    expect(quietHtml).toContain('denv-selfhost v0.1.0-dev')
    expect(quietHtml).toContain('protocol v1')

    // 3. With showLocalVersionLine: false -> renders zero visible elements
    const hiddenHtml = await renderServerVersionCard(
      {
        status: 'ok',
        service: 'denv-selfhost',
        mode: 'selfhost',
        time: 1700000000000,
        server_version: '0.1.0-dev',
        protocol_version: '1',
      },
      { showLocalVersionLine: false },
    )
    expect(hiddenHtml).not.toContain('server-update-card')
    expect(hiddenHtml).not.toContain('server-version-quiet-line')
  })

  it('renders current -> target version, highlights, and copyable upgrade command when populated, and hides on dismiss', async () => {
    setServerUpdateState({
      targetVersion: '0.2.0',
      severity: 'recommended',
      publishedAt: '2026-12-07',
      summary: '新增自托管成员准入审批与 Office 节点桥接安全加固。',
      highlights: ['增强 Office 节点配对码熵值与速率限制', '修复多空间会话归属隔离'],
      upgradeCommand: 'docker compose pull denv-selfhost && docker compose up -d',
      releaseNotesUrl: 'https://releases.tinadec.dev/denv/v0.2.0',
    })

    const html = await renderServerVersionCard({
      status: 'ok',
      service: 'denv-selfhost',
      mode: 'selfhost',
      time: 1700000000000,
      server_version: '0.1.0-dev',
      protocol_version: '1',
    })

    expect(html).toContain('server-update-card')
    expect(html).toContain('v0.1.0-dev')
    expect(html).toContain('v0.2.0')
    expect(html).toContain('建议尽早更新')
    expect(html).toContain('增强 Office 节点配对码熵值与速率限制')
    expect(html).toContain('docker compose pull denv-selfhost &amp;&amp; docker compose up -d')
    expect(html).toContain('server-update-copy-cmd-btn')
    expect(html).toContain('https://releases.tinadec.dev/denv/v0.2.0')

    // Dismissing hides the card cleanly for this targetVersion
    dismissServerUpdate()
    const dismissedHtml = await renderServerVersionCard({
      status: 'ok',
      service: 'denv-selfhost',
      mode: 'selfhost',
      time: 1700000000000,
      server_version: '0.1.0-dev',
      protocol_version: '1',
    })
    expect(dismissedHtml).not.toContain('server-update-card')
    expect(dismissedHtml).toContain('server-version-quiet-line')

    // A newer version re-surfaces the reserved update slot
    setServerUpdateState({
      targetVersion: '0.3.0',
      severity: 'protocol_incompatible',
      upgradeCommand: 'denv-selfhost upgrade --target v0.3.0',
    })
    const newerHtml = await renderServerVersionCard({
      status: 'ok',
      service: 'denv-selfhost',
      mode: 'selfhost',
      time: 1700000000000,
      server_version: '0.1.0-dev',
      protocol_version: '1',
    })
    expect(newerHtml).toContain('server-update-card')
    expect(newerHtml).toContain('协议版本需升级')
    expect(newerHtml).toContain('v0.3.0')
  })

  it('R4 P2-2: strictly allows only http/https releaseNotesUrl and blocks javascript:/data:/file: links', async () => {
    expect(resolveSafeReleaseNotesUrl('https://releases.tinadec.dev/v0.2.0')).toBe(
      'https://releases.tinadec.dev/v0.2.0',
    )
    expect(resolveSafeReleaseNotesUrl('http://intranet.local/releases/v0.2.0')).toBe(
      'http://intranet.local/releases/v0.2.0',
    )
    expect(resolveSafeReleaseNotesUrl('javascript:alert(1)')).toBeNull()
    expect(resolveSafeReleaseNotesUrl('  JAVASCRIPT:alert(document.cookie)  ')).toBeNull()
    expect(resolveSafeReleaseNotesUrl('data:text/html,<script>alert(1)</script>')).toBeNull()
    expect(resolveSafeReleaseNotesUrl('file:///etc/passwd')).toBeNull()
    expect(resolveSafeReleaseNotesUrl('not-a-valid-url')).toBeNull()

    for (const badUrl of [
      'javascript:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      'vbscript:msgbox(1)',
    ]) {
      setServerUpdateState({
        targetVersion: '0.2.1',
        summary: 'Security test',
        releaseNotesUrl: badUrl,
      })
      const html = await renderServerVersionCard({
        status: 'ok',
        service: 'denv-selfhost',
        mode: 'selfhost',
        time: 1700000000000,
        server_version: '0.1.0-dev',
        protocol_version: 1,
      })
      expect(html).toContain('server-update-card')
      expect(html).not.toContain('server-update-notes-link')
      expect(html).not.toContain('javascript:')
      expect(html).not.toContain('data:text/html')
      expect(html).not.toContain('vbscript:')
    }
  })

  it('static guard: serverUpdateState.ts and ServerVersionCard.vue contain zero outbound network calls', () => {
    const srcRoot = path.resolve(import.meta.dirname, '..')
    for (const rel of ['lib/serverUpdateState.ts', 'components/ServerVersionCard.vue']) {
      const content = readFileSync(path.join(srcRoot, rel), 'utf8')
      expect(content, `${rel} must not call fetch()`).not.toMatch(/\bfetch\s*\(/)
      expect(content, `${rel} must not use XMLHttpRequest`).not.toContain('XMLHttpRequest')
      expect(content, `${rel} must not use EventSource`).not.toContain('EventSource')
    }
  })
})
