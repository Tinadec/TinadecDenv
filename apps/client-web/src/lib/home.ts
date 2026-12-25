import { computed, ref, shallowRef, watch } from 'vue'
import type { DmListResponse, FriendsListResponse, PublicDirectoryResponse } from '@denv/ui-core/generated/contracts.gen'
import { activeChannelEntry, channelScope, joinedChannels, type JoinedChannelEntry } from './channelRegistry'
import { officialAccount } from './client'
import {
  ApiRequestError,
  getActionInboxApi,
  listConversations,
  markInboxReadApi,
  requestJson,
  type ActionInboxCategory,
  type ActionInboxItemDto,
  type ConversationDetailDto,
} from './realApi'

export interface HomeActivity {
  key: string
  entryId: string
  scope: string
  timestamp: number
  title: string
  preview: string
  unread: number
  conversationId?: string
  item?: ActionInboxItemDto
}

interface WorkspaceFeed {
  activities: HomeActivity[]
  unread: number
  error?: 'login' | 'unavailable'
}

export const feeds = shallowRef<Record<string, WorkspaceFeed>>({})
export const feedLoading = ref(false)
export const todayItems = computed(() => Object.values(feeds.value).flatMap((feed) => feed.activities)
  .sort((a, b) => b.timestamp - a.timestamp || a.key.localeCompare(b.key)))
export const homeBadgeCount = computed(() => Object.values(feeds.value).reduce((count, feed) => count + feed.unread, 0))

function target(entry: JoinedChannelEntry) {
  return { baseUrl: entry.baseUrl, token: entry.accessToken, channelId: entry.channelId }
}

export const inboxBadgeCount = computed(() => feeds.value[activeChannelEntry.value?.id ?? '']?.unread ?? 0)

export function inboxActivity(entry: JoinedChannelEntry, item: ActionInboxItemDto): HomeActivity {
  return {
    key: `${entry.id}:inbox:${item.item_id}`,
    entryId: entry.id,
    scope: channelScope(entry),
    title: item.title,
    preview: item.preview,
    timestamp: item.created_at,
    unread: item.read ? 0 : 1,
    conversationId: item.conversation_id,
    item,
  }
}

function conversationActivity(entry: JoinedChannelEntry, conv: ConversationDetailDto): HomeActivity {
  return {
    key: `${entry.id}:conversation:${conv.id}`,
    entryId: entry.id,
    scope: channelScope(entry),
    title: conv.title,
    preview: conv.last_preview_text ?? '',
    timestamp: conv.last_message_at ?? conv.updated_at,
    unread: conv.muted ? 0 : Math.max(0, conv.last_seq - conv.read_seq),
    conversationId: conv.id,
  }
}

type InboxSelection = ActionInboxItemDto | ActionInboxCategory | 'all'
function matchesSelection(item: ActionInboxItemDto, selection: InboxSelection): boolean {
  return typeof selection === 'string'
    ? selection === 'all' || item.category === selection
    : item.item_id === selection.item_id
}

// Only retain confirmations for the lifetime of the overlapping Today request.
const readsDuringLoad = new Map<string, InboxSelection[]>()
export const activityRead = shallowRef<Record<string, number>>({})

let feedGeneration = 0
let pendingFeed: Promise<void> | undefined
function feedScope() {
  return JSON.stringify(joinedChannels.value.map(channelScope))
}

watch(feedScope, () => {
  feedGeneration++
  readsDuringLoad.clear()
  activityRead.value = {}
  pendingFeed = undefined
  feedLoading.value = false
  feeds.value = {}
}, { flush: 'sync' })

/** Read each workspace directly. Never forward a self-hosted preview to the hub. */
export function loadToday(refresh = false): Promise<void> {
  if (pendingFeed && !refresh) return pendingFeed
  const gen = ++feedGeneration
  feedLoading.value = true
  const requests = joinedChannels.value.map(async (entry) => {
    const opts = { ...target(entry), signal: AbortSignal.timeout(12_000) }
    const snapshot = feeds.value[entry.id]
    const reads: InboxSelection[] = []
    readsDuringLoad.set(entry.id, reads)
    const [inbox, recent] = await Promise.allSettled([
      getActionInboxApi({ limit: 40 }, opts),
      listConversations(opts),
    ])
    if (gen !== feedGeneration) return
    readsDuringLoad.delete(entry.id)
    const activities: HomeActivity[] = []
    const covered = new Set<string>()
    if (inbox.status === 'fulfilled') {
      for (const item of inbox.value.items ?? []) {
        if (item.conversation_id && item.message_seq) covered.add(`${item.conversation_id}:${item.message_seq}`)
        if (!item.read && reads.some((selection) => matchesSelection(item, selection))) item.read = true
        activities.push(inboxActivity(entry, item))
      }
    }
    if (recent.status === 'fulfilled') {
      for (const conv of recent.value.items ?? []) {
        if (conv.archived || !conv.last_seq || covered.has(`${conv.id}:${conv.last_seq}`)) continue
        activities.push(conversationActivity(entry, conv))
      }
    }
    const failure = [inbox, recent].find((res) => res.status === 'rejected')
    const error = failure && (failure.reason instanceof ApiRequestError && failure.reason.status === 401 ? 'login' : 'unavailable')
    // A read may finish while the slower conversation list is still in flight.
    const current = feeds.value[entry.id]
    let unread = inbox.status === 'fulfilled' ? inbox.value.unread_count ?? 0 : current?.unread ?? 0
    if (current && current !== snapshot) unread = current.unread
    feeds.value = { ...feeds.value, [entry.id]: { activities, error, unread } }
  })
  pendingFeed = Promise.all(requests).then(() => {}).finally(() => {
    if (gen !== feedGeneration) return
    feedLoading.value = false
    pendingFeed = undefined
  })
  return pendingFeed
}

export function setInboxCount(entry: JoinedChannelEntry, unread: number) {
  const current = feeds.value[entry.id]
  if (current?.unread === unread) return
  feeds.value = { ...feeds.value, [entry.id]: current ? { ...current, unread } : { activities: [], unread } }
}

export async function markInboxSelection(entry: JoinedChannelEntry, selection: InboxSelection) {
  const scope = channelScope(entry)
  const result = await markInboxReadApi(typeof selection === 'string'
    ? { mark_all: true, category: selection === 'all' ? undefined : selection }
    : { item_ids: [selection.item_id] }, { ...target(entry), signal: AbortSignal.timeout(12_000) })
  if (!joinedChannels.value.some((ch) => channelScope(ch) === scope)) return result
  readsDuringLoad.get(entry.id)?.push(selection)
  const current = feeds.value[entry.id]
  const activities = current?.activities.map((row) => {
    if (!row.item || !row.unread) return row
    return matchesSelection(row.item, selection) ? { ...row, unread: 0, item: { ...row.item, read: true } } : row
  }) ?? []
  feeds.value = { ...feeds.value, [entry.id]: { ...current, activities, unread: result.unread_count } }
  return result
}

export async function markActivityRead(activity: HomeActivity): Promise<void> {
  if (!activity.item || !activity.unread) return
  const entry = joinedChannels.value.find((ch) => channelScope(ch) === activity.scope)
  if (!entry) return
  await markInboxSelection(entry, activity.item)
  if (joinedChannels.value.some((ch) => channelScope(ch) === activity.scope)) {
    activityRead.value = { ...activityRead.value, [activity.scope]: (activityRead.value[activity.scope] ?? 0) + 1 }
  }
}

export const friends = ref<FriendsListResponse | null>(null)
export const dms = ref<DmListResponse | null>(null)
export const directory = ref<PublicDirectoryResponse | null>(null)
export const officialError = ref<string | null>(null)
export const hubLoading = ref(false)
let hubGeneration = 0

watch(() => [officialAccount.value?.user.id, officialAccount.value?.baseUrl] as const, (next, prev) => {
  if (next[0] === prev[0] && next[1] === prev[1]) return
  hubGeneration++
  friends.value = null
  dms.value = null
  directory.value = null
  officialError.value = null
  hubLoading.value = false
}, { flush: 'sync' })

export function hubTarget() {
  const hub = officialAccount.value
  if (!hub) throw new Error('Sign in to Tinadec Official')
  return { baseUrl: hub.baseUrl, token: hub.accessToken, channelId: '' }
}

export async function loadHub(query?: string): Promise<void> {
  const gen = ++hubGeneration
  officialError.value = null
  if (!officialAccount.value && query === undefined) return
  hubLoading.value = true
  try {
    if (query !== undefined) {
      const account = officialAccount.value
      const options = account ? hubTarget() : { auth: false, baseUrl: '', channelId: '' }
      const data = await requestJson<PublicDirectoryResponse>(`/api/v1/directory/public?q=${encodeURIComponent(query.trim())}`, options)
      if (gen === hubGeneration) directory.value = data
    } else {
      const opts = hubTarget()
      const [people, chats] = await Promise.all([
        requestJson<FriendsListResponse>('/api/v1/friends', opts),
        requestJson<DmListResponse>('/api/v1/dms', opts),
      ])
      if (gen !== hubGeneration) return
      friends.value = people
      dms.value = chats
    }
  } catch (err) {
    if (gen === hubGeneration) officialError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (gen === hubGeneration) hubLoading.value = false
  }
}

export async function acceptFriendRequest(requestId: string): Promise<void> {
  try {
    await requestJson(`/api/v1/friends/requests/${encodeURIComponent(requestId)}`, {
      ...hubTarget(), method: 'PUT', body: { action: 'accept' },
    })
    await loadHub()
  } catch (err) {
    officialError.value = err instanceof Error ? err.message : String(err)
  }
}
