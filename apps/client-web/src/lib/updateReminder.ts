import { computed, ref } from 'vue'
import { currentBaseRole } from './sessionBoot'

export type ServerUpdateSeverity = 'normal' | 'recommended' | 'protocol_incompatible'
export type ClientUpdaterLifecycleState =
  | 'idle'
  | 'checking'
  | 'available'
  | 'downloading'
  | 'ready_to_install'
  | 'error'

export interface ClientUpdateReminder {
  version: string
  currentVersion?: string
  highlights?: string[]
  releaseNotesUrl?: string
  actionLabel?: string
  publishedAt?: string
}

export interface DesktopUpdaterProgressState {
  state: ClientUpdaterLifecycleState
  currentVersion: string
  availableVersion: string
  progressPct: number
  transferredBytes: number
  totalBytes: number
  error: string
  skippedReason: string
}

export interface ServerUpdateReminder {
  channelEntryId?: string
  channelName?: string
  version: string
  currentVersion?: string
  protocolVersion?: string | number
  severity: ServerUpdateSeverity
  highlights?: string[]
  releaseNotesUrl?: string
  adminUrl?: string
}

/**
 * Reserved reactive update-reminder state slots (ZERO outbound network checks).
 * Both default to `null` so normal sessions render 0 update clutter / 0 extra placeholders.
 */
export const clientUpdate = ref<ClientUpdateReminder | null>(null)
export const serverUpdate = ref<ServerUpdateReminder | null>(null)

export const desktopUpdaterState = ref<DesktopUpdaterProgressState>({
  state: 'idle',
  currentVersion: '',
  availableVersion: '',
  progressPct: 0,
  transferredBytes: 0,
  totalBytes: 0,
  error: '',
  skippedReason: '',
})

export const clientUpdateSnoozedVersion = ref<string | null>(null)
export const serverUpdateSnoozedKey = ref<string | null>(null)

export function isChannelAdminRole(role: string | null | undefined): boolean {
  const normalized = (role ?? '').trim().toLowerCase()
  return normalized === 'owner' || normalized === 'admin'
}

/**
 * Strictly validates external update links (R4 P2-2): allows ONLY `http:` or `https:`
 * URLs and rejects `javascript:`, `data:`, `vbscript:`, `file:`, or malformed inputs.
 */
export function sanitizeHttpUrl(raw: string | null | undefined): string | null {
  if (!raw) return null
  const trimmed = raw.trim()
  if (!trimmed) return null
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return null
    }
    return parsed.toString()
  } catch {
    return null
  }
}

export function sanitizeAdminHref(raw: string | null | undefined, fallback: string): string {
  if (!raw) return fallback
  const trimmed = raw.trim()
  if (trimmed.startsWith('/admin')) return trimmed
  return sanitizeHttpUrl(trimmed) ?? fallback
}

export function serverUpdateKey(reminder: ServerUpdateReminder): string {
  return `${reminder.channelEntryId ?? ''}:${reminder.version}`
}

export const isCurrentUserChannelAdmin = computed(() =>
  isChannelAdminRole(currentBaseRole.value),
)

/** Slot 1: Settings gear badge dot in SpaceRail — lights up ONLY when clientUpdate !== null. */
export const hasClientUpdateBadge = computed(() => clientUpdate.value !== null)

/** Slot 2a: Subtle top-bar right badge for channel admins when a server update exists. */
export const showTopBarServerAdminBadge = computed(
  () => serverUpdate.value !== null && isCurrentUserChannelAdmin.value,
)

/**
 * Slot 2b: Calm top-bar compatibility hint for non-admin members ONLY when
 * `serverUpdate.severity === 'protocol_incompatible'` (zero interruption on routine updates).
 */
export const showTopBarIncompatibleHint = computed(
  () =>
    serverUpdate.value !== null &&
    serverUpdate.value.severity === 'protocol_incompatible' &&
    !isCurrentUserChannelAdmin.value,
)

/** Slot 3a: Active unsnoozed client update card for bottom-right floating island. */
export const visibleClientUpdateCard = computed<ClientUpdateReminder | null>(() => {
  const u = clientUpdate.value
  if (!u) return null
  if (clientUpdateSnoozedVersion.value === u.version) return null
  return u
})

/** Slot 3b: Active unsnoozed server update card (admins only) for bottom-right floating island. */
export const visibleServerUpdateCard = computed<ServerUpdateReminder | null>(() => {
  const u = serverUpdate.value
  if (!u || !isCurrentUserChannelAdmin.value) return null
  if (serverUpdateSnoozedKey.value === serverUpdateKey(u)) return null
  return u
})

/** Whether bottom-right UpdateReminderIsland should mount at all. */
export const showUpdateReminderIsland = computed(
  () => Boolean(visibleClientUpdateCard.value || visibleServerUpdateCard.value),
)

export function setClientUpdateReminder(next: ClientUpdateReminder | null): void {
  clientUpdate.value = next
  if (!next || clientUpdateSnoozedVersion.value !== next.version) {
    clientUpdateSnoozedVersion.value = null
  }
}

export function setServerUpdateReminder(next: ServerUpdateReminder | null): void {
  serverUpdate.value = next
  if (!next || serverUpdateSnoozedKey.value !== serverUpdateKey(next)) {
    serverUpdateSnoozedKey.value = null
  }
}

export function snoozeClientUpdate(): void {
  if (clientUpdate.value) {
    clientUpdateSnoozedVersion.value = clientUpdate.value.version
  }
}

export function snoozeServerUpdate(): void {
  if (serverUpdate.value) {
    serverUpdateSnoozedKey.value = serverUpdateKey(serverUpdate.value)
  }
}

export function unsnoozeServerUpdate(): void {
  serverUpdateSnoozedKey.value = null
}

export function applyDesktopUpdaterStatus(payload: {
  state: ClientUpdaterLifecycleState
  currentVersion?: string
  availableVersion?: string
  progressPct?: number
  transferredBytes?: number
  totalBytes?: number
  releaseNotesUrl?: string
  error?: string
  skippedReason?: string
}): void {
  desktopUpdaterState.value = {
    state: payload.state,
    currentVersion: payload.currentVersion ?? desktopUpdaterState.value.currentVersion,
    availableVersion: payload.availableVersion ?? desktopUpdaterState.value.availableVersion,
    progressPct: Math.min(100, Math.max(0, Math.round(payload.progressPct ?? 0))),
    transferredBytes: payload.transferredBytes ?? 0,
    totalBytes: payload.totalBytes ?? 0,
    error: payload.error ?? '',
    skippedReason: payload.skippedReason ?? '',
  }
  if (
    (payload.state === 'available' ||
      payload.state === 'downloading' ||
      payload.state === 'ready_to_install' ||
      payload.state === 'error') &&
    (payload.availableVersion || clientUpdate.value)
  ) {
    const version = payload.availableVersion || clientUpdate.value?.version || ''
    if (version) {
      setClientUpdateReminder({
        version,
        currentVersion: payload.currentVersion ?? clientUpdate.value?.currentVersion,
        releaseNotesUrl: payload.releaseNotesUrl ?? clientUpdate.value?.releaseNotesUrl,
        highlights: clientUpdate.value?.highlights,
      })
    }
  }
}

export function resetUpdateReminders(): void {
  clientUpdate.value = null
  serverUpdate.value = null
  clientUpdateSnoozedVersion.value = null
  serverUpdateSnoozedKey.value = null
  desktopUpdaterState.value = {
    state: 'idle',
    currentVersion: '',
    availableVersion: '',
    progressPct: 0,
    transferredBytes: 0,
    totalBytes: 0,
    error: '',
    skippedReason: '',
  }
}
