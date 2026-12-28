import { existsSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  SETTINGS_SECTIONS,
  SETTINGS_SECTION_CATALOG,
  clearSettingsFeedback,
  filterSettingsSections,
  canManageGuestVisibility,
  hasAdminPermission,
  parseSettingsSectionHash,
  settingsError,
  settingsFailed,
  settingsSaved,
  settingsStatus,
} from './settings'
import { usePrefs } from './prefs'
import { useUserProfile } from './userProfile'
import { CUSTOM_ACCENT_FALLBACK, DEFAULT_ACCENT, useAccent } from '../composables/useAccent'
import { i18n } from '../i18n'

function translate(key: string): string {
  return String(i18n.global.t(key))
}

describe('settings catalog & search filtering', () => {
  it('exposes the 7 user-facing settings sections (including external IM apps, no SMTP/ops admin)', () => {
    expect(SETTINGS_SECTIONS).toEqual([
      'account',
      'appearance',
      'chat',
      'notifications',
      'privacy',
      'integrations',
      'about',
    ])
    expect(SETTINGS_SECTION_CATALOG.map((e) => e.group)).toEqual([
      'personal',
      'preferences',
      'preferences',
      'preferences',
      'preferences',
      'system',
      'system',
    ])
  })

  it('filters sections across Chinese and English keywords, labels, and multi-token queries', () => {
    expect(filterSettingsSections('', translate)).toHaveLength(7)

    const glassMatches = filterSettingsSections('毛玻璃', translate)
    expect(glassMatches.map((m) => m.section)).toEqual(['appearance'])

    const topicMatches = filterSettingsSections('bubble topic', translate)
    expect(topicMatches.map((m) => m.section)).toEqual(['chat'])

    const quietMatches = filterSettingsSections('免打扰', translate)
    expect(quietMatches.map((m) => m.section)).toEqual(['notifications'])

    const avatarMatches = filterSettingsSections('头像', translate)
    expect(avatarMatches.map((m) => m.section)).toEqual(['account'])

    const agentPrivacyMatches = filterSettingsSections('审批', translate)
    expect(agentPrivacyMatches.map((m) => m.section)).toEqual(['privacy'])

    const none = filterSettingsSections('nonexistent_xyz_setting_token', translate)
    expect(none).toHaveLength(0)
  })

  it('parses deep-link #/settings/<section> hashes safely', () => {
    expect(parseSettingsSectionHash('#/settings/appearance')).toBe('appearance')
    expect(parseSettingsSectionHash('#/settings/chat/')).toBe('chat')
    expect(parseSettingsSectionHash('#/settings')).toBeNull()
    expect(parseSettingsSectionHash('#/settings/email')).toBeNull()
    expect(parseSettingsSectionHash('#/settings/unknown')).toBeNull()
  })
})

describe('settings permissions for the active channel', () => {
  const tag = {
    id: 'delegated', channel_id: 'channel',
    permissions: { space_admin: ['manage_roles'], chat_access: [], work_scm: [], agent_device: [] },
  }
  it('distinguishes the console from delegated guest management', () => {
    expect(hasAdminPermission('owner')).toBe(true)
    expect(hasAdminPermission('admin')).toBe(true)
    expect(hasAdminPermission('member')).toBe(false)
    expect(canManageGuestVisibility('channel', 'member', [tag.id], [tag])).toBe(true)
    expect(canManageGuestVisibility('channel', 'member', [], [tag])).toBe(false)
    expect(canManageGuestVisibility('other', 'member', [tag.id], [tag])).toBe(false)
    expect(canManageGuestVisibility('channel', 'guest', [tag.id], [tag])).toBe(false)
    expect(canManageGuestVisibility('', 'owner', [], [])).toBe(false)
  })
})

describe('settings save feedback toast state', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    clearSettingsFeedback()
  })

  afterEach(() => {
    clearSettingsFeedback()
    vi.useRealTimers()
  })

  it('sets success status and auto-dismisses after timeout', () => {
    settingsSaved('已保存', 1500)
    expect(settingsStatus.value).toBe('已保存')
    expect(settingsError.value).toBeNull()

    vi.advanceTimersByTime(1500)
    expect(settingsStatus.value).toBeNull()
  })

  it('sets error status and clears previous success toast', () => {
    settingsSaved('已保存', 2000)
    settingsFailed(new Error('Network error'))
    expect(settingsStatus.value).toBeNull()
    expect(settingsError.value).toBe('Network error')
  })
})

describe('user preferences and profile state', () => {
  it('provides Plan A unified compact & drawer defaults and updates cleanly', () => {
    const { prefs, setPref, resetPrefs } = usePrefs()
    resetPrefs()
    expect(prefs.value.dmDefaultChatStyle).toBe('compact')
    expect(prefs.value.groupDefaultChatStyle).toBe('compact')
    expect(prefs.value.sendOnEnter).toBe(true)
    expect(prefs.value.detailViewMode).toBe('drawer')
    expect(prefs.value.topicOpenMode).toBe('drawer')
    expect(prefs.value.highRiskToolPolicy).toBe('ask')

    setPref('detailViewMode', 'focus')
    expect(prefs.value.detailViewMode).toBe('focus')
    expect(prefs.value.topicOpenMode).toBe('focus')

    setPref('dmDefaultChatStyle', 'bubble')
    setPref('quietHoursEnabled', true)
    expect(prefs.value.dmDefaultChatStyle).toBe('bubble')
    expect(prefs.value.quietHoursEnabled).toBe(true)
    resetPrefs()
    expect(prefs.value.detailViewMode).toBe('drawer')
  })

  it('updates and resets user profile avatar and bio', () => {
    const { userProfile, updateProfile, resetAvatar } = useUserProfile()
    updateProfile({ displayName: 'Alice', bio: 'Building Denv', avatar: 'vector:whale:indigo' })
    expect(userProfile.value.displayName).toBe('Alice')
    expect(userProfile.value.bio).toBe('Building Denv')
    expect(userProfile.value.avatar).toBe('vector:whale:indigo')

    resetAvatar()
    expect(userProfile.value.avatar).toBe('')
  })
})

describe('SettingsPage & modular section UI architecture invariants', () => {
  const componentsDir = path.resolve(import.meta.dirname, '../components')
  const settingsDir = path.join(componentsDir, 'settings')

  it('retires legacy UIE SettingsContentCard and SettingsNavCard', () => {
    expect(existsSync(path.join(settingsDir, 'SettingsContentCard.vue'))).toBe(false)
    expect(existsSync(path.join(settingsDir, 'SettingsNavCard.vue'))).toBe(false)
  })

  it('SettingsPage uses two-column layout with search, responsive drawer, and conditional /admin link (no UieShell)', () => {
    const src = readFileSync(path.join(componentsDir, 'SettingsPage.vue'), 'utf8')
    expect(src).not.toContain('UieShell')
    expect(src).not.toContain('initDenvUie')
    expect(src).toContain('data-testid="settings-page"')
    expect(src).toContain('data-testid="settings-nav"')
    expect(src).toContain('data-testid="settings-search"')
    expect(src).toContain('data-testid="settings-mobile-bar"')
    expect(src).toContain('data-testid="settings-admin-link"')
    expect(src).toContain(':href="adminConsoleHref"')
    expect(src).toContain('v-if="isAdmin"')
  })

  it('all 6 modular sections use TinadecUI primitives with zero bare selects, raw checkboxes, or system-ops forms', () => {
    const sectionFiles = [
      'ProfileAccountSection.vue',
      'AppearanceSection.vue',
      'ChatDefaultsSection.vue',
      'NotificationsSection.vue',
      'PrivacyPermissionsSection.vue',
      'AboutSection.vue',
    ]

    for (const file of sectionFiles) {
      const src = readFileSync(path.join(settingsDir, file), 'utf8')
      expect(src, `${file} must not use bare <select>`).not.toContain('<select')
      expect(src, `${file} must not use bare checkbox <input>`).not.toContain('type="checkbox"')
      expect(src, `${file} must not include SMTP gateway forms`).not.toContain('SettingsEmailPut')
      expect(src, `${file} must not include selfhost SetupActivate`).not.toContain('SetupActivate')
      // Guard against Vue 3.6-rc Vapor interop bug inside Transition/v-if
      expect(src).not.toMatch(/\b(UiBadge|UiLabel|UiSeparator|UiProgress|UiSkeleton)\b/)
    }

    const profileSrc = readFileSync(path.join(settingsDir, 'ProfileAccountSection.vue'), 'utf8')
    expect(profileSrc).toContain('DenvAvatar')
    expect(profileSrc).toContain('PICKER_CHARACTER_IDS')
    expect(profileSrc).toContain('DenvAvatarCropper')
    expect(profileSrc).toContain('uploadMyAvatar')

    const appearanceSrc = readFileSync(path.join(settingsDir, 'AppearanceSection.vue'), 'utf8')
    expect(appearanceSrc).toContain('PanelStyleControl')
    expect(appearanceSrc).toContain('usePanelStyles')
  })

  it('aligns default tokens and accent strictly to TinadecOffice Pure Monochrome Zinc (zero legacy teal)', () => {
    const repoRoot = path.resolve(import.meta.dirname, '../../../..')
    const tokensCss = readFileSync(path.join(repoRoot, 'packages/denv-theme/src/tokens.css'), 'utf8')
    expect(tokensCss).toContain('--background: 0 0% 100%;')
    expect(tokensCss).toContain('--primary: 240 6% 10%;')
    expect(tokensCss).toContain('--border: 240 6% 90%;')
    expect(tokensCss).toContain('--background: 240 10% 4%;')
    expect(tokensCss).toContain('--card: 240 6% 10%;')
    expect(tokensCss).toContain('--primary: 0 0% 98%;')
    expect(tokensCss).toContain('--border: 240 4% 16%;')
    expect(tokensCss).toContain('--bg-primary-button: #18181b;')
    expect(tokensCss).toContain('--bg-primary-button: #fafafa;')
    expect(tokensCss).not.toMatch(/#1f6f68|#2ec4b6|#1f8f80|#0a0e14/i)

    const manifest = readFileSync(path.join(repoRoot, 'apps/client-web/public/manifest.webmanifest'), 'utf8')
    expect(manifest).toContain('"background_color": "#09090b"')
    expect(manifest).toContain('"theme_color": "#18181b"')
    expect(manifest).not.toMatch(/#1f6f68|#2ec4b6|#1f8f80|#0a0e14/i)

    const { accentKey, customHex, setAccent, resetAccent } = useAccent(() => 'light')
    resetAccent()
    expect(accentKey.value).toBe(DEFAULT_ACCENT)
    expect(accentKey.value).toBe('monochrome')
    expect(customHex.value).toBe(CUSTOM_ACCENT_FALLBACK)
    expect(customHex.value).toBe('#18181b')

    // Unknown/legacy keys such as 'teal' normalize safely back to Monochrome Zinc.
    setAccent('teal')
    expect(accentKey.value).toBe('monochrome')
    resetAccent()
  })
})
