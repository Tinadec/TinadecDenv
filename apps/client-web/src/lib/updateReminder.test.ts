import { readFileSync } from 'node:fs'
import path from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { currentBaseRole } from './sessionBoot'
import {
  clientUpdate,
  hasClientUpdateBadge,
  resetUpdateReminders,
  sanitizeAdminHref,
  sanitizeHttpUrl,
  serverUpdate,
  setClientUpdateReminder,
  setServerUpdateReminder,
  showTopBarIncompatibleHint,
  showTopBarServerAdminBadge,
  showUpdateReminderIsland,
  snoozeClientUpdate,
  snoozeServerUpdate,
  unsnoozeServerUpdate,
  visibleClientUpdateCard,
  visibleServerUpdateCard,
} from './updateReminder'
import {
  getOfficeHostBridge,
  isRunningInOfficeHost,
  LOCAL_OFFICE_GATEWAY_URL,
  oneClickBindLocalOffice,
  resolveLocalOfficeGatewayUrl,
  type TinadecOfficeHostBridge,
} from './officeBridge'
import { session } from './client'

describe('#331 Reserved Client + Server Update Reminder UI Slots (zero network checks)', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    resetUpdateReminders()
    currentBaseRole.value = 'member'
  })

  afterEach(() => {
    resetUpdateReminders()
    currentBaseRole.value = 'member'
    globalThis.fetch = originalFetch
  })

  it('defaults to null with ZERO visible update UI and ZERO outbound network requests', () => {
    const fetchSpy = vi.fn()
    globalThis.fetch = fetchSpy as unknown as typeof fetch

    expect(clientUpdate.value).toBeNull()
    expect(serverUpdate.value).toBeNull()
    expect(hasClientUpdateBadge.value).toBe(false)
    expect(showTopBarServerAdminBadge.value).toBe(false)
    expect(showTopBarIncompatibleHint.value).toBe(false)
    expect(visibleClientUpdateCard.value).toBeNull()
    expect(visibleServerUpdateCard.value).toBeNull()
    expect(showUpdateReminderIsland.value).toBe(false)
    expect(fetchSpy).not.toHaveBeenCalled()
  })

  it('client update lights up Slot 1 settings dot + Slot 3 floating island and supports snooze', () => {
    setClientUpdateReminder({
      version: '0.2.0',
      currentVersion: '0.1.0',
      highlights: ['Faster multi-server switching', 'Improved dropdown scrolling'],
      releaseNotesUrl: 'https://tinadec.example/releases/v0.2.0',
    })

    expect(hasClientUpdateBadge.value).toBe(true)
    expect(visibleClientUpdateCard.value?.version).toBe('0.2.0')
    expect(showUpdateReminderIsland.value).toBe(true)

    snoozeClientUpdate()
    expect(visibleClientUpdateCard.value).toBeNull()
    expect(showUpdateReminderIsland.value).toBe(false)
    // Settings gear badge dot remains subtly lit while update is available
    expect(hasClientUpdateBadge.value).toBe(true)
  })

  it('routine server update shows ONLY for channel admins/owners (zero interruption for regular members)', () => {
    currentBaseRole.value = 'member'
    setServerUpdateReminder({
      channelEntryId: 'selfhost::alpha',
      channelName: 'Alpha Studio',
      version: '0.3.0',
      severity: 'recommended',
      highlights: ['Performance improvements'],
    })

    // Regular member: ZERO interruption
    expect(showTopBarServerAdminBadge.value).toBe(false)
    expect(showTopBarIncompatibleHint.value).toBe(false)
    expect(visibleServerUpdateCard.value).toBeNull()
    expect(showUpdateReminderIsland.value).toBe(false)

    // Channel admin: sees both top-bar badge and floating island card
    currentBaseRole.value = 'admin'
    expect(showTopBarServerAdminBadge.value).toBe(true)
    expect(showTopBarIncompatibleHint.value).toBe(false)
    expect(visibleServerUpdateCard.value?.version).toBe('0.3.0')
    expect(showUpdateReminderIsland.value).toBe(true)

    // Snoozing hides the floating island, clicking top-bar badge unsnoozes it
    snoozeServerUpdate()
    expect(visibleServerUpdateCard.value).toBeNull()
    expect(showUpdateReminderIsland.value).toBe(false)
    expect(showTopBarServerAdminBadge.value).toBe(true)

    unsnoozeServerUpdate()
    expect(visibleServerUpdateCard.value?.version).toBe('0.3.0')
    expect(showUpdateReminderIsland.value).toBe(true)

    // Owner role also counts as channel admin
    currentBaseRole.value = 'owner'
    expect(showTopBarServerAdminBadge.value).toBe(true)
    expect(visibleServerUpdateCard.value?.version).toBe('0.3.0')
  })

  it('protocol_incompatible server update shows calm member compatibility hint without admin upgrade island', () => {
    currentBaseRole.value = 'member'
    setServerUpdateReminder({
      channelEntryId: 'selfhost::legacy',
      version: '0.4.0',
      severity: 'protocol_incompatible',
    })

    expect(showTopBarIncompatibleHint.value).toBe(true)
    expect(showTopBarServerAdminBadge.value).toBe(false)
    expect(visibleServerUpdateCard.value).toBeNull()
    expect(showUpdateReminderIsland.value).toBe(false)
  })

  it('detects window.__TINADEC_OFFICE_HOST__ bridge cleanly and uses requestPairingAuth when present', async () => {
    const win = (globalThis as unknown as { window?: Record<string, unknown> }).window ?? {}
    const hadWindow = 'window' in globalThis
    if (!hadWindow) {
      Object.defineProperty(globalThis, 'window', { value: win, configurable: true, writable: true })
    }

    delete win.__TINADEC_OFFICE_HOST__
    expect(getOfficeHostBridge()).toBeNull()
    expect(isRunningInOfficeHost()).toBe(false)
    expect(resolveLocalOfficeGatewayUrl()).toBe(LOCAL_OFFICE_GATEWAY_URL)

    const requestPairingAuth = vi.fn(async () => ({
      ok: true,
      accepted: true,
      requestId: 'req_host_1',
      gatewayUrl: 'http://127.0.0.1:48999',
      officeVersion: '0.5.0',
    }))
    const hostBridge: TinadecOfficeHostBridge = Object.freeze({
      isOfficeHost: true,
      gatewayUrl: 'http://127.0.0.1:48999',
      officeVersion: '0.5.0',
      requestPairingAuth,
    })
    win.__TINADEC_OFFICE_HOST__ = hostBridge

    expect(getOfficeHostBridge()).toBe(hostBridge)
    expect(isRunningInOfficeHost()).toBe(true)
    expect(resolveLocalOfficeGatewayUrl()).toBe('http://127.0.0.1:48999')

    session.saveAuth('tok_1', 'ref_1', 'usr_1')
    const calledUrls: string[] = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      calledUrls.push(url)
      if (url.endsWith('/api/v1/office-bridge/pairing-codes')) {
        return new Response(
          JSON.stringify({ code: 'TND-HOST-9999', server_url: 'http://127.0.0.1:48800', expires_at: 999999 }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.endsWith('/api/companions/denv-bridge/pair')) {
        return Response.json({ node_id: 'node_1', space_id: 'spc_1' })
      }
      return new Response(JSON.stringify({ ok: true, items: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }) as typeof fetch

    await oneClickBindLocalOffice('spc_1')
    expect(requestPairingAuth).toHaveBeenCalledTimes(1)
    expect(calledUrls).toContain('http://127.0.0.1:48999/api/companions/denv-bridge/pair')

    delete win.__TINADEC_OFFICE_HOST__
    session.clear()
  })

  it('verifies Slot 1 (SpaceRail), Slot 2 (MainStage), and Slot 3 (UpdateReminderIsland) static UI contracts', () => {
    const componentsDir = path.resolve(import.meta.dirname, '../components')
    const railSrc = readFileSync(path.join(componentsDir, 'SpaceRail.vue'), 'utf8')
    const mainSrc = readFileSync(path.join(componentsDir, 'MainStage.vue'), 'utf8')
    const islandSrc = readFileSync(path.join(componentsDir, 'UpdateReminderIsland.vue'), 'utf8')
    const appSrc = readFileSync(path.resolve(import.meta.dirname, '../App.vue'), 'utf8')

    // Slot 1: Settings badge dot gated strictly by hasClientUpdateBadge
    expect(railSrc).toContain('hasClientUpdateBadge')
    expect(railSrc).toContain('settings-update-dot')

    // Slot 2: Top-bar admin badge + member protocol_incompatible calm hint
    expect(mainSrc).toContain('topbar-server-update-admin-badge')
    expect(mainSrc).toContain('topbar-server-incompatible-hint')
    expect(mainSrc).toContain('当前频道服务端版本偏旧，建议提醒管理员更新')

    // Slot 3: Opaque Monochrome Zinc floating island mounted in App.vue
    expect(appSrc).toContain('UpdateReminderIsland')
    expect(islandSrc).toContain('update-reminder-island')
    expect(islandSrc).toContain('当前频道服务端有新版本')
    expect(islandSrc).toContain('前往管理后台')
    expect(islandSrc).toContain('稍后提醒')
    expect(islandSrc).toContain('color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent)')
    expect(islandSrc).toContain('backdrop-filter: blur(14px)')
    expect(islandSrc).toContain('border-radius: 12px')
    expect(islandSrc).toContain('white-space: nowrap')
    expect(islandSrc).toContain('sanitizeHttpUrl')
    expect(islandSrc).toContain('safeClientReleaseNotesUrl')
    expect(islandSrc).toContain('safeServerReleaseNotesUrl')
  })

  it('Codex R4 P2-2: sanitizeHttpUrl strictly allows http/https only and rejects javascript:/data:/vbscript:/file:', () => {
    expect(sanitizeHttpUrl('https://tinadec.dev/releases/v0.2.0')).toBe('https://tinadec.dev/releases/v0.2.0')
    expect(sanitizeHttpUrl('http://127.0.0.1:48800/changelog')).toBe('http://127.0.0.1:48800/changelog')
    expect(sanitizeHttpUrl('javascript:alert(1)')).toBeNull()
    expect(sanitizeHttpUrl('JAVASCRIPT:alert(1)')).toBeNull()
    expect(sanitizeHttpUrl('data:text/html,<script>alert(1)</script>')).toBeNull()
    expect(sanitizeHttpUrl('vbscript:msgbox(1)')).toBeNull()
    expect(sanitizeHttpUrl('file:///etc/passwd')).toBeNull()
    expect(sanitizeHttpUrl('')).toBeNull()
    expect(sanitizeHttpUrl(null)).toBeNull()

    expect(sanitizeAdminHref('/admin/members', '/admin/')).toBe('/admin/members')
    expect(sanitizeAdminHref('https://node.example/admin/', '/admin/')).toBe('https://node.example/admin/')
    expect(sanitizeAdminHref('javascript:alert(1)', '/admin/')).toBe('/admin/')
  })
})
