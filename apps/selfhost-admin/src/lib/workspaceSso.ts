/**
 * Same-origin workspace SSO storage bridge between TinadecDenv Client Web (`/`)
 * and Self-Host Admin Console (`/admin/`).
 *
 * Reads/refreshes/clears the exact same-origin `localStorage` keys written by
 * `apps/client-web` (`denv_access_token`, `denv_refresh_token`, `denv_joined_channels_v1`)
 * so an authenticated Owner/Admin never hits a redundant `/admin/` login gate
 * or spawns a duplicate `Self-Host Admin Console` session.
 */

export const SHARED_ACCESS_TOKEN_KEY = 'denv_access_token'
export const SHARED_REFRESH_TOKEN_KEY = 'denv_refresh_token'
export const SHARED_USER_ID_KEY = 'denv_user_id'
export const SHARED_REGISTRY_KEY = 'denv_joined_channels_v1'

interface StoredChannelEntry {
  id?: string
  baseUrl?: string
  accessToken?: string
  refreshToken?: string
  userId?: string
  handle?: string
  displayName?: string
  [key: string]: unknown
}

export interface WorkspaceSsoTokens {
  accessToken: string | null
  refreshToken: string | null
  handle: string | null
  displayName: string | null
  registryEntryId: string | null
}

function getStorage(): Storage | null {
  try {
    if (typeof window === 'undefined' || !window.localStorage) return null
    return window.localStorage
  } catch {
    return null
  }
}

function currentOrigin(): string {
  try {
    if (typeof window === 'undefined' || !window.location?.origin) return ''
    return window.location.origin.replace(/\/+$/, '').toLowerCase()
  } catch {
    return ''
  }
}

export function isSameOriginBaseUrl(baseUrl?: string | null): boolean {
  const trimmed = (baseUrl ?? '').trim()
  if (!trimmed) return true
  const cur = currentOrigin()
  if (!cur) return false
  try {
    const normalized = new URL(trimmed).origin.replace(/\/+$/, '').toLowerCase()
    return normalized === cur
  } catch {
    return trimmed.replace(/\/+$/, '').toLowerCase() === cur
  }
}

function parseRegistry(storage: Storage): StoredChannelEntry[] {
  const raw = storage.getItem(SHARED_REGISTRY_KEY)
  if (!raw) return []
  try {
    const parsed = JSON.parse(raw) as unknown
    return Array.isArray(parsed) ? (parsed as StoredChannelEntry[]) : []
  } catch {
    return []
  }
}

export function readSameOriginWorkspaceTokens(): WorkspaceSsoTokens {
  const storage = getStorage()
  if (!storage) {
    return {
      accessToken: null,
      refreshToken: null,
      handle: null,
      displayName: null,
      registryEntryId: null,
    }
  }

  const entries = parseRegistry(storage)
  const sameOriginEntry =
    entries.find(
      (entry) =>
        isSameOriginBaseUrl(entry.baseUrl) &&
        Boolean(entry.accessToken?.trim() || entry.refreshToken?.trim()),
    ) ?? entries.find((entry) => isSameOriginBaseUrl(entry.baseUrl))

  const directAccess = storage.getItem(SHARED_ACCESS_TOKEN_KEY)?.trim() || null
  const directRefresh = storage.getItem(SHARED_REFRESH_TOKEN_KEY)?.trim() || null
  const entryAccess = sameOriginEntry?.accessToken?.trim() || null
  const entryRefresh = sameOriginEntry?.refreshToken?.trim() || null

  return {
    accessToken: directAccess ?? entryAccess,
    refreshToken: directRefresh ?? entryRefresh,
    handle: sameOriginEntry?.handle?.trim() || null,
    displayName: sameOriginEntry?.displayName?.trim() || null,
    registryEntryId: sameOriginEntry?.id ?? null,
  }
}

export function writeRefreshedWorkspaceTokens(
  accessToken: string,
  refreshToken?: string | null,
): void {
  const storage = getStorage()
  if (!storage) return
  try {
    storage.setItem(SHARED_ACCESS_TOKEN_KEY, accessToken)
    if (refreshToken && refreshToken.trim()) {
      storage.setItem(SHARED_REFRESH_TOKEN_KEY, refreshToken.trim())
    }

    const entries = parseRegistry(storage)
    let modified = false
    const updated = entries.map((entry) => {
      if (!isSameOriginBaseUrl(entry.baseUrl)) return entry
      modified = true
      return {
        ...entry,
        accessToken,
        refreshToken:
          refreshToken && refreshToken.trim() ? refreshToken.trim() : entry.refreshToken ?? '',
      }
    })
    if (modified) {
      storage.setItem(SHARED_REGISTRY_KEY, JSON.stringify(updated))
    }
  } catch {
    // Ignore private-mode / quota storage failures.
  }
}

export function clearSharedWorkspaceTokens(expected?: WorkspaceSsoTokens): void {
  const storage = getStorage()
  if (!storage) return
  if (expected) {
    const current = readSameOriginWorkspaceTokens()
    if (
      current.accessToken !== expected.accessToken ||
      current.refreshToken !== expected.refreshToken ||
      current.registryEntryId !== expected.registryEntryId
    ) {
      return
    }
  }
  try {
    storage.removeItem(SHARED_ACCESS_TOKEN_KEY)
    storage.removeItem(SHARED_REFRESH_TOKEN_KEY)
    storage.removeItem(SHARED_USER_ID_KEY)

    const entries = parseRegistry(storage)
    let modified = false
    const updated = entries.map((entry) => {
      if (!isSameOriginBaseUrl(entry.baseUrl)) return entry
      if (!entry.accessToken && !entry.refreshToken) return entry
      modified = true
      return {
        ...entry,
        accessToken: '',
        refreshToken: '',
        online: false,
      }
    })
    if (modified) {
      storage.setItem(SHARED_REGISTRY_KEY, JSON.stringify(updated))
    }
  } catch {
    // Ignore storage failures.
  }
}
