import { computed, ref } from 'vue'
import { createRestClient } from '@denv/ui-core/adapter'
import type {
  DmListResponse,
  DmMessagesPageResponse,
  FriendsListResponse,
  PublicDirectoryResponse,
  TodayInboxResponse,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, officialBaseUrl, session } from './client'
import { recordError } from './probe'
import { setupStatus } from './sessionBoot'

/**
 * Friends and cross-server Global DMs are hosted by Official Hub (denv-official),
 * with same-origin fallback when running an isolated local dev selfhost.
 */
const officialBase = officialBaseUrl()
export const officialAvailable = true

function resolveOfficialHubBaseUrl(): string {
  const mode = setupStatus.value?.host_mode
  if (mode === 'official_cloud' || mode === 'official') {
    return ''
  }
  const configured = (setupStatus.value?.official_url || officialBaseUrl() || '').trim()
  if (configured && typeof window !== 'undefined') {
    try {
      const origin = window.location.origin.replace(/\/+$/, '')
      if (configured.replace(/\/+$/, '').toLowerCase() === origin.toLowerCase()) {
        return ''
      }
    } catch {
      // ignore
    }
  }
  return configured.replace(/\/+$/, '')
}

function getOfficialHubClient() {
  const target = resolveOfficialHubBaseUrl()
  if (target === officialBase) return official
  return createRestClient({
    baseUrl: target,
    getAccessToken: () => session.accessToken,
  })
}

export const official = createRestClient({
  baseUrl: officialBase,
  getAccessToken: () => session.accessToken,
})

const EMPTY_TODAY: TodayInboxResponse = {
  mentions: [],
  pending_approvals: [],
  due_today_tasks: [],
  updated_at: 0,
}

export const today = ref<TodayInboxResponse>(EMPTY_TODAY)
export const friends = ref<FriendsListResponse | null>(null)
export const dms = ref<DmListResponse | null>(null)
export const dmMessages = ref<DmMessagesPageResponse | null>(null)
export const directory = ref<PublicDirectoryResponse | null>(null)
export const officialError = ref<string | null>(null)

export const todayItems = computed(() => [
  ...today.value.mentions,
  ...today.value.pending_approvals,
  ...today.value.due_today_tasks,
])

export const homeBadgeCount = computed(() => todayItems.value.length)

function isTodayInbox(value: unknown): value is TodayInboxResponse {
  if (typeof value !== 'object' || value === null) return false
  const candidate = value as Record<string, unknown>
  return Array.isArray(candidate.mentions) && Array.isArray(candidate.pending_approvals)
}

function describe(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export async function loadToday(): Promise<void> {
  if (!session.accessToken) {
    today.value = EMPTY_TODAY
    return
  }
  try {
    const data = await adapter.command({ op: 'cache.get_today_inbox', channel_id: '', data: {} })
    if (isTodayInbox(data)) today.value = data
  } catch {
    // Worker cache is optional in browser-only sessions.
  }
}

export async function loadFriends(): Promise<void> {
  if (!session.accessToken) {
    friends.value = null
    return
  }
  try {
    friends.value = await getOfficialHubClient().call<FriendsListResponse>('FriendsList')
    officialError.value = null
  } catch (err: unknown) {
    friends.value = null
    officialError.value = describe(err)
  }
}

export async function loadDms(): Promise<void> {
  if (!session.accessToken) {
    dms.value = null
    return
  }
  try {
    dms.value = await getOfficialHubClient().call<DmListResponse>('DmsList')
    officialError.value = null
  } catch (err: unknown) {
    dms.value = null
    officialError.value = describe(err)
  }
}

export async function loadDmMessages(dmId: string): Promise<void> {
  if (!session.accessToken) {
    dmMessages.value = null
    return
  }
  try {
    dmMessages.value = await getOfficialHubClient().call<DmMessagesPageResponse>('DmMessagesList', {
      path: { id: dmId },
    })
    officialError.value = null
  } catch (err: unknown) {
    dmMessages.value = null
    officialError.value = describe(err)
  }
}

export async function acceptFriendRequest(requestId: string): Promise<void> {
  if (!session.accessToken) return
  await getOfficialHubClient().call('FriendsRequestUpdate', {
    path: { id: requestId },
    body: { action: 'accept' },
  })
  await loadFriends()
}

export async function loadDirectory(query?: string): Promise<void> {
  if (!session.accessToken) {
    directory.value = null
    return
  }
  try {
    directory.value = await getOfficialHubClient().call<PublicDirectoryResponse>('DirectoryPublic', {
      query: query === undefined || query === '' ? undefined : { q: query },
    })
    officialError.value = null
  } catch (err: unknown) {
    directory.value = null
    recordError('directory_public_failed', describe(err))
  }
}
