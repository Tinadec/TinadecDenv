import { ref, watch } from 'vue'
import type { ChatStyle } from '@denv/ui-core/generated/contracts.gen'

export type DetailViewMode = 'focus' | 'drawer'
export type TopicOpenMode = DetailViewMode
export type DmPolicy = 'everyone' | 'channel_members' | 'friends_only'
export type HighRiskToolPolicy = 'ask' | 'deny'
export type FontScale = 'sm' | 'md' | 'lg'
export type UiDensity = 'compact' | 'comfortable'

/**
 * Client-local user preferences persisted per browser.
 */
export interface LocalPrefs {
  // Chat & Topic defaults
  dmDefaultChatStyle: ChatStyle
  groupDefaultChatStyle: ChatStyle
  sendOnEnter: boolean
  groupConsecutiveMessages: boolean
  detailViewMode: DetailViewMode
  topicOpenMode: TopicOpenMode
  topicReplyAlsoBroadcast: boolean
  // Notifications
  notifyDesktop: boolean
  notifyMentionOnly: boolean
  notifySound: boolean
  notifyTopicReplies: boolean
  quietHoursEnabled: boolean
  quietHoursStart: string
  quietHoursEnd: string
  // Privacy & Permissions
  showPresence: boolean
  sendReadReceipts: boolean
  dmPolicy: DmPolicy
  highRiskToolPolicy: HighRiskToolPolicy
  autoApproveReadOnlyTools: boolean
  // Display
  reducedMotion: boolean
  linkPreviewEnabled: boolean
  fontScale: FontScale
  density: UiDensity
  timezone: string
}

const STORAGE_KEY = 'denv_prefs'

const DEFAULTS: LocalPrefs = {
  dmDefaultChatStyle: 'compact',
  groupDefaultChatStyle: 'compact',
  sendOnEnter: true,
  groupConsecutiveMessages: true,
  detailViewMode: 'drawer',
  topicOpenMode: 'drawer',
  topicReplyAlsoBroadcast: false,
  notifyDesktop: false,
  notifyMentionOnly: true,
  notifySound: true,
  notifyTopicReplies: true,
  quietHoursEnabled: false,
  quietHoursStart: '22:00',
  quietHoursEnd: '08:00',
  showPresence: true,
  sendReadReceipts: true,
  dmPolicy: 'everyone',
  highRiskToolPolicy: 'ask',
  autoApproveReadOnlyTools: false,
  reducedMotion: false,
  linkPreviewEnabled: true,
  fontScale: 'md',
  density: 'comfortable',
  timezone: typeof Intl !== 'undefined' ? (Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC') : 'UTC',
}

function isDetailViewMode(value: unknown): value is DetailViewMode {
  return value === 'focus' || value === 'drawer'
}

function read(): LocalPrefs {
  if (typeof localStorage === 'undefined') return { ...DEFAULTS }
  const raw = localStorage.getItem(STORAGE_KEY)
  if (raw === null) return { ...DEFAULTS }
  try {
    const parsed = JSON.parse(raw) as Partial<LocalPrefs>
    const resolvedMode: DetailViewMode = isDetailViewMode(parsed.detailViewMode)
      ? parsed.detailViewMode
      : isDetailViewMode(parsed.topicOpenMode)
        ? parsed.topicOpenMode
        : DEFAULTS.detailViewMode
    return {
      ...DEFAULTS,
      ...parsed,
      detailViewMode: resolvedMode,
      topicOpenMode: resolvedMode,
    }
  } catch {
    return { ...DEFAULTS }
  }
}

const prefs = ref<LocalPrefs>(read())

function applyDisplayPrefs(next: LocalPrefs): void {
  if (typeof document === 'undefined') return
  if (next.reducedMotion) {
    document.documentElement.dataset.reducedMotion = 'true'
  } else {
    delete document.documentElement.dataset.reducedMotion
  }
  document.documentElement.dataset.fontScale = next.fontScale || 'md'
  document.documentElement.dataset.density = next.density || 'comfortable'
}

watch(
  prefs,
  (next) => {
    applyDisplayPrefs(next)
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
    } catch {
      // Private mode or a full quota: the choice still applies for this session.
    }
  },
  { deep: true, immediate: true },
)

const PREF_KEYS = new Set<string>(Object.keys(DEFAULTS))
let cloudSyncTimer: ReturnType<typeof setTimeout> | null = null
let cloudSyncPending: Partial<LocalPrefs> = {}
let applyingRemote = false

function scheduleCloudPrefSync(patch: Partial<LocalPrefs>): void {
  if (applyingRemote || typeof fetch === 'undefined') return
  cloudSyncPending = { ...cloudSyncPending, ...patch }
  if (cloudSyncTimer) clearTimeout(cloudSyncTimer)
  cloudSyncTimer = setTimeout(() => {
    const payload = { ...cloudSyncPending }
    cloudSyncPending = {}
    cloudSyncTimer = null
    void (async () => {
      try {
        const [{ session }, { patchMePreferences }] = await Promise.all([
          import('./client'),
          import('./p1Api'),
        ])
        if (!session.accessToken) return
        await patchMePreferences(payload as Record<string, unknown>)
      } catch {
        // Offline or unauthenticated: local preference remains saved.
      }
    })()
  }, 350)
}

export async function hydratePrefsFromServer(): Promise<void> {
  if (typeof fetch === 'undefined') return
  try {
    const [{ session }, { getMePreferences }] = await Promise.all([
      import('./client'),
      import('./p1Api'),
    ])
    if (!session.accessToken) return
    const res = await getMePreferences()
    const remote = res?.preferences
    if (!remote || typeof remote !== 'object') return
    const merged: Partial<LocalPrefs> = {}
    for (const [k, v] of Object.entries(remote)) {
      if (PREF_KEYS.has(k) && v !== undefined) {
        ;(merged as Record<string, unknown>)[k] = v
      }
    }
    if (Object.keys(merged).length === 0) return
    const resolvedMode: DetailViewMode = isDetailViewMode(merged.detailViewMode)
      ? merged.detailViewMode
      : isDetailViewMode(merged.topicOpenMode)
        ? merged.topicOpenMode
        : prefs.value.detailViewMode
    applyingRemote = true
    prefs.value = {
      ...prefs.value,
      ...merged,
      detailViewMode: resolvedMode,
      topicOpenMode: resolvedMode,
    }
  } catch {
    // Ignore when server doesn't support cloud prefs yet or user is offline.
  } finally {
    applyingRemote = false
  }
}

export function usePrefs() {
  function setPref<K extends keyof LocalPrefs>(key: K, value: LocalPrefs[K]): void {
    if (key === 'detailViewMode' || key === 'topicOpenMode') {
      const mode = isDetailViewMode(value) ? value : 'focus'
      prefs.value = {
        ...prefs.value,
        detailViewMode: mode,
        topicOpenMode: mode,
      }
      scheduleCloudPrefSync({ detailViewMode: mode, topicOpenMode: mode })
      return
    }
    prefs.value = { ...prefs.value, [key]: value }
    scheduleCloudPrefSync({ [key]: value } as Partial<LocalPrefs>)
  }

  function resetPrefs(): void {
    prefs.value = { ...DEFAULTS }
    scheduleCloudPrefSync({ ...DEFAULTS })
  }

  return { prefs, setPref, resetPrefs }
}
