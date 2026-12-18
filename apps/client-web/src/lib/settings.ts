import { ref } from 'vue'
import type { ChannelDto } from '@denv/ui-core/generated/contracts.gen'

export type SettingsSectionKey =
  | 'account'
  | 'appearance'
  | 'chat'
  | 'notifications'
  | 'privacy'
  | 'about'

export type SettingsGroupKey = 'personal' | 'preferences' | 'system'

export interface SettingsSearchEntry {
  section: SettingsSectionKey
  group: SettingsGroupKey
  labelKey: string
  descriptionKey: string
  keywords: readonly string[]
}

export const SETTINGS_SECTION_CATALOG: readonly SettingsSearchEntry[] = [
  {
    section: 'account',
    group: 'personal',
    labelKey: 'settings.section.account',
    descriptionKey: 'settings.sectionDesc.account',
    keywords: [
      'profile', 'account', 'avatar', 'nickname', 'bio', 'login', 'logout', 'session', 'device',
      '个人资料', '账号', '头像', '昵称', '签名', '登录', '登出', '退出', '设备', '票据',
    ],
  },
  {
    section: 'appearance',
    group: 'preferences',
    labelKey: 'settings.section.appearance',
    descriptionKey: 'settings.sectionDesc.appearance',
    keywords: [
      'appearance', 'theme', 'dark', 'light', 'system', 'material', 'glass', 'blur', 'frosted',
      'opaque', 'translucent', 'accent', 'color', 'language', 'motion',
      '外观', '材质', '主题', '浅色', '深色', '跟随系统', '毛玻璃', '磨砂', '半透明', '强调色', '颜色', '语言', '动效',
    ],
  },
  {
    section: 'chat',
    group: 'preferences',
    labelKey: 'settings.section.chat',
    descriptionKey: 'settings.sectionDesc.chat',
    keywords: [
      'chat', 'topic', 'thread', 'bubble', 'compact', 'dm', 'group', 'enter', 'send', 'layout',
      '聊天', '话题', '气泡', '紧凑', '私聊', '群聊', '频道', '回车', '发送', '布局', '默认策略',
    ],
  },
  {
    section: 'notifications',
    group: 'preferences',
    labelKey: 'settings.section.notifications',
    descriptionKey: 'settings.sectionDesc.notifications',
    keywords: [
      'notifications', 'desktop', 'mention', 'sound', 'quiet', 'dnd', 'alert', 'reply',
      '通知', '桌面通知', '提及', '提示音', '免打扰', '静默', '提醒', '话题回复',
    ],
  },
  {
    section: 'privacy',
    group: 'preferences',
    labelKey: 'settings.section.privacy',
    descriptionKey: 'settings.sectionDesc.privacy',
    keywords: [
      'privacy', 'permissions', 'presence', 'receipt', 'dm', 'agent', 'approval', 'guest',
      '隐私', '权限', '在线状态', '已读回执', '私信', '智能体', '审批', '访客', '可见范围',
    ],
  },
  {
    section: 'about',
    group: 'system',
    labelKey: 'settings.section.about',
    descriptionKey: 'settings.sectionDesc.about',
    keywords: [
      'about', 'version', 'license', 'shortcuts', 'diagnostics', 'environment',
      '关于', '版本', '许可', '快捷键', '环境', '诊断',
    ],
  },
] as const

export const SETTINGS_SECTIONS: readonly SettingsSectionKey[] = SETTINGS_SECTION_CATALOG.map(
  (entry) => entry.section,
)

export function parseSettingsSectionHash(hash: string): SettingsSectionKey | null {
  const match = /^#\/settings\/([a-z]+)\/?$/i.exec(hash.trim())
  if (!match) return null
  const candidate = match[1].toLowerCase()
  return (SETTINGS_SECTIONS as readonly string[]).includes(candidate)
    ? (candidate as SettingsSectionKey)
    : null
}

export const settingsSection = ref<SettingsSectionKey>('account')
export const settingsStatus = ref<string | null>(null)
export const settingsError = ref<string | null>(null)

let statusDismissTimer: ReturnType<typeof setTimeout> | null = null

export function clearSettingsFeedback(): void {
  if (statusDismissTimer !== null) {
    clearTimeout(statusDismissTimer)
    statusDismissTimer = null
  }
  settingsStatus.value = null
  settingsError.value = null
}

export function settingsFailed(err: unknown): void {
  if (statusDismissTimer !== null) {
    clearTimeout(statusDismissTimer)
    statusDismissTimer = null
  }
  settingsError.value = err instanceof Error ? err.message : String(err)
  settingsStatus.value = null
}

export function settingsSaved(message: string, autoDismissMs = 2600): void {
  if (statusDismissTimer !== null) {
    clearTimeout(statusDismissTimer)
    statusDismissTimer = null
  }
  settingsStatus.value = message
  settingsError.value = null
  if (autoDismissMs > 0) {
    statusDismissTimer = setTimeout(() => {
      settingsStatus.value = null
      statusDismissTimer = null
    }, autoDismissMs)
  }
}

/**
 * Filter settings sections against a free-text query (matches localized labels,
 * descriptions, and bilingual keywords).
 */
export function filterSettingsSections(
  query: string,
  translate: (key: string) => string,
): readonly SettingsSearchEntry[] {
  const needle = query.trim().toLowerCase()
  if (needle === '') return SETTINGS_SECTION_CATALOG
  const tokens = needle.split(/\s+/).filter(Boolean)
  return SETTINGS_SECTION_CATALOG.filter((entry) => {
    const haystack = [
      entry.section,
      translate(entry.labelKey),
      translate(entry.descriptionKey),
      ...entry.keywords,
    ]
      .join(' ')
      .toLowerCase()
    return tokens.every((token) => haystack.includes(token))
  })
}

/**
 * Determine whether the current user has channel/deployment admin privileges
 * so the `/admin` Self-Host Ops Console entry is shown only to administrators.
 */
export function hasAdminPermission(options: {
  userId: string | null
  channels: readonly Pick<ChannelDto, 'owner_user_id'>[]
  roleNames?: readonly string[]
}): boolean {
  const effectiveUserId = options.userId ?? 'usr_self'
  if (options.channels.some((channel) => channel.owner_user_id === effectiveUserId)) {
    return true
  }
  const normalizedRoles = (options.roleNames ?? []).map((name) => name.trim().toLowerCase())
  return normalizedRoles.some(
    (name) => name === 'owner' || name === 'admin' || name === 'channel_admin' || name === 'superadmin',
  )
}
