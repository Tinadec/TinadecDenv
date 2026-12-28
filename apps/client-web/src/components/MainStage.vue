<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useDocumentVisibility } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  ArrowLeft,
  Bell,
  BellOff,
  ChevronDown,
  ChevronUp,
  Clock,
  Hash,
  Kanban,
  Lock,
  MessageSquare,
  MessageSquarePlus,
  Monitor,
  MoreHorizontal,
  PanelLeft,
  Phone,
  RotateCcw,
  Search,
  Server,
  ShieldAlert,
  Trash2,
  TriangleExclamationPoint,
  UserPlus,
  Video,
  X,
} from '@lucide/vue'
import type { MessageDto, WorkItemDto } from '@denv/ui-core/generated/contracts.gen'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import { useShellLayout } from '../composables/useShellLayout'
import { openBusinessCard } from '../lib/businessCard'
import { activeChannelEntry, channelScope, getActiveBaseUrl, joinedChannels } from '../lib/channelRegistry'
import { adapterStatus, session } from '../lib/client'
import { syncedCompanions } from '../lib/officeBridge'
import { inGrace, loadPolicy, readonly } from '../lib/perm'
import { usePrefs } from '../lib/prefs'
import {
  downloadAuthenticatedAttachment,
  isGlobalDmConversationId,
  requestJson,
  resolveAuthenticatedAttachmentUrl,
  searchChannelApi,
  type ActionInboxItemDto,
  type ConversationNotificationPref,
} from '../lib/realApi'
import {
  activeRoomsByConversation,
  activeRtcCall,
  fetchActiveCallRoom,
  joinRtcCall,
  openMeetingNoteById,
  setRtcOverlayMode,
  startRtcCall,
  type RtcActiveCallRoomDto,
  type RtcCallMode,
} from '../lib/rtcClient'
import { useUserProfile } from '../lib/userProfile'
import { currentAuthUser, currentBaseRole } from '../lib/sessionBoot'
import { policyApi, type ResourcePolicyDto } from '../lib/policy'
import {
  serverUpdate,
  showTopBarIncompatibleHint,
  showTopBarServerAdminBadge,
  unsnoozeServerUpdate,
} from '../lib/updateReminder'
import { outboxPending } from '../lib/outbox'
import { createWorkItem, workError, workItems } from '../lib/work'
import { loadToday, markActivityRead, type HomeActivity } from '../lib/home'
import { useWorkspaceStore } from '../stores/workspace'
import {
  DenvAvatar,
  DenvComposer,
  DenvMessageStream,
  DenvTopicPanel,
  type ChatMirroredTopicRef,
  type ChatQuotedMessage,
  type ChatSlashCommandEvent,
  type ChatTopicSummary,
  type DenvCallCardPayload,
  type DenvComposerSubmitPayload,
  type DenvTopicReplySubmitPayload,
  type DenvVoiceRecordingResult,
} from '@denv/chat-kit'
import ActionInboxView from './ActionInboxView.vue'
import InboxReviewDialog from './InboxReviewDialog.vue'
import CompanionStreamBanner from './CompanionStreamBanner.vue'
import ComposerDispatchCapsule, { type DirectDispatchSelection } from './ComposerDispatchCapsule.vue'
import HomeView from './HomeView.vue'
import SemanticCard from './SemanticCard.vue'
import AgentDispatchStatus from './AgentDispatchStatus.vue'
import WorkItemDetailPanel from './WorkItemDetailPanel.vue'
import WorkThreadLivePanel from './WorkThreadLivePanel.vue'

const AutomationNodesView = defineAsyncComponent(() => import('./AutomationNodesView.vue'))
const CanvasWorkspaceView = defineAsyncComponent(() => import('./CanvasWorkspaceView.vue'))
const ChannelAgentBoard = defineAsyncComponent(() => import('./ChannelAgentBoard.vue'))
const ChannelManagePage = defineAsyncComponent(() => import('./ChannelManagePage.vue'))
const ChannelMembersView = defineAsyncComponent(() => import('./ChannelMembersView.vue'))
const WorkCenterView = defineAsyncComponent(() => import('./WorkCenterView.vue'))
import {
  allWorkThreads,
  createConversationWorkThread,
  interactionGates,
} from '../lib/workThreads'

const emit = defineEmits<{
  (event: 'open-invite'): void
  (event: 'open-create-group'): void
  (event: 'open-add-members'): void
  (event: 'open-new-companion'): void
  (event: 'open-join-channel'): void
}>()

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const shell = useShellLayout()
const { prefs } = usePrefs()
const { userProfile } = useUserProfile()

const draft = ref('')
const composerError = ref('')
const dispatching = ref(false)
const composingTopic = ref(false)
const refreshingPolicy = ref(false)

async function refreshPolicy(): Promise<void> {
  if (refreshingPolicy.value) return
  refreshingPolicy.value = true
  try {
    await loadPolicy()
  } finally {
    refreshingPolicy.value = false
  }
}
const newTopicTitle = ref('')
const directDispatch = ref<DirectDispatchSelection>({
  enabled: false,
  nodeId: '',
  projectId: '',
  executorKind: 'tinadec_mode',
  modeVersionId: '',
  modeSlug: '',
  externalAgentId: '',
})

// The license gate blocks channel writes only; global DMs are served by the DM
// endpoints, so their composer and message actions must stay available.
const channelReadonly = computed(() => readonly.value && !isGlobalDmConversationId(workspace.activeConvId))

function handlePickFastCompanion(companionName: string): void {
  const prefix = `@${companionName} `
  draft.value = draft.value.trim() ? `${prefix}${draft.value}` : prefix
  composerRef.value?.focus()
}

const streamRef = ref<InstanceType<typeof DenvMessageStream> | null>(null)
const composerRef = ref<InstanceType<typeof DenvComposer> | null>(null)
const searchInputRef = ref<HTMLInputElement | null>(null)

const isZh = computed(() => locale.value.startsWith('zh'))

const activeChannelBoardBadgeCount = computed(() => {
  const convId = workspace.activeConvId
  const runningThreads = allWorkThreads.value.filter(
    (t) =>
      !t.archived &&
      (t.status === 'running' || t.status === 'active' || t.status === 'awaiting_gate') &&
      (!convId || t.parent_conversation_id === convId),
  ).length
  const pendingReviewGates = interactionGates.value.filter(
    (g) => g.decision === 'pending' && (!convId || g.conversation_id === convId),
  ).length
  return runningThreads + pendingReviewGates
})

watch(
  () => workspace.activeConvId,
  () => {
    if (shell.channelStageMode.value !== 'chat') {
      shell.setChannelStageMode('chat')
    }
  },
)

function handleBoardOpenThread(payload: { conversationId: string; threadId: string }): void {
  shell.setChannelStageMode('chat')
  workspace.openWorkThreadInChat(payload.conversationId, payload.threadId)
  if (shell.isMobileViewport.value) {
    shell.enterMobileChat()
  }
}

const activeStageKey = computed(() => {
  if (workspace.isWorkItemFocusMode && workspace.activeWorkItemId) {
    return `work-focus-${workspace.activeWorkItemId}`
  }
  if (workspace.mainView === 'chat' && workspace.isTopicFocusMode && workspace.threadRootId) {
    return `topic-focus-${workspace.threadRootId}`
  }
  return workspace.mainView
})

// Selection alone is not a read: the mobile list, board and focus views can
// all have an active conversation without showing its timeline.
const visibility = useDocumentVisibility()
watch(() => {
  const conv = workspace.activeConversation
  if (!conv || !streamRef.value || activeStageKey.value !== 'chat' || visibility.value !== 'visible' ||
      !shell.chatTimelineVisible.value || workspace.messagesFailed || workspace.messagesLoading) return
  const rows = workspace.activeMessages
  const last = rows.at(-1)
  if (!last || last.id.startsWith('local_') || streamRef.value.visibleTailId !== last.id || last.seq > conv.last_seq) return
  if (last.seq <= conv.read_seq && !(last.seq === conv.last_seq && conv.mention_unread)) return
  return rows
}, (visible) => {
  const last = visible?.at(-1)
  if (last) workspace.markVisibleRead(last)
}, { flush: 'post' })

const workDetailReturnLabel = computed(() => {
  if (workspace.workItemReturnView === 'work') {
    return isZh.value ? '返回工作中心' : 'Back to Work Center'
  }
  if (workspace.workItemReturnView === 'home') {
    return isZh.value ? '返回主页' : 'Back to Home'
  }
  if (workspace.workItemReturnView === 'inbox') {
    return isZh.value ? '返回收件箱' : 'Back to Inbox'
  }
  return isZh.value ? '返回会话' : 'Back to chat'
})

// Save chat scroll position synchronously before pushing a Focus Layer onto MainStage,
// and restore it cleanly once the chat message stream remounts on back / Esc.
const pendingScrollRestoreConvId = ref<string | null>(null)

function captureActiveChatScroll(): void {
  const convId = workspace.activeConvId
  if (!convId || workspace.mainView !== 'chat') return
  const top = streamRef.value?.getScrollTop()
  if (typeof top === 'number' && Number.isFinite(top)) {
    workspace.saveChatScrollTop(convId, top)
  }
}

watch(
  () => workspace.hasActiveFocusLayer,
  (entering, wasActive) => {
    if (entering && !wasActive) {
      captureActiveChatScroll()
    } else if (!entering && wasActive && workspace.mainView === 'chat') {
      pendingScrollRestoreConvId.value = workspace.activeConvId
    }
  },
  { flush: 'sync' },
)

watch(
  () => streamRef.value,
  (stream) => {
    const convId = pendingScrollRestoreConvId.value
    if (!stream || !convId || workspace.activeConvId !== convId) return
    const saved = workspace.getSavedChatScrollTop(convId)
    pendingScrollRestoreConvId.value = null
    if (saved !== null) {
      void nextTick(() => {
        stream.setScrollTop(saved)
        workspace.clearSavedChatScrollTop(convId)
      })
    }
  },
)

const activeDraftKey = computed(() =>
  workspace.activeConvId ? workspace.conversationDraftKey(workspace.activeConvId) : null,
)

const conversationAvatarKind = computed<'user' | 'agent' | 'channel'>(() => {
  const kind = workspace.activeConversation?.kind
  if (kind === 'member_dm') return 'user'
  if (kind === 'agent_dm') return 'agent'
  return 'channel'
})

const styleToggleTitle = computed(() =>
  workspace.chatStyle === 'bubble'
    ? (isZh.value ? '切换为紧凑模式' : 'Switch to compact')
    : (isZh.value ? '切换为气泡模式' : 'Switch to bubbles'),
)

// ---- Chat header overflow (⋯) menu ----
const moreMenuOpen = ref(false)
const moreWrapRef = ref<HTMLElement | null>(null)

function runMore(action: () => unknown): void {
  moreMenuOpen.value = false
  void action()
}

function onMorePointerDown(event: PointerEvent): void {
  if (!moreMenuOpen.value) return
  const target = event.target as Node | null
  if (target && moreWrapRef.value?.contains(target)) return
  moreMenuOpen.value = false
}

function onMoreKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && moreMenuOpen.value) moreMenuOpen.value = false
}

watch(() => workspace.activeConvId, () => {
  moreMenuOpen.value = false
  composingTopic.value = false
  composerError.value = ''
  dispatching.value = false
  directDispatch.value = { ...directDispatch.value, enabled: false }
  taskCreatedToast.value = null
  if (!composerRef.value) draft.value = ''
})

onMounted(() => {
  window.addEventListener('pointerdown', onMorePointerDown, true)
  window.addEventListener('keydown', onMoreKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('pointerdown', onMorePointerDown, true)
  window.removeEventListener('keydown', onMoreKeydown)
  if (serverSearchTimer) clearTimeout(serverSearchTimer)
  serverSearchAbort?.abort()
  activityAttempt++
  activityJump?.abort()
})

// Short enough to stay on one line at the narrowest stage width; the @ / and
// Shift+Enter hints are discoverable from the composer itself.
const isAnnouncementLockedForMe = computed(() => {
  const conv = workspace.activeConversation
  if (!conv || conv.kind !== 'announcement') return false
  return currentBaseRole.value !== 'owner' && currentBaseRole.value !== 'admin'
})

// Content protection & watermark (wired to perm_resource_policies)
const activeConvPolicy = ref<ResourcePolicyDto | null>(null)
const isProtectedForMe = computed(() =>
  Boolean(activeConvPolicy.value?.protected_content) &&
  currentBaseRole.value !== 'owner' &&
  currentBaseRole.value !== 'admin',
)
const showWatermark = computed(() => Boolean(activeConvPolicy.value?.watermark_enabled))
const watermarkBgStyle = computed(() => {
  if (!showWatermark.value) return {}
  const rawLabel = (currentAuthUser.value?.handle || userProfile.value.displayName || 'Denv').replace(/[<>&"'\\]/g, '')
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="220" height="120"><text x="16" y="70" transform="rotate(-18 110 60)" fill="%23888888" fill-opacity="0.16" font-family="sans-serif" font-size="13">@${rawLabel}</text></svg>`
  return { backgroundImage: `url("data:image/svg+xml;utf8,${encodeURIComponent(svg)}")` }
})

function blockProtectedCopy(event: ClipboardEvent): void {
  if (isProtectedForMe.value) {
    event.preventDefault()
  }
}

watch(
  () => workspace.activeConvId,
  (convId) => {
    activeConvPolicy.value = null
    if (!convId || !workspace.activeChannelId) return
    void policyApi
      .getResourcePolicy('conversation', convId)
      .then((pol) => {
        if (workspace.activeConvId === convId) {
          activeConvPolicy.value = pol
        }
      })
      .catch(() => {
        // Ignore when policy API is unavailable or conversation has no custom policy.
      })
  },
  { immediate: true },
)

const composerPlaceholder = computed(() => {
  if (isAnnouncementLockedForMe.value) {
    return isZh.value ? '仅管理员可在公告频道发言' : 'Only admins can post in announcement channels'
  }
  if (composingTopic.value) return isZh.value ? '新话题的第一条消息' : 'Opening message for this topic'
  const title = workspace.activeConversation?.title?.trim()
  if (!title) return isZh.value ? '发消息' : 'Message'
  return isZh.value ? `发消息到 ${title}` : `Message ${title}`
})

// ---- In-Conversation & Full-Channel Message Search (Ctrl/Cmd+F + GET /api/v1/search) ----
interface ServerSearchResultItem {
  messageId: string
  conversationId: string
  conversationTitle: string
  senderName: string
  snippet: string
  matchStart: number
  matchEnd: number
  seq?: number
  createdAt: number
}

const searchMatchIndex = ref(0)
const manualHighlightId = ref<string | null>(null)
const searchScope = ref<'conversation' | 'all'>('conversation')
const serverSearchLoading = ref(false)
const serverSearchResults = ref<ServerSearchResultItem[]>([])
let serverSearchTimer: ReturnType<typeof setTimeout> | null = null
let serverSearchAbort: AbortController | null = null

const searchMatches = computed<MessageDto[]>(() => {
  if (!shell.inChatSearchOpen.value) return []
  return workspace.searchActiveMessages(shell.inChatSearchQuery.value)
})

const activeSearchQuery = computed(() =>
  shell.inChatSearchOpen.value ? shell.inChatSearchQuery.value.trim() : '',
)

watch(() => workspace.conversations.map((c) => c.id), (ids) => {
  if (!serverSearchResults.value.length) return
  const visible = new Set(ids)
  serverSearchResults.value = serverSearchResults.value.filter((item) => visible.has(item.conversationId))
})

function runServerSearch(): void {
  if (serverSearchTimer) {
    clearTimeout(serverSearchTimer)
    serverSearchTimer = null
  }
  serverSearchAbort?.abort()
  serverSearchAbort = null

  const query = activeSearchQuery.value
  if (!shell.inChatSearchOpen.value || !query || !session.accessToken) {
    serverSearchResults.value = []
    serverSearchLoading.value = false
    return
  }

  serverSearchLoading.value = true
  serverSearchTimer = setTimeout(async () => {
    const controller = new AbortController()
    serverSearchAbort = controller
    try {
      const res = await searchChannelApi(
        {
          q: query,
          conversation_id: searchScope.value === 'conversation' ? workspace.activeConvId || undefined : undefined,
          limit: 25,
        },
        { signal: controller.signal },
      )
      if (controller.signal.aborted) return
      const convTitleById = new Map(workspace.conversations.map((c) => [c.id, c.title]))
      const highlights = res.highlights?.filter((h) => convTitleById.has(h.conversation_id)) ?? []
      if (highlights.length > 0) {
        serverSearchResults.value = highlights.map((h) => ({
          messageId: h.message_id,
          conversationId: h.conversation_id,
          conversationTitle: convTitleById.get(h.conversation_id) || h.conversation_id,
          senderName: workspace.principalName(h.sender_id),
          snippet: h.snippet,
          matchStart: h.match_start,
          matchEnd: h.match_end,
          seq: h.seq,
          createdAt: h.created_at,
        }))
      } else {
        const msgs = res.messages?.filter((m) => convTitleById.has(m.conversation_id)) ?? []
        serverSearchResults.value = msgs.map((m) => ({
          messageId: m.id,
          conversationId: m.conversation_id,
          conversationTitle: convTitleById.get(m.conversation_id) || m.conversation_id,
          senderName: workspace.principalName(m.sender_id),
          snippet: m.body_text.slice(0, 140),
          matchStart: 0,
          matchEnd: 0,
          seq: m.seq,
          createdAt: m.created_at,
        }))
      }
    } catch {
      if (!controller.signal.aborted) {
        serverSearchResults.value = []
      }
    } finally {
      if (!controller.signal.aborted) {
        serverSearchLoading.value = false
      }
    }
  }, 180)
}

async function handleJumpToServerSearchResult(item: ServerSearchResultItem): Promise<void> {
  const result = await workspace.jumpToMessageWithAroundSeq(item.conversationId, item.messageId, item.seq)
  if (result.state === 'loaded' || result.state === 'out_of_window_loaded') {
    manualHighlightId.value = result.messageId
    await nextTick()
    void streamRef.value?.scrollToMessage(result.messageId)
  }
}

async function connectWorker(entryId?: string): Promise<void> {
  const id = entryId || activeChannelEntry.value?.id
  if (!id) return emit('open-join-channel')
  if (!await workspace.enterWorkspace(id)) return
  workspace.openChannelMembers()
  emit('open-new-companion')
}

const inboxRevision = ref(0)
const inboxReview = ref<{ item: ActionInboxItemDto; row: HomeActivity }>()
const activityError = ref('')
let activityAttempt = 0

let activityJump: AbortController | undefined
watch(shell.mobileChatEntered, (entered) => {
  if (!entered && shell.isMobileViewport.value) activityJump?.abort()
}, { flush: 'sync' })

const activityScope = computed(() => JSON.stringify([
  workspace.activeSpaceId, workspace.mainView, workspace.activeConvId, channelScope(activeChannelEntry.value),
]))
watch(activityScope, () => {
  inboxReview.value = undefined
  activityError.value = ''
}, { flush: 'sync' })
watch(() => workspace.workspaceError, (error) => {
  if (error) activityError.value = error
})

async function readOpenedActivity(row: HomeActivity) {
  const scope = activityScope.value
  try {
    await markActivityRead(row)
  } catch {
    if (scope === activityScope.value) {
      activityError.value = isZh.value ? '未能标为已读，可在收件箱重试。' : 'Could not mark as read. Try again in the inbox.'
    }
  }
}

function markInboxReviewRead() {
  if (inboxReview.value) void readOpenedActivity(inboxReview.value.row)
}

function refreshActivity() {
  inboxRevision.value++
  void loadToday(true)
}

function finishInboxReview() {
  inboxReview.value = undefined
  refreshActivity()
}

function closeFocusedWorkItem() {
  const activity = workspace.workItemReturnView === 'home' || workspace.workItemReturnView === 'inbox'
  workspace.closeWorkItemDetail()
  if (activity) refreshActivity()
}

async function openActivity(row: HomeActivity): Promise<void> {
  const entry = joinedChannels.value.find((ch) => channelScope(ch) === row.scope)
  if (!entry) return
  const attempt = ++activityAttempt
  activityJump?.abort()
  activityError.value = ''
  const originView = workspace.mainView
  const current = () => attempt === activityAttempt && workspace.activeSpaceId === entry.id &&
    channelScope(activeChannelEntry.value) === row.scope
  if (!await workspace.enterWorkspace(entry.id) || !current() ||
      workspace.mainView !== (originView === 'home' ? 'members' : originView)) return
  const { item, conversationId } = row
  const view = workspace.mainView
  const returnHome = () => {
    if (originView === 'home') workspace.selectSpace('home')
  }
  if (item?.source_type === 'admission' || item?.source_type === 'diff_approval' || item?.source_type === 'interaction_gate') {
    returnHome()
    inboxReview.value = { item, row }
    return
  }
  // The inbox can include a newly joined conversation missing from the hydrated sidebar.
  if (!item?.work_item_id && conversationId && !workspace.conversations.some((conv) => conv.id === conversationId)) {
    try {
      await workspace.findAvailableConversation(conversationId, AbortSignal.timeout(12_000))
      if (!current() || workspace.mainView !== view) return
    } catch (err) {
      if (!current() || workspace.mainView !== view) return
      returnHome()
      activityError.value = err instanceof Error ? err.message : String(err)
      return
    }
  }
  if (item?.work_item_id) {
    // A task can be assigned in another session after the board was hydrated.
    const id = item.work_item_id
    let task: WorkItemDto
    try {
      task = await requestJson<WorkItemDto>(`/api/v1/work/items/${encodeURIComponent(id)}`, {
        signal: AbortSignal.timeout(12_000),
      })
    } catch (err) {
      if (!current() || workspace.mainView !== view) return
      returnHome()
      activityError.value = err instanceof Error ? err.message : String(err)
      return
    }
    if (!current() || workspace.mainView !== view) return
    returnHome()
    if (task.id !== id || task.channel_id !== entry.channelId) {
      activityError.value = isZh.value ? '此任务已不存在或无权查看。' : 'This task is no longer available.'
      return
    }
    const index = workItems.value.findIndex((work) => work.id === id)
    if (index < 0) workItems.value.push(task)
    else workItems.value[index] = task
    workspace.openWorkItemDetail(id, 'focus')
  } else if (conversationId && workspace.conversations.some((conv) => conv.id === conversationId)) {
    shell.setChannelStageMode('chat')
    shell.closeInChatSearch()
    manualHighlightId.value = null
    workspace.closeThread()
    workspace.selectConversation(conversationId)
    if (shell.isMobileViewport.value) shell.enterMobileChat()
    if (item?.message_id) {
      const controller = new AbortController()
      activityJump = controller
      const jump = await workspace.jumpToMessageWithAroundSeq(conversationId, item.message_id, item.message_seq, controller.signal)
      if (activityJump === controller) activityJump = undefined
      if (controller.signal.aborted || jump.state === 'cancelled' || !current() ||
          workspace.mainView !== 'chat' || workspace.activeConvId !== conversationId) return
      if (jump.state === 'server_gap' || jump.state === 'recalled_or_deleted' || jump.messageId !== item.message_id) {
        workspace.closeThread()
        if (originView === 'home') returnHome()
        else void workspace.openActionInbox()
        activityError.value = jump.state === 'recalled_or_deleted'
          ? (isZh.value ? '目标消息已撤回或删除。' : 'The source message was recalled or deleted.')
          : (isZh.value ? '无法定位原消息，请重试。' : 'Could not locate the source message. Try again.')
        return
      }
      await nextTick()
      if (!current() || workspace.mainView !== 'chat' || workspace.activeConvId !== conversationId) return
      manualHighlightId.value = jump.messageId
    }
  } else {
    returnHome()
    activityError.value = isZh.value ? '无法打开来源，可能已移除或无权访问。' : 'The source has been removed or is no longer accessible.'
    return
  }
  await readOpenedActivity(row)
}

const activeServerOrigin = computed(() => {
  const base = getActiveBaseUrl()
  if (base) return base
  return typeof window !== 'undefined' ? window.location.origin : ''
})

async function handleLoadOlderMessages(): Promise<void> {
  const anchor = streamRef.value?.captureAnchor?.() ?? null
  const convId = workspace.activeConvId
  const added = await workspace.loadOlderMessages(convId)
  if (added > 0 && anchor && convId === workspace.activeConvId) {
    await nextTick()
    streamRef.value?.restoreAnchor?.(anchor)
  }
}

const activeNotifPref = computed<ConversationNotificationPref>(() => {
  const conv = workspace.activeConversation
  if (!conv) return 'all'
  if (conv.notification_pref) return conv.notification_pref
  return conv.muted ? 'muted' : 'all'
})

const notificationError = ref(false)
let notificationAttempt = 0
async function cycleNotifPref(): Promise<void> {
  const conv = workspace.activeConversation
  if (!conv || isGlobalDmConversationId(conv.id)) return
  const attempt = ++notificationAttempt
  notificationError.value = false
  const order: ConversationNotificationPref[] = ['all', 'mentions', 'muted']
  const next = order[(order.indexOf(activeNotifPref.value) + 1) % order.length]!
  const saved = await workspace.setConversationNotificationPref(conv.id, next)
  if (notificationAttempt === attempt) notificationError.value = !saved
}

const notifPrefLabel = computed(() => {
  if (activeNotifPref.value === 'muted') return isZh.value ? '免打扰' : 'Muted'
  if (activeNotifPref.value === 'mentions') return isZh.value ? '仅 @提及' : 'Mentions'
  return isZh.value ? '全部通知' : 'All alerts'
})

function splitSnippetHighlight(item: ServerSearchResultItem): { before: string; match: string; after: string } {
  const chars = Array.from(item.snippet || '')
  if (item.matchEnd > item.matchStart && item.matchStart >= 0 && item.matchEnd <= chars.length) {
    return {
      before: chars.slice(0, item.matchStart).join(''),
      match: chars.slice(item.matchStart, item.matchEnd).join(''),
      after: chars.slice(item.matchEnd).join(''),
    }
  }
  return { before: item.snippet, match: '', after: '' }
}

const typingBannerText = computed(() => {
  const list = workspace.activeTypingUsers
  if (list.length === 0) return ''
  const names = list.map((u) => u.displayName).slice(0, 3)
  if (isZh.value) {
    return list.length > 3 ? `${names.join('、')} 等正在输入…` : `${names.join('、')} 正在输入…`
  }
  return list.length === 1
    ? `${names[0]} is typing…`
    : `${names.join(', ')} are typing…`
})

watch(draft, (next) => {
  workspace.emitTypingStatus(Boolean(next.trim()))
})

async function handleVoiceSend(payload: DenvVoiceRecordingResult): Promise<void> {
  if (channelReadonly.value) return
  await workspace.sendVoiceMessage(payload)
  void nextTick(() => streamRef.value?.scrollToBottom())
}

const activeConvCallRoom = computed<RtcActiveCallRoomDto | null>(() => {
  const convId = workspace.activeConvId
  if (!convId) return null
  const room = activeRoomsByConversation.value[convId]
  return room && room.status === 'active' ? room : null
})

const isSelfInActiveConvCall = computed(() =>
  Boolean(activeConvCallRoom.value && activeRtcCall.value?.roomId === activeConvCallRoom.value.room_id),
)

function callModeLabel(mode: RtcCallMode | undefined): string {
  if (mode === 'video') return isZh.value ? '视频通话' : 'Video call'
  if (mode === 'screen') return isZh.value ? '共享屏幕通话' : 'Screen share call'
  return isZh.value ? '语音通话' : 'Voice call'
}

async function handleJoinCallRoom(room: {
  room_id: string
  conversation_id?: string
  mode: RtcCallMode
  meeting_id?: string | null
}): Promise<void> {
  const conv = workspace.activeConversation
  const convId = room.conversation_id || conv?.id || workspace.activeConvId
  if (!convId) return
  if (activeRtcCall.value?.roomId === room.room_id) {
    setRtcOverlayMode('floating')
    return
  }
  await joinRtcCall({
    roomId: room.room_id,
    conversationId: convId,
    conversationTitle: conv?.title || convId,
    mode: room.mode,
    meetingId: room.meeting_id,
    selfUserId: workspace.selfUserId || undefined,
    selfDisplayName: userProfile.value.displayName || workspace.principalName(workspace.selfUserId) || 'Me',
  })
}

async function handleCallCardJoin(card: DenvCallCardPayload): Promise<void> {
  await handleJoinCallRoom({
    room_id: card.room_id,
    conversation_id: workspace.activeConvId,
    mode: card.mode,
    meeting_id: card.meeting_id,
  })
}

async function handleCallCardOpenNote(card: DenvCallCardPayload): Promise<void> {
  if (!workspace.activeConvId) return
  await openMeetingNoteById(workspace.activeConvId, card.note_id, card.meeting_id)
}

async function launchRtcCall(mode: RtcCallMode): Promise<void> {
  const conv = workspace.activeConversation
  if (!conv) return
  const existing = activeConvCallRoom.value
  if (existing && existing.status === 'active') {
    await handleJoinCallRoom(existing)
    return
  }
  await startRtcCall({
    conversationId: conv.id,
    conversationTitle: conv.title,
    mode,
    selfUserId: workspace.selfUserId || undefined,
    selfDisplayName: userProfile.value.displayName || workspace.principalName(workspace.selfUserId) || 'Me',
  })
}

const activeSearchMatchId = computed<string | null>(() => {
  if (searchMatches.value.length === 0) return null
  const clamped = Math.max(0, Math.min(searchMatchIndex.value, searchMatches.value.length - 1))
  return searchMatches.value[clamped]?.id ?? null
})

const activeHighlightMessageId = computed<string | null>(
  () => activeSearchMatchId.value ?? manualHighlightId.value,
)

const searchCounterLabel = computed(() => {
  if (!activeSearchQuery.value) return ''
  const total = searchMatches.value.length
  if (total === 0) return '0 / 0'
  return `${Math.min(searchMatchIndex.value + 1, total)} / ${total}`
})

watch(
  () => shell.inChatSearchOpen.value,
  (open) => {
    if (open) {
      searchMatchIndex.value = 0
      void nextTick(() => {
        searchInputRef.value?.focus()
        searchInputRef.value?.select()
      })
    } else {
      searchMatchIndex.value = 0
    }
  },
)

watch(
  () => shell.inChatSearchQuery.value,
  () => {
    searchMatchIndex.value = 0
    const first = searchMatches.value[0]
    if (first) {
      void streamRef.value?.scrollToMessage(first.id)
    }
    runServerSearch()
  },
)

watch(searchScope, () => {
  runServerSearch()
})

watch(
  () => workspace.activeConvId,
  (convId) => {
    notificationAttempt++
    notificationError.value = false
    searchMatchIndex.value = 0
    manualHighlightId.value = null
    if (shell.inChatSearchOpen.value) {
      shell.closeInChatSearch()
    }
    runServerSearch()
    if (convId && session.accessToken) {
      void fetchActiveCallRoom(convId)
    }
  },
  { immediate: true },
)

function cycleSearchMatch(delta: number): void {
  const total = searchMatches.value.length
  if (total === 0) return
  searchMatchIndex.value = (searchMatchIndex.value + delta + total) % total
  const target = searchMatches.value[searchMatchIndex.value]
  if (target) {
    void streamRef.value?.scrollToMessage(target.id)
  }
}

function onSearchInputKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter') {
    event.preventDefault()
    cycleSearchMatch(event.shiftKey ? -1 : 1)
    return
  }
  if (event.key === 'Escape') {
    event.preventDefault()
    shell.closeInChatSearch()
    composerRef.value?.focus()
  }
}

// ---- Message Stream & Composer Handlers ----
async function handleMainSubmit(payload: DenvComposerSubmitPayload): Promise<void> {
  if (channelReadonly.value || dispatching.value) return
  composerError.value = ''
  if (directDispatch.value.enabled && workspace.activeConvId) {
    const sel = directDispatch.value
    const key = activeDraftKey.value
    dispatching.value = true
    try {
      await createConversationWorkThread(workspace.activeConvId, {
        title: payload.body.trim().slice(0, 64),
        node_id: sel.nodeId,
        project_id: sel.projectId,
        executor_kind: sel.executorKind,
        mode_version_id: sel.executorKind === 'tinadec_mode' ? sel.modeVersionId : undefined,
        mode_slug: sel.executorKind === 'tinadec_mode' ? sel.modeSlug : undefined,
        external_agent_id: sel.executorKind === 'external_cli' ? sel.externalAgentId : undefined,
        text: payload.body.trim(),
      })
      if (key !== activeDraftKey.value) return
      if (draft.value.trim() === payload.body) draft.value = ''
      directDispatch.value = { ...sel, enabled: false }
    } catch (err) {
      if (key === activeDraftKey.value) composerError.value = err instanceof Error ? err.message : String(err)
    } finally {
      if (key === activeDraftKey.value) dispatching.value = false
    }
    return
  } else if (composingTopic.value) {
    workspace.startNewTopic(newTopicTitle.value, payload.body, payload.mentionedIds, payload.attachments)
    draft.value = ''
    newTopicTitle.value = ''
    composingTopic.value = false
  } else if (payload.attachments && payload.attachments.length > 0 && !payload.body.trim()) {
    void workspace.sendUnifiedFiles(payload.attachments, {
      body: payload.body,
      mentionedIds: payload.mentionedIds,
      quote: payload.quotedMessage ?? workspace.quotedMessage,
    })
    draft.value = ''
  } else {
    workspace.sendMessage(payload.body, {
      mentionedIds: payload.mentionedIds,
      quote: payload.quotedMessage ?? workspace.quotedMessage,
      attachments: payload.attachments,
    })
    draft.value = ''
  }
  void nextTick(() => streamRef.value?.scrollToBottom())
}

function toggleNewTopicMode(): void {
  composingTopic.value = !composingTopic.value
  if (!composingTopic.value) {
    newTopicTitle.value = ''
  } else {
    composerRef.value?.focus()
  }
}

function onReplyInTopic(message: MessageDto): void {
  void workspace.openThread(message.id)
}

function onOpenTopic(summary: ChatTopicSummary): void {
  void workspace.openThread(summary.rootMessageId)
}

function onOpenMirroredTopic(refItem: ChatMirroredTopicRef): void {
  void workspace.openThread(refItem.rootMessageId)
}

function onQuoteMessage(payload: {
  message: MessageDto
  authorName: string
  quoted: ChatQuotedMessage
}): void {
  workspace.setQuotedMessage(payload.quoted)
  composerRef.value?.focus()
}

function onReactMessage(payload: { message: MessageDto; emoji: string }): void {
  workspace.toggleReaction(payload.message.id, payload.emoji)
}

function onTogglePinMessage(message: MessageDto): void {
  workspace.togglePinMessage(message.id)
}

function onEditStart(message: MessageDto): void {
  workspace.startEditingMessage(message.id)
}

function onEditSave(payload: { message: MessageDto; body: string }): void {
  workspace.editMessage(payload.message.id, payload.body)
}

function onEditCancel(): void {
  workspace.cancelEditingMessage()
}

function onDeleteMessage(message: MessageDto): void {
  workspace.deleteMessage(message.id)
}

const deliveryStatusByMsgId = computed<Record<string, { status: 'sending' | 'failed'; error?: string }>>(() => {
  const map: Record<string, { status: 'sending' | 'failed'; error?: string }> = {}
  const convId = workspace.activeConvId
  for (const item of outboxPending.value) {
    if (item.conversation_id !== convId || item.user_id !== workspace.selfUserId) continue
    if (item.status === 'pending' || item.status === 'sending' || item.status === 'retry_wait') {
      map[item.local_id] = { status: 'sending' }
    } else if (item.status === 'permanent_failed') {
      map[item.local_id] = { status: 'failed', error: item.last_error }
    }
  }
  for (const failed of workspace.failedActiveMessages) {
    map[failed.messageId] = { status: 'failed', error: failed.error }
  }
  return map
})

const firstUnreadMessageId = computed<string | null>(() => {
  const conv = workspace.activeConversation
  if (!conv) return null
  const readSeq = conv.read_seq ?? 0
  if (readSeq <= 0 || (conv.last_seq ?? 0) <= readSeq) return null
  const hit = workspace.activeMessages.find((m) => (m.seq ?? 0) > readSeq && m.sender_id !== workspace.selfUserId)
  return hit?.id ?? null
})

const taskCreatedToast = ref<{ id: string; title: string } | null>(null)
let taskCreatedTimer: ReturnType<typeof setTimeout> | null = null

async function onCreateTaskFromMessage(message: MessageDto): Promise<void> {
  const raw = (message.body_text ?? '').trim()
  if (readonly.value || !raw || !workspace.activeConvId) return
  const firstLine = raw.split(/\r?\n/)[0]?.trim() || raw
  const title = firstLine.length > 72 ? `${firstLine.slice(0, 72)}…` : firstLine
  const source = activeDraftKey.value
  const created = await createWorkItem({
    title,
    description_md: raw,
    status: 'todo',
    priority: 'medium',
    source_conversation_id: workspace.activeConvId,
    source_message_ids: [message.id],
  })
  if (source !== activeDraftKey.value) return
  if (!created) {
    composerError.value = workError.value || (isZh.value ? '创建任务失败' : 'Could not create task')
    return
  }
  if (created) {
    taskCreatedToast.value = { id: created.id, title: created.title }
    if (taskCreatedTimer) clearTimeout(taskCreatedTimer)
    taskCreatedTimer = setTimeout(() => {
      taskCreatedToast.value = null
    }, 4500)
  }
}

function onRetryInlineMessage(message: MessageDto): void {
  workspace.retryFailedMessage(message.id)
}

function onDiscardInlineMessage(message: MessageDto): void {
  workspace.discardFailedMessage(message.id)
}

function onJumpToMessage(messageId: string): void {
  manualHighlightId.value = messageId
  void streamRef.value?.scrollToMessage(messageId)
}

function handleEditLastOwn(): void {
  const lastOwn = workspace.lastOwnActiveMessage
  if (lastOwn) {
    workspace.startEditingMessage(lastOwn.id)
  }
}

function handleEditLastTopicReply(): void {
  const lastReply = workspace.lastOwnTopicReply
  if (lastReply) {
    workspace.startEditingMessage(lastReply.id)
  }
}

function openSenderCard(senderId: string, senderKind: string | undefined, anchorEl: HTMLElement | null): void {
  if (senderKind === 'agent' || senderKind === 'bot') {
    const kind = workspace.agentSenderKind(senderId)
    if (!kind) {
      composerError.value = isZh.value ? '无法确认发送者身份，请在通讯录选择目标。' : 'Choose the sender in the directory to confirm their identity.'
      return
    }
    const synced = kind === 'companion' ? syncedCompanions.value.find((c) => c.companion_id === senderId) : undefined
    const worker = kind === 'agent' ? workspace.chatAgents.find((c) => 'member_kind' in c && c.companion_id === senderId) : undefined
    openBusinessCard(
      {
        id: senderId,
        kind,
        name: synced?.name || worker?.name || senderId,
        avatar: synced?.avatar || worker?.avatar || null,
        roleSummary: synced?.role_summary,
        online: synced ? Boolean(synced.online && !synced.paused) : true,
        capabilities: synced?.capabilities,
        nodeName: synced?.node_name,
        hostLabel: synced?.host_label,
        nodeId: synced?.node_id,
      },
      anchorEl,
    )
    return
  }
  const member = workspace.directoryMembers.find((m) => m.user_id === senderId)
  openBusinessCard(
    {
      id: senderId,
      kind: 'user',
      name: member?.display_name || workspace.principalName(senderId),
      handle: member?.handle,
      avatar: member?.avatar_url || workspace.principalAvatar(senderId),
      role: member?.base_role,
      bio: member?.status_text || member?.note,
      online: member ? Boolean(member.online) : undefined,
      starred: member?.starred,
      dmConversationId: member?.dm_conversation_id,
    },
    anchorEl,
  )
}

function handleStreamAvatarClick(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (!target) return
  const trigger = target.closest('.avatar-msg-wrap, .msg-author-name') as HTMLElement | null
  if (!trigger) return
  const row = trigger.closest('[data-msg-id]') as HTMLElement | null
  const msgId = row?.getAttribute('data-msg-id')
  if (!msgId) return
  const msg =
    workspace.activeMessages.find((m) => m.id === msgId) ??
    workspace.activeTopicReplies.find((m) => m.id === msgId) ??
    (workspace.activeTopicRootMessage?.id === msgId ? workspace.activeTopicRootMessage : null)
  if (!msg || !msg.sender_id) return
  openSenderCard(msg.sender_id, msg.sender_kind, trigger)
}

function handleSlashCommand(event: ChatSlashCommandEvent): void {
  const name = event.command.name.toLowerCase()
  const args = event.args.trim()

  if (name === 'topic') {
    composingTopic.value = true
    if (args) newTopicTitle.value = args
    composerRef.value?.focus()
    return
  }

  if (name === 'work') {
    if (args) {
      const now = Date.now()
      const newItem: WorkItemDto = {
        id: `wrk_local_${now}_${Math.random().toString(36).slice(2, 6)}`,
        channel_id: workspace.activeChannelId || '',
        title: args,
        description_md: '',
        status: 'todo',
        priority: 'medium',
        progress_pct: 0,
        labels: [],
        board_order: workItems.value.length,
        created_by: workspace.selfUserId || '',
        created_at: now,
        updated_at: now,
      }
      workItems.value = [newItem, ...workItems.value]
    }
    workspace.openWorkCenter()
    return
  }

  if (name === 'agent') {
    const firstAgent = workspace.chatAgents.find((c) => c.sync_enabled &&
      (!args || c.name.toLowerCase().includes(args.toLowerCase()) || c.companion_id.toLowerCase().includes(args.toLowerCase())))
    if (args && firstAgent) {
      const kind = 'member_kind' in firstAgent ? firstAgent.member_kind : 'companion'
      void workspace.openAgentDm({ kind, id: firstAgent.companion_id }).catch((err: unknown) => {
        if (!(err instanceof DOMException && err.name === 'AbortError')) composerError.value = err instanceof Error ? err.message : String(err)
      })
    } else if (firstAgent) {
      draft.value = `@${firstAgent.name} `
      composerRef.value?.focus()
    } else {
      draft.value = '@'
      composerRef.value?.focus()
    }
    return
  }

  if (name === 'clear') {
    draft.value = ''
    workspace.clearQuotedMessage()
    composingTopic.value = false
    newTopicTitle.value = ''
    composerRef.value?.focus()
  }
}

function handleFocusTopicReply(payload: DenvTopicReplySubmitPayload): void {
  const rootId = workspace.threadRootId
  if (!rootId || channelReadonly.value) return
  workspace.sendThreadReply(rootId, payload.body, {
    alsoSendToMain: payload.alsoSendToMain,
    mentionedIds: payload.mentionedIds,
    quotedMessage: payload.quotedMessage,
    attachments: payload.attachments,
  })
}

function handleFocusTopicTitle(title: string): void {
  const rootId = workspace.threadRootId
  if (!rootId) return
  workspace.setTopicTitle(rootId, title)
}
</script>

<template>
  <main class="region region-main-stage" data-testid="main-stage">
    <div v-if="activityError" class="auth-error-banner" role="alert">
      <span>{{ activityError }}</span>
      <UiButton variant="ghost" size="xs" :aria-label="isZh ? '关闭提示' : 'Dismiss message'" @click="activityError = ''"><X :size="15" /></UiButton>
    </div>
    <InboxReviewDialog
      v-if="inboxReview" :key="inboxReview.row.key" :item="inboxReview.item"
      @close="inboxReview = undefined"
      @ready="markInboxReviewRead"
      @decided="finishInboxReview"
      @unavailable="refreshActivity"
    />
    <div
      v-if="adapterStatus === 'auth_error'"
      class="auth-error-banner"
      data-testid="auth-error-banner"
      role="alert"
    >
      <TriangleExclamationPoint class="ui-icon" />
      {{ t('shell.authError') }}
    </div>
    <div v-if="workspace.mainView !== 'home' && channelReadonly" class="auth-error-banner" data-testid="readonly-banner" role="alert">
      <Lock class="ui-icon" />
      <span>{{ t('shell.readonly') }}</span>
      <UiButton variant="ghost" size="xs" :disabled="refreshingPolicy" data-testid="refresh-license" @click="refreshPolicy">
        {{ refreshingPolicy ? (isZh ? '刷新中…' : 'Checking…') : (isZh ? '刷新许可' : 'Check license') }}
      </UiButton>
    </div>
    <div v-else-if="workspace.mainView !== 'home' && inGrace" class="grace-banner" data-testid="grace-banner" role="status">
      <Clock class="ui-icon" />
      {{ t('shell.grace') }}
    </div>

    <Transition name="focus-layer" mode="out-in">
      <!-- Structured Work-Item Focus Layer (restrained floating Large Island Card) -->
      <div
        v-if="workspace.isWorkItemFocusMode && workspace.activeWorkItem"
        :key="activeStageKey"
        class="work-detail-focus-stage"
        data-testid="work-detail-focus-stage"
      >
        <WorkItemDetailPanel
          :item="workspace.activeWorkItem"
          mode="focus"
          :return-label="workDetailReturnLabel"
          :locale="locale"
          @close="closeFocusedWorkItem"
          @dock-right="workspace.dockWorkItemToDrawer"
        />
      </div>

      <!-- Center-focus Topic Mode (transparent immersive canvas, no outer card box) -->
      <div
        v-else-if="workspace.mainView === 'chat' && workspace.isTopicFocusMode && workspace.threadRootId"
        :key="activeStageKey"
        class="topic-focus-shell"
        data-testid="topic-focus-view"
        @click="handleStreamAvatarClick"
      >
        <DenvTopicPanel
          :topic-id="workspace.threadRootId"
          :draft-key="workspace.conversationDraftKey(workspace.activeConvId, workspace.threadRootId)"
          :title="workspace.activeTopicTitle"
          :root-message="workspace.activeTopicRootMessage"
          :replies="workspace.activeTopicReplies"
          :can-mark-read="!shell.hasOpenOverlay.value && (!shell.isMobileViewport.value || shell.mobileChatEntered.value)"
          @reply-seen="workspace.markVisibleRead"
          :highlight-message-id="manualHighlightId"
          :linked-work-items="workspace.activeTopicLinkedWorkItems"
          :has-more="workspace.thread?.has_more ?? false"
          :error="workspace.threadError"
          mode="focus"
          :layout="workspace.chatStyle"
          :self-sender-id="workspace.selfUserId"
          :resolve-author="workspace.resolveAuthorProfile"
          :mention-candidates="workspace.mentionCandidates"
          :reactions-by-msg-id="workspace.reactionsByMsgId"
          :editing-message-id="workspace.editingMessageId"
          :disabled="channelReadonly"
          :send-on-enter="prefs.sendOnEnter"
          :default-also-send-to-main="prefs.topicReplyAlsoBroadcast"
          :resolve-attachment-url="resolveAuthenticatedAttachmentUrl"
          :download-attachment="downloadAuthenticatedAttachment"
          :active-call-room-id="activeRtcCall?.roomId ?? null"
          :locale="locale"
          @close="workspace.closeThread"
          @dock-right="workspace.dockTopicToDrawer"
          @toggle-layout="workspace.toggleChatStyle"
          @update-title="handleFocusTopicTitle"
          @submit-reply="handleFocusTopicReply"
          @react="onReactMessage"
          @edit-start="onEditStart"
          @edit-save="onEditSave"
          @edit-cancel="onEditCancel"
          @delete="onDeleteMessage"
          @slash-command="handleSlashCommand"
          @edit-last-own="handleEditLastTopicReply"
          @open-work-item="(item) => workspace.openWorkItemDetail(item.id)"
          @join-call="handleCallCardJoin"
          @open-meeting-note="handleCallCardOpenNote"
        >
          <template #dispatches="{ message }">
            <AgentDispatchStatus :message="message" :is-zh="isZh" />
          </template>
          <template #card="{ message }">
            <SemanticCard :message="message" />
          </template>
        </DenvTopicPanel>
        <div
          v-if="workspace.failedActiveTopicReplies.length > 0"
          class="delivery-failed-dock"
          data-testid="topic-delivery-failed-dock"
          role="alert"
        >
          <div
            v-for="item in workspace.failedActiveTopicReplies"
            :key="item.messageId"
            class="delivery-failed-row"
          >
            <AlertCircle :size="14" class="delivery-failed-icon" aria-hidden="true" />
            <div class="delivery-failed-copy">
              <strong class="delivery-failed-title">
                {{ isZh ? '话题回复发送失败：' : 'Reply failed: ' }}{{ item.previewText.slice(0, 60) }}
              </strong>
              <span v-if="item.error" class="delivery-failed-err">{{ item.error }}</span>
            </div>
            <div class="delivery-failed-actions">
              <UiButton
                variant="outline"
                size="xs"
                class="delivery-failed-btn"
                :disabled="channelReadonly || isAnnouncementLockedForMe"
                data-testid="retry-failed-reply-btn"
                @click="workspace.retryFailedMessage(item.messageId)"
              >
                <RotateCcw :size="12" aria-hidden="true" />
                <span>{{ isZh ? '重试' : 'Retry' }}</span>
              </UiButton>
              <UiButton
                variant="ghost"
                size="xs"
                class="delivery-failed-btn"
                data-testid="discard-failed-reply-btn"
                @click="workspace.discardFailedMessage(item.messageId)"
              >
                <Trash2 :size="12" aria-hidden="true" />
                <span>{{ isZh ? '删除' : 'Delete' }}</span>
              </UiButton>
            </div>
          </div>
        </div>
      </div>

      <!-- Base Main Stage (Chat / Home / Work Center) -->
      <div v-else key="base-stage" class="base-stage-shell">
        <Transition name="stage-view" mode="out-in">
          <!-- Standard Main Conversation Stream (ONLY when an actual conversation is selected) -->
          <div
            v-if="workspace.mainView === 'chat' && workspace.activeConversation"
            id="message-stream-view"
            key="chat"
            class="message-stream"
            :class="{ 'is-protected-content': isProtectedForMe }"
            data-testid="message-stream"
            :data-chat-style="workspace.chatStyle"
            @copy="blockProtectedCopy"
            @cut="blockProtectedCopy"
          >
        <div
          v-if="showWatermark"
          class="stream-watermark-layer"
          :style="watermarkBgStyle"
          aria-hidden="true"
          data-testid="stream-watermark-layer"
        />
        <header class="stream-toolbar">
          <button
            v-if="shell.isMobileViewport.value"
            type="button"
            class="mobile-chat-back-btn ui-pressable"
            data-testid="mobile-chat-back-btn"
            :aria-label="isZh ? '返回会话列表' : 'Back to chats'"
            @click="shell.exitMobileChat"
          >
            <ArrowLeft :size="18" aria-hidden="true" />
          </button>
          <div class="stream-identity">
            <DenvAvatar
              v-if="workspace.activeConversation"
              :id="workspace.activeConversation.id"
              :name="workspace.activeConversation.title"
              :avatar="workspace.activeConversation.avatar_url ?? null"
              :kind="conversationAvatarKind"
              :rounded="conversationAvatarKind === 'user' ? 'circle' : 'rounded'"
              :size="28"
            />
            <div class="stream-title-group">
              <strong class="stream-title" :title="workspace.activeConversation?.title ?? ''">{{ workspace.activeConversation?.title ?? '' }}</strong>
              <span
                v-if="workspace.activeConversation && (workspace.activeConversation.kind === 'group' || workspace.activeConversation.kind === 'announcement')"
                class="stream-subtitle-meta"
                style="font-size:11px;color:var(--text-secondary);display:flex;align-items:center;gap:6px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:360px;"
                @click="shell.rightCollapsed.value = !shell.rightCollapsed.value"
              >
                <span>{{ workspace.activeConversation.kind === 'announcement' ? (isZh ? '公告群' : 'Announcement') : (workspace.activeConversation.visibility === 'private' ? (isZh ? '私密群' : 'Private') : (isZh ? '公开群' : 'Public')) }}</span>
                <span v-if="workspace.activeConversation.members?.length">{{ workspace.activeConversation.members.length }} {{ isZh ? '人' : 'members' }}</span>
                <span v-if="workspace.activeConversation.topic" class="truncate">{{ workspace.activeConversation.topic }}</span>
              </span>
            </div>
          </div>

          <div
            class="stream-mode-switch"
            role="tablist"
            data-testid="channel-stage-mode-switch"
            :aria-label="isZh ? '频道视图切换' : 'Channel view mode'"
          >
            <button
              type="button"
              role="tab"
              class="stream-mode-pill"
              :class="{ 'is-active': shell.channelStageMode.value === 'chat' }"
              :aria-selected="shell.channelStageMode.value === 'chat'"
              data-testid="channel-view-tab-chat"
              @click="shell.setChannelStageMode('chat')"
            >
              <MessageSquare :size="12" aria-hidden="true" />
              <span>{{ isZh ? '对话' : 'Chat' }}</span>
            </button>
            <button
              type="button"
              role="tab"
              class="stream-mode-pill"
              :class="{ 'is-active': shell.channelStageMode.value === 'board' }"
              :aria-selected="shell.channelStageMode.value === 'board'"
              data-testid="channel-view-tab-board"
              @click="shell.setChannelStageMode('board')"
            >
              <Kanban :size="12" aria-hidden="true" />
              <span>{{ isZh ? '看板' : 'Board' }}</span>
              <span
                v-if="activeChannelBoardBadgeCount > 0"
                class="stream-mode-badge"
                data-testid="channel-board-live-badge"
              >
                {{ activeChannelBoardBadgeCount }}
              </span>
            </button>
          </div>
          <span class="shell-topbar-spacer" />

          <!-- Slot 2: Reserved Server Update Top-Bar Indicator (hidden when serverUpdate === null) -->
          <button
            v-if="showTopBarServerAdminBadge && serverUpdate"
            type="button"
            class="stream-server-update-badge"
            data-testid="topbar-server-update-admin-badge"
            :title="
              isZh
                ? `当前频道服务端有新版本 ${serverUpdate.version}`
                : `Channel server update ${serverUpdate.version} available`
            "
            @click="unsnoozeServerUpdate"
          >
            <Server :size="12" aria-hidden="true" />
            <span>
              {{
                isZh
                  ? `服务端更新 ${serverUpdate.version.startsWith('v') ? serverUpdate.version : `v${serverUpdate.version}`}`
                  : `Server ${serverUpdate.version.startsWith('v') ? serverUpdate.version : `v${serverUpdate.version}`}`
              }}
            </span>
          </button>
          <span
            v-else-if="showTopBarIncompatibleHint"
            class="stream-server-incompatible-hint"
            data-testid="topbar-server-incompatible-hint"
            role="status"
          >
            <ShieldAlert :size="12" aria-hidden="true" />
            <span>
              {{
                isZh
                  ? '当前频道服务端版本偏旧，建议提醒管理员更新'
                  : 'This channel server is outdated; please ask an admin to update'
              }}
            </span>
          </span>

          <!-- Header actions degrade by priority instead of overlapping the
               title: below ~520px of stage width (a container query, so it
               follows the inspector opening, not just the window) the call
               and style buttons fold into the ⋯ menu. The title never hides. -->
          <div v-if="workspace.activeConversation" ref="moreWrapRef" class="stream-rtc-actions">
            <button
              type="button"
              class="stream-icon-btn stream-act--wide ui-pressable"
              data-testid="chat-call-audio-btn"
              :title="isZh ? '语音通话' : 'Voice call'"
              :aria-label="isZh ? '语音通话' : 'Voice call'"
              @click="launchRtcCall('audio')"
            >
              <Phone :size="15" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="stream-icon-btn stream-act--wide ui-pressable"
              data-testid="chat-call-video-btn"
              :title="isZh ? '视频通话' : 'Video call'"
              :aria-label="isZh ? '视频通话' : 'Video call'"
              @click="launchRtcCall('video')"
            >
              <Video :size="15" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="stream-icon-btn ui-pressable"
              :class="{ 'is-active': shell.inChatSearchOpen.value }"
              data-testid="chat-search-toggle"
              :title="isZh ? '搜索会话消息 (Ctrl+F)' : 'Search messages (Ctrl+F)'"
              :aria-label="isZh ? '搜索会话消息' : 'Search messages'"
              :aria-pressed="shell.inChatSearchOpen.value"
              @click="shell.toggleInChatSearch"
            >
              <Search :size="15" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="stream-icon-btn stream-act--wide ui-pressable"
              data-testid="chat-style-toggle"
              :title="styleToggleTitle"
              :aria-label="styleToggleTitle"
              @click="workspace.toggleChatStyle"
            >
              <MessageSquare v-if="workspace.chatStyle === 'bubble'" :size="15" aria-hidden="true" />
              <PanelLeft v-else :size="15" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="stream-icon-btn ui-pressable"
              :class="{ 'is-active': moreMenuOpen }"
              data-testid="chat-more-btn"
              :title="isZh ? '更多' : 'More'"
              :aria-label="isZh ? '更多' : 'More'"
              :aria-expanded="moreMenuOpen"
              aria-haspopup="menu"
              @click="moreMenuOpen = !moreMenuOpen"
            >
              <MoreHorizontal :size="15" aria-hidden="true" />
            </button>

            <Transition name="stream-more-pop">
              <div v-if="moreMenuOpen" class="stream-more-menu" role="menu" data-testid="chat-more-menu">
                <button type="button" role="menuitem" class="stream-more-item stream-more-item--compact" @click="runMore(() => shell.setChannelStageMode(shell.channelStageMode.value === 'chat' ? 'board' : 'chat'))">
                  <Kanban :size="14" aria-hidden="true" />
                  <span>{{ shell.channelStageMode.value === 'chat' ? (isZh ? '切换到看板' : 'Show board') : (isZh ? '返回对话' : 'Back to chat') }}</span>
                </button>
                <button type="button" role="menuitem" class="stream-more-item stream-more-item--narrow" @click="runMore(() => launchRtcCall('audio'))">
                  <Phone :size="14" aria-hidden="true" />
                  <span>{{ isZh ? '语音通话' : 'Voice call' }}</span>
                </button>
                <button type="button" role="menuitem" class="stream-more-item stream-more-item--narrow" @click="runMore(() => launchRtcCall('video'))">
                  <Video :size="14" aria-hidden="true" />
                  <span>{{ isZh ? '视频通话' : 'Video call' }}</span>
                </button>
                <button
                  type="button"
                  role="menuitem"
                  class="stream-more-item"
                  data-testid="chat-call-screen-btn"
                  @click="runMore(() => launchRtcCall('screen'))"
                >
                  <Monitor :size="14" aria-hidden="true" />
                  <span>{{ isZh ? '共享屏幕' : 'Share screen' }}</span>
                </button>
                <button
                  type="button"
                  role="menuitem"
                  class="stream-more-item"
                  v-if="!isGlobalDmConversationId(workspace.activeConvId)"
                  data-testid="chat-notif-pref-btn"
                  @click="cycleNotifPref"
                >
                  <BellOff v-if="activeNotifPref === 'muted'" :size="14" aria-hidden="true" />
                  <Bell v-else :size="14" aria-hidden="true" />
                  <span>{{ isZh ? '通知' : 'Alerts' }}</span>
                  <span class="stream-more-meta">{{ notifPrefLabel }}</span>
                </button>
                <span v-if="notificationError" role="alert" class="stream-more-meta">{{ isZh ? '通知设置未保存' : 'Notification setting not saved' }}</span>
                <button type="button" role="menuitem" class="stream-more-item stream-more-item--narrow" @click="runMore(workspace.toggleChatStyle)">
                  <MessageSquare v-if="workspace.chatStyle === 'bubble'" :size="14" aria-hidden="true" />
                  <PanelLeft v-else :size="14" aria-hidden="true" />
                  <span>{{ styleToggleTitle }}</span>
                </button>
              </div>
            </Transition>
          </div>

          <button
            v-if="workspace.activeConversation && workspace.canManageGroup(workspace.activeConversation) && !readonly"
            type="button"
            class="stream-add-btn ui-pressable"
            data-testid="chat-add-members-btn"
            :title="isZh ? '拉人进群' : 'Add members'"
            :aria-label="isZh ? '拉人进群' : 'Add members'"
            @click="emit('open-add-members')"
          >
            <UserPlus :size="14" aria-hidden="true" />
            <span class="stream-add-label">{{ isZh ? '拉人' : 'Add' }}</span>
          </button>
        </header>

        <!-- Live Call Banner for Discoverable Group/DM Calls -->
        <div
          v-if="activeConvCallRoom"
          class="active-call-banner"
          data-testid="active-call-banner"
          role="status"
          aria-live="polite"
        >
          <div class="active-call-banner-left">
            <span class="active-call-pulse" aria-hidden="true" />
            <Phone v-if="activeConvCallRoom.mode === 'audio'" :size="14" aria-hidden="true" />
            <Video v-else-if="activeConvCallRoom.mode === 'video'" :size="14" aria-hidden="true" />
            <Monitor v-else :size="14" aria-hidden="true" />
            <strong class="active-call-text">
              <template v-if="isSelfInActiveConvCall">
                {{
                  isZh
                    ? `你正在通话中，${activeConvCallRoom.participants.length} 人在房间`
                    : `You are in the call, ${activeConvCallRoom.participants.length} in room`
                }}
              </template>
              <template v-else>
                {{
                  isZh
                    ? `${callModeLabel(activeConvCallRoom.mode)}进行中，${activeConvCallRoom.participants.length} 人在房间`
                    : `${callModeLabel(activeConvCallRoom.mode)} in progress, ${activeConvCallRoom.participants.length} in room`
                }}
              </template>
            </strong>
          </div>
          <button
            v-if="isSelfInActiveConvCall"
            type="button"
            class="active-call-btn"
            data-testid="active-call-expand-btn"
            @click="setRtcOverlayMode('floating')"
          >
            <span>{{ isZh ? '展开通话' : 'Expand Call' }}</span>
          </button>
          <button
            v-else
            type="button"
            class="active-call-btn active-call-btn--join"
            data-testid="active-call-join-btn"
            @click="handleJoinCallRoom(activeConvCallRoom)"
          >
            <span>{{ isZh ? '加入通话' : 'Join Call' }}</span>
          </button>
        </div>

        <!-- In-Conversation Message Search Bar (Ctrl+F) -->
        <Transition name="chat-search-slide">
          <div
            v-if="shell.inChatSearchOpen.value"
            class="chat-search-bar"
            data-testid="chat-search-bar"
            role="search"
          >
            <Search :size="14" class="chat-search-icon" aria-hidden="true" />
            <input
              ref="searchInputRef"
              v-model="shell.inChatSearchQuery.value"
              type="text"
              class="chat-search-input"
              data-testid="chat-search-input"
              :placeholder="
                searchScope === 'all'
                  ? (isZh ? '搜索全频道消息…' : 'Search all channel messages…')
                  : (isZh ? '在当前会话中搜索消息…' : 'Search in this conversation…')
              "
              @keydown="onSearchInputKeydown"
            />
            <div class="chat-search-scope-group" role="group">
              <button
                type="button"
                class="chat-search-scope-btn"
                :class="{ 'is-active': searchScope === 'conversation' }"
                data-testid="chat-search-scope-conv"
                @click="searchScope = 'conversation'"
              >
                {{ isZh ? '本会话' : 'Current' }}
              </button>
              <button
                type="button"
                class="chat-search-scope-btn"
                :class="{ 'is-active': searchScope === 'all' }"
                data-testid="chat-search-scope-all"
                @click="searchScope = 'all'"
              >
                {{ isZh ? '全频道' : 'All' }}
              </button>
            </div>
            <span
              v-if="activeSearchQuery"
              class="chat-search-count"
              :class="{ 'is-empty': searchMatches.length === 0 }"
              data-testid="chat-search-count"
            >
              {{ searchCounterLabel }}
            </span>
            <div class="chat-search-actions">
              <button
                type="button"
                class="chat-search-nav-btn"
                data-testid="chat-search-prev"
                :disabled="searchMatches.length === 0"
                :title="isZh ? '上一条匹配 (Shift+Enter)' : 'Previous match (Shift+Enter)'"
                :aria-label="isZh ? '上一条匹配' : 'Previous match'"
                @click="cycleSearchMatch(-1)"
              >
                <ChevronUp :size="14" aria-hidden="true" />
              </button>
              <button
                type="button"
                class="chat-search-nav-btn"
                data-testid="chat-search-next"
                :disabled="searchMatches.length === 0"
                :title="isZh ? '下一条匹配 (Enter)' : 'Next match (Enter)'"
                :aria-label="isZh ? '下一条匹配' : 'Next match'"
                @click="cycleSearchMatch(1)"
              >
                <ChevronDown :size="14" aria-hidden="true" />
              </button>
              <button
                type="button"
                class="chat-search-nav-btn"
                data-testid="chat-search-close"
                :title="isZh ? '关闭搜索 (Esc)' : 'Close search (Esc)'"
                :aria-label="isZh ? '关闭搜索' : 'Close search'"
                @click="shell.closeInChatSearch"
              >
                <X :size="14" aria-hidden="true" />
              </button>
            </div>
          </div>
        </Transition>

        <!-- Server-backed Search Results Dropdown (GET /api/v1/search) -->
        <div
          v-if="shell.inChatSearchOpen.value && activeSearchQuery && (serverSearchLoading || serverSearchResults.length > 0)"
          class="chat-search-results-panel"
          data-testid="chat-search-results-panel"
        >
          <div v-if="serverSearchLoading" class="chat-search-loading">
            {{ isZh ? '正在搜索服务端历史消息…' : 'Searching server history…' }}
          </div>
          <button
            v-for="item in serverSearchResults"
            :key="`${item.conversationId}:${item.messageId}`"
            type="button"
            class="chat-search-result-row"
            :data-testid="`chat-search-result-${item.messageId}`"
            @click="handleJumpToServerSearchResult(item)"
          >
            <div class="chat-search-result-meta">
              <strong>{{ item.senderName }}</strong>
              <span class="chat-search-result-conv"># {{ item.conversationTitle }}</span>
            </div>
            <div class="chat-search-result-snippet">
              <span>{{ splitSnippetHighlight(item).before }}</span>
              <mark v-if="splitSnippetHighlight(item).match">{{ splitSnippetHighlight(item).match }}</mark>
              <span>{{ splitSnippetHighlight(item).after }}</span>
            </div>
          </button>
        </div>

        <ChannelAgentBoard
          v-if="shell.channelStageMode.value === 'board'"
          :conversation-id="workspace.activeConvId"
          @open-thread="handleBoardOpenThread"
          @switch-to-chat="shell.setChannelStageMode('chat')"
        />

        <template v-else>
        <Transition name="conv-stream">
          <div
            :key="workspace.activeConvId || 'empty'"
            class="stream-transition-wrap"
            @click="handleStreamAvatarClick"
          >
            <div v-if="isProtectedForMe" class="protected-content-banner" data-testid="protected-content-banner">
              {{ isZh ? '此会话已启用内容保护，禁止复制与转发' : 'Protected content: copying and forwarding are disabled' }}
            </div>
            <div v-if="workspace.messagesFailed" class="history-error" role="alert">
              <span>{{ isZh ? '消息同步失败' : 'Message sync failed' }}</span>
              <UiButton variant="outline" size="xs" @click="workspace.loadMessagesForConversation(workspace.activeConvId)">
                {{ isZh ? '重试' : 'Retry' }}
              </UiButton>
            </div>
            <div v-if="!workspace.activeMessages.length && workspace.messagesLoading" class="history-loading" role="status" aria-busy="true">
              <span>{{ isZh ? '正在加载消息…' : 'Loading messages…' }}</span>
            </div>
            <DenvMessageStream
              v-else-if="workspace.activeMessages.length || !workspace.messagesFailed"
              ref="streamRef"
              :messages="workspace.activeMessages"
              :layout="workspace.chatStyle"
              :self-sender-id="workspace.selfUserId"
              :resolve-author="workspace.resolveAuthorProfile"
              :topic-summaries-by-msg-id="workspace.topicSummariesByMsgId"
              :mirrored-refs-by-msg-id="workspace.mirroredTopicRefs"
              :reactions-by-msg-id="workspace.reactionsByMsgId"
              :pinned-message-ids="workspace.pinnedMessageIds"
              :editing-message-id="workspace.editingMessageId"
              :delivery-status-by-msg-id="deliveryStatusByMsgId"
              :can-edit="!readonly"
              :can-delete="!readonly"
              :can-pin="!readonly && currentBaseRole !== 'guest' && !isAnnouncementLockedForMe"
              :can-react="!readonly"
              :can-create-task="!readonly"
              :can-retry="!channelReadonly"
              :first-unread-message-id="firstUnreadMessageId"
              :search-query="activeSearchQuery"
              :highlight-message-id="activeHighlightMessageId"
              :active-topic-id="workspace.threadRootId"
              :server-origin="activeServerOrigin"
              :conversation-id="workspace.activeConvId"
              :has-more-before="Boolean(workspace.hasMoreBeforeByConvId[workspace.activeConvId])"
              :loading-older="Boolean(workspace.loadingOlderByConvId[workspace.activeConvId])"
              :empty-text="t('shell.emptyConversation')"
              :resolve-attachment-url="resolveAuthenticatedAttachmentUrl"
              :download-attachment="downloadAuthenticatedAttachment"
              :active-call-room-id="activeRtcCall?.roomId ?? null"
              :auto-lightbox="true"
              :locale="locale"
              @load-older="handleLoadOlderMessages"
              @reply-in-topic="onReplyInTopic"
              @open-topic="onOpenTopic"
              @open-mirrored-topic="onOpenMirroredTopic"
              @quote="onQuoteMessage"
              @react="onReactMessage"
              @toggle-pin="onTogglePinMessage"
              @edit-start="onEditStart"
              @edit-save="onEditSave"
              @edit-cancel="onEditCancel"
              @delete="onDeleteMessage"
              @create-task="onCreateTaskFromMessage"
              @retry="onRetryInlineMessage"
              @discard="onDiscardInlineMessage"
              @jump-to-message="onJumpToMessage"
              @join-call="handleCallCardJoin"
              @open-meeting-note="handleCallCardOpenNote"
            >
              <template #dispatches="{ message }">
                <AgentDispatchStatus :message="message" :is-zh="isZh" />
              </template>
              <template #card="{ message }">
                <SemanticCard :message="message" />
              </template>
            </DenvMessageStream>
          </div>
        </Transition>

        <WorkThreadLivePanel
          v-if="workspace.activeConvId"
          :conversation-id="workspace.activeConvId"
          :locale="locale"
        />

        <CompanionStreamBanner
          v-if="workspace.activeConvId"
          :conversation-id="workspace.activeConvId"
        />

        <!-- Failed optimistic message delivery bar (P2-8: explicit failed status + Retry / Discard) -->
        <div
          v-if="workspace.failedActiveMessages.length > 0"
          class="delivery-failed-dock"
          data-testid="delivery-failed-dock"
          role="alert"
        >
          <div
            v-for="item in workspace.failedActiveMessages"
            :key="item.messageId"
            class="delivery-failed-row"
            :data-testid="`delivery-failed-${item.messageId}`"
          >
            <AlertCircle :size="14" class="delivery-failed-icon" aria-hidden="true" />
            <div class="delivery-failed-copy">
              <strong class="delivery-failed-title">
                {{ isZh ? '消息发送失败：' : 'Failed to send: ' }}{{ item.previewText.slice(0, 60) }}
              </strong>
              <span v-if="item.error" class="delivery-failed-err">{{ item.error }}</span>
            </div>
            <div class="delivery-failed-actions">
              <UiButton
                variant="outline"
                size="xs"
                class="delivery-failed-btn"
                :disabled="channelReadonly || isAnnouncementLockedForMe"
                data-testid="retry-failed-msg-btn"
                @click="workspace.retryFailedMessage(item.messageId)"
              >
                <RotateCcw :size="12" aria-hidden="true" />
                <span>{{ isZh ? '重试' : 'Retry' }}</span>
              </UiButton>
              <UiButton
                variant="ghost"
                size="xs"
                class="delivery-failed-btn"
                data-testid="discard-failed-msg-btn"
                @click="workspace.discardFailedMessage(item.messageId)"
              >
                <Trash2 :size="12" aria-hidden="true" />
                <span>{{ isZh ? '删除' : 'Delete' }}</span>
              </UiButton>
            </div>
          </div>
        </div>

        <!-- Live Typing Indicator Strip -->
        <div
          v-if="taskCreatedToast"
          class="task-created-toast"
          data-testid="task-created-toast"
          role="status"
        >
          <Kanban :size="14" aria-hidden="true" />
          <span class="task-created-toast-text">
            {{ isZh ? `已转为看板任务：${taskCreatedToast.title}` : `Task created: ${taskCreatedToast.title}` }}
          </span>
          <button
            type="button"
            class="task-created-toast-btn"
            @click="workspace.openWorkItemDetail(taskCreatedToast.id, 'focus'); taskCreatedToast = null"
          >
            {{ isZh ? '打开任务' : 'Open task' }}
          </button>
          <button
            type="button"
            class="task-created-toast-close"
            :aria-label="isZh ? '关闭提示' : 'Dismiss'"
            @click="taskCreatedToast = null"
          >
            <X :size="12" aria-hidden="true" />
          </button>
        </div>

        <div
          v-if="typingBannerText"
          class="typing-indicator-bar"
          data-testid="typing-indicator-bar"
          role="status"
          aria-live="polite"
        >
          <span class="typing-dots" aria-hidden="true"><i /><i /><i /></span>
          <span>{{ typingBannerText }}</span>
        </div>

        <footer class="main-composer-dock">
          <p v-if="composerError" class="composer-error" role="alert">{{ composerError }}</p>
          <DenvComposer
            ref="composerRef"
            v-model="draft"
            :placeholder="composerPlaceholder"
            :disabled="channelReadonly || isAnnouncementLockedForMe"
            :busy="dispatching"
            :send-on-enter="prefs.sendOnEnter"
            :locale="locale"
            :mention-candidates="workspace.mentionCandidates"
            :mention-label="isZh ? '提及' : 'Mention'"
            :quoted-message="workspace.quotedMessage"
            :attachments-enabled="!directDispatch.enabled"
            :voice-enabled="!directDispatch.enabled"
            :emoji-enabled="true"
            :slash-commands-enabled="!directDispatch.enabled"
            :draft-key="activeDraftKey"
            :submit-label="t('shell.send')"
            input-test-id="composer-input"
            send-test-id="composer-send"
            @submit="handleMainSubmit"
            @voice-send="handleVoiceSend"
            @clear-quote="workspace.clearQuotedMessage"
            @slash-command="handleSlashCommand"
            @edit-last-own="handleEditLastOwn"
          >
            <template v-if="composingTopic" #header>
              <div class="new-topic-header" data-testid="new-topic-composer-bar">
                <Hash :size="13" class="new-topic-icon" aria-hidden="true" />
                <UiInput
                  v-model="newTopicTitle"
                  class="new-topic-title-input"
                  :placeholder="isZh ? '新话题标题（可选）' : 'Topic title (optional)'"
                  data-testid="new-topic-title-input"
                />
                <button
                  type="button"
                  class="new-topic-cancel"
                  :title="isZh ? '取消新话题' : 'Cancel new topic'"
                  data-testid="cancel-new-topic-btn"
                  @click="toggleNewTopicMode"
                >
                  <X :size="13" aria-hidden="true" />
                </button>
              </div>
            </template>

            <template #toolbar-left>
              <ComposerDispatchCapsule
                :key="activeDraftKey || ''"
                v-model="directDispatch"
                :locale="locale"
                :disabled="channelReadonly || dispatching || composingTopic || Boolean(workspace.quotedMessage)"
                @connect="emit('open-new-companion')"
                @pick-companion="handlePickFastCompanion"
              />
              <button
                type="button"
                class="composer-topic-trigger"
                :class="{ 'is-active': composingTopic }"
                :disabled="channelReadonly || directDispatch.enabled"
                data-testid="start-new-topic-btn"
                @click="toggleNewTopicMode"
              >
                <MessageSquarePlus :size="13" aria-hidden="true" />
                <span>{{ isZh ? '发起新话题' : 'New topic' }}</span>
              </button>
            </template>
          </DenvComposer>
        </footer>
        </template>
      </div>

          <div
            v-else-if="workspace.mainView === 'chat'"
            key="chat-empty"
            class="stage-empty-chat"
            data-testid="chat-no-conversation-state"
          >
            <div class="stage-empty-chat-card">
              <div class="stage-empty-chat-icon" aria-hidden="true">
                <MessageSquare :size="26" />
              </div>
              <h2 class="stage-empty-chat-title">
                {{ isZh ? '选择一个会话开始聊天' : 'Select a conversation to start chatting' }}
              </h2>
              <p class="stage-empty-chat-desc">
                {{
                  isZh
                    ? '从左侧列表点选群聊或私聊，或回到频道主页通讯录向成员与 AI 伙伴发起对话。'
                    : 'Choose a group or direct message from the sidebar, or open the Channel Home directory to message members and AI companions.'
                }}
              </p>
              <div class="stage-empty-chat-actions">
                <UiButton
                  variant="default"
                  size="sm"
                  data-testid="empty-chat-open-directory-btn"
                  @click="workspace.openChannelMembers"
                >
                  <span>{{ isZh ? '打开频道主页与通讯录' : 'Open Channel Home' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="sm"
                  data-testid="empty-chat-create-group-btn"
                  @click="emit('open-create-group')"
                >
                  <span>{{ isZh ? '新建群聊' : 'New group' }}</span>
                </UiButton>
                <UiButton
                  variant="outline"
                  size="sm"
                  data-testid="empty-chat-invite-btn"
                  @click="emit('open-invite')"
                >
                  <UserPlus :size="14" aria-hidden="true" />
                  <span>{{ isZh ? '邀请成员' : 'Invite' }}</span>
                </UiButton>
              </div>
            </div>
          </div>

          <HomeView
            v-else-if="workspace.mainView === 'home'"
            key="home"
            @open-join-channel="emit('open-join-channel')"
            @open-new-companion="connectWorker"
            @open-activity="openActivity"
          />
          <ChannelAgentBoard
            v-else-if="workspace.mainView === 'board'"
            key="board"
            :standalone="true"
            @open-thread="handleBoardOpenThread"
          />
          <WorkCenterView v-else-if="workspace.mainView === 'work'" key="work" />
          <CanvasWorkspaceView v-else-if="workspace.mainView === 'canvas'" key="canvas" />
          <AutomationNodesView v-else-if="workspace.mainView === 'automation'" key="automation" />
          <ChannelMembersView
            v-else-if="workspace.mainView === 'members'"
            key="members"
            @open-invite="emit('open-invite')"
            @open-create-group="emit('open-create-group')"
            @open-new-companion="emit('open-new-companion')"
          />
          <ChannelManagePage
            v-else-if="workspace.mainView === 'manage'"
            key="manage"
            @close="workspace.closeChannelManage()"
          />
          <ActionInboxView
            v-else-if="workspace.mainView === 'inbox'"
            key="inbox"
            :revision="inboxRevision"
            @open="openActivity"
          />
          <div v-else key="placeholder" class="stage-placeholder" data-testid="stage-placeholder">
            {{ workspace.mainView }}
          </div>
        </Transition>
      </div>
    </Transition>
  </main>
</template>

<style scoped>
.composer-error { color: var(--text-error); font-size: 13px; overflow-wrap: anywhere; padding: 4px 0; }
.active-call-banner {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin: 0 12px 6px;
  padding: 7px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  color: var(--text-primary);
  font-size: 12px;
}

.active-call-banner-left {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  min-width: 0;
  white-space: nowrap;
}

.active-call-banner-left svg {
  flex-shrink: 0;
}

.active-call-pulse {
  width: 8px;
  height: 8px;
  border-radius: 999px;
  background: var(--text-primary);
  flex-shrink: 0;
}

.active-call-text {
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.active-call-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
  flex-shrink: 0;
  padding: 4px 11px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-button);
  color: var(--text-primary);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}

.active-call-btn--join {
  background: var(--accent-success);
  border-color: var(--accent-success);
  color: #ffffff;
}

.auth-error-banner {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  margin: 0 12px 6px;
  padding: 6px 10px;
  border-radius: 8px;
  font-size: 12px;
  color: var(--text-error);
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
}

.grace-banner {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  margin: 0 12px 6px;
  padding: 6px 10px;
  border-radius: 8px;
  font-size: 12px;
  color: var(--text-secondary);
  background: var(--surface-hover);
}

.auth-error-banner svg,
.grace-banner svg {
  flex-shrink: 0;
}

.base-stage-shell {
  flex: 1 1 auto;
  min-height: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.topic-focus-shell {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 0;
  background: transparent;
}

.work-detail-focus-stage {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 12px 18px 16px;
  overflow: hidden;
  background: transparent;
}

.message-stream {
  position: relative;
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.history-loading, .history-error {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--text-muted);
  font-size: 13px;
  padding: 12px;
}

.history-loading {
  flex: 1;
  /* Fast cache hits need no visible intermediate state. */
  animation: show-history-status 100ms ease-out 130ms backwards;
}

@keyframes show-history-status {
  from { opacity: 0; }
}

@media (prefers-reduced-motion: reduce) {
  .history-loading { animation: none; }
}
:global(:root[data-reduced-motion='true']) .history-loading { animation: none; }

.stream-transition-wrap {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.stream-transition-wrap :deep(.avatar-msg-wrap),
.stream-transition-wrap :deep(.msg-author-name),
.topic-focus-shell :deep(.avatar-msg-wrap),
.topic-focus-shell :deep(.msg-author-name) {
  cursor: pointer;
}

.delivery-failed-dock {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 6px 14px 4px;
}

.delivery-failed-row {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 7px 10px;
  border-radius: 10px;
  border: 1px solid color-mix(in srgb, var(--accent-danger) 38%, var(--border-card));
  background: color-mix(in srgb, var(--accent-danger) 9%, var(--surface-raised));
  font-size: 12px;
}

.delivery-failed-icon {
  flex: none;
  color: var(--text-error);
}

.delivery-failed-copy {
  flex: 1 1 180px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.delivery-failed-title {
  color: var(--text-primary);
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.delivery-failed-err {
  font-size: 11px;
  color: var(--text-error);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.delivery-failed-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
}

.delivery-failed-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  white-space: nowrap;
}

.delivery-failed-btn :deep(svg) {
  flex-shrink: 0;
}

.stream-toolbar {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  min-height: 48px;
  padding: 6px 12px 6px 14px;
  border-bottom: 1px solid color-mix(in srgb, var(--border-card) 70%, transparent);
  /* Actions fold by the stage's own width, which the inspector changes. */
  container: stream-head / inline-size;
}

.stream-identity {
  flex: 1 1 auto;
  display: flex;
  align-items: center;
  gap: 9px;
  min-width: 0;
  overflow: hidden;
}

.stream-identity > :first-child {
  flex-shrink: 0;
}

.stream-title-group {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
}

.stream-title {
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.stream-toolbar > .shell-topbar-spacer {
  display: none;
}

.stream-rtc-actions {
  position: relative;
  flex: none;
  display: inline-flex;
  align-items: center;
  gap: 2px;
}

.stream-icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  padding: 0;
  flex: none;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.stream-icon-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.stream-icon-btn:focus-visible,
.stream-add-btn:focus-visible,
.stream-more-item:focus-visible {
  outline: none;
  box-shadow: var(--shadow-focus);
}

.stream-icon-btn.is-active {
  background: var(--surface-selected);
  color: var(--text-primary);
}

.stream-add-btn {
  flex: none;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 30px;
  margin-left: 4px;
  padding: 0 10px;
  border: 1px solid var(--border-card);
  border-radius: 8px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12.5px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
}

.stream-add-btn:hover {
  background: var(--surface-hover);
}

.stream-more-menu {
  position: absolute;
  top: calc(100% + 6px);
  right: 0;
  z-index: 30;
  display: flex;
  flex-direction: column;
  min-width: 188px;
  padding: 4px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  border-radius: 10px;
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  transform-origin: top right;
}

.stream-more-item {
  display: flex;
  align-items: center;
  gap: 9px;
  height: 32px;
  padding: 0 9px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 13px;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
}

.stream-more-item svg {
  flex-shrink: 0;
  color: var(--text-secondary);
}

.stream-more-item:hover {
  background: var(--surface-hover);
}

.stream-more-meta {
  margin-left: auto;
  padding-left: 12px;
  font-size: 12px;
  color: var(--text-muted);
}

.stream-more-item--narrow {
  display: none;
}

@container stream-head (max-width: 520px) {
  .stream-act--wide {
    display: none;
  }

  .stream-more-item--narrow {
    display: flex;
  }
}

@container stream-head (max-width: 400px) {
  .stream-add-label {
    display: none;
  }

  .stream-add-btn {
    width: 30px;
    padding: 0;
    justify-content: center;
  }
}

.stream-more-pop-enter-active,
.stream-more-pop-leave-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.stream-more-pop-enter-from,
.stream-more-pop-leave-to {
  opacity: 0;
  transform: translateY(-4px) scale(0.97);
}

/* One line, always: a wrapped placeholder gets clipped by the single-row
   textarea and reads as a rendering bug. */
.main-composer-dock :deep(textarea::placeholder) {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.stream-style-btn {
  gap: 5px;
  font-size: 11.5px;
  white-space: nowrap;
}

/* ---- In-Conversation Search Bar ---- */
.chat-search-bar {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  margin: 6px 12px 2px;
  padding: 5px 8px 5px 10px;
  border: 1px solid var(--border-card);
  border-radius: 9px;
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 94%, transparent);
  backdrop-filter: blur(12px);
  -webkit-backdrop-filter: blur(12px);
  box-shadow: var(--shadow-card-subtle);
}

.chat-search-icon {
  flex: none;
  color: var(--text-muted);
}

.chat-search-input {
  flex: 1 1 auto;
  min-width: 0;
  height: 24px;
  border: 0;
  outline: none;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12.5px;
}

.chat-search-input::placeholder {
  color: var(--text-muted);
}

.chat-search-count {
  flex: none;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--surface-raised);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  color: var(--text-secondary);
  white-space: nowrap;
}

.chat-search-count.is-empty {
  color: var(--text-error);
}

.chat-search-actions {
  flex: none;
  display: inline-flex;
  align-items: center;
  gap: 2px;
}

.chat-search-nav-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) ease, color var(--duration-tap, 120ms) ease;
}

.chat-search-nav-btn:hover:not(:disabled) {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.chat-search-nav-btn:disabled {
  opacity: 0.4;
  cursor: default;
}

.main-composer-dock {
  flex: none;
  padding: 6px 12px 10px;
}

.new-topic-header {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 4px 8px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--accent-primary) 8%, var(--surface-raised));
  border: 1px solid color-mix(in srgb, var(--accent-primary) 24%, var(--border-card));
}

.new-topic-icon {
  color: var(--accent-primary);
  flex-shrink: 0;
}

.new-topic-title-input {
  flex: 1;
  height: 24px;
  border: 0;
  background: transparent;
  padding: 0 4px;
  font-size: 12px;
}

.new-topic-cancel {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.new-topic-cancel:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.composer-topic-trigger {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 8px;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  transition:
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease,
    border-color var(--duration-tap, 120ms) ease;
}

.composer-topic-trigger svg {
  flex-shrink: 0;
}

.composer-topic-trigger:hover:not(:disabled) {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.composer-topic-trigger.is-active {
  background: color-mix(in srgb, var(--accent-primary) 12%, var(--surface-raised));
  border-color: color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
  color: var(--accent-primary);
}

.stream-server-update-badge,
.stream-server-incompatible-hint {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 9px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
}

.stream-server-update-badge {
  cursor: pointer;
  transition: background-color 120ms ease, color 120ms ease;
}

.stream-server-update-badge:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.stream-server-incompatible-hint {
  border-color: color-mix(in srgb, var(--accent-warning, #f59e0b) 42%, var(--border-card));
  background: color-mix(in srgb, var(--accent-warning, #f59e0b) 10%, var(--surface-section));
  color: var(--text-primary);
}

.stream-server-update-badge svg,
.stream-server-incompatible-hint svg {
  flex-shrink: 0;
}

.stage-placeholder {
  flex: 1 1 auto;
  min-height: 0;
  padding: 12px;
  overflow-y: auto;
  color: var(--text-muted);
}

.stream-rtc-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 3px;
  flex-shrink: 0;
}

.chat-search-scope-group {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 7px;
  border: 1px solid var(--border-muted);
  background: var(--surface-section);
  flex-shrink: 0;
}

.chat-search-scope-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  padding: 2px 7px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  white-space: nowrap;
  cursor: pointer;
}

.chat-search-scope-btn.is-active {
  background: var(--accent-primary, #18181b);
  color: var(--bg-primary, #ffffff);
}

.chat-search-results-panel {
  flex: none;
  max-height: 220px;
  overflow-y: auto;
  margin: 0 14px 6px;
  padding: 6px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  box-shadow: 0 10px 28px rgba(0, 0, 0, 0.14);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.chat-search-loading {
  padding: 6px 8px;
  font-size: 12px;
  color: var(--text-muted);
}

.chat-search-result-row {
  display: flex;
  flex-direction: column;
  gap: 2px;
  width: 100%;
  padding: 6px 9px;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  color: var(--text-primary);
  text-align: left;
  font: inherit;
  cursor: pointer;
}

.chat-search-result-row:hover {
  background: var(--surface-hover);
  border-color: var(--border-muted);
}

.chat-search-result-meta {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 11.5px;
}

.chat-search-result-conv {
  color: var(--text-muted);
}

.chat-search-result-snippet {
  font-size: 12px;
  color: var(--text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.chat-search-result-snippet mark {
  background: color-mix(in srgb, var(--accent-primary, #18181b) 16%, transparent);
  color: var(--text-primary);
  border-radius: 3px;
  padding: 0 2px;
}

.typing-indicator-bar {
  flex: none;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  padding: 3px 16px 2px;
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
}

.typing-dots {
  display: inline-flex;
  align-items: center;
  gap: 3px;
}

.typing-dots i {
  width: 4px;
  height: 4px;
  border-radius: 999px;
  background: var(--text-muted);
  opacity: 0.7;
  animation: denv-typing-pulse 1.1s infinite ease-in-out;
}

.typing-dots i:nth-child(2) {
  animation-delay: 0.16s;
}

.typing-dots i:nth-child(3) {
  animation-delay: 0.32s;
}

@keyframes denv-typing-pulse {
  0%, 80%, 100% {
    opacity: 0.3;
    transform: translateY(0);
  }
  40% {
    opacity: 1;
    transform: translateY(-2px);
  }
}

.stage-empty-chat {
  flex: 1;
  min-height: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 32px 24px;
  background: var(--bg-primary);
}

.stage-empty-chat-card {
  width: 100%;
  max-width: 440px;
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  gap: 12px;
  padding: 28px 24px;
  border-radius: 16px;
  border: 1px solid var(--border-card);
  background: var(--bg-secondary);
}

.stage-empty-chat-icon {
  width: 52px;
  height: 52px;
  border-radius: 14px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  background: var(--bg-tertiary);
  color: var(--text-secondary);
}

.stage-empty-chat-title {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
  color: var(--text-primary);
}

.stage-empty-chat-desc {
  margin: 0;
  font-size: 13px;
  line-height: 1.55;
  color: var(--text-muted);
}

.stage-empty-chat-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 8px;
  margin-top: 6px;
}

.mobile-chat-back-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 36px;
  height: 36px;
  margin-right: 2px;
  border: 0;
  border-radius: 10px;
  background: transparent;
  color: var(--text-primary);
  cursor: pointer;
  flex-shrink: 0;
}

.mobile-chat-back-btn:hover {
  background: var(--surface-hover);
}

.stream-mode-switch {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  margin-left: 8px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  flex-shrink: 0;
}

.stream-mode-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 9px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
}

.stream-mode-pill:hover {
  color: var(--text-primary);
}

.stream-mode-pill.is-active {
  background: var(--bg-primary);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: var(--shadow-card-subtle);
}

.stream-mode-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 16px;
  height: 16px;
  padding: 0 4px;
  border-radius: 999px;
  background: var(--accent-primary);
  color: var(--bg-primary);
  font-size: 10px;
  font-weight: 700;
}

.stream-more-item--compact { display: none; }
@container stream-head (max-width: 440px) {
  .stream-mode-switch { display: none; }
  .stream-more-item--compact { display: flex; }
  .stream-server-update-badge span { display: none; }
}

@media (max-width: 768px) {
  .stream-mode-switch {
    margin-left: 4px;
  }

  .stream-mode-pill {
    min-height: 32px;
    padding: 0 8px;
    font-size: 11.5px;
  }
}

.task-created-toast {
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 0 14px 6px;
  padding: 7px 10px;
  border-radius: 9px;
  border: 1px solid var(--border-default, var(--border-card));
  background: var(--surface-raised);
  color: var(--text-primary);
  font-size: 12px;
}

.task-created-toast-text {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.task-created-toast-btn {
  height: 24px;
  padding: 0 9px;
  border-radius: 6px;
  border: 1px solid var(--border-default, var(--border-card));
  background: var(--bg-primary);
  color: var(--text-primary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
}

.task-created-toast-btn:hover {
  background: var(--surface-hover);
}

.task-created-toast-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.task-created-toast-close:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.is-protected-content {
  user-select: none;
  -webkit-user-select: none;
}

.stream-watermark-layer {
  position: absolute;
  inset: 0;
  pointer-events: none;
  z-index: 4;
  background-repeat: repeat;
}

.protected-content-banner {
  padding: 4px 12px;
  font-size: 11px;
  color: var(--text-secondary);
  border-bottom: 1px solid var(--border-muted);
  background: var(--surface-section);
  text-align: center;
}
</style>
