import { defineStore } from 'pinia'
import { computed, onScopeDispose, ref, watch } from 'vue'
import {
  ChatStyleValues,
  WireChannel,
  WireOp,
  type AgentDispatchDto,
  type AgentProfileDto,
  type ChannelDto,
  type ChatStyle,
  type ConversationDto,
  type ConversationKind,
  type ConversationVisibility,
  type MessageDto,
  type ReactionToggleDto,
  type ThreadResponse,
  type WorkItemDto,
} from '@denv/ui-core/generated/contracts.gen'
import {
  defaultChatLayoutForKind,
  resolveConversationStyleKind,
  toggleReactionList,
  type ChatAuthorProfile,
  type ChatComposerAttachment,
  type ChatMessageAttachment,
  type ChatMessageReaction,
  type ChatMirroredTopicRef,
  type ChatQuotedMessage,
  type ChatTopicParticipant,
  type ChatTopicSummary,
  type ConversationStyleKind,
} from '@denv/chat-kit/layout'
import { clearChatDraft, clearChatDraftsByPrefix, listChatDraftKeysByPrefix } from '@denv/chat-kit/drafts'
import { dispatchIncomingNotification } from '../lib/desktopNotifier'
import type { ChatMentionCandidate } from '@denv/chat-kit/mentions'
import type { DenvAvatarEntityKind } from '@denv/chat-kit/avatar'
import {
  activeChannelEntry,
  channelScope,
  activeChannelEntryId,
  findJoinedChannelById,
  getActiveBaseUrl,
  joinedChannels,
  setActiveChannelEntry,
  updateChannelEntryStatus,
} from '../lib/channelRegistry'
import { adapter, channelBearer, deviceId, renewSession, session, startAdapter, stopAdapter } from '../lib/client'
import { globalHumanMembers, refreshGlobalDirectory } from '../lib/globalDirectory'
import {
  getActiveCacheScope,
  buildScopePrefix,
  clientMessageKey,
  getScopedConversations,
  listScopedConversationIds,
  getScopedMessages,
  getScopedOutboxRecord,
  getScopedSyncCursor,
  clearConversationData,
  putScopedConversation,
  isMessageAck,
  mergeScopedMessages,
  putScopedConversations,
  putScopedMessages,
  putScopedSyncCursor,
  type CacheScope,
} from '../lib/localCacheDb'
import {
  clearOfficeBridgeState,
  loadOfficeBridgeState,
  setOfficeBridgeCallbacks,
  startOfficeBridgeEvents,
  stopOfficeBridgeEvents,
  syncedCompanions,
  type SyncedCompanionDto,
} from '../lib/officeBridge'
import {
  dispatchUnifiedFileTransfer,
  fetchStorageTransferPolicy,
  shouldAttemptDirectTransfer,
} from '../lib/p2pTransfer'
import {
  CATCHUP_GAP_THRESHOLD,
  classifyJumpResult,
  configureOutboxCallbacks,
  enqueueScopedOutboxMessage,
  markOutboxAcked,
  outboxGapReloadNotice,
  outboxPending,
  pauseConversationSends,
  pauseReadOnlySends,
  refreshOutbox,
  sendQueuedOutboxNow,
  replayScopedOutbox,
  stopOutboxAndPurgeScope,
  stopOutboxReplay,
  type JumpMessageResult,
} from '../lib/outbox'
import { usePrefs, type DetailViewMode } from '../lib/prefs'
import { recordError } from '../lib/probe'
import {
  ApiRequestError,
  addConversationMembers,
  createConversation,
  createDirectDm,
  createSpace,
  getAuthMe,
  getConversationDetail,
  getConversationThread,
  getPrimaryChannel,
  conversationMemberKey,
  confirmedConversationDeletions,
  deleteConversation,
  isGlobalDmConversationId,
  listConversationMembers,
  listConversationMessages,
  listConversations,
  listWorkerAgents,
  listDirectoryMembers,
  listSpaces,
  patchConversation,
  patchChannelProfile,
  patchMessage,
  pinMessage,
  postConversationMessage,
  postConversationReadAck,
  putConversationNotificationPref,
  putConversationPinned,
  recallMessage,
  removeConversationMember,
  resolveMediaAssetUrl,
  toggleMessageReaction,
  unpinMessage,
  updateDirectoryMemberPrefs,
  uploadChannelAvatar,
  uploadConversationAvatar,
  type CompanionPolicy,
  type ConversationDetailDto,
  type ConversationMemberDetailDto,
  type ConversationNotificationPref,
  type DirectoryMemberDto,
} from '../lib/realApi'
import {
  currentAuthUser,
  currentBaseRole,
  currentAvatarLocked,
  currentIsOpsAdmin,
  currentRoleTagIds,
  setupStatus,
} from '../lib/sessionBoot'
import { useUserProfile } from '../lib/userProfile'
import {
  onWireEvent,
  sendWireFrame,
} from '../lib/wireClient'
import { beginPolicyLoad, noteExpiredHello, readonly } from '../lib/perm'
import { loadWorkViews, workItems } from '../lib/work'
import { loadProjects } from '../lib/projects'
import {
  activeWorkThreadId,
  handleNodeBusRealtimeEvent,
  loadConversationWorkThreads,
  loadSpaceCatalog,
} from '../lib/workThreads'

export type DenvMainView = 'chat' | 'board' | 'work' | 'canvas' | 'automation' | 'members' | 'manage' | 'home' | 'inbox'
export type ChannelManageTabKey = 'general' | 'members' | 'groups' | 'invites' | 'permissions' | 'governance'
export type TopicViewMode = 'closed' | DetailViewMode
export type WorkItemDetailViewMode = 'closed' | DetailViewMode

export interface DenvSpace {
  id: string
  name: string
  kind: 'home' | 'channel'
  description?: string
  avatarUrl?: string
  hostMode?: 'selfhost' | 'official'
  baseUrl?: string
  online?: boolean
  lastError?: string | null
}

export type WorkspaceQuoteRef = ChatQuotedMessage
export type WorkspaceReactionEntry = ChatMessageReaction
export type WorkspaceAttachment = ChatMessageAttachment | ChatComposerAttachment

export type MessageDeliveryStatus = 'pending' | 'sent' | 'failed'

export interface MessageDeliveryState {
  messageId: string
  queueId?: string
  enqueueFailed?: boolean
  clientMsgId: string
  conversationId: string
  threadRootId?: string
  replyToId?: string
  body: string
  previewText: string
  payloadJson: Record<string, unknown>
  rawAttachments?: readonly WorkspaceAttachment[]
  topicTitle?: string
  status: MessageDeliveryStatus
  error?: string
}

export interface TypingUserEntry {
  userId: string
  displayName: string
  expiresAt: number
}

function styleStorageKey(channelId: string): string {
  return `denv_chat_style_${channelId}`
}

function channelKindStyleStorageKey(channelId: string, kind: ConversationStyleKind): string {
  return `denv_chat_style_${channelId}_${kind}`
}

function kindStyleStorageKey(kind: ConversationStyleKind): string {
  return `denv_chat_style_kind_${kind}`
}

const TOPIC_TITLES_STORAGE_KEY = 'denv_topic_titles_v1'
const USER_AVATAR_STORAGE_KEY = 'denv_user_avatar'
const ACTIVE_SPACE_STORAGE_KEY = 'denv_active_space_v1'
const ACTIVE_CONV_STORAGE_KEY = 'denv_active_conv_v1'

function safeStorageGet(key: string): string | null {
  try {
    return typeof window !== 'undefined' ? window.localStorage.getItem(key) : null
  } catch {
    return null
  }
}

function safeStorageSet(key: string, value: string): void {
  try {
    if (typeof window !== 'undefined') window.localStorage.setItem(key, value)
  } catch {
    // Private mode / quota exceeded.
  }
}

function safeStorageRemove(key: string): void {
  try {
    if (typeof window !== 'undefined') window.localStorage.removeItem(key)
  } catch {
    // Ignore storage error.
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}


function isChatStyle(value: string | null): value is ChatStyle {
  return value !== null && (ChatStyleValues as readonly string[]).includes(value)
}

function loadKindDefaults(): Record<ConversationStyleKind, ChatStyle> {
  const dmRaw = safeStorageGet(kindStyleStorageKey('dm'))
  const groupRaw = safeStorageGet(kindStyleStorageKey('group'))
  return {
    dm: isChatStyle(dmRaw) ? dmRaw : defaultChatLayoutForKind('dm'),
    group: isChatStyle(groupRaw) ? groupRaw : defaultChatLayoutForKind('group'),
  }
}

function loadTopicTitles(): Record<string, string> {
  const raw = safeStorageGet(TOPIC_TITLES_STORAGE_KEY)
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    if (isRecord(parsed)) {
      const merged: Record<string, string> = {}
      for (const [key, val] of Object.entries(parsed)) {
        if (typeof val === 'string' && val.trim()) merged[key] = val.trim()
      }
      return merged
    }
  } catch {
    // Corrupted JSON falls back cleanly.
  }
  return {}
}

export const useWorkspaceStore = defineStore('workspace', () => {
  const spaces = ref<DenvSpace[]>([{ id: 'home', name: 'Home', kind: 'home' }])
  const channels = ref<ChannelDto[]>([])
  const conversations = ref<ConversationDetailDto[]>([])
  const messages = ref<MessageDto[]>([])
  const workerAgents = ref<AgentProfileDto[]>([])
  const directoryMembers = ref<DirectoryMemberDto[]>([])
  const directoryGroups = ref<string[]>([])
  const conversationMembersByConvId = ref<Record<string, ConversationMemberDetailDto[]>>({})
  const principals = ref<Record<string, string>>({})
  const principalAvatars = ref<Record<string, string>>({})
  const styleOverrides = ref<Record<string, ChatStyle>>({})
  const channelKindOverrides = ref<Record<string, ChatStyle>>({})
  const kindStyleDefaults = ref<Record<ConversationStyleKind, ChatStyle>>(loadKindDefaults())

  const activeSpaceId = ref<string>('home')
  const activeConvId = ref<string>('')
  const activeCanvasBoardId = ref<string>('brd_space_default')
  const mainView = ref<DenvMainView>('chat')
  const convFilter = ref<string>('')
  const hydrating = ref(false)
  const homeTab = ref<'today' | 'directory' | 'friends' | 'discovery'>('today')
  const messageLoads = new Map<string, Promise<void>>()
  const pendingReads = new Map<string, number>()
  type Preference = boolean | ConversationNotificationPref
  interface PreferenceWrite {
    confirmed: Preference
    revision: number
    pending?: Promise<boolean>
    reconcile?: boolean
  }
  interface ConversationChanges {
    pin?: PreferenceWrite
    notifications?: PreferenceWrite
    inserted?: number
    metadata?: number
    members?: number
  }
  let conversationRevision = 0
  const changes = new Map<string, ConversationChanges>()
  let lastList = 0
  let deletionRequest: AbortController | undefined
  type Removal = 'absent' | 'archived' | 'left' | 'deleted'
  const unavailable = new Map<string, { since: number; reason: Removal }>()
  // A confirmed departure can outlive a temporary removal from the list.
  const leavingConversations = new Map<string, symbol>()
  function changeFor(id: string): ConversationChanges {
    let state = changes.get(id)
    if (!state) changes.set(id, state = {})
    return state
  }

  function confirmedConversation(conv: ConversationDetailDto): ConversationDetailDto {
    const state = changes.get(conv.id)
    if (!state?.pin?.pending && !state?.notifications?.pending) return conv
    const saved = { ...conv }
    if (state.pin?.pending) saved.pinned = Boolean(state.pin.confirmed)
    if (state.notifications?.pending) {
      saved.notification_pref = state.notifications.confirmed as ConversationNotificationPref
      saved.muted = saved.notification_pref === 'muted'
      if (saved.muted) saved.mention_unread = 0
    }
    return saved
  }

  function cacheConversation(conv: ConversationDetailDto): void {
    if (!session.accessToken || unavailable.has(conv.id)) return
    void putScopedConversation(currentScope(), confirmedConversation(conv)).catch((err) => {
      recordError('conversation_cache_write_failed', err instanceof Error ? err.message : String(err))
    })
  }
  // A confirmed send may arrive before its predecessor, or behind an unseen peer.
  const ownReceipts = new Map<string, Set<number>>()
  // The timeline and each topic are sparse views of the same conversation sequence.
  const seenMessages = new Map<string, Set<number>>()
  const messageStates = ref<Record<string, 'loading' | 'loaded' | 'error'>>({})
  const messagesLoading = computed(() => messageStates.value[activeConvId.value] === 'loading')
  const messagesFailed = computed(() => messageStates.value[activeConvId.value] === 'error')
  const workspaceError = ref<string | null>(null)
  const hasMoreBeforeByConvId = ref<Record<string, boolean>>({})
  const loadingOlderByConvId = ref<Record<string, boolean>>({})
  const lastJumpNotice = ref<string | null>(null)

  const thread = ref<ThreadResponse | null>(null)
  const threadRootId = ref<string | null>(null)
  const threadError = ref<string | null>(null)
  const topicViewMode = ref<TopicViewMode>('closed')
  const activeWorkItemId = ref<string | null>(null)
  const workItemViewMode = ref<WorkItemDetailViewMode>('closed')
  const workItemReturnView = ref<DenvMainView>('chat')
  const manageReturnView = ref<DenvMainView>('chat')
  const manageInitialTab = ref<ChannelManageTabKey>('general')
  const savedChatScrollTopByConv = ref<Record<string, number>>({})
  const localThreadReplies = ref<Record<string, MessageDto[]>>({})
  const topicTitles = ref<Record<string, string>>(loadTopicTitles())
  const mirroredTopicRefs = ref<Record<string, ChatMirroredTopicRef>>({})
  const quotedMessage = ref<WorkspaceQuoteRef | null>(null)
  const editingMessageId = ref<string | null>(null)
  const messageDeliveryById = ref<Record<string, MessageDeliveryState>>({})
  const typingUsersByConvId = ref<Record<string, TypingUserEntry[]>>({})
  let lastTypingSentAt = 0
  let typingCleanupTimer: ReturnType<typeof setInterval> | null = null

  const activeFailures = computed<MessageDeliveryState[]>(() => {
    const id = activeConvId.value
    const failed: MessageDeliveryState[] = Object.values(messageDeliveryById.value).filter((d) => d.conversationId === id && d.status === 'failed')
    if (!id || !outboxPending.value.length) return failed
    const scope = currentScope()
    for (const row of outboxPending.value) {
      if (row.conversation_id !== id || row.user_id !== scope.userId || row.channel_id !== scope.channelId ||
          row.server_origin !== scope.serverOrigin || messageDeliveryById.value[row.local_id] ||
          !(row.status === 'permanent_failed' || (row.last_error && row.status !== 'sending'))) continue
      failed.push({
        messageId: row.local_id, queueId: row.queue_id, clientMsgId: row.client_msg_id,
        conversationId: id, threadRootId: row.thread_root_id, replyToId: row.reply_to_id,
        body: row.body, previewText: row.preview_text, payloadJson: row.payload_json,
        topicTitle: row.topic_title, status: 'failed', error: row.last_error,
      })
    }
    return failed
  })
  const failedActiveMessages = computed(() => activeFailures.value.filter((d) => !d.threadRootId))
  const failedActiveTopicReplies = computed(() =>
    activeFailures.value.filter((d) => d.threadRootId && d.threadRootId === threadRootId.value),
  )

  const selfUserId = computed(() => session.userId || currentAuthUser.value?.id || '')

  const primarySpaceId = computed(
    () => spaces.value.find((s) => s.kind !== 'home')?.id ?? channels.value[0]?.id ?? '',
  )

  function isRegistrySpaceKey(id: string | undefined): boolean {
    if (!id) return false
    return id.includes('::') || Boolean(findJoinedChannelById(id))
  }

  const activeChannelId = computed(() => {
    if (channels.value[0]?.id) return channels.value[0].id
    if (activeChannelEntry.value?.channelId) return activeChannelEntry.value.channelId
    return activeSpaceId.value === 'home' || isRegistrySpaceKey(activeSpaceId.value)
      ? ''
      : activeSpaceId.value
  })

  // Real backend `spaces.id` hydrated from the active server (e.g. `spc_...` or `chn_...`)
  const backendSpaceId = ref<string>('')

  // Canonical backend space_id (NEVER the client multi-server registry key `selfhost::...`)
  const activeBackendSpaceId = computed<string | undefined>(() => {
    if (backendSpaceId.value && !isRegistrySpaceKey(backendSpaceId.value)) {
      return backendSpaceId.value
    }
    if (activeChannelEntry.value?.spaceId && !isRegistrySpaceKey(activeChannelEntry.value.spaceId)) {
      return activeChannelEntry.value.spaceId
    }
    if (activeChannelId.value && !isRegistrySpaceKey(activeChannelId.value)) {
      return activeChannelId.value
    }
    if (activeSpaceId.value && activeSpaceId.value !== 'home' && !isRegistrySpaceKey(activeSpaceId.value)) {
      return activeSpaceId.value
    }
    return undefined
  })

  function syncSpacesFromRegistry(): void {
    const next: DenvSpace[] = [{ id: 'home', name: 'Home', kind: 'home' }]
    for (const ch of joinedChannels.value) {
      next.push({
        id: ch.id,
        name: ch.name,
        kind: 'channel',
        description: ch.description,
        avatarUrl: ch.avatarUrl,
        hostMode: ch.hostMode,
        baseUrl: ch.baseUrl,
        online: ch.online,
        lastError: ch.lastError,
      })
    }
    if (next.length > 1) {
      spaces.value = next
    }
  }

  watch(joinedChannels, () => {
    if (joinedChannels.value.length > 0) {
      syncSpacesFromRegistry()
    }
  }, { deep: true })

  function convBelongsToSpace(conv: ConversationDetailDto, spaceId: string): boolean {
    if (spaceId === 'home') return true
    // When spaceId is a multi-server registry entry, all loaded conversations belong to the active server/channel
    if (findJoinedChannelById(spaceId)) {
      return true
    }
    const convSpace = conv.space_id || conv.channel_id
    if (convSpace === spaceId) return true
    if (!conv.space_id && spaceId === primarySpaceId.value) return true
    return false
  }

  const visibleConversations = computed(() => {
    const needle = convFilter.value.trim().toLowerCase()
    return conversations.value.filter((c) => {
      if (c.archived) return false
      if (!convBelongsToSpace(c, activeSpaceId.value)) return false
      return needle === '' || c.title.toLowerCase().includes(needle)
    })
  })

  const activeConversation = computed<ConversationDetailDto | null>(
    () => conversations.value.find((c) => c.id === activeConvId.value) ?? null,
  )

  const activeConversationMembers = computed<ConversationMemberDetailDto[]>(
    () => conversationMembersByConvId.value[activeConvId.value] ?? activeConversation.value?.members ?? [],
  )

  const activeConversationStyleKind = computed<ConversationStyleKind>(() =>
    resolveConversationStyleKind(activeConversation.value?.kind),
  )

  const { prefs, setPref } = usePrefs()
  const { userProfile } = useUserProfile()

  const chatStyle = computed<ChatStyle>(() => {
    const channelId = activeChannelId.value || activeSpaceId.value
    const kind = activeConversationStyleKind.value
    const perChannelKind = channelKindOverrides.value[`${channelId}:${kind}`]
    if (perChannelKind) return perChannelKind
    const perChannel = styleOverrides.value[channelId]
    if (perChannel) return perChannel
    const prefDefault = kind === 'dm' ? prefs.value.dmDefaultChatStyle : prefs.value.groupDefaultChatStyle
    return prefDefault ?? kindStyleDefaults.value[kind] ?? defaultChatLayoutForKind(kind)
  })

  const activeMessages = computed(() =>
    messages.value
      .filter((m) => m.conversation_id === activeConvId.value && !m.thread_root_id)
      .slice()
      .sort((a, b) => a.seq - b.seq || a.created_at - b.created_at),
  )

  function isSelfSender(id: string): boolean {
    const me = selfUserId.value
    return Boolean(me && id === me)
  }

  function principalName(id: string): string {
    if (isSelfSender(id)) {
      if (userProfile.value.displayName.trim()) return userProfile.value.displayName.trim()
      if (currentAuthUser.value?.display_name) return currentAuthUser.value.display_name
    }
    const comp = syncedCompanions.value.find((c) => c.companion_id === id)
    if (comp?.name) return comp.name
    const worker = workerAgents.value.find((agent) => agent.id === id)
    if (worker) return worker.display_name || worker.handle
    const member = directoryMembers.value.find((m) => m.user_id === id)
    if (member?.display_name) return member.display_name
    return principals.value[id] ?? id
  }

  function principalKind(id: string, senderKind?: string): DenvAvatarEntityKind {
    if (senderKind === 'user') return 'user'
    if (
      senderKind === 'agent' ||
      senderKind === 'bot' ||
      id.startsWith('agt_') ||
      id.startsWith('cmp_') ||
      syncedCompanions.value.some((c) => c.companion_id === id)
    ) {
      return 'agent'
    }
    return 'user'
  }

  function principalAvatar(id: string): string | null {
    let raw: string | null = null
    if (isSelfSender(id)) {
      if (userProfile.value.avatar.trim()) raw = userProfile.value.avatar.trim()
    }
    if (!raw) {
      const comp = syncedCompanions.value.find((c) => c.companion_id === id)
      if (comp?.avatar) raw = comp.avatar
    }
    if (!raw) {
      const member = directoryMembers.value.find((m) => m.user_id === id)
      if (member?.avatar_url) raw = member.avatar_url
    }
    if (!raw) {
      raw = principalAvatars.value[id] ?? null
    }
    return raw ? resolveMediaAssetUrl(raw) : null
  }

  function setPrincipalAvatar(id: string, avatar: string | null): void {
    if (avatar) {
      principalAvatars.value = { ...principalAvatars.value, [id]: avatar }
    } else {
      const next = { ...principalAvatars.value }
      delete next[id]
      principalAvatars.value = next
    }
  }

  function resolveAuthorProfile(message: Pick<MessageDto, 'sender_id' | 'sender_kind'>): ChatAuthorProfile {
    return {
      id: message.sender_id,
      name: principalName(message.sender_id),
      avatar: principalAvatar(message.sender_id),
      kind: principalKind(message.sender_id, message.sender_kind),
    }
  }

  function syncPrincipalsFromCompanions(list: readonly SyncedCompanionDto[]): void {
    const nextNames = { ...principals.value }
    const nextAvatars = { ...principalAvatars.value }
    for (const c of list) {
      nextNames[c.companion_id] = c.name
      if (c.avatar) nextAvatars[c.companion_id] = c.avatar
    }
    principals.value = nextNames
    principalAvatars.value = nextAvatars
  }

  watch(syncedCompanions, (list) => {
    syncPrincipalsFromCompanions(list)
  }, { immediate: true })

  // Office and Worker messages share sender_kind=agent. Prefer the group roster,
  // and never guess a recipient when the same ID has both identities.
  function agentSenderKind(id: string): 'agent' | 'companion' | undefined {
    let worker = false
    let office = false
    for (const member of activeConversationMembers.value) {
      if ((member.member_id || member.companion_id || member.id) !== id) continue
      const kind = member.member_kind ?? member.kind
      if (kind === 'agent') worker = true
      if (kind === 'companion' || (!kind && member.companion_id)) office = true
    }
    if (!worker && !office) {
      worker = workerAgents.value.some((a) => a.id === id)
      office = syncedCompanions.value.some((c) => c.companion_id === id)
    }
    if (worker === office) return undefined
    return worker ? 'agent' : 'companion'
  }

  const chatAgents = computed(() => [
    ...syncedCompanions.value,
    ...workerAgents.value.map((agent) => ({
      companion_id: agent.id,
      member_kind: 'agent' as const,
      node_id: agent.worker_device_id,
      node_name: 'Worker',
      name: agent.display_name || agent.handle,
      avatar: '',
      role_summary: `@${agent.handle}`,
      online: undefined,
      paused: agent.state === 'disabled',
      sync_enabled: agent.state !== 'disabled',
    })),
  ])

  const mentionCandidates = computed<ChatMentionCandidate[]>(() => {
    const seen = new Set<string>()
    const candidates: ChatMentionCandidate[] = []

    for (const comp of chatAgents.value) {
      if (!comp.sync_enabled || seen.has(comp.companion_id)) continue
      seen.add(comp.companion_id)
      candidates.push({
        id: comp.companion_id,
        name: comp.name,
        avatar: comp.avatar || null,
        kind: 'agent',
        tagline: comp.online === undefined
          ? `Worker · ${comp.role_summary}`
          : `${comp.node_name || 'Office'} · ${comp.online && !comp.paused ? 'Online' : 'Offline'}`,
      })
    }

    // 2. Real org human members
    for (const member of directoryMembers.value) {
      if (isSelfSender(member.user_id) || seen.has(member.user_id)) continue
      seen.add(member.user_id)
      candidates.push({
        id: member.user_id,
        name: member.display_name || member.handle,
        avatar: member.avatar_url || null,
        kind: 'user',
        tagline: member.base_role || 'Member',
      })
    }

    // 3. Any extra known principals
    for (const [id, name] of Object.entries(principals.value)) {
      if (isSelfSender(id) || seen.has(id)) continue
      seen.add(id)
      const kind = principalKind(id)
      candidates.push({
        id,
        name,
        avatar: principalAvatar(id),
        kind,
        tagline: kind === 'agent' ? 'Companion' : 'Member',
      })
    }
    return candidates
  })

  function hydrateStyleOverridesForChannels(list: readonly ChannelDto[]): void {
    const nextStyle: Record<string, ChatStyle> = { ...styleOverrides.value }
    const nextKind: Record<string, ChatStyle> = { ...channelKindOverrides.value }
    const kinds: ConversationStyleKind[] = ['dm', 'group']
    for (const ch of list) {
      const raw = safeStorageGet(styleStorageKey(ch.id))
      if (isChatStyle(raw)) nextStyle[ch.id] = raw
      for (const kind of kinds) {
        const kRaw = safeStorageGet(channelKindStyleStorageKey(ch.id, kind))
        if (isChatStyle(kRaw)) nextKind[`${ch.id}:${kind}`] = kRaw
      }
    }
    styleOverrides.value = nextStyle
    channelKindOverrides.value = nextKind
  }

  function conversationDraftKey(id: string, root?: string): string {
    const base = `conv:${getActiveBaseUrl()}:${selfUserId.value}:${activeChannelId.value}:${id}`
    return root === undefined ? base : `${base}:topic:${root}`
  }

  function selfMembership(conv: ConversationDetailDto) {
    const members = conversationMembersByConvId.value[conv.id] ?? conv.members
    return members?.find((m) => conversationMemberKey(m) === `user:${selfUserId.value}`)
  }

  const canCreateConversation = computed(() => !readonly.value && currentBaseRole.value !== 'guest')

  function conversationReadOnly(id: string): boolean {
    return readonly.value && !isGlobalDmConversationId(id)
  }

  function requireChannelWrite(): void {
    if (readonly.value) throw new Error('频道许可已过期，当前只读')
  }

  function canManageGroup(conv: ConversationDetailDto): boolean {
    if ((conv.kind !== 'group' && conv.kind !== 'announcement') || !canCreateConversation.value) return false
    if (currentBaseRole.value === 'owner' || currentBaseRole.value === 'admin') return true
    const role = selfMembership(conv)?.role
    return role === 'owner' || role === 'admin'
  }

  function currentScope(): CacheScope {
    return getActiveCacheScope({
      serverOrigin: activeChannelEntry.value?.baseUrl ?? getActiveBaseUrl(),
      userId: selfUserId.value,
      channelId: activeChannelId.value,
    })
  }

  function advanceRead(conv: ConversationDetailDto, seq: number): void {
    conv.read_seq = Math.max(conv.read_seq, seq)
    const own = ownReceipts.get(conv.id)
    if (own) {
      while (own.delete(conv.read_seq + 1)) conv.read_seq++
      if (!own.size || conv.read_seq >= conv.last_seq) ownReceipts.delete(conv.id)
      else if (seq > 0) for (const n of own) if (n <= conv.read_seq) own.delete(n)
    }
    const seen = seenMessages.get(conv.id)
    if (seen) {
      for (const n of seen) if (n <= conv.read_seq) seen.delete(n)
      if (!seen.size) seenMessages.delete(conv.id)
      else if (conv.read_seq < conv.last_seq && seen.has(conv.read_seq + 1)) requestRead(conv, conv.read_seq + 1)
    }
    if (conv.read_seq >= conv.last_seq) conv.mention_unread = 0
  }

  function observeReceipt(conv: ConversationDetailDto, msg: MessageDto): void {
    if (msg.conversation_id !== conv.id || msg.id.startsWith('local_') || msg.seq <= 0) return
    if (msg.seq >= conv.last_seq) {
      conv.last_seq = msg.seq
      conv.last_message_at = msg.created_at
      if (msg.recalled_at || msg.payload_json?.recalled) conv.last_preview_text = '消息已撤回'
      else if (msg.body_text) conv.last_preview_text = `${principalName(msg.sender_id)}: ${msg.body_text}`
    }
    if (msg.sender_kind !== 'user' || !isSelfSender(msg.sender_id) || msg.seq <= conv.read_seq) return
    if (msg.seq === conv.read_seq + 1) {
      advanceRead(conv, msg.seq)
    } else {
      let pending = ownReceipts.get(conv.id)
      if (!pending) ownReceipts.set(conv.id, pending = new Set())
      pending.add(msg.seq)
    }
  }

  // A list/detail request can finish after a push or a read on another device.
  function mergeProgress(next: ConversationDetailDto, current: ConversationDetailDto | undefined, started: number): ConversationDetailDto {
    if (!current) return next
    const state = changes.get(next.id)
    if (state?.pin?.pending || (state?.pin?.revision ?? 0) > started) next.pinned = current.pinned
    if (state?.notifications?.pending || (state?.notifications?.revision ?? 0) > started) {
      next.notification_pref = current.notification_pref
      next.muted = current.muted
    }
    if ((state?.metadata ?? 0) > started || current.updated_at > next.updated_at) {
      next.title = current.title
      next.topic = current.topic
      next.avatar_url = current.avatar_url
      next.visibility = current.visibility
      next.description = current.description
      next.allowed_companion_ids = current.allowed_companion_ids
      next.companion_policy = current.companion_policy
      next.space_id = current.space_id
      next.updated_at = current.updated_at
    }
    if ((state?.members ?? 0) > started || !next.members) next.members = current.members
    if (current.last_seq > next.last_seq) {
      next.last_seq = current.last_seq
      next.last_message_at = current.last_message_at
      next.last_preview_text = current.last_preview_text
      next.mention_unread = current.mention_unread
    }
    advanceRead(next, current.read_seq)
    if (state?.notifications?.pending) next.mention_unread = current.mention_unread
    else if (next.muted) next.mention_unread = 0
    return next
  }

  function replaceConversationList(items: ConversationDetailDto[], started: number): void {
    if (started < lastList) return
    lastList = started
    const previous = new Map(conversations.value.map((conv) => [conv.id, conv]))
    const next: ConversationDetailDto[] = []
    for (const conv of items) {
      if (conv.channel_id && conv.channel_id !== activeChannelId.value) continue
      const current = previous.get(conv.id)
      const removed = unavailable.get(conv.id)
      if (removed && (removed.reason === 'deleted' || removed.since > started)) continue
      if (conv.archived) {
        if (current && (changes.get(conv.id)?.metadata ?? 0) <= started) {
          previous.delete(conv.id)
          clearConversationState(conv.id, 'archived')
        }
        continue
      }
      if (unavailable.delete(conv.id)) leavingConversations.delete(conv.id)
      previous.delete(conv.id)
      next.push(mergeProgress(conv, current, started))
    }
    for (const conv of previous.values()) {
      const state = changes.get(conv.id)
      // Global direct messages are not returned by the channel list.
      if (isGlobalDmConversationId(conv.id) || (state?.inserted ?? 0) > started || (state?.metadata ?? 0) > started) next.push(conv)
      else clearConversationState(conv.id, 'absent')
    }
    conversations.value = next
    void confirmOfflineDeletions(items, started)
  }

  // List omission can mean a temporary access change. Only a scoped receipt is final.
  async function confirmOfflineDeletions(listed: ConversationDetailDto[], started: number): Promise<void> {
    deletionRequest?.abort()
    const scope = currentScope()
    if (!scope.channelId || !scope.userId || !session.accessToken) return
    const gen = switchGeneration
    const entry = channelScope(activeChannelEntry.value)
    const prefix = conversationDraftKey('')
    const revision = conversationRevision
    const current = () => gen === switchGeneration && started === lastList &&
      entry === channelScope(activeChannelEntry.value) && prefix === conversationDraftKey('')
    let request: AbortController | undefined
    try {
      const candidates = new Set(await listScopedConversationIds(scope))
      if (!current()) return
      for (const key of listChatDraftKeysByPrefix(prefix)) {
        const topic = key.indexOf(':topic:', prefix.length)
        const id = key.slice(prefix.length, topic < 0 ? undefined : topic)
        if (id) candidates.add(id)
      }
      if (!candidates.size) return
      for (const conv of listed) candidates.delete(conv.id)
      for (const conv of conversations.value) candidates.delete(conv.id)
      for (const id of candidates) {
        const reason = unavailable.get(id)?.reason
        if (isGlobalDmConversationId(id) || reason === 'deleted' || reason === 'left') candidates.delete(id)
      }
      if (!candidates.size) return
      request = new AbortController()
      deletionRequest = request
      const deleted = await confirmedConversationDeletions(scope.userId, scope.channelId, [...candidates], { signal: request.signal })
      if (!current() || request.signal.aborted) return
      for (const id of deleted) {
        if ((unavailable.get(id)?.since ?? 0) > revision || conversations.value.some((c) => c.id === id)) continue
        removeLocalConversation(id, 'deleted')
      }
    } catch (err) {
      if (current() && !request?.signal.aborted && !(err instanceof ApiRequestError && err.status === 404)) {
        recordError('conversation_deletions_failed', err instanceof Error ? err.message : String(err))
      }
    } finally {
      if (deletionRequest === request) deletionRequest = undefined
    }
  }

  async function findAvailableConversation(id: string, signal: AbortSignal): Promise<void> {
    if (unavailable.get(id)?.reason === 'deleted') return
    const assertCurrent = conversationRequestGuard()
    const started = ++conversationRevision
    const page = await listConversations({ signal })
    assertCurrent()
    const blocked = unavailable.get(id)
    if (signal.aborted || lastList > started || (blocked && blocked.since > started) || conversations.value.some((c) => c.id === id)) return
    const target = page.items.find((c) => c.id === id && c.channel_id === activeChannelId.value && !c.archived)
    if (!target) return
    if (unavailable.delete(id)) leavingConversations.delete(id)
    changeFor(id).inserted = ++conversationRevision
    conversations.value.push(target)
    cacheConversation(target)
  }

  function mergeMessagesForConversation(convId: string, remoteItems: readonly MessageDto[], source: 'remote' | 'cache' | 'outbox' = 'remote'): void {
    if (remoteItems.length === 0 || unavailable.has(convId)) return
    const topLevelIncoming: MessageDto[] = []
    const replies = new Map<string, MessageDto[]>()
    const conv = conversations.value.find((c) => c.id === convId)
    const channel = isGlobalDmConversationId(convId) ? '' : activeChannelId.value
    const belongs = (item: MessageDto) => item.conversation_id === convId && item.channel_id === channel
    const items = remoteItems.every(belongs) ? remoteItems : remoteItems.filter(belongs)
    for (const item of items) {
      if (source !== 'cache') {
        reconcileMessageDelivery(item, source === 'outbox')
        if (conv) observeReceipt(conv, item)
      }
      const rootId = item.thread_root_id
      if (!rootId) {
        topLevelIncoming.push(item)
        continue
      }
      const bucket = replies.get(rootId)
      if (bucket) bucket.push(item)
      else replies.set(rootId, [item])
    }
    for (const [rootId, items] of replies) {
      localThreadReplies.value[rootId] = mergeScopedMessages(localThreadReplies.value[rootId] ?? [], items)
      if (thread.value?.root_message.id === rootId) {
        thread.value.replies = mergeScopedMessages(thread.value.replies, items)
      }
    }
    if (topLevelIncoming.length) {
      const others = messages.value.filter((existing) => existing.conversation_id !== convId)
      const existingConv = messages.value.filter((existing) => existing.conversation_id === convId)
      messages.value = [...others, ...mergeScopedMessages(existingConv, topLevelIncoming)]
    }

    if (source === 'cache' || !items.length) return
    const scope = currentScope()
    if (scope.userId && scope.channelId && convId) {
      void putScopedMessages({ ...scope, conversationId: convId }, items).catch((err) => {
        recordError('message_cache_write_failed', err instanceof Error ? err.message : String(err))
      })
    }
  }

  function loadMessagesForConversation(convId: string): Promise<void> {
    if (!convId || unavailable.has(convId) || !session.accessToken) return Promise.resolve()
    const existing = messageLoads.get(convId)
    if (existing) return existing
    const gen = switchGeneration
    const state = changeFor(convId)
    const scope = currentScope()
    const cold = messageStates.value[convId] !== 'loaded'
    if (cold) messageStates.value[convId] = 'loading'
    // IndexedDB must neither delay the request nor overwrite a fresher page or live event.
    if (cold && scope.userId && scope.channelId && !messages.value.some((m) => m.conversation_id === convId)) {
      void getScopedMessages({ ...scope, conversationId: convId }).then((cached) => {
        if (gen !== switchGeneration || changes.get(convId) !== state || messageStates.value[convId] === 'loaded' ||
            messages.value.some((m) => m.conversation_id === convId)) return
        mergeMessagesForConversation(convId, cached, 'cache')
      }).catch(() => {})
    }
    const request = listConversationMessages(convId, { limit: 100 }).then((res) => {
      if (gen !== switchGeneration || changes.get(convId) !== state) return
      mergeMessagesForConversation(convId, res.items ?? [])
      hasMoreBeforeByConvId.value[convId] = Boolean(res.has_more_before ?? res.has_more ?? (res.items?.length ?? 0) >= 100)
      messageStates.value[convId] = 'loaded'
    }).catch((err: unknown) => {
      if (gen !== switchGeneration || changes.get(convId) !== state) return
      messageStates.value[convId] = 'error'
      recordError('conv_messages_load_failed', err instanceof Error ? err.message : String(err))
    }).finally(() => {
      if (messageLoads.get(convId) === request) messageLoads.delete(convId)
    })
    messageLoads.set(convId, request)
    return request
  }

  async function loadOlderMessages(convId = activeConvId.value): Promise<number> {
    if (!convId || !session.accessToken || unavailable.has(convId) || loadingOlderByConvId.value[convId]) return 0
    const gen = switchGeneration
    const state = changeFor(convId)
    // History pages include replies even though the main stream stores them separately.
    let oldestSeq = Number.POSITIVE_INFINITY
    function include(message: MessageDto) {
      if (message.conversation_id === convId && !message.id.startsWith('local_')) oldestSeq = Math.min(oldestSeq, message.seq)
    }
    messages.value.forEach(include)
    for (const replies of Object.values(localThreadReplies.value)) replies.forEach(include)
    if (!Number.isFinite(oldestSeq) || oldestSeq <= 1) {
      hasMoreBeforeByConvId.value = { ...hasMoreBeforeByConvId.value, [convId]: false }
      return 0
    }
    loadingOlderByConvId.value = { ...loadingOlderByConvId.value, [convId]: true }
    try {
      const res = await listConversationMessages(convId, { before_seq: oldestSeq, limit: 60 })
      if (gen !== switchGeneration || changes.get(convId) !== state) return 0
      const items = res.items ?? []
      if (items.length > 0) {
        mergeMessagesForConversation(convId, items)
      }
      hasMoreBeforeByConvId.value = {
        ...hasMoreBeforeByConvId.value,
        [convId]: Boolean(res.has_more_before ?? res.has_more ?? items.length >= 60),
      }
      return items.length
    } catch (err: unknown) {
      recordError('conv_older_messages_failed', err instanceof Error ? err.message : String(err))
      return 0
    } finally {
      if (gen === switchGeneration && changes.get(convId) === state) loadingOlderByConvId.value[convId] = false
    }
  }

  async function catchUpConversationAfterSeq(convId = activeConvId.value): Promise<void> {
    if (!convId || !session.accessToken || unavailable.has(convId)) return
    const scope = currentScope()
    const gen = switchGeneration
    const state = changeFor(convId)
    const convMsgs = [...messages.value, ...Object.values(localThreadReplies.value).flat()]
      .filter((m) => m.conversation_id === convId && !m.id.startsWith('local_'))
    let afterSeq = convMsgs.reduce((max, m) => Math.max(max, m.seq), 0)
    if (afterSeq === 0 && scope.userId && scope.channelId) {
      const cursor = await getScopedSyncCursor({ ...scope, conversationId: convId }).catch(() => null)
      afterSeq = cursor?.lastSeq ?? 0
    }
    if (gen !== switchGeneration || changes.get(convId) !== state) return
    if (afterSeq <= 0) {
      await loadMessagesForConversation(convId)
      if (gen === switchGeneration && changes.get(convId) === state) await replayScopedOutbox(scope)
      return
    }
    try {
      const res = await listConversationMessages(convId, { after_seq: afterSeq, limit: CATCHUP_GAP_THRESHOLD + 1 })
      if (gen !== switchGeneration || changes.get(convId) !== state) return
      const items = res.items ?? []
      if (items.length > CATCHUP_GAP_THRESHOLD || res.has_more_after) {
        const fresh = await listConversationMessages(convId, { limit: 100 })
        if (gen !== switchGeneration || changes.get(convId) !== state) return
        const latest = fresh.items ?? []
        messages.value = messages.value.filter((m) => m.conversation_id !== convId || m.id.startsWith('local_'))
        mergeMessagesForConversation(convId, latest)
        hasMoreBeforeByConvId.value = {
          ...hasMoreBeforeByConvId.value,
          [convId]: Boolean(fresh.has_more_before ?? fresh.has_more ?? latest.length >= 100),
        }
        outboxGapReloadNotice.value = '已跳过较多离线消息，已为您加载最新窗口'
      } else if (items.length > 0) {
        mergeMessagesForConversation(convId, items)
      }
      if (gen === switchGeneration && changes.get(convId) === state) await replayScopedOutbox(scope)
    } catch {
      // Non-fatal on offline catch-up
    }
  }

  let jumpGeneration = 0
  watch([activeSpaceId, activeConvId, mainView, activeWorkItemId, threadRootId], () => {
    jumpGeneration++
  }, { flush: 'sync' })

  async function jumpToMessageWithAroundSeq(
    convId: string,
    messageId: string,
    targetSeq?: number,
    signal?: AbortSignal,
  ): Promise<JumpMessageResult | { state: 'cancelled' }> {
    if (unavailable.has(convId)) return { state: 'cancelled' }
    if (convId && convId !== activeConvId.value) {
      selectConversation(convId)
    } else if (mainView.value !== 'chat') {
      mainView.value = 'chat'
    }
    const targetConv = convId || activeConvId.value
    const gen = switchGeneration
    const currentMsgs = messages.value.filter((m) => m.conversation_id === targetConv)
    const localResult = classifyJumpResult(currentMsgs, messageId, targetSeq, false)
    let jump = ++jumpGeneration
    const stillInChat = () => !signal?.aborted && jump === jumpGeneration && gen === switchGeneration &&
      activeConvId.value === targetConv && mainView.value === 'chat'
    if (localResult.state === 'loaded' || localResult.state === 'recalled_or_deleted') {
      lastJumpNotice.value =
        localResult.state === 'recalled_or_deleted' ? '目标消息已被撤回或删除' : null
      return localResult
    }
    if (targetSeq && targetSeq > 0 && session.accessToken) {
      try {
        const res = await listConversationMessages(targetConv, { around_seq: targetSeq, limit: 60 }, { signal })
        if (!stillInChat()) return { state: 'cancelled' }
        if (res.target_status === 'not_found' || res.items?.some((m) => m.conversation_id !== targetConv || m.channel_id !== activeChannelId.value)) {
          lastJumpNotice.value = '目标消息不存在或已被清理'
          return { state: 'server_gap', messageId, seq: targetSeq }
        }
        if (res.items?.length) {
          mergeMessagesForConversation(targetConv, res.items)
        }
        hasMoreBeforeByConvId.value = {
          ...hasMoreBeforeByConvId.value,
          [targetConv]: Boolean(res.has_more_before ?? true),
        }
        if (res.target_status === 'recalled') {
          lastJumpNotice.value = '目标消息已被撤回'
          return { state: 'recalled_or_deleted', messageId, seq: targetSeq }
        }
        // The main stream excludes topic replies. Resolve against the original page before
        // looking in the topic bucket, including when the reply is beyond the first thread page.
        const resolved = classifyJumpResult(res.items ?? [], messageId, targetSeq, true)
        const reply = res.items?.find((m) => m.id === messageId && m.thread_root_id)
        if (reply?.thread_root_id && resolved.state === 'out_of_window_loaded') {
          const opening = openThread(reply.thread_root_id, 'focus')
          // The synchronous transition to this topic is part of our own jump.
          jump = jumpGeneration
          await opening
          if (!stillInChat()) return { state: 'cancelled' }
          if (threadRootId.value !== reply.thread_root_id || !activeTopicRootMessage.value) {
            return { state: 'server_gap', messageId }
          }
          // The thread request can be newer than the around-seq page (e.g. a recall).
          const visible = classifyJumpResult(activeTopicReplies.value, messageId, targetSeq, true)
          if (visible.state !== 'out_of_window_loaded') return visible
        }
        lastJumpNotice.value =
          resolved.state === 'recalled_or_deleted'
            ? '目标消息已被撤回或删除'
            : resolved.state === 'server_gap'
              ? '目标消息不存在或已被清理'
              : null
        return resolved
      } catch {
        if (!stillInChat()) return { state: 'cancelled' }
        lastJumpNotice.value = '无法定位历史消息'
        return { state: 'server_gap', messageId, seq: targetSeq }
      }
    }
    await loadMessagesForConversation(targetConv)
    if (!stillInChat()) return { state: 'cancelled' }
    const fallbackMsgs = messages.value.filter((m) => m.conversation_id === targetConv)
    return classifyJumpResult(fallbackMsgs, messageId, targetSeq, true)
  }

  async function loadConversationDetails(convId: string): Promise<ConversationDetailDto | null> {
    if (!convId || unavailable.has(convId) || !session.accessToken) return null
    const gen = switchGeneration
    const state = changeFor(convId)
    const started = ++conversationRevision
    const stale = () => gen !== switchGeneration || changes.get(convId) !== state || (state.members ?? 0) > started
    try {
      const detail = await getConversationDetail(convId)
      if (stale() || detail.id !== convId) return null
      const idx = conversations.value.findIndex((c) => c.id === convId)
      const channel = channels.value[0]?.id || activeChannelEntry.value?.channelId || conversations.value[idx]?.channel_id || activeChannelId.value
      if (detail.channel_id && detail.channel_id !== channel && !isGlobalDmConversationId(convId)) return null
      if (detail.archived) {
        removeLocalConversation(convId, 'archived')
        return null
      }
      if (idx >= 0) {
        const current = conversations.value[idx]!
        conversations.value[idx] = mergeProgress({ ...current, ...detail,
          avatar_url: detail.avatar_url ?? '', channel_id: detail.channel_id || current.channel_id }, current, started)
      }
      if (detail.members) {
        state.members = started
        conversationMembersByConvId.value = {
          ...conversationMembersByConvId.value,
          [convId]: detail.members,
        }
        const nextNames = { ...principals.value }
        const nextAvatars = { ...principalAvatars.value }
        for (const m of detail.members) {
          const mid = m.member_id || m.user_id || m.companion_id || m.id
          if (mid && m.display_name) nextNames[mid] = m.display_name
          if (mid && m.avatar_url) nextAvatars[mid] = m.avatar_url
        }
        principals.value = nextNames
        principalAvatars.value = nextAvatars
        if (idx >= 0) cacheConversation(conversations.value[idx]!)
      }
      return detail
    } catch {
      if (stale()) return null
      try {
        const memRes = await listConversationMembers(convId)
        if (stale()) return null
        state.members = started
        const conv = conversations.value.find((c) => c.id === convId)
        if (conv) {
          conv.members = memRes.items ?? []
          cacheConversation(conv)
        }
        conversationMembersByConvId.value = {
          ...conversationMembersByConvId.value,
          [convId]: memRes.items ?? [],
        }
      } catch {
        // Non-fatal.
      }
      return null
    }
  }

  async function refreshWorkerAgents(): Promise<void> {
    if (!session.accessToken) return
    const gen = switchGeneration
    try {
      const res = await listWorkerAgents()
      if (gen === switchGeneration) workerAgents.value = res.items ?? []
    } catch (err) {
      if (gen === switchGeneration) recordError('agents_load_failed', err instanceof Error ? err.message : String(err))
    }
  }

  let directoryRequest = 0
  async function refreshDirectory(q?: string): Promise<void> {
    if (!session.accessToken) return
    const gen = switchGeneration
    const request = ++directoryRequest
    const scope = channelScope(activeChannelEntry.value)
    try {
      const res = await listDirectoryMembers({ q })
      if (gen !== switchGeneration || request !== directoryRequest || scope !== channelScope(activeChannelEntry.value)) return
      directoryMembers.value = res.items ?? []
      const self = directoryMembers.value.find((member) => member.user_id === selfUserId.value && member.channel_id === activeChannelId.value)
      if (self?.base_role) {
        currentBaseRole.value = self.status === 'active' ? self.base_role : 'member'
        const ids = self.status === 'active' ? self.role_tag_ids ?? [] : []
        if (ids.length !== currentRoleTagIds.value.length || ids.some((id, i) => id !== currentRoleTagIds.value[i])) {
          currentRoleTagIds.value = ids
        }
      }
      directoryGroups.value = res.groups ?? []
      const nextNames = { ...principals.value }
      const nextAvatars = { ...principalAvatars.value }
      for (const m of directoryMembers.value) {
        nextNames[m.user_id] = m.display_name || m.handle
        if (m.avatar_url) nextAvatars[m.user_id] = m.avatar_url
      }
      principals.value = nextNames
      principalAvatars.value = nextAvatars
    } catch (err: unknown) {
      recordError('directory_load_failed', err instanceof Error ? err.message : String(err))
    }
  }

  async function toggleMemberStar(userId: string): Promise<DirectoryMemberDto | null> {
    const existing = directoryMembers.value.find((m) => m.user_id === userId)
    const nextStarred = !(existing?.starred ?? false)
    const updated = await updateDirectoryMemberPrefs(userId, { starred: nextStarred })
    const idx = directoryMembers.value.findIndex((m) => m.user_id === userId)
    if (idx >= 0) directoryMembers.value[idx] = updated
    return updated
  }

  const hydratedEntryId = ref<string>('')
  watch(() => channelScope(activeChannelEntry.value), () => {
    hydratedEntryId.value = ''
  }, { flush: 'sync' })
  let switchGeneration = 0

  async function hydrateWorkspace(expectedGen?: number): Promise<void> {
    if (!session.accessToken) return
    const gen = expectedGen ?? ++switchGeneration
    changes.clear()
    leavingConversations.clear()
    messageLoads.clear()
    pendingReads.clear()
    messageStates.value = {}
    hydrating.value = true
    workspaceError.value = null
    const entry = activeChannelEntry.value
    const initialChannelScope = channelScope(entry)
    const isOfficialHost =
      setupStatus.value?.host_mode === 'official_cloud' ||
      setupStatus.value?.host_mode === 'official'
    if (!entry && isOfficialHost) {
      spaces.value = [{ id: 'home', name: 'Home', kind: 'home' }]
      channels.value = []
      conversations.value = []
      activeSpaceId.value = 'home'
      activeConvId.value = ''
      mainView.value = 'home'
      hydrating.value = false
      if (session.accessToken) {
        void startAdapter({
          baseUrl: '',
          channelId: 'official_home',
          token: session.accessToken,
        })
      }
      return
    }
    if (entry?.hostMode === 'official' && entry.channelId && session.channelId !== entry.channelId) {
      session.saveChannelTicket(entry.channelId, session.channelTicket ?? '', 0)
    }
    const targetBaseUrl = entry?.baseUrl ?? ''
    const targetToken = session.baseUrl === targetBaseUrl && (!entry || session.userId === entry.userId)
      ? session.accessToken : entry?.accessToken
    const initialScope = getActiveCacheScope({
      serverOrigin: targetBaseUrl,
      userId: entry?.userId || session.userId || '',
      channelId: entry?.channelId || activeChannelId.value,
    })
    try {
      if (conversations.value.length === 0 && initialScope.userId && initialScope.channelId) {
        const cachedConvs = await getScopedConversations(initialScope).catch(() => [])
        if (cachedConvs.length > 0 && gen === switchGeneration) {
          if (!conversations.value.length) conversations.value = cachedConvs.filter((c) => !unavailable.has(c.id)) as ConversationDetailDto[]
          for (const conv of conversations.value) conv.read_seq = Math.min(conv.read_seq, conv.last_seq)
        }
      }

      if (gen !== switchGeneration || initialChannelScope !== channelScope(activeChannelEntry.value)) return
      const listStarted = ++conversationRevision
      const applyPolicy = beginPolicyLoad()
      const [chanRes, convsRes, spacesRes, meRes] = await Promise.all([
        getPrimaryChannel({ baseUrl: targetBaseUrl, token: targetToken }),
        listConversations({ baseUrl: targetBaseUrl, token: targetToken }),
        listSpaces({ baseUrl: targetBaseUrl, token: targetToken }).catch(() => ({ items: [] })),
        getAuthMe(targetToken, targetBaseUrl).catch(() => null),
      ])

      if (gen !== switchGeneration || initialChannelScope !== channelScope(activeChannelEntry.value)) return

      // Sync target server's authoritative role & identity (R4 P2-1: zero role bleed across servers)
      if (meRes) {
        currentAuthUser.value = meRes.user
        currentBaseRole.value = meRes.base_role || 'member'
        currentRoleTagIds.value = meRes.role_tag_ids ?? []
        currentIsOpsAdmin.value = Boolean(meRes.is_ops_admin)
        currentAvatarLocked.value = Boolean(meRes.avatar_locked)
        const meUser = meRes.user as typeof meRes.user & { status_text?: string }
        const { updateProfile } = useUserProfile()
        updateProfile({
          displayName: meUser.display_name || meUser.handle || 'User',
          avatar: meUser.avatar_url ?? '',
          ...(typeof meUser.status_text === 'string' ? { bio: meUser.status_text } : {}),
        })
      }

      const resolvedBackendSpaceId =
        spacesRes?.items?.[0]?.id ||
        convsRes.items.find((c) => c.space_id && !isRegistrySpaceKey(c.space_id))?.space_id ||
        (entry?.spaceId && !isRegistrySpaceKey(entry.spaceId) ? entry.spaceId : '') ||
        chanRes?.channel?.id ||
        ''
      backendSpaceId.value = resolvedBackendSpaceId

      if (chanRes?.channel) {
        applyPolicy(chanRes)
        channels.value = [chanRes.channel]
        hydrateStyleOverridesForChannels([chanRes.channel])
        if (session.channelId !== chanRes.channel.id) {
          session.saveChannelTicket(chanRes.channel.id, session.channelTicket ?? '', 0)
        }
        if (entry) {
          updateChannelEntryStatus(entry.id, {
            name: chanRes.channel.name || entry.name,
            description: chanRes.channel.description ?? entry.description,
            avatarUrl: chanRes.channel.avatar_url ?? entry.avatarUrl,
            channelId: chanRes.channel.id,
            spaceId: resolvedBackendSpaceId || entry.spaceId,
            ...(meRes?.user?.display_name ? { displayName: meRes.user.display_name } : {}),
            ...(meRes?.user?.handle ? { handle: meRes.user.handle } : {}),
            online: true,
            lastError: null,
          })
        }
      }

      if (joinedChannels.value.length > 0) {
        syncSpacesFromRegistry()
      } else {
        const realSpaces: DenvSpace[] = [{ id: 'home', name: 'Home', kind: 'home' }]
        if (chanRes?.channel) {
          realSpaces.push({
            id: chanRes.channel.id,
            name: chanRes.channel.name,
            kind: 'channel',
            description: chanRes.channel.description,
            avatarUrl: chanRes.channel.avatar_url,
          })
        }
        spaces.value = realSpaces
      }

      replaceConversationList(convsRes.items, listStarted)
      hydratedEntryId.value = entry?.id ?? ''
      const hydratedScope = getActiveCacheScope({
        serverOrigin: targetBaseUrl,
        userId: meRes?.user?.id || entry?.userId || session.userId || '',
        channelId: chanRes?.channel?.id || entry?.channelId || activeChannelId.value,
      })
      if (hydratedScope.userId && hydratedScope.channelId) {
        void putScopedConversations(hydratedScope, conversations.value.map(confirmedConversation)).catch(() => {})
        void refreshOutbox(hydratedScope)
      }

      if (currentAuthUser.value) {
        principals.value[currentAuthUser.value.id] =
          currentAuthUser.value.display_name || currentAuthUser.value.handle
        if (currentAuthUser.value.avatar_url) {
          principalAvatars.value[currentAuthUser.value.id] = currentAuthUser.value.avatar_url
        }
      }

      // Determine active space & conversation
      const savedSpace = safeStorageGet(ACTIVE_SPACE_STORAGE_KEY)
      const savedConv = safeStorageGet(ACTIVE_CONV_STORAGE_KEY)
      const activeEntrySpaceId = entry?.id || spaces.value.find((s) => s.kind !== 'home')?.id || 'home'

      // A slow channel switch must not restore storage over a newer navigation.
      if (expectedGen === undefined || (activeSpaceId.value === activeEntrySpaceId && mainView.value === 'members')) {
        const home = expectedGen === undefined && (savedSpace === 'home' || !savedSpace)
        activeSpaceId.value = home ? 'home' : activeEntrySpaceId
        mainView.value = home ? 'home' : 'members'
        activeConvId.value = savedSpace === activeEntrySpaceId && savedConv && conversations.value.some((c) => c.id === savedConv)
          ? savedConv : ''
      }

      // Parallel hydration of active conversation messages, directory, work items, and Office bridge
      await Promise.all([
        activeConvId.value ? loadMessagesForConversation(activeConvId.value) : Promise.resolve(),
        activeConvId.value ? loadConversationDetails(activeConvId.value) : Promise.resolve(),
        refreshDirectory(),
        loadOfficeBridgeState(resolvedBackendSpaceId || undefined),
        refreshWorkerAgents(),
        loadWorkViews(),
      ])

      if (gen !== switchGeneration) return


      // Connect real-time Office Bridge SSE against the active channel server (Authorization header only!)
      setOfficeBridgeCallbacks({
        onMessageSyncNeeded: (convId) => {
          void loadMessagesForConversation(convId)
        },
        onCompanionAddedToGroup: (convId) => {
          void loadConversationDetails(convId)
        },
        onRosterUpdated: (list) => {
          syncPrincipalsFromCompanions(list)
        },
      })
      const liveToken = session.accessToken ?? targetToken
      if (!liveToken) return
      startOfficeBridgeEvents(targetBaseUrl, liveToken)
      void startAdapter({
        baseUrl: targetBaseUrl,
        channelId: chanRes?.channel?.id || entry?.channelId || activeChannelId.value,
        token: liveToken,
      })
    } catch (err: unknown) {
      if (gen !== switchGeneration) return
      const msg = err instanceof Error ? err.message : String(err)
      workspaceError.value = msg
      if (entry) {
        updateChannelEntryStatus(entry.id, { online: false, lastError: msg })
      }
      recordError('workspace_hydrate_failed', msg)
      // A failed policy or list request must not hide local deliveries or start a replay.
      if (session.accessToken && initialScope.userId && initialScope.channelId &&
          initialChannelScope === channelScope(activeChannelEntry.value) &&
          buildScopePrefix(initialScope) === buildScopePrefix(currentScope())) {
        await refreshOutbox(initialScope)
      }
    } finally {
      if (gen === switchGeneration) {
        hydrating.value = false
      }
    }
  }

  function clearChannelState(): void {
    deletionRequest?.abort()
    changes.clear()
    leavingConversations.clear()
    unavailable.clear()
    messageLoads.clear()
    ownReceipts.clear()
    seenMessages.clear()
    pendingReads.clear()
    messageStates.value = {}
    hasMoreBeforeByConvId.value = {}
    loadingOlderByConvId.value = {}
    savedChatScrollTopByConv.value = {}
    messageDeliveryById.value = {}
    mirroredTopicRefs.value = {}
    localThreadReplies.value = {}
    typingUsersByConvId.value = {}
    directoryGroups.value = []
    principals.value = {}
    principalAvatars.value = {}
    channels.value = []
    conversations.value = []
    messages.value = []
    directoryMembers.value = []
    workerAgents.value = []
    conversationMembersByConvId.value = {}
    activeConvId.value = ''
    hydratedEntryId.value = ''
    currentIsOpsAdmin.value = false
    currentAvatarLocked.value = false
    closeThread()
    closeWorkItemDetail(false)
    quotedMessage.value = null
    editingMessageId.value = null
    clearOfficeBridgeState()
  }

  async function switchChannelEntry(entryId: string): Promise<boolean> {
    const entry = findJoinedChannelById(entryId)
    if (!entry) return false
    const gen = ++switchGeneration
    const scope = channelScope(entry)
    stopOfficeBridgeEvents()
    // Switching is not logout: keep unsent messages and cached history under their original scope.
    stopOutboxReplay()
    const stopped = stopAdapter()
    clearChannelState()
    setActiveChannelEntry(entry.id)
    activeSpaceId.value = entry.id
    safeStorageSet(ACTIVE_SPACE_STORAGE_KEY, entry.id)
    mainView.value = 'members'
    session.saveAuth(entry.accessToken, entry.refreshToken, entry.userId, entry.baseUrl)
    session.saveChannelTicket(entry.channelId || '', '', 0)
    currentBaseRole.value = 'member'
    currentRoleTagIds.value = []
    if (entry.userId) {
      currentAuthUser.value = {
        id: entry.userId,
        handle: entry.handle || entry.userId,
        display_name: entry.displayName || entry.handle || 'User',
        email: '',
        created_at: 0,
      } as unknown as typeof currentAuthUser.value
    }

    backendSpaceId.value = entry.spaceId && !isRegistrySpaceKey(entry.spaceId) ? entry.spaceId : ''
    await stopped
    if (gen !== switchGeneration || channelScope(activeChannelEntry.value) !== scope) return false
    await hydrateWorkspace(gen)
    return gen === switchGeneration && hydratedEntryId.value === entryId && !workspaceError.value &&
      activeSpaceId.value === entryId && mainView.value === 'members'
  }

  async function enterWorkspace(entryId: string): Promise<boolean> {
    if (entryId !== hydratedEntryId.value || entryId !== activeChannelEntry.value?.id) return switchChannelEntry(entryId)
    if (mainView.value === 'home') mainView.value = 'members'
    activeSpaceId.value = entryId
    safeStorageSet(ACTIVE_SPACE_STORAGE_KEY, entryId)
    return true
  }

  function resetWorkspace(): void {
    switchGeneration += 1
    const prevScope = currentScope()
    stopOfficeBridgeEvents()
    void stopOutboxAndPurgeScope(prevScope).catch(() => {})
    typingUsersByConvId.value = {}
    if (typingCleanupTimer) {
      clearInterval(typingCleanupTimer)
      typingCleanupTimer = null
    }
    void stopAdapter()
    clearChannelState()
    backendSpaceId.value = ''
    spaces.value = [{ id: 'home', name: 'Home', kind: 'home' }]
    activeSpaceId.value = 'home'
    homeTab.value = 'today'
    mainView.value = 'home'
    hydrating.value = false
  }

  async function createRealSpace(name: string, description = ''): Promise<DenvSpace> {
    requireChannelWrite()
    const gen = switchGeneration
    const created = await createSpace({ name: name.trim(), description: description.trim() || undefined })
    const space: DenvSpace = {
      id: created.id,
      name: created.name,
      kind: 'channel',
      description: created.description,
    }
    if (gen !== switchGeneration) return space
    if (!spaces.value.some((s) => s.id === space.id)) {
      spaces.value.push(space)
    }
    // Reload conversations in case the server auto-created a default conversation for this space
    try {
      const listStarted = ++conversationRevision
      const convRes = await listConversations()
      if (gen === switchGeneration) replaceConversationList(convRes.items, listStarted)
    } catch {
      // Non-fatal.
    }
    if (gen === switchGeneration) selectSpace(space.id)
    return space
  }

  function conversationRequestGuard() {
    const gen = switchGeneration
    const scope = channelScope(activeChannelEntry.value)
    const channel = activeChannelId.value
    const space = activeSpaceId.value
    const backend = activeBackendSpaceId.value
    const user = selfUserId.value
    return () => {
      if (gen !== switchGeneration || scope !== channelScope(activeChannelEntry.value) ||
          channel !== activeChannelId.value || space !== activeSpaceId.value ||
          backend !== activeBackendSpaceId.value || user !== selfUserId.value) {
        throw new DOMException('Workspace changed', 'AbortError')
      }
    }
  }

  type AgentTarget = { kind: 'agent' | 'companion'; id: string }

  function uniqueAgentTargets(targets: readonly AgentTarget[]): AgentTarget[] {
    const unique = new Map<string, AgentTarget>()
    for (const target of targets) {
      const id = target.id.trim()
      if (id) unique.set(`${target.kind}:${id}`, { kind: target.kind, id })
    }
    return [...unique.values()]
  }

  async function createRealConversation(input: {
    title: string
    kind: ConversationKind
    visibility?: ConversationVisibility
    spaceId?: string
    topic?: string
    userIds?: string[]
    agents?: AgentTarget[]
  }): Promise<ConversationDetailDto> {
    const assertCurrent = conversationRequestGuard()
    const started = conversationRevision
    const targetSpaceId =
      input.spaceId && input.spaceId !== 'home' && !isRegistrySpaceKey(input.spaceId)
        ? input.spaceId
        : activeBackendSpaceId.value

    const userIds = [...new Set(input.userIds?.map((id) => id.trim()))]
    const agents = uniqueAgentTargets(input.agents ?? [])
    const companionIds = [...new Set(agents.map(({ id }) => id))]
    const officeIds: string[] = []
    const memberRefs: { kind: 'agent'; id: string }[] = []
    for (const { kind, id } of agents) {
      if (kind === 'agent') memberRefs.push({ kind, id })
      else officeIds.push(id)
    }
    const direct = input.kind === 'member_dm' || input.kind === 'agent_dm'
    const visibility = input.visibility ?? (direct || userIds.length || companionIds.length ? 'private' : 'members')
    if (direct && (visibility !== 'private' || userIds.length + agents.length !== 1 ||
        (input.kind === 'member_dm' ? !userIds[0] || userIds[0] === selfUserId.value : !agents[0]))) {
      throw new Error('A private direct message requires one matching recipient')
    }
    requireChannelWrite()
    const created = await createConversation({
      title: input.title.trim(),
      kind: input.kind,
      visibility,
      space_id: targetSpaceId,
      topic: input.topic?.trim() || undefined,
      member_user_ids: userIds.length ? userIds : undefined,
      member_refs: memberRefs.length ? memberRefs : undefined,
      companion_ids: officeIds.length ? officeIds : undefined,
      allowed_companion_ids: companionIds.length ? companionIds : undefined,
      companion_policy: companionIds.length ? 'allowlist' : 'all',
    }).catch((err: unknown) => {
      assertCurrent()
      throw err
    })
    assertCurrent()
    if (!created?.id || created.visibility !== visibility || created.kind !== input.kind ||
        unavailable.has(created.id) ||
        (activeChannelId.value && created.channel_id !== activeChannelId.value) ||
        (targetSpaceId && created.space_id && created.space_id !== targetSpaceId)) {
      throw new Error('The server did not confirm the requested conversation')
    }
    if (userIds.length || companionIds.length) {
      const confirmed = new Set(created.members?.map(conversationMemberKey))
      if (userIds.some((id) => !confirmed.has(`user:${id}`)) ||
          officeIds.some((id) => !confirmed.has(`companion:${id}`)) ||
          memberRefs.some(({ id }) => !confirmed.has(`agent:${id}`))) {
        throw new Error('The server did not confirm all selected conversation members')
      }
    }
    const state = changeFor(created.id)
    const existing = conversations.value.find((c) => c.id === created.id)
    if (existing) mergeProgress(created, existing, started)
    if (created.members) conversationMembersByConvId.value[created.id] = created.members
    if (!existing) conversations.value.unshift(created)
    else Object.assign(existing, created)
    state.inserted = ++conversationRevision
    cacheConversation(existing ?? created)
    const convSpace = created.space_id || targetSpaceId || primarySpaceId.value
    if (convSpace && activeSpaceId.value !== convSpace && spaces.value.some((s) => s.id === convSpace)) {
      activeSpaceId.value = convSpace
    }
    selectConversation(created.id)
    return created
  }

  async function updateConversationSettings(
    convId: string,
    patch: {
      title?: string
      topic?: string
      description?: string
      avatar_url?: string
      allowed_companion_ids?: string[]
      companion_policy?: CompanionPolicy
    },
  ): Promise<ConversationDetailDto> {
    const assertCurrent = conversationWriteGuard(convId)
    const updated = await patchConversation(convId, patch)
    assertCurrent()
    const current = conversations.value.find((item) => item.id === convId)
    if (updated.id !== convId || updated.channel_id !== activeChannelId.value ||
        (current && updated.updated_at < current.updated_at)) throw new Error('Stale conversation receipt')
    applyConversationSignal(updated)
    return updated
  }

  function conversationWriteGuard(id: string) {
    requireChannelWrite()
    const check = conversationRequestGuard()
    if (isGlobalDmConversationId(id) || unavailable.has(id)) throw new DOMException('Conversation unavailable', 'AbortError')
    const state = changeFor(id)
    return () => {
      check()
      if (changes.get(id) !== state) throw new DOMException('Conversation changed', 'AbortError')
      return state
    }
  }

  async function addMembersToConversation(
    convId: string,
    userIds: string[],
    targets: AgentTarget[],
    emitNotice = false,
  ): Promise<ConversationMemberDetailDto[]> {
    const assertCurrent = conversationWriteGuard(convId)
    const started = conversationRevision
    const roster = conversationMembersByConvId.value[convId] ?? conversations.value.find((item) => item.id === convId)?.members
    const known = new Set(roster?.map(conversationMemberKey))
    const people = [...new Set(userIds.map((id) => id.trim()))].filter((id) => id && !known.has(`user:${id}`))
    const agents = uniqueAgentTargets(targets).filter(({ kind, id }) => !known.has(`${kind}:${id}`))
    if (!people.length && !agents.length) return roster ?? []
    const res = await addConversationMembers(convId, {
      user_ids: people.length ? people : undefined,
      members: agents,
      emit_notice: emitNotice || agents.length > 0,
    }).catch((err: unknown) => {
      assertCurrent()
      throw err
    })
    const state = assertCurrent()
    if (res.conversation_id !== convId || !Array.isArray(res.members)) throw new Error('Invalid membership receipt')
    const confirmed = new Set(res.members.map(conversationMemberKey))
    if (people.some((id) => !confirmed.has(`user:${id}`)) || agents.some(({ kind, id }) => !confirmed.has(`${kind}:${id}`))) {
      throw new Error('The server did not confirm all selected conversation members')
    }
    if ((state.members ?? 0) <= started) {
      state.members = ++conversationRevision
      conversationMembersByConvId.value[convId] = res.members
      const conv = conversations.value.find((c) => c.id === convId)
      if (conv) {
        conv.members = res.members
        cacheConversation(conv)
      }
    }
    if (res.notice_message?.conversation_id === convId) applyIncomingMessageDto(res.notice_message)
    return res.members
  }

  async function removeMemberFromConversation(convId: string, memberId: string, kind: 'user' | 'agent' | 'companion'): Promise<void> {
    const assertCurrent = conversationWriteGuard(convId)
    const started = conversationRevision
    const ack = await removeConversationMember(convId, memberId, { kind })
    const state = assertCurrent()
    if (!ack.removed || ack.conversation_id !== convId || ack.member_id !== memberId || ack.member_kind !== kind) {
      throw new Error('Invalid removal receipt')
    }
    if ((state.members ?? 0) > started) return
    state.members = ++conversationRevision
    const conv = conversations.value.find((c) => c.id === convId)
    const members = conversationMembersByConvId.value[convId] ?? conv?.members
    if (!members) {
      await loadConversationDetails(convId)
      return
    }
    const next = members.filter((m) => conversationMemberKey(m) !== `${kind}:${memberId}`)
    conversationMembersByConvId.value[convId] = next
    if (conv) {
      conv.members = next
      cacheConversation(conv)
    }
  }

  async function openMemberDm(
    userId: string,
    fallbackName?: string,
    targetChannelEntryId?: string,
  ): Promise<ConversationDetailDto | null> {
    if (!userId) return null

    // Multi-server DM routing: if triggered from Home Global Directory for a member
    // belonging to another joined channel server, switch to that server first!
    if (targetChannelEntryId && targetChannelEntryId !== hydratedEntryId.value) {
      const switched = await enterWorkspace(targetChannelEntryId)
      if (!switched) return null
    } else if (activeSpaceId.value === 'home' && activeChannelEntryId.value) {
      activeSpaceId.value = activeChannelEntryId.value
    }

    if (userId === selfUserId.value) return null
    const member = directoryMembers.value.find((m) => m.user_id === userId)
    const title = member?.display_name || fallbackName || principalName(userId)

    // Check existing conversation first
    const existing = conversations.value.find(
      (c) =>
        (c.kind === 'member_dm' && (conversationMembersByConvId.value[c.id] ?? c.members)?.some(
          (m) => conversationMemberKey(m) === `user:${userId}`,
        )) ||
        (member?.dm_conversation_id && c.id === member.dm_conversation_id),
    )
    if (existing) {
      selectConversation(existing.id)
      return existing
    }

    if (!session.accessToken) return null
    const assertCurrent = conversationRequestGuard()
    if (activeChannelEntry.value?.hostMode !== 'official') {
      try {
        return await createRealConversation({ kind: 'member_dm', title, visibility: 'private', userIds: [userId] })
      } catch (err: unknown) {
        assertCurrent()
        // Only unsupported channel DM endpoints may fall back to global DMs.
        if (!(err instanceof ApiRequestError && (err.status === 404 || err.status === 501))) {
          workspaceError.value = err instanceof Error ? err.message : String(err)
          throw err
        }
      }
    }
    const dm = await createDirectDm({ kind: 'direct', member_user_ids: [userId], target_user_id: userId })
    assertCurrent()
    if (!dm?.id) return null
    const normalized: ConversationDetailDto = {
      ...dm,
      kind: dm.kind || 'member_dm',
      title: dm.title || title,
      channel_id: dm.channel_id || activeChannelId.value,
    }
    if (!conversations.value.some((c) => c.id === normalized.id)) conversations.value.unshift(normalized)
    selectConversation(normalized.id)
    return normalized
  }

  const repliesByRoot = computed(() => {
    const index = new Map<string, MessageDto[]>()
    for (const message of messages.value) {
      if (!message.thread_root_id) continue
      const bucket = index.get(message.thread_root_id)
      if (bucket) bucket.push(message)
      else index.set(message.thread_root_id, [message])
    }
    return index
  })

  function repliesForRoot(rootId: string): MessageDto[] {
    const serverReplies = thread.value?.root_message.id === rootId ? thread.value.replies : []
    const localReplies = localThreadReplies.value[rootId] ?? []
    const wireReplies = repliesByRoot.value.get(rootId) ?? []
    const merged: MessageDto[] = []
    const seenIds = new Set<string>()
    const seenClientKeys = new Set<string>()

    for (const source of [serverReplies, wireReplies, localReplies]) {
      for (const item of source) {
        if (seenIds.has(item.id)) continue
        const key = clientMessageKey(item)
        if (key && seenClientKeys.has(key)) continue
        seenIds.add(item.id)
        if (key) seenClientKeys.add(key)
        merged.push(item)
      }
    }
    return merged.sort((a, b) => {
      const aLocal = a.id.startsWith('local_')
      const bLocal = b.id.startsWith('local_')
      if (aLocal !== bLocal) return aLocal ? 1 : -1
      return a.seq - b.seq || a.created_at - b.created_at
    })
  }

  const topicSummariesByMsgId = computed<Record<string, ChatTopicSummary>>(() => {
    const map: Record<string, ChatTopicSummary> = {}
    for (const msg of activeMessages.value) {
      const replies = repliesForRoot(msg.id)
      const explicitTitle =
        topicTitles.value[msg.id]
        ?? (typeof msg.payload_json?.topic_title === 'string' ? msg.payload_json.topic_title : null)
      if (replies.length === 0 && !explicitTitle) continue

      const participantsMap = new Map<string, ChatTopicParticipant>()
      for (const reply of replies) {
        if (participantsMap.has(reply.sender_id)) continue
        const profile = resolveAuthorProfile(reply)
        participantsMap.set(reply.sender_id, {
          id: profile.id,
          name: profile.name,
          avatar: profile.avatar,
          kind: profile.kind,
        })
      }
      if (participantsMap.size === 0) {
        const rootProfile = resolveAuthorProfile(msg)
        participantsMap.set(rootProfile.id, {
          id: rootProfile.id,
          name: rootProfile.name,
          avatar: rootProfile.avatar,
          kind: rootProfile.kind,
        })
      }

      const lastReply = replies[replies.length - 1] ?? null
      map[msg.id] = {
        topicId: msg.id,
        rootMessageId: msg.id,
        title: explicitTitle,
        replyCount: replies.length,
        participants: [...participantsMap.values()],
        lastReplyPreview: lastReply?.body_text.trim().slice(0, 120) ?? null,
        lastReplyAt: lastReply?.created_at ?? null,
      }
    }
    return map
  })

  const activeTopicRootMessage = computed<MessageDto | null>(() => {
    const rootId = threadRootId.value
    if (!rootId) return null
    if (thread.value?.root_message && thread.value.root_message.id === rootId) {
      return thread.value.root_message
    }
    return messages.value.find((m) => m.id === rootId) ?? null
  })

  const activeTopicReplies = computed<MessageDto[]>(() => {
    const rootId = threadRootId.value
    if (!rootId) return []
    return repliesForRoot(rootId)
  })

  const activeTopicLinkedWorkItems = computed<WorkItemDto[]>(() =>
    thread.value?.root_message.id === threadRootId.value ? thread.value.linked_work_items : [],
  )

  const activeTopicTitle = computed<string | null>(() => {
    const rootId = threadRootId.value
    if (!rootId) return null
    const stored = topicTitles.value[rootId]
    if (stored) return stored
    const root = activeTopicRootMessage.value
    const fromPayload = root?.payload_json?.topic_title
    return typeof fromPayload === 'string' && fromPayload.trim() ? fromPayload.trim() : null
  })

  const isTopicFocusMode = computed(() =>
    topicViewMode.value === 'focus' && threadRootId.value !== null,
  )

  const isTopicDrawerOpen = computed(() =>
    topicViewMode.value === 'drawer' && threadRootId.value !== null,
  )

  const activeWorkItem = computed<WorkItemDto | null>(() => {
    const id = activeWorkItemId.value
    if (!id) return null
    return (
      workItems.value.find((item) => item.id === id) ??
      activeTopicLinkedWorkItems.value.find((item) => item.id === id) ??
      null
    )
  })

  const isWorkItemFocusMode = computed(
    () => workItemViewMode.value === 'focus' && activeWorkItemId.value !== null,
  )

  const isWorkItemDrawerOpen = computed(
    () => workItemViewMode.value === 'drawer' && activeWorkItemId.value !== null,
  )

  const hasActiveFocusLayer = computed(
    () => isTopicFocusMode.value || isWorkItemFocusMode.value,
  )

  function saveChatScrollTop(convId: string, scrollTop: number): void {
    if (!convId || !Number.isFinite(scrollTop)) return
    savedChatScrollTopByConv.value = {
      ...savedChatScrollTopByConv.value,
      [convId]: Math.max(0, Math.round(scrollTop)),
    }
  }

  function getSavedChatScrollTop(convId: string): number | null {
    const val = savedChatScrollTopByConv.value[convId]
    return typeof val === 'number' && Number.isFinite(val) ? val : null
  }

  function clearSavedChatScrollTop(convId: string): void {
    if (!(convId in savedChatScrollTopByConv.value)) return
    const next = { ...savedChatScrollTopByConv.value }
    delete next[convId]
    savedChatScrollTopByConv.value = next
  }

  function selectSpace(spaceId: string): void {
    activeSpaceId.value = spaceId
    safeStorageSet(ACTIVE_SPACE_STORAGE_KEY, spaceId)
    closeThread()
    closeWorkItemDetail(false)
    quotedMessage.value = null
    editingMessageId.value = null
    if (spaceId === 'home') {
      if (joinedChannels.value.length > 0) syncSpacesFromRegistry()
      homeTab.value = 'today'
      mainView.value = 'home'
      return
    }
    // If selecting a multi-server joined channel that isn't currently hydrated, switch servers!
    if (findJoinedChannelById(spaceId) && hydratedEntryId.value !== spaceId) {
      void switchChannelEntry(spaceId)
      return
    }
    // Entering a channel lands on its Channel Home & Contacts view (like QQ/WeChat contacts
    // or Discord Server Home) rather than forcing a blank chat composer with no target.
    mainView.value = 'members'
    activeConvId.value = ''
    void Promise.all([
      refreshDirectory(),
      refreshWorkerAgents(),
      loadOfficeBridgeState(activeBackendSpaceId.value),
    ])
  }

  function selectConversation(convId: string): void {
    if (unavailable.has(convId)) return
    if (convId === activeConvId.value && mainView.value === 'chat' && !hasActiveFocusLayer.value && !messagesFailed.value) return
    activeConvId.value = convId
    safeStorageSet(ACTIVE_CONV_STORAGE_KEY, convId)
    mainView.value = 'chat'
    if (workItemViewMode.value === 'focus') {
      closeWorkItemDetail(false)
    }
    quotedMessage.value = null
    editingMessageId.value = null
    if (threadRootId.value) {
      const root = messages.value.find((m) => m.id === threadRootId.value)
      if (!root || root.conversation_id !== convId) closeThread()
    }
    if (session.accessToken) {
      void loadMessagesForConversation(convId)
      void loadConversationDetails(convId)
    }
  }

  function openDirectory(): void {
    selectSpace('home')
    homeTab.value = 'directory'
  }

  function setPreferenceValue(conv: ConversationDetailDto, value: Preference, confirmed: boolean): void {
    if (typeof value === 'boolean') {
      conv.pinned = value
    } else {
      conv.notification_pref = value
      conv.muted = value === 'muted'
      if (confirmed && conv.muted) conv.mention_unread = 0
    }
  }

  // Serialize each field. Roll back only the newest intent, to the last value
  // confirmed by the server, even when a refresh replaced the original object.
  function savePreference(conv: ConversationDetailDto, value: Preference): Promise<boolean> {
    const id = conv.id
    if (isGlobalDmConversationId(id)) return Promise.resolve(false)
    if (!session.accessToken) {
      setPreferenceValue(conv, value, true)
      return Promise.resolve(true)
    }
    const field = typeof value === 'boolean' ? 'pin' : 'notifications'
    const change = changeFor(id)
    const previous = change[field]
    const initial = field === 'pin' ? conv.pinned : conv.notification_pref ?? (conv.muted ? 'muted' : 'all')
    const state: PreferenceWrite = previous?.pending ? previous : { confirmed: initial, revision: 0 }
    change[field] = state
    const revision = ++conversationRevision
    state.revision = revision
    const gen = switchGeneration
    const current = () => gen === switchGeneration && changes.get(id)?.[field] === state
    setPreferenceValue(conv, value, false)
    const save = async (): Promise<boolean> => {
      if (!current() || state.revision !== revision) return false
      let ok = false
      try {
        if (typeof value === 'boolean') {
          const res = await putConversationPinned(id, value)
          if (res.conversation_id !== id || res.pinned !== value) throw new Error('Invalid pin receipt')
        } else {
          const res = await putConversationNotificationPref(id, value)
          if (res.conversation_id !== id || res.preference !== value || res.muted !== (value === 'muted')) {
            throw new Error('Invalid notification receipt')
          }
        }
        if (!current()) return false
        state.confirmed = value
        ok = true
      } catch (err: unknown) {
        if (!current()) return false
        recordError(field === 'pin' ? 'conversation_pin_failed' : 'notification_pref_failed', err instanceof Error ? err.message : String(err))
      }
      if (state.revision === revision) {
        state.pending = undefined
        state.revision = ++conversationRevision
        const latest = conversations.value.find((c) => c.id === id)
        if (state.reconcile && ok && latest) void loadConversationDetails(id)
        if (latest) {
          setPreferenceValue(latest, state.confirmed, true)
          cacheConversation(latest)
        }
      }
      return ok
    }
    state.pending = state.pending ? state.pending.then(save) : save()
    return state.pending
  }

  async function togglePinConversation(convId: string): Promise<boolean> {
    const conv = conversations.value.find((c) => c.id === convId)
    return conv ? savePreference(conv, !conv.pinned) : false
  }

  async function toggleMuteConversation(convId: string): Promise<boolean> {
    const conv = conversations.value.find((c) => c.id === convId)
    return conv ? savePreference(conv, conv.muted ? 'all' : 'muted') : false
  }

  function markConversationRead(convId: string, through?: number): void {
    const conv = conversations.value.find((c) => c.id === convId)
    if (conv) requestRead(conv, through ?? conv.last_seq)
  }

  function requestRead(conv: ConversationDetailDto, through: number): void {
    const convId = conv.id
    let seq = Math.min(through, conv.last_seq)
    const seen = seenMessages.get(convId)
    const own = ownReceipts.get(convId)
    while (seq < conv.last_seq && (seen?.has(seq + 1) || own?.has(seq + 1))) seq++
    if (seq < conv.read_seq || (seq === conv.read_seq && !conv.mention_unread)) return
    if (!session.accessToken || seq === 0) {
      advanceRead(conv, seq)
      return
    }
    const pending = pendingReads.get(convId)
    if (pending !== undefined) {
      if (seq > pending) pendingReads.set(convId, seq)
      return
    }
    pendingReads.set(convId, seq)
    const gen = switchGeneration
    const state = changeFor(convId)
    const current = () => gen === switchGeneration && changes.get(convId) === state
    void postConversationReadAck(convId, seq).then((ack) => {
      if (current() && ack.conversation_id === convId && Number.isSafeInteger(ack.read_seq) && ack.read_seq >= 0) {
        applyReadAckSync({ conversation_id: convId, last_read_seq: ack.read_seq })
      }
    }).catch((err) => {
      if (gen === switchGeneration) recordError('read_ack_failed', err instanceof Error ? err.message : String(err))
    }).finally(() => {
      if (!current()) return
      const next = pendingReads.get(convId)
      pendingReads.delete(convId)
      if (next && next > seq) markConversationRead(convId, next)
    })
  }

  function markVisibleRead(last: MessageDto): void {
    const conv = activeConversation.value
    const root = last.thread_root_id
    if (!conv || last.conversation_id !== conv.id || (root && root !== threadRootId.value) ||
        last.id.startsWith('local_') || last.seq > conv.last_seq) return
    const rows = root ? activeTopicReplies.value : activeMessages.value
    if (rows.at(-1)?.id !== last.id) return
    if (last.seq <= conv.read_seq + 1) {
      if (last.seq > conv.read_seq || (last.seq === conv.last_seq && conv.mention_unread)) requestRead(conv, last.seq)
      return
    }
    // Only include rows from the visible stream. A newer main message is not
    // evidence that the user opened the topic between it and the last read.
    let seen = seenMessages.get(conv.id)
    if (!seen) seenMessages.set(conv.id, seen = new Set())
    for (let i = rows.length - 1; i >= 0; i--) {
      const row = rows[i]!
      if (row.seq <= conv.read_seq) break
      if (row.conversation_id === conv.id && !row.id.startsWith('local_')) seen.add(row.seq)
    }
    if (seen.has(conv.read_seq + 1)) requestRead(conv, conv.read_seq + 1)
  }

  async function renameConversation(convId: string, nextTitle: string): Promise<boolean> {
    const title = nextTitle.trim()
    const conv = conversations.value.find((c) => c.id === convId)
    if (!title || !conv || isGlobalDmConversationId(convId)) return false
    if (!session.accessToken) {
      conv.title = title
      conv.updated_at = Date.now()
      return true
    }
    try {
      await updateConversationSettings(convId, { title })
      return true
    } catch (err) {
      if (!(err instanceof DOMException && err.name === 'AbortError')) recordError('conversation_rename_failed', String(err))
      return false
    }
  }

  function clearConversationState(id: string, reason: Removal): void {
    unavailable.set(id, { since: ++conversationRevision, reason })
    const purge = reason === 'deleted' || reason === 'left'
    if (purge) {
      clearChatDraft(conversationDraftKey(id))
      clearChatDraftsByPrefix(conversationDraftKey(id, ''))
    }
    changes.delete(id)
    if (purge) leavingConversations.delete(id)
    ownReceipts.delete(id)
    seenMessages.delete(id)
    pendingReads.delete(id)
    messageLoads.delete(id)
    delete conversationMembersByConvId.value[id]
    delete typingUsersByConvId.value[id]
    delete messageStates.value[id]
    delete hasMoreBeforeByConvId.value[id]
    delete loadingOlderByConvId.value[id]
    delete savedChatScrollTopByConv.value[id]
    if (thread.value?.root_message.conversation_id === id || (activeConvId.value === id && threadRootId.value)) closeThread()
    let titlesChanged = false
    for (const msg of messages.value) {
      if (msg.conversation_id !== id) continue
      delete localThreadReplies.value[msg.id]
      delete mirroredTopicRefs.value[msg.id]
      if (purge && Object.hasOwn(topicTitles.value, msg.id)) {
        delete topicTitles.value[msg.id]
        titlesChanged = true
      }
    }
    if (titlesChanged) safeStorageSet(TOPIC_TITLES_STORAGE_KEY, JSON.stringify(topicTitles.value))
    for (const [root, replies] of Object.entries(localThreadReplies.value)) {
      if (replies[0]?.conversation_id === id) delete localThreadReplies.value[root]
    }
    messages.value = messages.value.filter((m) => m.conversation_id !== id)
    for (const entry of Object.values(messageDeliveryById.value)) {
      if (entry.conversationId === id) delete messageDeliveryById.value[entry.messageId]
    }
    const scope = currentScope()
    const gen = switchGeneration
    pauseConversationSends(scope, id)
    void clearConversationData({ ...scope, conversationId: id }, purge).then(() => {
      if (gen === switchGeneration && outboxPending.value.some((item) => item.conversation_id === id)) {
        void refreshOutbox(scope)
      }
    }).catch((err) => recordError('conversation_cache_clear_failed', String(err)))
  }

  function selectAfterRemoval(): void {
    if (!activeConvId.value || activeConversation.value) return
    quotedMessage.value = null
    editingMessageId.value = null
    activeConvId.value = ''
    safeStorageSet(ACTIVE_CONV_STORAGE_KEY, '')
    if (mainView.value !== 'chat') return
    const next = conversations.value.find((c) => convBelongsToSpace(c, activeSpaceId.value))
    if (next) selectConversation(next.id)
    else mainView.value = activeSpaceId.value === 'home' ? 'home' : 'members'
  }

  function removeLocalConversation(id: string, reason: Removal): void {
    if (unavailable.get(id)?.reason === 'deleted') return
    const index = conversations.value.findIndex((c) => c.id === id)
    if (index >= 0) conversations.value.splice(index, 1)
    clearConversationState(id, reason)
    selectAfterRemoval()
  }

  async function leaveConversation(convId: string): Promise<boolean> {
    const conv = conversations.value.find((c) => c.id === convId)
    if (readonly.value || !conv || isGlobalDmConversationId(convId) || leavingConversations.has(convId)) return false
    if (!session.accessToken) {
      removeLocalConversation(convId, 'left')
      return true
    }
    const user = selfUserId.value
    if (!user) return false
    const request = Symbol('leave')
    leavingConversations.set(convId, request)
    try {
      const ack = await removeConversationMember(convId, user, { kind: 'user' })
      if (leavingConversations.get(convId) !== request) return false
      if (!ack.removed || ack.conversation_id !== convId || ack.member_id !== user || ack.member_kind !== 'user') {
        throw new Error('Invalid leave receipt')
      }
      removeLocalConversation(convId, 'left')
      return true
    } catch (err) {
      if (leavingConversations.get(convId) === request) recordError('leave_conversation_failed', String(err))
      return false
    } finally {
      if (leavingConversations.get(convId) === request) leavingConversations.delete(convId)
    }
  }

  async function dissolveConversation(convId: string): Promise<boolean> {
    if (readonly.value) return false
    const conv = conversations.value.find((c) => c.id === convId)
    // Archived groups are only in the administrative directory.
    const allowed = conv ? canManageGroup(conv) : ['owner', 'admin'].includes(currentBaseRole.value)
    if (!convId || isGlobalDmConversationId(convId) || !session.accessToken || !allowed || leavingConversations.has(convId)) return false
    const gen = switchGeneration
    const request = Symbol('dissolve')
    leavingConversations.set(convId, request)
    try {
      const ack = await deleteConversation(convId)
      if (gen !== switchGeneration || !ack.deleted || ack.conversation_id !== convId) return false
      removeLocalConversation(convId, 'deleted')
      return true
    } catch (err) {
      if (gen === switchGeneration && unavailable.get(convId)?.reason === 'deleted') return true
      if (gen === switchGeneration) recordError('conversation_delete_failed', String(err))
      return false
    } finally {
      if (leavingConversations.get(convId) === request) leavingConversations.delete(convId)
    }
  }

  async function openAgentDm(target: AgentTarget, targetChannelEntryId?: string): Promise<ConversationDetailDto | null> {
    if (targetChannelEntryId && targetChannelEntryId !== hydratedEntryId.value) {
      if (!await enterWorkspace(targetChannelEntryId)) return null
    } else if (activeSpaceId.value === 'home' && activeChannelEntryId.value) {
      activeSpaceId.value = activeChannelEntryId.value
    }
    const { id: agentId, kind } = target
    const key = `${kind}:${agentId}`
    const matches = (c: ConversationDetailDto) => c.kind === 'agent_dm' &&
      (conversationMembersByConvId.value[c.id] ?? c.members)?.some((m) => conversationMemberKey(m) === key)
    let existing = conversations.value.find(matches)
    if (!existing && session.accessToken) {
      // The list carries policy IDs, not recipient kinds. Resolve only plausible DMs.
      const check = conversationRequestGuard()
      for (const c of conversations.value) {
        if (c.kind !== 'agent_dm' || !c.allowed_companion_ids?.includes(agentId) ||
            conversationMembersByConvId.value[c.id] || c.members) continue
        await loadConversationDetails(c.id)
        check()
        existing = conversations.value.find(matches)
        if (existing) break
        if (conversations.value.some((v) => v.id === c.id) && !conversationMembersByConvId.value[c.id]) {
          throw new Error('Could not verify the direct message recipient')
        }
      }
    }
    if (existing) {
      selectConversation(existing.id)
      return existing
    }

    const agent = chatAgents.value.find((c) => c.companion_id === agentId &&
      ('member_kind' in c ? c.member_kind : 'companion') === kind)
    const agentName = agent?.name || agentId
    if (session.accessToken) {
      return createRealConversation({
        title: agentName, kind: 'agent_dm', visibility: 'private', agents: [target],
      })
    }

    const channelId = activeChannelId.value || channels.value[0]?.id || ''
    const now = Date.now()
    const created: ConversationDetailDto = {
      id: `cnv_${kind}_${agentId}`,
      channel_id: channelId,
      kind: 'agent_dm',
      title: agentName,
      visibility: 'private',
      last_seq: 0,
      read_seq: 0,
      mention_unread: 0,
      last_preview_text: '',
      last_message_at: now,
      pinned: false,
      muted: false,
      created_at: now,
      updated_at: now,
      allowed_companion_ids: [agentId],
      companion_policy: 'allowlist',
      members: [{ member_kind: kind, member_id: agentId, display_name: agentName }],
    }
    conversations.value.unshift(created)
    if (channelId) activeSpaceId.value = channelId
    selectConversation(created.id)
    return created
  }

  function openChatView(): void {
    mainView.value = 'chat'
    if (workItemViewMode.value === 'focus') {
      activeWorkItemId.value = null
      workItemViewMode.value = 'closed'
    }
  }

  function openWorkCenter(): void {
    mainView.value = 'work'
    if (topicViewMode.value === 'focus') topicViewMode.value = 'drawer'
    if (workItemViewMode.value === 'focus') {
      activeWorkItemId.value = null
      workItemViewMode.value = 'closed'
    }
    void Promise.all([
      loadProjects(activeBackendSpaceId.value),
      activeBackendSpaceId.value ? loadSpaceCatalog(activeBackendSpaceId.value) : Promise.resolve(),
    ])
  }

  function openCanvasView(boardId?: string): void {
    if (boardId) {
      activeCanvasBoardId.value = boardId
    } else if (!activeCanvasBoardId.value) {
      const sp = activeBackendSpaceId.value || activeChannelId.value || 'default'
      activeCanvasBoardId.value = `brd_${sp}`
    }
    mainView.value = 'canvas'
    if (topicViewMode.value === 'focus') topicViewMode.value = 'drawer'
    if (workItemViewMode.value === 'focus') {
      activeWorkItemId.value = null
      workItemViewMode.value = 'closed'
    }
  }

  function openAutomationView(): void {
    mainView.value = 'automation'
    if (topicViewMode.value === 'focus') topicViewMode.value = 'drawer'
    if (workItemViewMode.value === 'focus') {
      activeWorkItemId.value = null
      workItemViewMode.value = 'closed'
    }
    void Promise.all([
      loadProjects(activeBackendSpaceId.value),
      loadOfficeBridgeState(activeBackendSpaceId.value),
      activeBackendSpaceId.value ? loadSpaceCatalog(activeBackendSpaceId.value) : Promise.resolve(),
    ])
  }

  function openWorkThreadInChat(convId: string, threadId: string): void {
    selectConversation(convId)
    activeWorkThreadId.value = threadId
    mainView.value = 'chat'
    void loadConversationWorkThreads(convId)
  }

  function openChannelMembers(): void {
    mainView.value = 'members'
    if (topicViewMode.value === 'focus') topicViewMode.value = 'drawer'
    if (workItemViewMode.value === 'focus') {
      activeWorkItemId.value = null
      workItemViewMode.value = 'closed'
    }
    void Promise.all([
      refreshDirectory(),
      refreshWorkerAgents(),
      loadOfficeBridgeState(activeBackendSpaceId.value),
    ])
  }

  function openChannelBoard(): void {
    mainView.value = 'board'
    if (topicViewMode.value === 'focus') topicViewMode.value = 'drawer'
    if (workItemViewMode.value === 'focus') {
      activeWorkItemId.value = null
      workItemViewMode.value = 'closed'
    }
    void Promise.all([
      loadWorkViews(),
      loadProjects(activeBackendSpaceId.value),
      activeBackendSpaceId.value ? loadSpaceCatalog(activeBackendSpaceId.value) : Promise.resolve(),
      activeConvId.value ? loadConversationWorkThreads(activeConvId.value) : Promise.resolve(),
    ])
  }

  function openChannelManage(tab: ChannelManageTabKey = 'general'): void {
    if (mainView.value !== 'manage') {
      manageReturnView.value = mainView.value
    }
    manageInitialTab.value = tab
    mainView.value = 'manage'
  }

  function closeChannelManage(): void {
    const target = manageReturnView.value
    mainView.value = target && target !== 'manage' ? target : 'chat'
  }

  function openContactsHub(): void {
    if (activeSpaceId.value === 'home') {
      homeTab.value = 'directory'
      mainView.value = 'home'
    } else {
      openChannelMembers()
    }
  }

  async function openActionInbox(): Promise<void> {
    const entry = activeChannelEntry.value
    if (!entry) return selectSpace('home')
    if (activeSpaceId.value === 'home' || hydratedEntryId.value !== entry.id) {
      if (!await enterWorkspace(entry.id) || activeSpaceId.value !== entry.id || mainView.value !== 'members') return
    }
    mainView.value = 'inbox'
    if (topicViewMode.value === 'focus') topicViewMode.value = 'drawer'
    if (workItemViewMode.value === 'focus') {
      activeWorkItemId.value = null
      workItemViewMode.value = 'closed'
    }
  }

  async function setConversationNotificationPref(
    convId: string,
    preference: ConversationNotificationPref,
  ): Promise<boolean> {
    const conv = conversations.value.find((c) => c.id === convId)
    return conv ? savePreference(conv, preference) : false
  }

  function applyRemotePreference(data: unknown): void {
    if (!isRecord(data) || data.channel_id !== activeChannelId.value || data.user_id !== selfUserId.value) return
    const conv = conversations.value.find((c) => c.id === data.conversation_id)
    if (!conv || isGlobalDmConversationId(conv.id)) return
    const value = typeof data.pinned === 'boolean' ? data.pinned : data.preference
    if (typeof value !== 'boolean' && value !== 'all' && value !== 'mentions' && value !== 'muted') return
    const state = changeFor(conv.id)
    const field = typeof value === 'boolean' ? 'pin' : 'notifications'
    const pending = state[field]
    if (pending?.pending) {
      pending.confirmed = value
      pending.reconcile = true
      if (value === 'muted') conv.mention_unread = 0
      cacheConversation(conv)
      return
    }
    state[field] = { confirmed: value, revision: ++conversationRevision }
    setPreferenceValue(conv, value, true)
    cacheConversation(conv)
  }

  function applyReadAckSync(payload: {
    conversation_id?: string
    last_read_seq?: number
    source_device_id?: string
  }): void {
    const convId = (payload.conversation_id || '').trim()
    const nextSeq = Number(payload.last_read_seq ?? 0)
    if (!convId || !Number.isSafeInteger(nextSeq) || nextSeq <= 0) return
    if (payload.source_device_id && payload.source_device_id === deviceId()) return
    const conv = conversations.value.find((c) => c.id === convId)
    if (!conv || nextSeq < conv.read_seq) return
    advanceRead(conv, nextSeq)
    const scope = currentScope()
    if (scope.userId && scope.channelId) {
      void putScopedSyncCursor({ ...scope, conversationId: convId }, { lastReadSeq: conv.read_seq }).catch(() => {})
    }
  }

  const globalUnreadSummary = computed(() => {
    let totalUnread = 0
    let totalMentions = 0
    for (const c of conversations.value) {
      if (c.muted || c.notification_pref === 'muted') continue
      const unread = Math.max(0, (c.last_seq ?? 0) - (c.read_seq ?? 0))
      const mentions = Math.max(0, c.mention_unread ?? 0)
      if (c.notification_pref === 'mentions') {
        totalUnread += mentions
      } else {
        totalUnread += unread
      }
      totalMentions += mentions
    }
    return { count: totalUnread, hasMention: totalMentions > 0, mentionCount: totalMentions }
  })

  function applySelfProfileSync(updated: {
    id: string
    handle?: string
    display_name?: string
    avatar_url?: string
    status_text?: string
  }): void {
    const uid = updated.id || selfUserId.value
    const nextName = (updated.display_name ?? '').trim()
    const nextAvatar = updated.avatar_url ?? ''
    const nextStatus = updated.status_text

    if (uid && nextName) {
      principals.value = { ...principals.value, [uid]: nextName }
    }
    if (uid) {
      const nextAvatars = { ...principalAvatars.value }
      if (nextAvatar) nextAvatars[uid] = nextAvatar
      else delete nextAvatars[uid]
      principalAvatars.value = nextAvatars
    }
    if (uid && directoryMembers.value.length > 0) {
      directoryMembers.value = directoryMembers.value.map((m) =>
        m.user_id === uid
          ? {
              ...m,
              ...(nextName ? { display_name: nextName } : {}),
              avatar_url: nextAvatar || undefined,
              ...(typeof nextStatus === 'string' ? { status_text: nextStatus } : {}),
            }
          : m,
      )
    }
    if (uid && globalHumanMembers.value.length > 0) {
      const currentEntryId = activeChannelEntry.value?.id
      globalHumanMembers.value = globalHumanMembers.value.map((m) =>
        m.user_id === uid && (!currentEntryId || m.channelEntryId === currentEntryId)
          ? {
              ...m,
              ...(nextName ? { display_name: nextName } : {}),
              avatar_url: nextAvatar || undefined,
              ...(typeof nextStatus === 'string' ? { status_text: nextStatus } : {}),
            }
          : m,
      )
    }
    if (activeChannelEntry.value && nextName) {
      updateChannelEntryStatus(activeChannelEntry.value.id, { displayName: nextName })
    }
    if (currentAuthUser.value && (!uid || currentAuthUser.value.id === uid)) {
      currentAuthUser.value = {
        ...currentAuthUser.value,
        ...(nextName ? { display_name: nextName } : {}),
        avatar_url: nextAvatar || undefined,
        ...(typeof nextStatus === 'string' ? { status_text: nextStatus } : {}),
      } as typeof currentAuthUser.value
    }
  }

  function applyThreadSnapshot(remote: ThreadResponse): void {
    thread.value = remote
    // Only fold confirmed sends into the conversation window. An isolated topic
    // snapshot must not move the conversation's history pagination boundary.
    const acknowledged = remote.replies.filter((item) => reconcileMessageDelivery(item))
    if (acknowledged.length) {
      const rootId = remote.root_message.id
      localThreadReplies.value[rootId] = mergeScopedMessages(localThreadReplies.value[rootId] ?? [], acknowledged)
      const conv = conversations.value.find((c) => c.id === remote.root_message.conversation_id)
      if (conv) for (const message of acknowledged) observeReceipt(conv, message)
    }
  }

  async function openThread(messageId: string, mode?: DetailViewMode): Promise<void> {
    const conv = activeConversation.value
    const localRoot = messages.value.find((m) => m.id === messageId) ?? null
    if (!conv && !localRoot) return

    activeWorkItemId.value = null
    workItemViewMode.value = 'closed'

    threadRootId.value = messageId
    topicViewMode.value = mode ?? prefs.value.detailViewMode ?? 'focus'
    threadError.value = null

    if (localRoot) {
      thread.value = {
        root_message: localRoot,
        replies: repliesForRoot(messageId),
        linked_work_items: thread.value?.root_message.id === messageId ? thread.value.linked_work_items : [],
        has_more: false,
      }
    }

    // E2E-3: Never fetch server thread endpoint for an unpersisted optimistic local_ ID (avoids 404).
    if (!conv || !channelBearer.value || messageId.startsWith('local_')) return
    const gen = switchGeneration
    try {
      const remote = await getConversationThread(conv.id, messageId)
      if (gen === switchGeneration && activeConvId.value === conv.id && threadRootId.value === messageId) {
        applyThreadSnapshot(remote)
      }
    } catch (err: unknown) {
      if (!localRoot && gen === switchGeneration && activeConvId.value === conv.id && threadRootId.value === messageId) {
        thread.value = null
        threadError.value = err instanceof Error ? err.message : String(err)
      }
    }
  }

  function expandTopicToFocus(): void {
    if (threadRootId.value === null) return
    topicViewMode.value = 'focus'
    setPref('detailViewMode', 'focus')
  }

  function dockTopicToDrawer(): void {
    if (threadRootId.value === null) return
    topicViewMode.value = 'drawer'
    setPref('detailViewMode', 'drawer')
  }

  function closeThread(): void {
    thread.value = null
    threadRootId.value = null
    threadError.value = null
    topicViewMode.value = 'closed'
  }

  function openWorkItemDetail(workItemId: string, mode?: DetailViewMode): void {
    if (!workItemId) return
    if (workItemViewMode.value !== 'focus') {
      workItemReturnView.value = mainView.value
    }
    closeThread()
    activeWorkItemId.value = workItemId
    workItemViewMode.value = mode ?? prefs.value.detailViewMode ?? 'focus'
  }

  function expandWorkItemToFocus(): void {
    if (activeWorkItemId.value === null) return
    if (workItemViewMode.value !== 'focus') {
      workItemReturnView.value = mainView.value
    }
    workItemViewMode.value = 'focus'
    setPref('detailViewMode', 'focus')
  }

  function dockWorkItemToDrawer(): void {
    if (activeWorkItemId.value === null) return
    workItemViewMode.value = 'drawer'
    setPref('detailViewMode', 'drawer')
  }

  function closeWorkItemDetail(restoreReturnView = true): void {
    const wasFocus = workItemViewMode.value === 'focus'
    activeWorkItemId.value = null
    workItemViewMode.value = 'closed'
    if (restoreReturnView && wasFocus) {
      mainView.value = workItemReturnView.value
    }
  }

  function setTopicTitle(rootMessageId: string, title: string): void {
    const trimmed = title.trim()
    const next = { ...topicTitles.value }
    if (trimmed) next[rootMessageId] = trimmed
    else delete next[rootMessageId]
    topicTitles.value = next
    safeStorageSet(TOPIC_TITLES_STORAGE_KEY, JSON.stringify(next))
  }

  function serializeAttachments(
    items: readonly WorkspaceAttachment[] | undefined,
  ): ChatMessageAttachment[] {
    if (!items || items.length === 0) return []
    return items.map((att) => {
      const extended = att as ChatMessageAttachment & {
        kind?: 'image' | 'video' | 'audio' | 'file'
        durationMs?: number | null
        width?: number | null
        height?: number | null
        waveform?: readonly number[] | null
        posterUrl?: string | null
        isVoice?: boolean
      }
      return {
        id: att.id,
        name: att.name,
        mimeType: att.mimeType,
        size: att.size,
        url: att.url ?? att.previewUrl ?? null,
        previewUrl: att.previewUrl ?? att.url ?? null,
        isImage: att.isImage,
        ...(extended.kind ? { kind: extended.kind } : {}),
        ...(extended.durationMs !== undefined ? { durationMs: extended.durationMs } : {}),
        ...(extended.width !== undefined ? { width: extended.width } : {}),
        ...(extended.height !== undefined ? { height: extended.height } : {}),
        ...(extended.waveform ? { waveform: extended.waveform } : {}),
        ...(extended.posterUrl ? { posterUrl: extended.posterUrl } : {}),
        ...(extended.isVoice !== undefined ? { isVoice: extended.isVoice } : {}),
      } as ChatMessageAttachment
    })
  }

  function sendThreadReply(
    rootMessageId: string,
    body: string,
    options: {
      alsoSendToMain?: boolean
      mentionedIds?: string[]
      quotedMessage?: ChatQuotedMessage | null
      attachments?: readonly WorkspaceAttachment[]
    } = {},
  ): MessageDto | null {
    const text = body.trim()
    const attachments = serializeAttachments(options.attachments)
    if (text === '' && attachments.length === 0) return null
    const root = messages.value.find((m) => m.id === rootMessageId) ?? thread.value?.root_message ?? null
    const conv = activeConversation.value
    const channelId = root?.channel_id ?? conv?.channel_id ?? activeChannelId.value
    const conversationId = root?.conversation_id ?? conv?.id ?? activeConvId.value
    if (!conversationId || conversationId !== conv?.id || readonly.value || unavailable.has(conversationId) ||
        leavingConversations.has(conversationId)) return null

    const existingReplies = repliesForRoot(rootMessageId)
    const seq = existingReplies.reduce((max, m) => Math.max(max, m.seq), 100) + 1
    const clientMsgId = `cli_tr_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`
    const payloadJson: Record<string, unknown> = {}
    if (options.mentionedIds?.length) payloadJson.mentioned_ids = options.mentionedIds
    if (options.quotedMessage) payloadJson.quoted_message = options.quotedMessage
    if (attachments.length > 0) payloadJson.attachments = attachments

    const localId = `local_${clientMsgId}`
    const initialStatus: MessageDeliveryStatus = session.accessToken ? 'pending' : 'sent'
    const replyPayload: Record<string, unknown> = {
      ...payloadJson,
      delivery_status: initialStatus,
    }

    const reply: MessageDto = {
      id: localId,
      channel_id: isGlobalDmConversationId(conversationId) ? '' : channelId,
      conversation_id: conversationId,
      seq,
      sender_kind: 'user',
      sender_id: selfUserId.value,
      client_msg_id: clientMsgId,
      thread_root_id: rootMessageId,
      reply_to_id: options.quotedMessage?.messageId ?? rootMessageId,
      kind: 'text',
      body_text: text,
      payload_json: replyPayload,
      created_at: Date.now(),
    }

    const bucket = localThreadReplies.value[rootMessageId] ?? []
    localThreadReplies.value = {
      ...localThreadReplies.value,
      [rootMessageId]: [...bucket, reply],
    }

    if (thread.value && thread.value.root_message.id === rootMessageId) {
      thread.value = {
        ...thread.value,
        replies: [...thread.value.replies, reply],
      }
    }

    if (session.accessToken) {
      void startMessageDelivery({
        messageId: localId,
        queueId: crypto.randomUUID(),
        clientMsgId,
        conversationId,
        threadRootId: rootMessageId,
        replyToId: options.quotedMessage?.messageId ?? rootMessageId,
        body: text,
        previewText: text || `[${attachments.length} attachment(s)]`,
        payloadJson,
        rawAttachments: options.attachments,
        status: 'pending',
      })
    }

    if (options.alsoSendToMain) {
      const mirrored = sendMessage(text, {
        mentionedIds: options.mentionedIds,
        quote: options.quotedMessage,
        attachments: options.attachments,
      })
      if (mirrored) {
        mirroredTopicRefs.value = {
          ...mirroredTopicRefs.value,
          [mirrored.id]: {
            topicId: rootMessageId,
            rootMessageId,
            title: topicTitles.value[rootMessageId] ?? null,
          },
        }
      }
    }

    return reply
  }

  function startNewTopic(
    title: string, body: string, mentionedIds: string[] = [], attachments?: readonly WorkspaceAttachment[],
  ): MessageDto | null {
    const cleanTitle = title.trim()
    const cleanBody = body.trim()
    if (!cleanBody && !attachments?.length) return null
    const rootMsg = sendMessage(cleanBody, {
      mentionedIds, attachments,
      topicTitle: cleanTitle || undefined,
    })
    if (!rootMsg) return null
    if (cleanTitle) setTopicTitle(rootMsg.id, cleanTitle)
    void openThread(rootMsg.id)
    return rootMsg
  }

  function toggleChatStyle(): void {
    const channelId = activeChannelId.value || activeSpaceId.value
    const kind = activeConversationStyleKind.value
    const next: ChatStyle = chatStyle.value === 'bubble' ? 'compact' : 'bubble'
    channelKindOverrides.value = {
      ...channelKindOverrides.value,
      [`${channelId}:${kind}`]: next,
    }
    safeStorageSet(channelKindStyleStorageKey(channelId, kind), next)
  }

  function setChatStyle(channelId: string, style: ChatStyle): void {
    styleOverrides.value = { ...styleOverrides.value, [channelId]: style }
    safeStorageSet(styleStorageKey(channelId), style)
    const nextKindOverrides = { ...channelKindOverrides.value }
    delete nextKindOverrides[`${channelId}:dm`]
    delete nextKindOverrides[`${channelId}:group`]
    channelKindOverrides.value = nextKindOverrides
    safeStorageRemove(channelKindStyleStorageKey(channelId, 'dm'))
    safeStorageRemove(channelKindStyleStorageKey(channelId, 'group'))
  }

  function setKindChatStyle(kind: ConversationStyleKind, style: ChatStyle): void {
    kindStyleDefaults.value = { ...kindStyleDefaults.value, [kind]: style }
    safeStorageSet(kindStyleStorageKey(kind), style)
  }

  function clearStyleOverride(channelId: string): void {
    const next = { ...styleOverrides.value }
    delete next[channelId]
    styleOverrides.value = next
    safeStorageRemove(styleStorageKey(channelId))

    const nextKind = { ...channelKindOverrides.value }
    delete nextKind[`${channelId}:dm`]
    delete nextKind[`${channelId}:group`]
    channelKindOverrides.value = nextKind
    safeStorageRemove(channelKindStyleStorageKey(channelId, 'dm'))
    safeStorageRemove(channelKindStyleStorageKey(channelId, 'group'))
  }

  const pinnedMessages = computed<MessageDto[]>(() =>
    activeMessages.value.filter(
      (m) => Boolean(m.payload_json?.pinned) && !m.payload_json?.deleted && !m.payload_json?.recalled,
    ),
  )

  const pinnedMessageIds = computed<string[]>(() =>
    pinnedMessages.value.map((m) => m.id),
  )

  const lastOwnActiveMessage = computed<MessageDto | null>(() => {
    for (let i = activeMessages.value.length - 1; i >= 0; i -= 1) {
      const msg = activeMessages.value[i]!
      if (isSelfSender(msg.sender_id) && !msg.payload_json?.deleted && !msg.payload_json?.recalled) {
        return msg
      }
    }
    return null
  })

  const lastOwnTopicReply = computed<MessageDto | null>(() => {
    for (let i = activeTopicReplies.value.length - 1; i >= 0; i -= 1) {
      const msg = activeTopicReplies.value[i]!
      if (isSelfSender(msg.sender_id) && !msg.payload_json?.deleted && !msg.payload_json?.recalled) {
        return msg
      }
    }
    return null
  })

  function setQuotedMessage(quote: ChatQuotedMessage | null): void {
    quotedMessage.value = quote
  }

  function clearQuotedMessage(): void {
    quotedMessage.value = null
  }

  function startEditingMessage(messageId: string): boolean {
    if (readonly.value) return false
    const target =
      messages.value.find((m) => m.id === messageId) ??
      Object.values(localThreadReplies.value)
        .flat()
        .find((m) => m.id === messageId)
    if (!target || !isSelfSender(target.sender_id) || target.payload_json?.deleted || target.payload_json?.recalled) {
      return false
    }
    editingMessageId.value = messageId
    return true
  }

  function cancelEditingMessage(): void {
    editingMessageId.value = null
  }

  function updateMessageById(
    messageId: string,
    updater: (msg: MessageDto) => MessageDto,
  ): MessageDto | null {
    const idx = messages.value.findIndex((m) => m.id === messageId)
    if (idx >= 0) {
      const updated = updater(messages.value[idx]!)
      messages.value[idx] = updated
      if (thread.value?.root_message.id === messageId) {
        thread.value = { ...thread.value, root_message: updated }
      }
      return updated
    }

    for (const [rootId, bucket] of Object.entries(localThreadReplies.value)) {
      const replyIdx = bucket.findIndex((m) => m.id === messageId)
      if (replyIdx >= 0) {
        const updated = updater(bucket[replyIdx]!)
        const nextBucket = bucket.map((m, i) => (i === replyIdx ? updated : m))
        localThreadReplies.value = {
          ...localThreadReplies.value,
          [rootId]: nextBucket,
        }
        if (thread.value && thread.value.root_message.id === rootId) {
          thread.value = {
            ...thread.value,
            replies: thread.value.replies.map((r) => (r.id === messageId ? updated : r)),
          }
        }
        return updated
      }
    }

    return null
  }

  function updateDispatches(messageId: string, dispatches: AgentDispatchDto[]): void {
    const update = (msg: MessageDto) => ({ ...msg, dispatches })
    if (updateMessageById(messageId, update) || !thread.value) return
    if (thread.value.root_message.id === messageId) thread.value.root_message = update(thread.value.root_message)
    thread.value.replies = thread.value.replies.map((r) => r.id === messageId ? update(r) : r)
  }

  function normalizeReactions(raw: unknown): ChatMessageReaction[] {
    const selfId = selfUserId.value
    if (Array.isArray(raw)) {
      const list: ChatMessageReaction[] = []
      for (const item of raw) {
        if (!isRecord(item) || typeof item.emoji !== 'string' || !item.emoji) continue
        const userIds = Array.isArray(item.userIds)
          ? item.userIds.filter((u): u is string => typeof u === 'string')
          : Array.isArray(item.users)
            ? item.users.filter((u): u is string => typeof u === 'string')
            : []
        const count =
          typeof item.count === 'number' && Number.isFinite(item.count)
            ? item.count
            : userIds.length
        const reactedBySelf =
          typeof item.reactedBySelf === 'boolean'
            ? item.reactedBySelf
            : Boolean(selfId && userIds.includes(selfId))
        if (count > 0) {
          list.push({
            emoji: item.emoji,
            count,
            reactedBySelf,
            userIds: userIds.length > 0 ? [...new Set(userIds)] : undefined,
          })
        }
      }
      return list
    }
    if (isRecord(raw)) {
      const list: ChatMessageReaction[] = []
      for (const [emoji, users] of Object.entries(raw)) {
        if (Array.isArray(users)) {
          const userIds = [...new Set(users.filter((u): u is string => typeof u === 'string'))]
          if (userIds.length > 0) {
            list.push({
              emoji,
              count: userIds.length,
              reactedBySelf: Boolean(selfId && userIds.includes(selfId)),
              userIds,
            })
          }
        }
      }
      return list
    }
    return []
  }

  const reactionsByMsgId = computed<Record<string, readonly ChatMessageReaction[]>>(() => {
    const map: Record<string, readonly ChatMessageReaction[]> = {}
    for (const msg of messages.value) {
      const list = normalizeReactions(msg.payload_json?.reactions)
      if (list.length > 0) map[msg.id] = list
    }
    for (const bucket of Object.values(localThreadReplies.value)) {
      for (const reply of bucket) {
        const list = normalizeReactions(reply.payload_json?.reactions)
        if (list.length > 0) map[reply.id] = list
      }
    }
    return map
  })

  // HTTP and im.event report membership, not a second toggle. An echo may
  // arrive before the request settles, including when its response is lost.
  const pendingReactions = new Map<string, { acknowledged: boolean }>()
  const reactionKey = (id: string, emoji: string) => JSON.stringify([switchGeneration, id, emoji])

  function applyReaction(delta: ReactionToggleDto, convId?: string): void {
    const { message_id: id, emoji, user_id: actor, added } = delta
    const self = selfUserId.value
    updateMessageById(id, (msg) => {
      if ((convId && msg.conversation_id !== convId) || msg.recalled_at) return msg
      if (actor === self) {
        const pending = pendingReactions.get(reactionKey(id, emoji))
        if (pending) pending.acknowledged = true
      }
      const current = normalizeReactions(msg.payload_json?.reactions)
      const prior = current.find((r) => r.emoji === emoji)
      const users = new Set(prior?.userIds)
      if (added) users.add(actor)
      else users.delete(actor)
      const count = delta.counts[emoji] ?? users.size
      const reactions = current.filter((r) => r.emoji !== emoji)
      if (count > 0) reactions.push({ emoji, count, userIds: [...users], reactedBySelf: users.has(self) })
      return { ...msg, payload_json: { ...msg.payload_json, reactions } }
    })
  }

  function toggleReaction(messageId: string, emoji: string, userId?: string): boolean {
    if (readonly.value) return false
    const cleanEmoji = emoji.trim()
    const actor = userId || selfUserId.value
    const gen = switchGeneration
    const key = reactionKey(messageId, cleanEmoji)
    if (!cleanEmoji || !actor || pendingReactions.has(key)) return false
    const remote = Boolean(session.accessToken && !messageId.startsWith('local_'))
    let wasAdded = false
    const updated = updateMessageById(messageId, (msg) => {
      const current = normalizeReactions(msg.payload_json?.reactions)
      wasAdded = Boolean(current.find((r) => r.emoji === cleanEmoji)?.reactedBySelf)
      const next = toggleReactionList(current, cleanEmoji, actor)
      return { ...msg, payload_json: { ...msg.payload_json, reactions: next } }
    })
    if (updated && remote) {
      const pending = { acknowledged: false }
      pendingReactions.set(key, pending)
      void toggleMessageReaction(messageId, cleanEmoji).then((delta) => {
        if (gen === switchGeneration && !pending.acknowledged) applyReaction(delta, updated.conversation_id)
      }, (err: unknown) => {
        if (gen !== switchGeneration || pending.acknowledged) return
        applyReaction({ message_id: messageId, emoji: cleanEmoji, user_id: actor, added: wasAdded, counts: {} }, updated.conversation_id)
        recordError('reaction_failed', err instanceof Error ? err.message : String(err))
      }).finally(() => pendingReactions.delete(key))
    }
    return updated !== null
  }

  function togglePinMessage(messageId: string): boolean {
    if (readonly.value) return false
    let previousPayload: Record<string, unknown> | undefined
    let nextPinned = false
    const updated = updateMessageById(messageId, (msg) => {
      previousPayload = msg.payload_json ? { ...msg.payload_json } : undefined
      nextPinned = !Boolean(msg.payload_json?.pinned)
      return {
        ...msg,
        payload_json: {
          ...(msg.payload_json ?? {}),
          pinned: nextPinned,
          pinned_at: nextPinned ? Date.now() : undefined,
          pinned_by: nextPinned ? selfUserId.value || undefined : undefined,
        },
      }
    })
    if (updated && session.accessToken && !messageId.startsWith('local_')) {
      const req = nextPinned ? pinMessage(messageId) : unpinMessage(messageId)
      void req
        .then((persisted) => {
          if (persisted?.id) {
            updateMessageById(persisted.id, () => persisted)
          }
        })
        .catch((err: unknown) => {
          // Roll back optimistic toggle if server rejected the pin update.
          updateMessageById(messageId, (msg) => ({
            ...msg,
            payload_json: previousPayload ?? {},
          }))
          recordError('message_pin_failed', err instanceof Error ? err.message : String(err))
        })
    }
    return nextPinned
  }

  function editMessage(messageId: string, nextBody: string): boolean {
    if (readonly.value) return false
    const trimmed = nextBody.trim()
    if (!trimmed) return false
    let didEdit = false
    const updated = updateMessageById(messageId, (msg) => {
      if (!isSelfSender(msg.sender_id) || msg.payload_json?.deleted || msg.payload_json?.recalled) {
        return msg
      }
      didEdit = true
      return {
        ...msg,
        body_text: trimmed,
        payload_json: {
          ...(msg.payload_json ?? {}),
          edited: true,
          edited_at: Date.now(),
        },
      }
    })
    if (didEdit && updated) {
      const conv = conversations.value.find((c) => c.id === updated.conversation_id)
      if (conv && activeMessages.value[activeMessages.value.length - 1]?.id === updated.id) {
        conv.last_preview_text = `${principalName(selfUserId.value)}: ${trimmed}`
      }
      if (editingMessageId.value === messageId) {
        editingMessageId.value = null
      }
      if (session.accessToken && !messageId.startsWith('local_')) {
        void patchMessage(messageId, { body_text: trimmed }).catch(() => {})
      }
    }
    return didEdit
  }

  function deleteMessage(messageId: string): boolean {
    if (readonly.value) return false
    let didDelete = false
    const updated = updateMessageById(messageId, (msg) => {
      if (!isSelfSender(msg.sender_id)) return msg
      didDelete = true
      return {
        ...msg,
        body_text: '',
        payload_json: {
          ...(msg.payload_json ?? {}),
          recalled: true,
          deleted: true,
          deleted_at: Date.now(),
          pinned: false,
        },
      }
    })
    if (didDelete && updated) {
      if (editingMessageId.value === messageId) {
        editingMessageId.value = null
      }
      if (quotedMessage.value?.messageId === messageId) {
        quotedMessage.value = null
      }
      if (session.accessToken && !messageId.startsWith('local_')) {
        void recallMessage(messageId).catch(() => {})
      }
    }
    return didDelete
  }

  function clearActiveConversationMessages(): void {
    const convId = activeConvId.value
    if (!convId) return
    messages.value = messages.value.filter((m) => m.conversation_id !== convId)
    const conv = activeConversation.value
    if (conv) {
      conv.last_preview_text = ''
    }
    closeThread()
    quotedMessage.value = null
    editingMessageId.value = null
  }

  function searchActiveMessages(query: string): MessageDto[] {
    const needle = query.trim().toLowerCase()
    if (!needle) return []
    return activeMessages.value.filter((msg) => {
      if (msg.payload_json?.deleted || msg.payload_json?.recalled) return false
      const bodyMatch = msg.body_text.toLowerCase().includes(needle)
      const authorMatch = principalName(msg.sender_id).toLowerCase().includes(needle)
      return bodyMatch || authorMatch
    })
  }

  function setDelivery(entry: MessageDeliveryState, status: MessageDeliveryStatus, error?: string): void {
    messageDeliveryById.value[entry.messageId] = { ...entry, status, error }
    updateMessageById(entry.messageId, (msg) => ({
      ...msg, payload_json: { ...msg.payload_json, delivery_status: status, delivery_error: error },
    }))
  }

  // Once persisted, a row is visible to reconnect replay before enqueue returns.
  const startingDeliveries = new Set<string>()

  async function startMessageDelivery(entry: MessageDeliveryState): Promise<boolean> {
    const gen = switchGeneration
    const scope = currentScope()
    const current = () => gen === switchGeneration && messageDeliveryById.value[entry.messageId]?.queueId === entry.queueId
    const raw = entry.rawAttachments
    const files = raw?.length ? raw.map((att) => ('file' in att && att.file) || null) : undefined
    const payloadJson = files ? {
      ...entry.payloadJson,
      attachments: (entry.payloadJson.attachments as ChatMessageAttachment[]).map((att) => ({
        ...att, url: null, previewUrl: null, posterUrl: null,
      })),
    } : entry.payloadJson
    if (entry.enqueueFailed) setDelivery(entry, 'pending')
    else messageDeliveryById.value[entry.messageId] = entry
    let queued = false
    startingDeliveries.add(entry.messageId)
    try {
      const record = await enqueueScopedOutboxMessage({
        scope, queueId: entry.queueId, conversationId: entry.conversationId,
        clientMsgId: entry.clientMsgId, localMessageId: entry.messageId,
        body: entry.body, previewText: entry.previewText, payloadJson, attachmentSources: files,
        replyToId: entry.replyToId, threadRootId: entry.threadRootId, topicTitle: entry.topicTitle,
      })
      if (!record) throw new Error('无法保存待发消息')
      queued = true
      if (!current()) return false
      const delivery = messageDeliveryById.value[entry.messageId]!
      delete delivery.enqueueFailed
      delete delivery.rawAttachments
      return await sendQueuedOutboxNow(record)
    } catch (err) {
      if (current()) {
        const message = queued ? '无法更新发件箱，请重试' : '无法保存待发消息，请检查本机存储空间后重试'
        setDelivery({ ...entry, enqueueFailed: !queued }, 'failed', message)
        recordError('outbox_write_failed', String(err))
      }
      return false
    } finally {
      startingDeliveries.delete(entry.messageId)
    }
  }

  function deliveryFor(messageId: string): MessageDeliveryState | undefined {
    return messageDeliveryById.value[messageId] ?? activeFailures.value.find((d) => d.messageId === messageId)
  }

  async function retryFailedMessage(messageId: string): Promise<boolean> {
    const entry = deliveryFor(messageId)
    if (!entry || entry.status !== 'failed' || conversationReadOnly(entry.conversationId) || !session.accessToken) return false
    if (entry.enqueueFailed) return startMessageDelivery(entry)
    const gen = switchGeneration
    const scope = { ...currentScope(), conversationId: entry.conversationId }
    try {
      const record = await getScopedOutboxRecord(scope, entry.clientMsgId)
      if (!record || record.queueId !== entry.queueId || gen !== switchGeneration ||
          deliveryFor(messageId)?.status !== 'failed') return false
      if (await sendQueuedOutboxNow(record)) return true
      // The wire ACK can retire the queue before HTTP returns.
      const rows = entry.threadRootId ? repliesForRoot(entry.threadRootId) : messages.value
      return gen === switchGeneration && rows.some((m) => isMessageAck(m, entry.conversationId, scope.userId,
        entry.clientMsgId, isGlobalDmConversationId(entry.conversationId) ? '' : scope.channelId, entry.threadRootId))
    } catch (err) {
      recordError('outbox_retry_failed', String(err))
      return false
    }
  }

  function discardFailedMessage(messageId: string): boolean {
    const entry = deliveryFor(messageId)
    if (!entry) return false
    delete messageDeliveryById.value[messageId]
    outboxPending.value = outboxPending.value.filter((row) => row.local_id !== messageId || row.queue_id !== entry.queueId)
    void markOutboxAcked(entry.clientMsgId, entry.conversationId, currentScope(), entry.queueId).catch((err) => {
      recordError('outbox_discard_failed', String(err))
    })

    if (entry.threadRootId) {
      const cur = localThreadReplies.value[entry.threadRootId] ?? []
      localThreadReplies.value = {
        ...localThreadReplies.value,
        [entry.threadRootId]: cur.filter((r) => r.id !== messageId),
      }
      if (thread.value && thread.value.root_message.id === entry.threadRootId) {
        thread.value = {
          ...thread.value,
          replies: thread.value.replies.filter((r) => r.id !== messageId),
        }
      }
    } else {
      messages.value = messages.value.filter((m) => m.id !== messageId)
    }
    return true
  }

  function sendMessage(
    body: string,
    options: {
      mentionedIds?: string[]
      conversationId?: string
      topicTitle?: string
      quote?: ChatQuotedMessage | null
      attachments?: readonly WorkspaceAttachment[]
    } = {},
  ): MessageDto | null {
    const text = body.trim()
    const attachments = serializeAttachments(options.attachments)
    if (text === '' && attachments.length === 0) return null
    const target = options.conversationId ?? activeConvId.value
    const active = target === activeConvId.value
    const conv = active ? activeConversation.value : conversations.value.find((c) => c.id === target)
    if (!conv || conversationReadOnly(target) || unavailable.has(target) || leavingConversations.has(target)) return null
    const rows = active ? activeMessages.value : messages.value
    const seq = rows.reduce((max, m) => m.conversation_id === target ? Math.max(max, m.seq) : max, 0) + 1
    const clientMsgId = `cli_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`
    const payloadJson: Record<string, unknown> = {}
    if (options.mentionedIds?.length) payloadJson.mentioned_ids = options.mentionedIds
    if (options.topicTitle) payloadJson.topic_title = options.topicTitle
    const activeQuote = options.quote !== undefined ? options.quote : active ? quotedMessage.value : null
    if (activeQuote) {
      payloadJson.quoted_message = {
        messageId: activeQuote.messageId,
        authorName: activeQuote.authorName,
        excerpt: activeQuote.excerpt,
        senderKind: activeQuote.senderKind,
      }
    }
    if (attachments.length > 0) {
      payloadJson.attachments = attachments
    }

    const previewText =
      text || (attachments.length === 1 ? `[附件] ${attachments[0]!.name}` : `[${attachments.length} 个附件]`)

    const localId = `local_${clientMsgId}`
    const initialStatus: MessageDeliveryStatus = session.accessToken ? 'pending' : 'sent'
    const created: MessageDto = {
      id: localId,
      channel_id: isGlobalDmConversationId(conv.id) ? '' : conv.channel_id,
      conversation_id: conv.id,
      seq,
      sender_kind: 'user',
      sender_id: selfUserId.value,
      client_msg_id: clientMsgId,
      reply_to_id: activeQuote?.messageId,
      kind: 'text',
      body_text: text,
      payload_json: {
        ...payloadJson,
        delivery_status: initialStatus,
      },
      created_at: Date.now(),
    }
    messages.value.push(created)
    // A local sequence is for rendering only. Only the server can assign it to this send.
    if (!session.accessToken) {
      conv.last_preview_text = `${principalName(selfUserId.value)}: ${previewText}`
      conv.last_message_at = created.created_at
      conv.last_seq = Math.max(conv.last_seq, seq)
      advanceRead(conv, seq)
    }
    if (active) quotedMessage.value = null

    if (session.accessToken) {
      void startMessageDelivery({
        messageId: localId,
        queueId: crypto.randomUUID(),
        clientMsgId,
        conversationId: conv.id,
        replyToId: activeQuote?.messageId,
        body: text,
        previewText,
        payloadJson,
        rawAttachments: options.attachments,
        topicTitle: options.topicTitle,
        status: 'pending',
      })
    }

    if (conv.id === activeConvId.value) emitTypingStatus(false)
    return created
  }

  async function sendVoiceMessage(payload: {
    blob: Blob
    mimeType: string
    durationMs: number
    waveform: number[]
  }): Promise<MessageDto | null> {
    const conv = activeConversation.value
    if (!conv) return null
    const ext = payload.mimeType.includes('ogg') ? 'ogg' : payload.mimeType.includes('mp4') ? 'm4a' : 'webm'
    const fileName = `voice-${Date.now()}.${ext}`
    const file =
      typeof File !== 'undefined'
        ? new File([payload.blob], fileName, { type: payload.mimeType || 'audio/webm' })
        : (payload.blob as unknown as File)
    const previewUrl =
      typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function'
        ? URL.createObjectURL(payload.blob)
        : null
    const voiceAtt = {
      id: `voice_${Date.now()}`,
      name: fileName,
      mimeType: payload.mimeType || 'audio/webm',
      size: payload.blob.size,
      url: previewUrl,
      previewUrl,
      isImage: false,
      kind: 'audio' as const,
      isVoice: true,
      durationMs: payload.durationMs,
      waveform: payload.waveform,
      file,
    }
    return sendMessage('', { attachments: [voiceAtt as unknown as WorkspaceAttachment] })
  }

  async function sendFileViaBlobStore(file: File, conversationId?: string): Promise<MessageDto | null> {
    const targetConvId = conversationId || activeConvId.value
    if (!targetConvId || conversationReadOnly(targetConvId) || unavailable.has(targetConvId)) return null
    const previewUrl =
      file.type.startsWith('image/') && typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function'
        ? URL.createObjectURL(file)
        : null
    const att: ChatComposerAttachment = {
      id: `file_${Date.now()}`,
      name: file.name,
      mimeType: file.type || 'application/octet-stream',
      size: file.size,
      url: previewUrl,
      previewUrl,
      isImage: file.type.startsWith('image/'),
      file,
    }
    return sendMessage('', { conversationId: targetConvId, attachments: [att] })
  }

  function resolveDmPeerForConversation(convId: string): { id: string; name: string; online: boolean } | null {
    const conv = conversations.value.find((c) => c.id === convId)
    if (!conv) return null
    const kind = String(conv.kind)
    if (kind !== 'member_dm' && kind !== 'dm') return null
    const selfId = selfUserId.value
    const members = conversationMembersByConvId.value[convId] ?? []
    for (const m of members) {
      const id = m.user_id || m.member_id || m.id || ''
      if (!id || id === selfId || m.kind === 'companion' || m.member_kind === 'companion') continue
      const dirEntry = directoryMembers.value.find((d) => d.user_id === id)
      return {
        id,
        name: m.display_name || dirEntry?.display_name || principalName(id),
        online: Boolean(m.online || dirEntry?.online),
      }
    }
    return null
  }

  async function sendUnifiedFiles(
    attachments: readonly WorkspaceAttachment[],
    options: {
      body?: string
      mentionedIds?: string[]
      quote?: ChatQuotedMessage | null
    } = {},
  ): Promise<void> {
    const conv = activeConversation.value
    if (!conv || conversationReadOnly(conv.id)) return
    const dmPeer = resolveDmPeerForConversation(conv.id)
    if (!dmPeer || options.body?.trim() || !attachments.length) {
      sendMessage(options.body ?? '', { ...options, attachments })
      return
    }

    const gen = switchGeneration
    const scope = buildScopePrefix(currentScope())
    const available = () => gen === switchGeneration && scope === buildScopePrefix(currentScope()) &&
      !unavailable.has(conv.id) && !leavingConversations.has(conv.id) && !conversationReadOnly(conv.id)
    const policy = await fetchStorageTransferPolicy()
    if (!available()) return
    const serverBound: WorkspaceAttachment[] = []
    const directCandidates: File[] = []

    for (const att of attachments) {
      const rawFile = 'file' in att ? att.file : undefined
      if (
        rawFile &&
        shouldAttemptDirectTransfer({
          policy,
          fileSize: rawFile.size,
          isDm: true,
          peerOnline: dmPeer.online,
        })
      ) {
        directCandidates.push(rawFile)
      } else {
        serverBound.push(att)
      }
    }

    if (serverBound.length > 0) {
      sendMessage('', {
        conversationId: conv.id,
        mentionedIds: options.mentionedIds,
        quote: options.quote,
        attachments: serverBound,
      })
    }

    for (const rawFile of directCandidates) {
      if (!available()) return
      await dispatchUnifiedFileTransfer({
        file: rawFile,
        conversationId: conv.id,
        isDm: true,
        peerUserId: dmPeer?.id,
        peerName: dmPeer?.name,
        peerOnline: dmPeer?.online,
        policy,
        uploadViaBlobStore: async (fallbackFile, targetConvId) => {
          if (available() && targetConvId === conv.id) await sendFileViaBlobStore(fallbackFile, targetConvId)
        },
      })
    }
  }

  function pruneExpiredTyping(): void {
    const now = Date.now()
    let changed = false
    const next: Record<string, TypingUserEntry[]> = {}
    for (const [convId, list] of Object.entries(typingUsersByConvId.value)) {
      const alive = list.filter((entry) => entry.expiresAt > now)
      if (alive.length !== list.length) changed = true
      if (alive.length > 0) next[convId] = alive
    }
    if (changed) {
      typingUsersByConvId.value = next
    }
    if (Object.keys(next).length === 0 && typingCleanupTimer) {
      clearInterval(typingCleanupTimer)
      typingCleanupTimer = null
    }
  }

  function handleTypingWirePayload(raw: unknown): void {
    if (!isRecord(raw)) return
    const convId = typeof raw.conversation_id === 'string' ? raw.conversation_id : ''
    const userId = typeof raw.user_id === 'string' ? raw.user_id : ''
    if (!convId || unavailable.has(convId) || !userId || userId === selfUserId.value) return
    const isTyping = Boolean(raw.is_typing)
    const displayName =
      (typeof raw.display_name === 'string' && raw.display_name.trim()) ||
      principalName(userId)
    const ttlMs =
      typeof raw.ttl_ms === 'number' && raw.ttl_ms > 0 ? Math.min(raw.ttl_ms, 30_000) : 5000
    const expiresAt =
      typeof raw.expires_at === 'number' && raw.expires_at > Date.now()
        ? raw.expires_at
        : Date.now() + ttlMs

    const existing = typingUsersByConvId.value[convId] ?? []
    const filtered = existing.filter((u) => u.userId !== userId)
    const updated = isTyping ? [...filtered, { userId, displayName, expiresAt }] : filtered
    const nextMap = { ...typingUsersByConvId.value }
    if (updated.length > 0) {
      nextMap[convId] = updated
      if (!typingCleanupTimer) {
        typingCleanupTimer = setInterval(pruneExpiredTyping, 1000)
      }
    } else {
      delete nextMap[convId]
    }
    typingUsersByConvId.value = nextMap
  }

  const activeTypingUsers = computed<TypingUserEntry[]>(() => {
    const convId = activeConvId.value
    if (!convId) return []
    const now = Date.now()
    return (typingUsersByConvId.value[convId] ?? []).filter((u) => u.expiresAt > now)
  })

  function emitTypingStatus(isTyping: boolean): void {
    if (isTyping && conversationReadOnly(activeConvId.value)) return
    const convId = activeConvId.value
    if (!convId || !session.accessToken) return
    const now = Date.now()
    if (isTyping && now - lastTypingSentAt < 1500) return
    lastTypingSentAt = isTyping ? now : 0
    void sendWireFrame(WireChannel.Signal, 'typing.update', {
      conversation_id: convId,
      scope: 'channel',
      is_typing: isTyping,
      ttl_ms: 5000,
    })
  }

  function reconcileMessageDelivery(message: MessageDto, alreadyRemoved = false): boolean {
    if (!isSelfSender(message.sender_id) || message.id.startsWith('local_') || !message.client_msg_id?.trim()) return false
    const channel = isGlobalDmConversationId(message.conversation_id) ? '' : activeChannelId.value
    const entry = Object.values(messageDeliveryById.value).find((pending) =>
      isMessageAck(message, pending.conversationId, selfUserId.value, pending.clientMsgId, channel, pending.threadRootId),
    )
    const restored = !entry && !alreadyRemoved ? outboxPending.value.find((pending) =>
      isMessageAck(message, pending.conversation_id, pending.user_id, pending.client_msg_id, channel, pending.thread_root_id),
    ) : undefined
    if (!entry && !restored) return alreadyRemoved
    if (!alreadyRemoved) {
      void markOutboxAcked(message.client_msg_id, message.conversation_id, currentScope(), entry?.queueId ?? restored?.queue_id)
    }
    if (!entry) return true
    delete messageDeliveryById.value[entry.messageId]
    if (entry.threadRootId) return true

    // Promote a local topic root whichever transport delivered the first ACK.
    if (threadRootId.value === entry.messageId) threadRootId.value = message.id
    if (thread.value?.root_message.id === entry.messageId) thread.value.root_message = message
    const replies = localThreadReplies.value[entry.messageId]
    if (replies) {
      const moved = replies.map((r) => ({ ...r, thread_root_id: message.id }))
      delete localThreadReplies.value[entry.messageId]
      localThreadReplies.value[message.id] = mergeScopedMessages(localThreadReplies.value[message.id] ?? [], moved)
    }
    if (entry.topicTitle) setTopicTitle(message.id, entry.topicTitle)
    return true
  }

  function applyIncomingMessageDto(message: MessageDto): boolean {
    if (!message.conversation_id ||
        message.channel_id !== (isGlobalDmConversationId(message.conversation_id) ? '' : activeChannelId.value)) return false
    const hidden = unavailable.get(message.conversation_id)
    if (hidden) {
      if (hidden.reason === 'archived' || hidden.reason === 'absent') reconcileMessageDelivery(message)
      return false
    }
    mergeMessagesForConversation(message.conversation_id, [message])
    if (message.thread_root_id) return true
    if (thread.value && thread.value.root_message.id === message.id) {
      thread.value = { ...thread.value, root_message: message }
    }

    return true
  }

  function ingestPublishedMessage(message: MessageDto, createdWorkItems?: WorkItemDto[]): void {
    if (!message?.id || !applyIncomingMessageDto(message)) return
    if (createdWorkItems && createdWorkItems.length > 0) {
      const existingIds = new Set(workItems.value.map((w) => w.id))
      const fresh = createdWorkItems.filter((w) => w.channel_id === activeChannelId.value && !existingIds.has(w.id))
      if (fresh.length > 0) {
        workItems.value = [...fresh, ...workItems.value]
      }
    }
  }

  async function jumpToSearchResult(conversationId: string, messageId: string): Promise<string> {
    if (unavailable.has(conversationId)) return ''
    const gen = switchGeneration
    if (conversationId && conversationId !== activeConvId.value) {
      selectConversation(conversationId)
      await loadMessagesForConversation(conversationId)
    } else if (mainView.value !== 'chat') {
      mainView.value = 'chat'
    }
    return gen === switchGeneration && activeConvId.value === conversationId ? messageId : ''
  }

  let recovery: Promise<void> | null = null
  let recoveryRequested = false
  function recoverRealtimeSnapshot(): void {
    if (!session.accessToken) return
    const isOfficialHost =
      setupStatus.value?.host_mode === 'official_cloud' ||
      setupStatus.value?.host_mode === 'official'
    if (isOfficialHost && activeSpaceId.value === 'home' && !activeChannelEntry.value) {
      if (joinedChannels.value.length > 0) {
        void refreshGlobalDirectory()
      }
      return
    }
    recoveryRequested = true
    if (recovery) return
    recovery = (async () => {
      while (recoveryRequested) {
        recoveryRequested = false
        const gen = switchGeneration
        const scope = currentScope()
        const scopeKey = buildScopePrefix(scope)
        const convId = activeConvId.value
        try {
          const listStarted = ++conversationRevision
          const result = await listConversations()
          if (gen !== switchGeneration || scopeKey !== buildScopePrefix(currentScope())) continue
          replaceConversationList(result.items, listStarted)
          selectAfterRemoval()
          void putScopedConversations(scope, conversations.value.map(confirmedConversation)).catch((err) => {
            recordError('conversation_cache_write_failed', err instanceof Error ? err.message : String(err))
          })
          await Promise.all([
            convId && activeConvId.value === convId ? catchUpConversationAfterSeq(convId) : Promise.resolve(),
            convId && activeConvId.value === convId ? loadConversationDetails(convId) : Promise.resolve(),
            refreshOutbox(scope),
          ])
          if (gen !== switchGeneration || scopeKey !== buildScopePrefix(currentScope())) continue
          if (threadRootId.value && convId && channelBearer.value && !threadRootId.value.startsWith('local_')) {
            const rootId = threadRootId.value
            const refreshed = await getConversationThread(convId, rootId)
            if (gen === switchGeneration && threadRootId.value === rootId) applyThreadSnapshot(refreshed)
          }
          if (!convId || convId !== activeConvId.value) await replayScopedOutbox(scope)
        } catch (err) {
          recordError('realtime_recovery_failed', err instanceof Error ? err.message : String(err))
        }
      }
    })().finally(() => { recovery = null })
  }

  let wsAuthRefreshInFlight = false
  let lastWsAuthRefreshAt = 0

  async function attemptWsAuthRecovery(): Promise<void> {
    if (wsAuthRefreshInFlight || Date.now() - lastWsAuthRefreshAt < 10_000) return
    const { baseUrl, userId, accessToken, refreshToken } = session
    if (!userId || !accessToken || !refreshToken) return
    const gen = switchGeneration
    wsAuthRefreshInFlight = true
    lastWsAuthRefreshAt = Date.now()
    try {
      const refreshed = await renewSession({ baseUrl, userId, accessToken, refreshToken })
      if (gen !== switchGeneration || session.accessToken !== refreshed.access_token) return
      await startAdapter({
        baseUrl,
        channelId: hydratedEntryId.value ? activeChannelId.value : 'official_home',
        token: refreshed.access_token,
        forceRestart: true,
      })
    } catch {
      // Leave auth_error state visible if refresh genuinely failed
    } finally {
      wsAuthRefreshInFlight = false
    }
  }

  function applyConversationSignal(data: unknown): void {
    if (!isRecord(data) || (data.channel_id && data.channel_id !== activeChannelId.value)) return
    const raw = isRecord(data.conversation) ? data.conversation : data
    if (typeof raw.id !== 'string' || !raw.id || isGlobalDmConversationId(raw.id) ||
        (raw.channel_id && raw.channel_id !== activeChannelId.value)) return
    const incoming = raw as unknown as ConversationDetailDto
    const blocked = unavailable.get(incoming.id)
    if (blocked) {
      if (blocked.reason !== 'deleted' && !incoming.archived) recoverRealtimeSnapshot()
      return
    }
    const index = conversations.value.findIndex((c) => c.id === incoming.id)
    const current = conversations.value[index]
    if (!current) {
      if (!incoming.archived) recoverRealtimeSnapshot()
      return
    }
    if (incoming.updated_at && incoming.updated_at < current.updated_at) return
    if (incoming.archived) {
      removeLocalConversation(incoming.id, 'archived')
      return
    }
    // Profile responses may predate a membership change or carry the editor's preferences.
    const complete = typeof incoming.topic === 'string' && typeof incoming.description === 'string' &&
      typeof incoming.updated_at === 'number' && incoming.kind === current.kind
    const next = {
      ...current, ...incoming,
      avatar_url: incoming.avatar_url ?? (complete ? '' : current.avatar_url),
      members: current.members,
      pinned: current.pinned, muted: current.muted, notification_pref: current.notification_pref,
      read_seq: current.read_seq, mention_unread: current.mention_unread,
    }
    conversations.value[index] = mergeProgress(next, current, conversationRevision)
    changeFor(incoming.id).metadata = ++conversationRevision
    cacheConversation(next)
  }

  const realtimeDisposers = [
    adapter.onStatus((status) => {
      if (status === 'ws_connected') recoverRealtimeSnapshot()
      else {
        typingUsersByConvId.value = {}
        if (status === 'auth_error') {
          void attemptWsAuthRecovery()
        }
      }
    }),
    onWireEvent(WireOp.CtrlHelloOk, (_op, data) => {
      if (isRecord(data) && data.channel_id === activeChannelId.value &&
          isRecord(data.user) && data.user.id === selfUserId.value && isRecord(data.quota_state) &&
          data.quota_state.channel_id === data.channel_id && data.quota_state.state === 'readonly_expired') {
        noteExpiredHello(activeChannelId.value)
      }
      recoverRealtimeSnapshot()
    }),
    onWireEvent(WireOp.ImEvent, (_op, data) => {
      if (!isRecord(data) || (data.channel_id && data.channel_id !== activeChannelId.value)) return
      if (data.event_kind === 'reaction.toggled' && isRecord(data.reaction)) {
        const r = data.reaction
        if (typeof data.conversation_id === 'string' && typeof r.message_id === 'string' &&
          typeof r.user_id === 'string' && typeof r.emoji === 'string' && typeof r.added === 'boolean' && isRecord(r.counts)) {
          applyReaction(r as unknown as ReactionToggleDto, data.conversation_id)
        }
        return
      }
      if (!isRecord(data.message) || typeof data.message.id !== 'string') return
      const message = data.message as unknown as MessageDto
      const applied = applyIncomingMessageDto(message)
      if (applied && data.event_kind !== 'message.updated' && data.event_kind !== 'message.recalled' && !isSelfSender(message.sender_id)) {
        const conv = conversations.value.find((c) => c.id === message.conversation_id)
        const myHandle = (currentAuthUser.value?.handle || activeChannelEntry.value?.handle || '').trim().toLowerCase()
        const bodyText = message.body_text || ''
        const isMention = Boolean(
          (myHandle && bodyText.toLowerCase().includes(`@${myHandle}`)) ||
          /(^|\s)@(everyone|all)(\b|$)/i.test(bodyText),
        )
        const senderName = resolveAuthorProfile(message).name || message.sender_id
        void dispatchIncomingNotification(
          {
            conversationId: message.conversation_id,
            conversationTitle: conv?.title || '',
            senderName,
            bodyText,
            isTopicReply: Boolean(message.thread_root_id),
            isMention,
            conversationPref: conv?.notification_pref,
            muted: Boolean(conv?.muted),
            isSelf: false,
            isViewingActive: mainView.value === 'chat' && activeConvId.value === message.conversation_id,
          },
          () => {
            selectConversation(message.conversation_id)
          },
        )
      }
    }),
    onWireEvent('message.updated', (_op, data) => {
      if (!isRecord(data)) return
      const raw = isRecord(data.message) ? data.message : data
      if (typeof raw.id !== 'string') return
      const message = raw as unknown as MessageDto
      applyIncomingMessageDto(message)
    }),
    onWireEvent('typing.update', (_op, data) => handleTypingWirePayload(data)),
    onWireEvent(WireOp.SignalTyping, (_op, data) => handleTypingWirePayload(data)),
    onWireEvent(WireOp.ImReadAck, (_op, data) => {
      // Membership broadcasts include other readers; only our own cursor belongs in the sidebar.
      if (!isRecord(data) || data.user_id !== selfUserId.value || typeof data.conversation_id !== 'string' ||
          (data.channel_id && data.channel_id !== activeChannelId.value)) return
      if (typeof data.read_seq === 'number') applyReadAckSync({ conversation_id: data.conversation_id, last_read_seq: data.read_seq })
    }),
    onWireEvent('read_ack.sync', (_op, data) => {
      if (isRecord(data) && (!data.channel_id || data.channel_id === activeChannelId.value) &&
          (!data.user_id || data.user_id === selfUserId.value)) {
        applyReadAckSync(data as { conversation_id?: string; last_read_seq?: number; source_device_id?: string })
      }
    }),
    onWireEvent('channel.updated', (_op, data) => {
      if (!isRecord(data)) return
      const raw = isRecord(data.channel) ? data.channel : data
      if (typeof raw.id === 'string') {
        applyChannelDtoUpdate(raw as unknown as ChannelDto)
      }
    }),
    onWireEvent('conversation.updated', (_op, data) => applyConversationSignal(data)),
    onWireEvent('conversation.created', (_op, data) => applyConversationSignal(data)),
    onWireEvent('conversation.preference', (_op, data) => applyRemotePreference(data)),
    onWireEvent('conversation.deleted', (_op, data) => {
      if (!isRecord(data) || data.channel_id !== activeChannelId.value) return
      const id = data.conversation_id
      if (typeof id === 'string' && id && !isGlobalDmConversationId(id)) removeLocalConversation(id, 'deleted')
    }),
    onWireEvent('conversation.members_changed', (_op, data) => {
      if (!isRecord(data) || data.channel_id !== activeChannelId.value || typeof data.conversation_id !== 'string') return
      const id = data.conversation_id
      if (!id || unavailable.get(id)?.reason === 'deleted') return
      const conv = conversations.value.find((c) => c.id === id)
      if (!conv) return recoverRealtimeSnapshot()
      // A snapshot started before our re-invitation can still omit this group.
      if (recovery || hydrating.value) recoverRealtimeSnapshot()
      changeFor(id).members = ++conversationRevision
      delete conversationMembersByConvId.value[id]
      delete conv.members
      cacheConversation(conv)
      if (activeConvId.value === id) void loadConversationDetails(id)
    }),
    onWireEvent('conversation.membership_removed', (_op, data) => {
      if (!isRecord(data) || data.channel_id !== activeChannelId.value || typeof data.conversation_id !== 'string' ||
          (data.user_id && data.user_id !== selfUserId.value)) return
      const id = data.conversation_id
      if (!id || isGlobalDmConversationId(id) || unavailable.get(id)?.reason === 'deleted') return
      removeLocalConversation(id, 'absent')
      recoverRealtimeSnapshot()
    }),
    onWireEvent(WireOp.NodeManifestSync, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.SessionDelta, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.SessionProgress, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.SessionArtifact, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.SessionComplete, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.SessionError, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.SessionArchive, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.InteractionGateRequested, (op, data) => handleNodeBusRealtimeEvent(op, data)),
    onWireEvent(WireOp.InteractionGateDecided, (op, data) => handleNodeBusRealtimeEvent(op, data)),
  ]
  onScopeDispose(() => {
    deletionRequest?.abort()
    stopOutboxReplay()
    for (const dispose of realtimeDisposers) dispose()
    clearInterval(typingCleanupTimer ?? undefined)
    switchGeneration += 1
    leavingConversations.clear()
    recoveryRequested = false
  })

  watch(readonly, (locked) => {
    if (locked) pauseReadOnlySends(currentScope())
  }, { flush: 'sync' })

  configureOutboxCallbacks({
    isReadOnly: conversationReadOnly,
    canReplay: (rec, automatic) => Boolean(session.accessToken) &&
      !(automatic && startingDeliveries.has(rec.localMessageId)) &&
      rec.scopePrefix === buildScopePrefix(currentScope()) && !unavailable.has(rec.conversationId) &&
      !leavingConversations.has(rec.conversationId) &&
      (isGlobalDmConversationId(rec.conversationId) || conversations.value.some((c) => c.id === rec.conversationId)),
    executor: async (rec, signal) => {
      const message = await postConversationMessage(rec.conversationId, {
        client_msg_id: rec.clientMsgId, kind: 'text', body_text: rec.body || rec.previewText,
        thread_root_id: rec.threadRootId, reply_to_id: rec.replyToId, payload_json: rec.payloadJson,
      }, { signal })
      return { ok: true, message }
    },
    onAcked: (rec, persisted) => {
      mergeMessagesForConversation(rec.conversationId, [persisted], 'outbox')
    },
    onFailed: (rec, error) => {
      const entry = messageDeliveryById.value[rec.localMessageId]
      if (entry && entry.queueId === rec.queueId) {
        setDelivery({ ...entry, payloadJson: rec.payloadJson }, 'failed', error)
      }
      recordError(rec.threadRootId ? 'thread_reply_send_failed' : 'im_send_failed', error)
    },
  })

  function applyChannelDtoUpdate(ch: ChannelDto): void {
    if (!ch?.id || (activeChannelId.value && ch.id !== activeChannelId.value)) return
    const idx = channels.value.findIndex((c) => c.id === ch.id)
    if (idx >= 0) {
      const current = channels.value[idx]!
      if (ch.updated_at < current.updated_at) return
      channels.value[idx] = { ...current, ...ch, avatar_url: ch.avatar_url ?? '' }
    } else if (channels.value.length === 0) {
      channels.value = [ch]
    }
    const entry = activeChannelEntry.value
    if (entry && (!entry.channelId || entry.channelId === ch.id)) {
      updateChannelEntryStatus(entry.id, {
        name: ch.name || entry.name,
        description: ch.description ?? entry.description,
        avatarUrl: ch.avatar_url ?? '',
      })
    }
    if (joinedChannels.value.length > 0) {
      syncSpacesFromRegistry()
    } else {
      spaces.value = spaces.value.map((sp) =>
        sp.id === ch.id
          ? {
              ...sp,
              name: ch.name || sp.name,
              description: ch.description ?? sp.description,
              avatarUrl: ch.avatar_url ?? '',
            }
          : sp,
      )
    }
  }

  async function uploadActiveChannelIcon(file: Blob, mimeType?: string): Promise<string> {
    requireChannelWrite()
    const assertCurrent = conversationRequestGuard()
    const res = await uploadChannelAvatar(file, mimeType)
    assertCurrent()
    if (!res.avatar_url || res.channel?.id !== activeChannelId.value || res.channel.avatar_url !== res.avatar_url) {
      throw new Error('Invalid channel avatar receipt')
    }
    applyChannelDtoUpdate(res.channel)
    return res.avatar_url
  }

  async function updateActiveChannelIconUrl(avatarUrl: string): Promise<string> {
    requireChannelWrite()
    const assertCurrent = conversationRequestGuard()
    const res = await patchChannelProfile({ avatar_url: avatarUrl })
    assertCurrent()
    if (res.channel?.id !== activeChannelId.value || (res.channel.avatar_url ?? '') !== avatarUrl.trim()) {
      throw new Error('Invalid channel avatar receipt')
    }
    applyChannelDtoUpdate(res.channel)
    return res.channel.avatar_url ?? ''
  }

  async function uploadGroupAvatar(convId: string, file: Blob, mimeType?: string): Promise<string> {
    const assertCurrent = conversationWriteGuard(convId)
    const res = await uploadConversationAvatar(convId, file, mimeType)
    assertCurrent()
    const updated = res.conversation
    const current = conversations.value.find((c) => c.id === convId)
    if (!res.avatar_url || !updated || updated.id !== convId || updated.channel_id !== activeChannelId.value ||
        (updated.kind !== 'group' && updated.kind !== 'announcement') || updated.avatar_url !== res.avatar_url ||
        (current && updated.updated_at < current.updated_at)) throw new Error('Invalid avatar receipt')
    applyConversationSignal(updated)
    return res.avatar_url
  }

  return {
    spaces,
    channels,
    conversations,
    messages,
    directoryMembers,
    directoryGroups,
    conversationMembersByConvId,
    activeConversationMembers,
    principals,
    principalAvatars,
    selfUserId,
    activeSpaceId,
    activeBackendSpaceId,
    activeConvId,
    activeCanvasBoardId,
    activeChannelId,
    activeConversationStyleKind,
    mainView,
    chatStyle,
    kindStyleDefaults,
    convFilter,
    hydrating,
    messagesLoading,
    messagesFailed,
    homeTab,
    enterWorkspace,
    workspaceError,
    visibleConversations,
    activeConversation,
    activeMessages,
    mentionCandidates,
    updateDispatches,
    chatAgents,
    agentSenderKind,
    refreshWorkerAgents,
    principalName,
    principalAvatar,
    setPrincipalAvatar,
    resolveAuthorProfile,
    hydrateWorkspace,
    switchChannelEntry,
    syncSpacesFromRegistry,
    resetWorkspace,
    refreshDirectory,
    toggleMemberStar,
    loadMessagesForConversation,
    loadConversationDetails,
    createRealSpace,
    createRealConversation,
    updateConversationSettings,
    addMembersToConversation,
    applyConversationSignal,
    removeMemberFromConversation,
    openMemberDm,
    openDirectory,
    selectSpace,
    selectConversation,
    togglePinConversation,
    toggleMuteConversation,
    markConversationRead,
    markVisibleRead,
    renameConversation,
    leaveConversation,
    dissolveConversation,
    selfMembership,
    canCreateConversation,
    canManageGroup,
    conversationDraftKey,
    findAvailableConversation,
    openAgentDm,
    openChatView,
    openWorkCenter,
    openCanvasView,
    openAutomationView,
    openWorkThreadInChat,
    openChannelMembers,
    openChannelManage,
    closeChannelManage,
    manageInitialTab,
    openChannelBoard,
    openContactsHub,
    openActionInbox,
    setConversationNotificationPref,
    applyReadAckSync,
    globalUnreadSummary,
    hasMoreBeforeByConvId,
    loadingOlderByConvId,
    lastJumpNotice,
    loadOlderMessages,
    catchUpConversationAfterSeq,
    jumpToMessageWithAroundSeq,
    applySelfProfileSync,
    openThread,
    expandTopicToFocus,
    dockTopicToDrawer,
    closeThread,
    openWorkItemDetail,
    expandWorkItemToFocus,
    dockWorkItemToDrawer,
    closeWorkItemDetail,
    saveChatScrollTop,
    getSavedChatScrollTop,
    clearSavedChatScrollTop,
    setTopicTitle,
    sendThreadReply,
    startNewTopic,
    thread,
    threadRootId,
    threadError,
    topicViewMode,
    isTopicFocusMode,
    isTopicDrawerOpen,
    activeWorkItemId,
    activeWorkItem,
    workItemViewMode,
    workItemReturnView,
    isWorkItemFocusMode,
    isWorkItemDrawerOpen,
    hasActiveFocusLayer,
    savedChatScrollTopByConv,
    topicSummariesByMsgId,
    mirroredTopicRefs,
    activeTopicRootMessage,
    activeTopicReplies,
    activeTopicLinkedWorkItems,
    activeTopicTitle,
    quotedMessage,
    editingMessageId,
    pinnedMessages,
    pinnedMessageIds,
    reactionsByMsgId,
    lastOwnActiveMessage,
    lastOwnTopicReply,
    setQuotedMessage,
    clearQuotedMessage,
    startEditingMessage,
    cancelEditingMessage,
    toggleReaction,
    togglePinMessage,
    editMessage,
    deleteMessage,
    clearActiveConversationMessages,
    searchActiveMessages,
    toggleChatStyle,
    setChatStyle,
    setKindChatStyle,
    clearStyleOverride,
    styleOverrides,
    channelKindOverrides,
    messageDeliveryById,
    failedActiveMessages,
    failedActiveTopicReplies,
    retryFailedMessage,
    discardFailedMessage,
    sendMessage,
    sendVoiceMessage,
    sendFileViaBlobStore,
    sendUnifiedFiles,
    typingUsersByConvId,
    activeTypingUsers,
    emitTypingStatus,
    ingestPublishedMessage,
    jumpToSearchResult,
    applyChannelDtoUpdate,
    uploadActiveChannelIcon,
    updateActiveChannelIconUrl,
    uploadGroupAvatar,
  }
})
