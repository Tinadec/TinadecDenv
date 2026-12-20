import { ref, watch } from 'vue'
import type { ChatStyle } from '@denv/ui-core/generated/contracts.gen'

export type DetailViewMode = 'focus' | 'drawer'
export type TopicOpenMode = DetailViewMode
export type DmPolicy = 'everyone' | 'channel_members' | 'friends_only'
export type HighRiskToolPolicy = 'ask' | 'deny'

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

function applyReducedMotion(enabled: boolean): void {
  if (typeof document === 'undefined') return
  if (enabled) {
    document.documentElement.dataset.reducedMotion = 'true'
  } else {
    delete document.documentElement.dataset.reducedMotion
  }
}

watch(
  prefs,
  (next) => {
    applyReducedMotion(next.reducedMotion)
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
    } catch {
      // Private mode or a full quota: the choice still applies for this session.
    }
  },
  { deep: true, immediate: true },
)

export function usePrefs() {
  function setPref<K extends keyof LocalPrefs>(key: K, value: LocalPrefs[K]): void {
    if (key === 'detailViewMode' || key === 'topicOpenMode') {
      const mode = isDetailViewMode(value) ? value : 'focus'
      prefs.value = {
        ...prefs.value,
        detailViewMode: mode,
        topicOpenMode: mode,
      }
      return
    }
    prefs.value = { ...prefs.value, [key]: value }
  }

  function resetPrefs(): void {
    prefs.value = { ...DEFAULTS }
  }

  return { prefs, setPref, resetPrefs }
}
