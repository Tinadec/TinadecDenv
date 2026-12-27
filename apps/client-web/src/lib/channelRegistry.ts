import { computed, ref, shallowRef } from 'vue'

export type ChannelHostMode = 'selfhost' | 'official'

export interface JoinedChannelEntry {
  /** Stable local registry ID (e.g. `selfhost::<baseUrl>` or `official::<channelId>`). */
  id: string
  name: string
  description: string
  avatarUrl?: string
  hostMode: ChannelHostMode
  /** Empty string `''` means current browser origin; otherwise `http://host:port` (no trailing slash). */
  baseUrl: string
  channelId: string
  spaceId?: string
  accessToken: string
  refreshToken: string
  userId: string
  handle: string
  displayName: string
  online: boolean
  lastError: string | null
  unreadCount: number
}

export interface ParsedJoinInput {
  kind: 'invite_url' | 'invite_code' | 'server_url' | 'empty'
  /** Normalized remote base URL (`''` means current origin). */
  serverUrl: string
  /** Extracted invite code or token if present. */
  code: string
}

const REGISTRY_STORAGE_KEY = 'denv_joined_channels_v1'
const ACTIVE_ENTRY_STORAGE_KEY = 'denv_active_channel_entry_v1'

function safeGet(key: string): string | null {
  try {
    return typeof window !== 'undefined' && window.localStorage ? window.localStorage.getItem(key) : null
  } catch {
    return null
  }
}

function safeSet(key: string, value: string): void {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      window.localStorage.setItem(key, value)
    }
  } catch {
    // Ignore storage quota / private mode failures.
  }
}

function safeRemove(key: string): void {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      window.localStorage.removeItem(key)
    }
  } catch {
    // Ignore storage failures.
  }
}

export function currentOrigin(): string {
  if (typeof window === 'undefined' || !window.location?.origin) return ''
  return window.location.origin.replace(/\/+$/, '')
}

/**
 * Normalizes a server base URL. Returns `''` if empty or equal to the current
 * window origin so same-origin requests remain relative.
 */
export function normalizeServerBaseUrl(raw: string | null | undefined): string {
  const trimmed = (raw ?? '').trim()
  if (!trimmed) return ''
  let candidate = trimmed
  if (!/^https?:\/\//i.test(candidate)) {
    candidate = `http://${candidate}`
  }
  try {
    const parsed = new URL(candidate)
    const origin = parsed.origin.replace(/\/+$/, '')
    const cur = currentOrigin()
    if (cur && origin.toLowerCase() === cur.toLowerCase()) {
      return ''
    }
    return origin
  } catch {
    return trimmed.replace(/\/+$/, '')
  }
}

/**
 * Returns the full shareable origin for a given normalized `baseUrl` (`''` -> `window.location.origin`).
 */
export function resolveShareOrigin(baseUrl: string): string {
  if (baseUrl && baseUrl.trim()) return baseUrl.replace(/\/+$/, '')
  return currentOrigin()
}

/**
 * Smart-parses user input in JoinChannelModal:
 * 1. Full invite URL: `http://192.168.1.10:8090/#/invite/482910` or `http://host:8090/?invite=482910` or `?invite=482910&server=http://...`
 * 2. Direct server URL: `http://192.168.1.10:8090` or `https://denv.example.com` or `127.0.0.1:8091`
 * 3. 6-digit invite code or invite token: `482910`, `inv_abc`, etc.
 */
export function parseJoinInput(raw: string): ParsedJoinInput {
  const trimmed = raw.trim()
  if (!trimmed) {
    return { kind: 'empty', serverUrl: '', code: '' }
  }

  // Case 1: Looks like a URL (starts with http:// or https:// or contains :// or host:port/...)
  const looksLikeUrl =
    /^https?:\/\//i.test(trimmed) ||
    /^[a-z0-9.-]+:\d{2,5}(\/|\?|#|$)/i.test(trimmed) ||
    /^[a-z0-9.-]+\.[a-z]{2,}(\/|\?|#|$)/i.test(trimmed)

  if (looksLikeUrl) {
    const withScheme = /^https?:\/\//i.test(trimmed) ? trimmed : `http://${trimmed}`
    try {
      const url = new URL(withScheme)
      const explicitServer = url.searchParams.get('server')?.trim()
      const serverUrl = normalizeServerBaseUrl(explicitServer || url.origin)

      // Check query ?invite=CODE
      const queryInvite = url.searchParams.get('invite')?.trim()
      if (queryInvite) {
        return { kind: 'invite_url', serverUrl, code: queryInvite }
      }

      // Check hash #/invite/CODE (or #/invite/CODE?...)
      const hashMatch = /^#\/invite\/([^/?#]+)/i.exec(url.hash)
      if (hashMatch?.[1]) {
        return {
          kind: 'invite_url',
          serverUrl,
          code: decodeURIComponent(hashMatch[1]).trim(),
        }
      }

      // Check path /invite/CODE
      const pathMatch = /^\/invite\/([^/?#]+)/i.exec(url.pathname)
      if (pathMatch?.[1]) {
        return {
          kind: 'invite_url',
          serverUrl,
          code: decodeURIComponent(pathMatch[1]).trim(),
        }
      }

      return { kind: 'server_url', serverUrl, code: '' }
    } catch {
      // Fall through to code parsing if URL parsing fails.
    }
  }

  // Case 2: Hash-only invite link `#/invite/CODE`
  const hashOnly = /^#\/invite\/([^/?#]+)/i.exec(trimmed)
  if (hashOnly?.[1]) {
    return { kind: 'invite_code', serverUrl: '', code: decodeURIComponent(hashOnly[1]).trim() }
  }

  // Case 3: Plain 6-digit invite code or invite token
  return { kind: 'invite_code', serverUrl: '', code: trimmed }
}

export function buildRegistryEntryId(hostMode: ChannelHostMode, baseUrl: string, channelId: string): string {
  const norm = normalizeServerBaseUrl(baseUrl)
  if (hostMode === 'official' && channelId) {
    return `official::${norm || 'origin'}::${channelId}`
  }
  return `selfhost::${norm || 'origin'}`
}

function readStoredChannels(): JoinedChannelEntry[] {
  const raw = safeGet(REGISTRY_STORAGE_KEY)
  if (!raw) return []
  try {
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const result: JoinedChannelEntry[] = []
    for (const item of parsed) {
      if (!item || typeof item !== 'object') continue
      const rec = item as Partial<JoinedChannelEntry>
      if (typeof rec.id !== 'string' || !rec.id) continue
      const rawHostMode: string = typeof rec.hostMode === 'string' ? rec.hostMode : ''
      const hostMode: ChannelHostMode =
        rawHostMode === 'official' || rawHostMode === 'official_cloud' ? 'official' : 'selfhost'
      const channelId = typeof rec.channelId === 'string' ? rec.channelId.trim() : ''
      // Prune legacy phantom official-hub entries created before channel selection (empty channelId).
      if (hostMode === 'official' && !channelId) continue
      result.push({
        id: rec.id,
        name: typeof rec.name === 'string' && rec.name.trim() ? rec.name : 'Tinadec Channel',
        description: typeof rec.description === 'string' ? rec.description : '',
        avatarUrl: typeof rec.avatarUrl === 'string' ? rec.avatarUrl : '',
        hostMode,
        baseUrl: typeof rec.baseUrl === 'string' ? normalizeServerBaseUrl(rec.baseUrl) : '',
        channelId,
        spaceId: typeof rec.spaceId === 'string' ? rec.spaceId : undefined,
        accessToken: typeof rec.accessToken === 'string' ? rec.accessToken : '',
        refreshToken: typeof rec.refreshToken === 'string' ? rec.refreshToken : '',
        userId: typeof rec.userId === 'string' ? rec.userId : '',
        handle: typeof rec.handle === 'string' ? rec.handle : '',
        displayName: typeof rec.displayName === 'string' ? rec.displayName : '',
        online: rec.online !== false,
        lastError: typeof rec.lastError === 'string' ? rec.lastError : null,
        unreadCount: typeof rec.unreadCount === 'number' && Number.isFinite(rec.unreadCount) ? rec.unreadCount : 0,
      })
    }
    if (result.length !== parsed.length) {
      persistChannels(result)
    }
    return result
  } catch {
    return []
  }
}

function persistChannels(list: readonly JoinedChannelEntry[]): void {
  safeSet(REGISTRY_STORAGE_KEY, JSON.stringify(list))
}

export const joinedChannels = ref<JoinedChannelEntry[]>(readStoredChannels())
export const activeChannelEntryId = ref<string>(safeGet(ACTIVE_ENTRY_STORAGE_KEY) ?? '')

export const activeChannelEntry = computed<JoinedChannelEntry | null>(() => {
  const target = joinedChannels.value.find((c) => c.id === activeChannelEntryId.value)
  return target ?? joinedChannels.value[0] ?? null
})

/** Token refresh does not change the owner of a workspace request. */
export function channelScope(entry: JoinedChannelEntry | null): string {
  return entry ? JSON.stringify([entry.id, entry.userId, entry.baseUrl, entry.channelId]) : ''
}

// A response belongs to one activation, not just a channel ID: A → B → A
// must retire A's old requests. Persist only a confirmed restriction.
type WriteScope = { baseUrl: string; channelId: string; key: string; expired: boolean }
export const channelWriteScope = shallowRef<WriteScope>({ baseUrl: '', channelId: '', key: '', expired: false })

export function bindChannelWrites(baseUrl: string, channelId: string, userId: string): void {
  const key = channelId && userId ? 'denv_readonly_expired:' + JSON.stringify([baseUrl, channelId, userId]) : ''
  channelWriteScope.value = { baseUrl, channelId, key, expired: Boolean(key && safeGet(key) === '1') }
}

export function setChannelExpired(scope: WriteScope, expired: boolean): void {
  if (scope !== channelWriteScope.value || (!expired && !scope.expired)) return
  if (scope.key && scope.expired !== expired) {
    if (expired) safeSet(scope.key, '1')
    else safeRemove(scope.key)
  }
  // Repeated expiry also invalidates channel reads that are still in flight.
  channelWriteScope.value = { ...scope, expired }
}

export const activeBaseUrl = computed<string>(() => activeChannelEntry.value?.baseUrl ?? '')

export function getActiveBaseUrl(): string {
  return activeBaseUrl.value
}

/**
 * Resolves the Admin Console URL for the currently active channel server.
 * Same-origin returns `/admin/` (or `/admin/<subpath>`), while a remote
 * cross-origin self-host returns `${baseUrl}/admin/...`.
 * NEVER embeds any Bearer token in URL query or hash!
 */
export function resolveActiveAdminUrl(subpath = ''): string {
  const cleanSub = subpath.replace(/^\/+/, '')
  const suffix = cleanSub ? `/admin/${cleanSub}` : '/admin/'
  const base = getActiveBaseUrl()
  if (!base) return suffix
  return `${base.replace(/\/+$/, '')}${suffix}`
}

export function getActiveChannelEntry(): JoinedChannelEntry | null {
  return activeChannelEntry.value
}

export function findJoinedChannelById(id: string): JoinedChannelEntry | null {
  return joinedChannels.value.find((c) => c.id === id) ?? null
}

export function upsertJoinedChannel(entry: Omit<JoinedChannelEntry, 'id'> & { id?: string }): JoinedChannelEntry {
  const normBase = normalizeServerBaseUrl(entry.baseUrl)
  const id = entry.id || buildRegistryEntryId(entry.hostMode, normBase, entry.channelId)
  const normalized: JoinedChannelEntry = {
    ...entry,
    id,
    baseUrl: normBase,
    name: entry.name.trim() || 'Tinadec Channel',
    description: entry.description ?? '',
    online: entry.online !== false,
    lastError: entry.lastError ?? null,
    unreadCount: entry.unreadCount ?? 0,
  }
  const idx = joinedChannels.value.findIndex((c) => c.id === id)
  if (idx >= 0) {
    joinedChannels.value = joinedChannels.value.map((c, i) => (i === idx ? { ...c, ...normalized } : c))
  } else {
    joinedChannels.value = [...joinedChannels.value, normalized]
  }
  persistChannels(joinedChannels.value)
  return normalized
}

export function setActiveChannelEntry(entryId: string): JoinedChannelEntry | null {
  const found = joinedChannels.value.find((c) => c.id === entryId) ?? null
  if (!found) return null
  activeChannelEntryId.value = found.id
  safeSet(ACTIVE_ENTRY_STORAGE_KEY, found.id)
  return found
}

export function updateChannelEntryStatus(
  entryId: string,
  patch: Partial<Pick<JoinedChannelEntry, 'online' | 'lastError' | 'unreadCount' | 'name' | 'description' | 'avatarUrl' | 'accessToken' | 'refreshToken' | 'channelId' | 'spaceId' | 'displayName' | 'handle'>>,
): void {
  const idx = joinedChannels.value.findIndex((c) => c.id === entryId)
  if (idx < 0) return
  const current = joinedChannels.value[idx]!
  if (Object.keys(patch).every((key) => current[key as keyof typeof patch] === patch[key as keyof typeof patch])) return
  joinedChannels.value = joinedChannels.value.map((c, i) => (i === idx ? { ...c, ...patch } : c))
  persistChannels(joinedChannels.value)
}

/** A single sign-in may back several cloud workspaces. Persist rotations as one update. */
export function syncChannelCredentials(
  baseUrl: string,
  userId: string,
  accessToken: string,
  refreshToken: string,
  previousRefreshToken?: string,
): void {
  let changed = false
  const next = joinedChannels.value.map((entry) => {
    if (entry.baseUrl !== baseUrl || entry.userId !== userId ||
        (previousRefreshToken !== undefined && entry.refreshToken !== previousRefreshToken) ||
        (entry.accessToken === accessToken && entry.refreshToken === refreshToken)) return entry
    changed = true
    return { ...entry, accessToken, refreshToken }
  })
  if (changed) {
    joinedChannels.value = next
    persistChannels(next)
  }
}

export function removeJoinedChannel(entryId: string): void {
  joinedChannels.value = joinedChannels.value.filter((c) => c.id !== entryId)
  persistChannels(joinedChannels.value)
  if (activeChannelEntryId.value === entryId) {
    const next = joinedChannels.value[0]?.id ?? ''
    activeChannelEntryId.value = next
    if (next) safeSet(ACTIVE_ENTRY_STORAGE_KEY, next)
    else safeRemove(ACTIVE_ENTRY_STORAGE_KEY)
  }
}

export function clearChannelRegistry(): void {
  joinedChannels.value = []
  activeChannelEntryId.value = ''
  safeRemove(REGISTRY_STORAGE_KEY)
  safeRemove(ACTIVE_ENTRY_STORAGE_KEY)
}

export function reloadChannelRegistryFromStorage(): void {
  joinedChannels.value = readStoredChannels()
  activeChannelEntryId.value = safeGet(ACTIVE_ENTRY_STORAGE_KEY) ?? ''
}
