<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Monitor, Phone, PhoneOff, Video } from '@lucide/vue'
import { usePanelStyles } from '@denv/tinadec-ui/composables/usePanelStyles.ts'
import { useAccent } from './composables/useAccent'
import { bindShellResponsiveCollapse, useShellLayout } from './composables/useShellLayout'
import { useShortcuts } from './composables/useShortcuts'
import { useTheme } from './composables/useTheme'
import { closeBusinessCard } from './lib/businessCard'
import {
  buildRegistryEntryId,
  joinedChannels,
  normalizeServerBaseUrl,
  removeJoinedChannel,
  setActiveChannelEntry,
  upsertJoinedChannel,
} from './lib/channelRegistry'
import { getOfficialMyChannels } from './lib/realApi'
import {
  getDesktopBridge,
  session as authClientSession,
  startAdapter,
  type DesktopDeepLinkPayload,
} from './lib/client'
import {
  bindDesktopBridgeListeners,
  syncDesktopUnreadBadge,
} from './lib/desktopBridge'
import { bindMobileViewportAdapters, ensureWebPushSubscribed, initPwaRuntime } from './lib/pwa'
import {
  appGateState,
  bootstrapSession,
  clearInviteQueryParam,
  currentAuthUser,
  pendingConnectServerUrl,
  pendingInviteCode,
  pendingInviteServerUrl,
  readInviteFromUrl,
  setupStatus,
} from './lib/sessionBoot'
import {
  configureP2pTransfer,
  disposeAllP2pTransfers,
  ensureP2pSignalListener,
  fetchStorageTransferPolicy,
} from './lib/p2pTransfer'
import {
  closeViewingMeetingNote,
  declineIncomingRtcCall,
  disposeRtcResources,
  ensureRtcWireListeners,
  getRtcTurnCredentials,
  incomingRtcCall,
  joinRtcCall,
  setRtcConversationResolver,
  setRtcPublishedCallback,
  viewingMeetingNote,
  type RtcCallMode,
} from './lib/rtcClient'
import { useUserProfile } from './lib/userProfile'
import { useWorkspaceStore } from './stores/workspace'
import ConvList from './components/ConvList.vue'
import MainStage from './components/MainStage.vue'
import MobileBottomNav from './components/MobileBottomNav.vue'
import SpaceRail from './components/SpaceRail.vue'
import TopBar from './components/TopBar.vue'

const AuthGateView = defineAsyncComponent(() => import('./components/AuthGateView.vue'))
const BusinessCardIsland = defineAsyncComponent(() => import('./components/BusinessCardIsland.vue'))
const InspectorDrawer = defineAsyncComponent(() => import('./components/InspectorDrawer.vue'))
const InviteModal = defineAsyncComponent(() => import('./components/InviteModal.vue'))
const JoinChannelModal = defineAsyncComponent(() => import('./components/JoinChannelModal.vue'))
const MobileMeView = defineAsyncComponent(() => import('./components/MobileMeView.vue'))
const NewCompanionModal = defineAsyncComponent(() => import('./components/NewCompanionModal.vue'))
const P2pTransferTray = defineAsyncComponent(() => import('./components/P2pTransferTray.vue'))
const QuickSwitcherModal = defineAsyncComponent(() => import('./components/QuickSwitcherModal.vue'))
const RtcCallOverlay = defineAsyncComponent(() => import('./components/RtcCallOverlay.vue'))
const SettingsPage = defineAsyncComponent(() => import('./components/SettingsPage.vue'))
const ShuttleMemberPickerModal = defineAsyncComponent(() => import('./components/ShuttleMemberPickerModal.vue'))
const UpdateReminderIsland = defineAsyncComponent(() => import('./components/UpdateReminderIsland.vue'))

// Initialize theme & accent on the root shell so Monochrome Zinc (or a user-selected
// override) applies immediately on first load and stays synced on every Light/Dark toggle.
const { resolvedTheme } = useTheme()
const { applyNow: applyAccent } = useAccent(() => resolvedTheme.value)
watch(
  resolvedTheme,
  (nextTheme) => {
    applyAccent()
    void getDesktopBridge()?.windowControls?.setTheme(nextTheme)
  },
  { immediate: true, flush: 'sync' },
)
const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const { userProfile } = useUserProfile()
const { getPanelDataAttributes } = usePanelStyles()
const workspace = useWorkspaceStore()
const shell = useShellLayout()

function incomingCallModeLabel(mode: RtcCallMode): string {
  if (mode === 'video') return isZh.value ? '视频通话' : 'video call'
  if (mode === 'screen') return isZh.value ? '共享屏幕通话' : 'screen share call'
  return isZh.value ? '语音通话' : 'voice call'
}

async function acceptIncomingCall(): Promise<void> {
  const incoming = incomingRtcCall.value
  if (!incoming) return
  if (incoming.conversationId && workspace.activeConvId !== incoming.conversationId) {
    workspace.selectConversation(incoming.conversationId)
  }
  await joinRtcCall({
    roomId: incoming.roomId,
    conversationId: incoming.conversationId,
    conversationTitle: incoming.conversationTitle,
    mode: incoming.mode,
    meetingId: incoming.meetingId,
    selfUserId: workspace.selfUserId || undefined,
    selfDisplayName: userProfile.value.displayName || workspace.principalName(workspace.selfUserId) || 'Me',
  })
}

// computed, not a plain call: getPanelDataAttributes() reads panelStyle.value,
// so the attributes only follow the material setting when the read is tracked.
const panelAttrs = computed(() => getPanelDataAttributes())

const showInspector = computed(() => workspace.isWorkItemDrawerOpen || workspace.isTopicDrawerOpen ||
  (workspace.mainView === 'chat' && !!workspace.activeConversation && !workspace.hasActiveFocusLayer))

const shellStyle = computed(() => ({
  '--conv-width': `${shell.effectiveLeftWidth.value}px`,
  '--inspector-width': `${shell.effectiveRightWidth.value}px`,
}))

const mobileViewMode = computed<'list' | 'stage'>(() => {
  if (!shell.isMobileViewport.value) return 'stage'
  return shell.mobileTab.value === 'messages' && !shell.mobileChatEntered.value ? 'list' : 'stage'
})

const showMobileMeView = computed(
  () => shell.isMobileViewport.value && shell.mobileTab.value === 'me' && !shell.mobileChatEntered.value,
)

watch([shell.isMobileViewport, () => workspace.mainView, () => workspace.homeTab], ([mobile, view, homeTab]) => {
  if (!mobile) return
  if (view === 'home') shell.selectMobileTab(homeTab === 'directory' ? 'contacts' : 'home')
  else if (view === 'members') shell.selectMobileTab('contacts')
  else if (view === 'board' || view === 'inbox' || view === 'manage') shell.selectMobileTab('board')
}, { immediate: true })

// On mobile, opening a DM from Contacts or jumping to a conversation from Action Inbox
// automatically enters the full-screen chat view.
watch(
  () => [workspace.mainView, workspace.activeConvId] as const,
  ([view, convId], [prevView, prevConvId]) => {
    if (!shell.isMobileViewport.value) return
    if (view === 'chat' && convId && (prevView !== 'chat' || (convId !== prevConvId && shell.mobileTab.value !== 'messages'))) {
      shell.enterMobileChat()
    }
  },
)

// Global social & Office bridge modals
const inviteModalOpen = ref(false)
const joinChannelModalOpen = ref(false)
const joinChannelInitialInput = ref('')
const newCompanionModalOpen = ref(false)
const shuttleOpen = ref(false)
const shuttlePicker = ref<InstanceType<typeof ShuttleMemberPickerModal> | null>(null)
const shuttleMode = ref<'create-group' | 'add-members'>('create-group')
const shuttleConvId = ref<string | undefined>(undefined)
const shuttleInitial = ref<Array<{ id: string; kind: 'user' | 'agent' | 'companion' }>>([])

function closeAllModals(): void {
  closeBusinessCard()
  shell.closeQuickSwitcher()
  inviteModalOpen.value = false
  joinChannelModalOpen.value = false
  newCompanionModalOpen.value = false
  shuttleOpen.value = false
}

function openInviteModal(): void {
  // One modal owns the screen at a time: opening any modal swaps out any
  // previously active dialog instead of stacking underneath it.
  closeAllModals()
  inviteModalOpen.value = true
}

function openJoinChannelModal(initial = ''): void {
  closeAllModals()
  joinChannelInitialInput.value = initial
  joinChannelModalOpen.value = true
}

function openNewCompanionModal(): void {
  closeAllModals()
  newCompanionModalOpen.value = true
}

function openCreateGroupShuttle(initial: Array<{ id: string; kind: 'user' | 'agent' | 'companion' }> = []): void {
  closeAllModals()
  shuttleMode.value = 'create-group'
  shuttleConvId.value = undefined
  shuttleInitial.value = initial
  shuttleOpen.value = true
}

function openAddMembersShuttle(convId?: string): void {
  const target = convId || workspace.activeConvId
  const conv = workspace.conversations.find((item) => item.id === target)
  if (!target || !conv || !workspace.canManageGroup(conv)) return
  closeAllModals()
  shuttleMode.value = 'add-members'
  shuttleConvId.value = target
  shuttleInitial.value = []
  shuttleOpen.value = true
}

async function handleAddToGroupFromCard({ id, kind, channelEntryId }: {
  id: string; kind: 'user' | 'agent' | 'companion'; channelEntryId?: string
}): Promise<void> {
  if (channelEntryId && channelEntryId !== workspace.activeSpaceId && !await workspace.enterWorkspace(channelEntryId)) return
  const payload = { id, kind }
  const active = workspace.activeConversation
  if (active && workspace.canManageGroup(active)) {
    closeAllModals()
    shuttleMode.value = 'add-members'
    shuttleConvId.value = active.id
    shuttleInitial.value = [payload]
    shuttleOpen.value = true
  } else {
    openCreateGroupShuttle([payload])
  }
}

watch(inviteModalOpen, (open, prev) => {
  if (open && !prev) shell.activeDialogCount.value += 1
  else if (!open && prev) shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
})
watch(joinChannelModalOpen, (open, prev) => {
  if (open && !prev) shell.activeDialogCount.value += 1
  else if (!open && prev) shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
})
watch(newCompanionModalOpen, (open, prev) => {
  if (open && !prev) shell.activeDialogCount.value += 1
  else if (!open && prev) shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
})
watch(shuttleOpen, (open, prev) => {
  if (open && !prev) shell.activeDialogCount.value += 1
  else if (!open && prev) shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
})

// Closing a phone detail returns to the underlying view, not another covering panel.
watch(
  [() => workspace.isTopicDrawerOpen ? workspace.threadRootId : workspace.isWorkItemDrawerOpen ? workspace.activeWorkItemId : null,
    shell.isMobileViewport, showInspector],
  ([detail, mobile]) => {
    if (detail) shell.setRightCollapsed(false)
    else if (mobile) shell.setRightCollapsed(true)
  },
  { immediate: true },
)

// Settings is a dedicated full-window page backed by URL hash
// so browser back/forward navigation works cleanly.
const SETTINGS_HASH = '#/settings'

function isSettingsHash(hash: string): boolean {
  return hash === SETTINGS_HASH || hash.startsWith(`${SETTINGS_HASH}/`)
}

const WORKSPACE_HASH_PREFIX = '#/workspace/'

function parseWorkspaceHash(hash: string): string {
  if (!hash.startsWith(WORKSPACE_HASH_PREFIX)) return ''
  try {
    return decodeURIComponent(hash.slice(WORKSPACE_HASH_PREFIX.length)).split('/')[0] || ''
  } catch {
    return hash.slice(WORKSPACE_HASH_PREFIX.length).split('/')[0] || ''
  }
}

const onSettings = ref(isSettingsHash(window.location.hash))
const activeOfficialWorkspaceId = ref(parseWorkspaceHash(window.location.hash))
const lastOfficialWorkspaceIdBeforeSettings = ref(activeOfficialWorkspaceId.value)

const conversationLinkError = ref(false)
let linkAttempt = 0

async function openConversationHash(): Promise<void> {
  const hash = window.location.hash
  const attempt = ++linkAttempt
  conversationLinkError.value = false
  if (!hash.startsWith('#/space/') || appGateState.value !== 'ready') return
  const current = () => attempt === linkAttempt && window.location.hash === hash && appGateState.value === 'ready'
  try {
    const parts = hash.split('/')
    if (parts.length !== 5 || parts[3] !== 'conv') throw new Error('Invalid link')
    const channel = decodeURIComponent(parts[2]!)
    const id = decodeURIComponent(parts[4]!)
    if (!channel || !id) throw new Error('Invalid conversation')
    const entries = joinedChannels.value.filter((entry) => entry.channelId === channel)
    if (entries.length === 1) {
      if (!await workspace.enterWorkspace(entries[0]!.id)) throw new Error('Could not open channel')
    } else if (entries.length || workspace.activeChannelId !== channel) {
      throw new Error('Unknown or ambiguous channel')
    }
    if (!current()) return
    const target = workspace.conversations.find((c) => c.id === id && c.channel_id === channel && !c.archived)
    if (!target || workspace.activeChannelId !== channel) throw new Error('Conversation unavailable')
    if (!entries.length) workspace.selectSpace(target.space_id || channel)
    workspace.selectConversation(id)
    shell.setChannelStageMode('chat')
    if (shell.isMobileViewport.value) shell.enterMobileChat()
  } catch {
    if (current()) conversationLinkError.value = true
  }
}

function syncFromHash(): void {
  void openConversationHash()
  const nextOnSettings = isSettingsHash(window.location.hash)
  const nextWorkspaceId = parseWorkspaceHash(window.location.hash)
  if (nextOnSettings && activeOfficialWorkspaceId.value) {
    lastOfficialWorkspaceIdBeforeSettings.value = activeOfficialWorkspaceId.value
  }
  onSettings.value = nextOnSettings
  if (!nextOnSettings) {
    activeOfficialWorkspaceId.value = nextWorkspaceId
    if (nextWorkspaceId) {
      lastOfficialWorkspaceIdBeforeSettings.value = nextWorkspaceId
    }
  }
  const invite = readInviteFromUrl()
  if (invite) {
    if (appGateState.value === 'ready') {
      const href = window.location.href
      clearInviteQueryParam()
      openJoinChannelModal(href)
    } else {
      void runBoot()
    }
  }
}

function openSettings(): void {
  shell.closeQuickSwitcher()
  lastOfficialWorkspaceIdBeforeSettings.value = activeOfficialWorkspaceId.value
  onSettings.value = true
  window.location.hash = SETTINGS_HASH
}

function closeSettings(): void {
  const restoreId = lastOfficialWorkspaceIdBeforeSettings.value
  onSettings.value = false
  activeOfficialWorkspaceId.value = restoreId
  window.location.hash = restoreId
    ? `${WORKSPACE_HASH_PREFIX}${encodeURIComponent(restoreId)}`
    : ''
}

const isOfficialHubHost = computed(
  () =>
    setupStatus.value?.host_mode === 'official_cloud' ||
    setupStatus.value?.host_mode === 'official',
)

async function syncOfficialCloudWorkspacesToSidebar(): Promise<void> {
  if (!isOfficialHubHost.value || !authClientSession.accessToken) return
  try {
    const baseUrl = authClientSession.baseUrl
    const normBase = normalizeServerBaseUrl(baseUrl)
    const res = await getOfficialMyChannels({ baseUrl, token: authClientSession.accessToken })
    const user = currentAuthUser.value
    const liveIds = new Set<string>()
    for (const ch of res.channels ?? []) {
      if (ch.host_mode !== 'official_cloud' && ch.host_mode !== 'official') continue
      if (ch.status === 'paused' || ch.status === 'suspended') continue
      const entryId = buildRegistryEntryId('official', baseUrl, ch.id)
      liveIds.add(entryId)
      upsertJoinedChannel({
        id: entryId,
        name: ch.name || ch.id,
        description: ch.description || '',
        avatarUrl: ch.avatar_url || '',
        hostMode: 'official',
        baseUrl,
        channelId: ch.id,
        spaceId: ch.id,
        accessToken: authClientSession.accessToken || '',
        refreshToken: authClientSession.refreshToken || '',
        userId: user?.id || authClientSession.userId || '',
        handle: user?.handle || '',
        displayName: user?.display_name || user?.handle || '',
        online: true,
        lastError: null,
        unreadCount: 0,
      })
    }
    const staleEntries = joinedChannels.value.filter(
      (c) => c.hostMode === 'official' && normalizeServerBaseUrl(c.baseUrl) === normBase && !liveIds.has(c.id),
    )
    for (const stale of staleEntries) {
      removeJoinedChannel(stale.id)
    }
  } catch {
    // Non-fatal: Home and already-joined selfhost channels remain available.
  }
}

async function enterOfficialCloudWorkspace(payload: {
  id: string
  name: string
  description?: string
}): Promise<void> {
  if (!payload?.id) return
  const user = currentAuthUser.value
  const entry = upsertJoinedChannel({
    id: buildRegistryEntryId('official', authClientSession.baseUrl, payload.id),
    name: payload.name || payload.id,
    description: payload.description || '',
    hostMode: 'official',
    baseUrl: authClientSession.baseUrl,
    channelId: payload.id,
    spaceId: payload.id,
    accessToken: authClientSession.accessToken || '',
    refreshToken: authClientSession.refreshToken || '',
    userId: user?.id || '',
    handle: user?.handle || '',
    displayName: user?.display_name || user?.handle || '',
    online: true,
    lastError: null,
    unreadCount: 0,
  })
  setActiveChannelEntry(entry.id)
  activeOfficialWorkspaceId.value = payload.id
  window.location.hash = `${WORKSPACE_HASH_PREFIX}${encodeURIComponent(payload.id)}`
  await workspace.switchChannelEntry(entry.id)
  void fetchStorageTransferPolicy(true)
}

async function runBoot(): Promise<void> {
  await bootstrapSession(async () => {
    if (isOfficialHubHost.value) {
      await syncOfficialCloudWorkspacesToSidebar()
      const requestedWsId = activeOfficialWorkspaceId.value
      if (requestedWsId) {
        const matched = joinedChannels.value.find((c) => c.hostMode === 'official' && c.baseUrl === authClientSession.baseUrl && c.channelId === requestedWsId)
        if (matched) {
          await workspace.switchChannelEntry(matched.id)
          void fetchStorageTransferPolicy(true)
          return
        }
      }
      // On Official Unified App root (`/`), default cleanly to Global Home (🏠) with all
      // Official Cloud Workspaces & joined Self-Host Servers ready in the left SpaceRail,
      // and connect the .NET WASM real-time worker to Official Hub `/ws/v1` for global DMs/presence.
      workspace.selectSpace('home')
      if (authClientSession.accessToken) {
        void startAdapter({
          baseUrl: authClientSession.baseUrl,
          channelId: 'official_home',
          token: authClientSession.accessToken,
        })
      }
      return
    }
    await workspace.hydrateWorkspace()
    void fetchStorageTransferPolicy(true)
  })
}

async function handleAuthenticated(): Promise<void> {
  await runBoot()
}

// Unified shell keyboard shortcuts with layered Escape dismissal
useShortcuts({
  isOnSettings: () => onSettings.value || appGateState.value !== 'ready',
  isInChat: () => workspace.mainView === 'chat' && !workspace.hasActiveFocusLayer,
  onQuickSwitcher: () => {
    if (appGateState.value !== 'ready') return
    if (onSettings.value) {
      closeSettings()
      shell.openQuickSwitcher()
    } else {
      shell.toggleQuickSwitcher()
    }
  },
  onInChatSearch: () => {
    shell.openInChatSearch()
  },
  onToggleLeftPanel: () => {
    shell.toggleLeftPanel()
  },
  onToggleRightPanel: () => {
    shell.toggleRightPanel()
  },
  onPrevConversation: () => {
    const list = workspace.visibleConversations
    if (list.length === 0) return
    const idx = list.findIndex((c) => c.id === workspace.activeConvId)
    const next = list[(idx - 1 + list.length) % list.length]
    if (next) workspace.selectConversation(next.id)
  },
  onNextConversation: () => {
    const list = workspace.visibleConversations
    if (list.length === 0) return
    const idx = list.findIndex((c) => c.id === workspace.activeConvId)
    const next = list[(idx + 1) % list.length]
    if (next) workspace.selectConversation(next.id)
  },
  onPrevUnreadConversation: () => {
    const unread = workspace.visibleConversations.filter(
      (c) => !c.muted && c.notification_pref !== 'muted' && (c.last_seq ?? 0) > (c.read_seq ?? 0),
    )
    if (unread.length === 0) return
    const idx = unread.findIndex((c) => c.id === workspace.activeConvId)
    const target = unread[(idx - 1 + unread.length) % unread.length]
    if (target) workspace.selectConversation(target.id)
  },
  onNextUnreadConversation: () => {
    const unread = workspace.visibleConversations.filter(
      (c) => !c.muted && c.notification_pref !== 'muted' && (c.last_seq ?? 0) > (c.read_seq ?? 0),
    )
    if (unread.length === 0) return
    const idx = unread.findIndex((c) => c.id === workspace.activeConvId)
    const target = unread[(idx + 1) % unread.length]
    if (target) workspace.selectConversation(target.id)
  },
  onEscape: () => {
    if (viewingMeetingNote.value) {
      closeViewingMeetingNote()
      return true
    }
    if (joinChannelModalOpen.value) {
      joinChannelModalOpen.value = false
      return true
    }
    if (inviteModalOpen.value) {
      inviteModalOpen.value = false
      return true
    }
    if (newCompanionModalOpen.value) {
      newCompanionModalOpen.value = false
      return true
    }
    if (shuttleOpen.value) {
      shuttlePicker.value?.requestClose()
      return true
    }
    if (shell.quickSwitcherOpen.value) {
      shell.closeQuickSwitcher()
      return true
    }
    if (shell.activeDialogCount.value > 0) {
      return false
    }
    if (shell.convMenuOpenId.value !== null) {
      shell.convMenuOpenId.value = null
      return true
    }
    if (shell.userMenuOpen.value) {
      shell.userMenuOpen.value = false
      return true
    }
    if (shell.inChatSearchOpen.value) {
      shell.closeInChatSearch()
      return true
    }
    if (workspace.editingMessageId) {
      workspace.cancelEditingMessage()
      return true
    }
    if (workspace.quotedMessage) {
      workspace.clearQuotedMessage()
      return true
    }
    if (workspace.isWorkItemDrawerOpen || workspace.isWorkItemFocusMode) {
      workspace.closeWorkItemDetail()
      return true
    }
    if (workspace.isTopicDrawerOpen || workspace.isTopicFocusMode) {
      workspace.closeThread()
      return true
    }
    if (shell.isMobileViewport.value && !shell.rightCollapsed.value) {
      shell.setRightCollapsed(true)
      return true
    }
    return false
  },
})

let unbindResponsive: (() => void) | null = null
let unbindDeepLink: (() => void) | null = null
let unbindDesktopBridge: (() => void) | null = null
let unbindMobileViewport: (() => void) | null = null

watch(
  () => workspace.globalUnreadSummary,
  (summary) => {
    void syncDesktopUnreadBadge(summary.count, summary.hasMention, summary.hasMention)
  },
  { immediate: true },
)

watch(
  appGateState,
  (state) => {
    if (state === 'ready') {
      void ensureWebPushSubscribed()
      void openConversationHash()
    }
  },
  { immediate: true },
)

function handleOnlineOrVisible(): void {
  if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return
  if (appGateState.value === 'ready' && workspace.activeConvId) {
    void workspace.catchUpConversationAfterSeq(workspace.activeConvId)
  }
}

function handleDesktopDeepLink(payload: DesktopDeepLinkPayload): void {
  if (!payload || !payload.ok) return
  if (payload.action === 'invite' && payload.inviteCode) {
    const shareInput = payload.serverUrl
      ? `${payload.serverUrl}/#/invite/${encodeURIComponent(payload.inviteCode)}`
      : payload.inviteCode
    if (appGateState.value === 'ready') {
      openJoinChannelModal(shareInput)
    } else {
      pendingInviteCode.value = payload.inviteCode
      pendingInviteServerUrl.value = payload.serverUrl || ''
      pendingConnectServerUrl.value = payload.serverUrl || ''
      void runBoot()
    }
    return
  }
  if (payload.action === 'channel' && payload.serverUrl) {
    if (appGateState.value === 'ready') {
      openJoinChannelModal(payload.serverUrl)
    } else {
      pendingConnectServerUrl.value = payload.serverUrl
      void runBoot()
    }
  }
}

onMounted(() => {
  window.addEventListener('hashchange', syncFromHash)
  window.addEventListener('online', handleOnlineOrVisible)
  document.addEventListener('visibilitychange', handleOnlineOrVisible)
  unbindResponsive = bindShellResponsiveCollapse()
  unbindMobileViewport = bindMobileViewportAdapters()
  void initPwaRuntime()
  unbindDesktopBridge = bindDesktopBridgeListeners({
    onNavigateTarget: (target) => {
      if (target.conversationId) {
        if (target.messageId) {
          void workspace.jumpToMessageWithAroundSeq(target.conversationId, target.messageId)
        } else {
          workspace.selectConversation(target.conversationId)
        }
      }
    },
  })
  const desktop = getDesktopBridge()
  if (desktop?.onDeepLink) {
    unbindDeepLink = desktop.onDeepLink(handleDesktopDeepLink)
  }
  if (desktop?.consumePendingDeepLink) {
    void desktop.consumePendingDeepLink().then((pending) => {
      if (pending) handleDesktopDeepLink(pending)
    })
  }
  configureP2pTransfer({
    fetchIceServers: async () => {
      const creds = await getRtcTurnCredentials()
      return creds.ice_servers ?? []
    },
    resolvePeerName: (uid) => workspace.principalName(uid),
    fallbackUpload: async (file, convId) => {
      await workspace.sendFileViaBlobStore(file, convId)
    },
  })
  ensureP2pSignalListener()
  ensureRtcWireListeners()
  setRtcConversationResolver((convId) => {
    const conv = workspace.conversations.find((c) => c.id === convId)
    return conv ? { title: conv.title, kind: String(conv.kind) } : null
  })
  setRtcPublishedCallback((message, createdWorkItems) => {
    workspace.ingestPublishedMessage(message, createdWorkItems)
  })
  void runBoot()
})

onBeforeUnmount(() => {
  window.removeEventListener('hashchange', syncFromHash)
  window.removeEventListener('online', handleOnlineOrVisible)
  document.removeEventListener('visibilitychange', handleOnlineOrVisible)
  unbindResponsive?.()
  unbindDeepLink?.()
  unbindDesktopBridge?.()
  unbindMobileViewport?.()
  disposeRtcResources()
  disposeAllP2pTransfers()
})
</script>

<template>
  <AuthGateView
    v-if="appGateState !== 'ready'"
    @authenticated="handleAuthenticated"
    @retry="runBoot"
  />
  <Transition v-else name="settings-route" mode="out-in">
    <SettingsPage v-if="onSettings" key="settings" @close="closeSettings" />
    <div
      v-else
      key="workspace-shell"
      class="shell-root"
      :class="{ 'is-resizing': shell.isResizing.value }"
      :style="shellStyle"
      data-testid="shell-root"
      :data-left-collapsed="shell.leftCollapsed.value ? 'true' : 'false'"
      :data-right-collapsed="!showInspector || shell.rightCollapsed.value ? 'true' : 'false'"
      :data-resizing="shell.isResizing.value ? 'true' : 'false'"
      :data-mobile-view="mobileViewMode"
      :data-mobile-chat="shell.mobileChatEntered.value ? 'true' : 'false'"
      v-bind="panelAttrs"
    >
      <TopBar :show-inspector="showInspector" />
      <button v-if="conversationLinkError" class="conversation-link-error" type="button" @click="conversationLinkError = false">
        {{ isZh ? '无法打开会话，请检查频道和访问权限。点击关闭' : 'Cannot open conversation. Check the channel and access. Dismiss' }}
      </button>
      <div class="shell-grid">
        <SpaceRail
          v-bind="panelAttrs"
          @open-settings="openSettings"
          @open-join-channel="openJoinChannelModal()"
        />
        <ConvList
          v-bind="panelAttrs"
          @open-invite="openInviteModal"
          @open-create-group="openCreateGroupShuttle()"
          @open-new-companion="openNewCompanionModal"
        />
        <main
          v-if="showMobileMeView"
          class="region region-main-stage"
          data-testid="mobile-me-stage"
        >
          <MobileMeView
            @open-settings="openSettings"
            @open-join-channel="openJoinChannelModal()"
          />
        </main>
        <MainStage
          v-else
          @open-invite="openInviteModal"
          @open-create-group="openCreateGroupShuttle()"
          @open-add-members="openAddMembersShuttle()"
          @open-new-companion="openNewCompanionModal"
          @open-join-channel="openJoinChannelModal()"
        />
        <InspectorDrawer
          v-if="showInspector"
          v-bind="panelAttrs"
          @open-add-members="openAddMembersShuttle()"
          @open-new-companion="openNewCompanionModal"
        />
      </div>
      <MobileBottomNav @open-join-channel="openJoinChannelModal()" />
      <QuickSwitcherModal @open-settings="openSettings" />
      <BusinessCardIsland @add-to-group="handleAddToGroupFromCard" />
      <InviteModal :open="inviteModalOpen" @close="inviteModalOpen = false" />
      <JoinChannelModal
        :open="joinChannelModalOpen"
        :initial-input="joinChannelInitialInput"
        @close="joinChannelModalOpen = false"
      />
      <ShuttleMemberPickerModal
        ref="shuttlePicker"
        :open="shuttleOpen"
        :mode="shuttleMode"
        :conversation-id="shuttleConvId"
        :initial-selected="shuttleInitial"
        @open-invite="openInviteModal"
        @close="shuttleOpen = false"
      />
      <NewCompanionModal :open="newCompanionModalOpen" @close="newCompanionModalOpen = false" />
      <!-- Global DM Incoming Call Toast Banner -->
      <aside
        v-if="incomingRtcCall"
        class="incoming-call-banner"
        data-testid="incoming-call-banner"
        role="alert"
      >
        <div class="incoming-call-info">
          <Phone v-if="incomingRtcCall.mode === 'audio'" :size="15" aria-hidden="true" />
          <Video v-else-if="incomingRtcCall.mode === 'video'" :size="15" aria-hidden="true" />
          <Monitor v-else :size="15" aria-hidden="true" />
          <span class="incoming-call-copy">
            {{
              isZh
                ? `${incomingRtcCall.initiatorName} 邀请你${incomingCallModeLabel(incomingRtcCall.mode)}`
                : `${incomingRtcCall.initiatorName} invited you to a ${incomingCallModeLabel(incomingRtcCall.mode)}`
            }}
          </span>
        </div>
        <div class="incoming-call-actions">
          <button
            type="button"
            class="incoming-call-btn incoming-call-btn--accept"
            data-testid="incoming-call-accept-btn"
            @click="acceptIncomingCall"
          >
            <Phone :size="13" aria-hidden="true" />
            <span>{{ isZh ? '接听' : 'Accept' }}</span>
          </button>
          <button
            type="button"
            class="incoming-call-btn"
            data-testid="incoming-call-decline-btn"
            @click="declineIncomingRtcCall"
          >
            <PhoneOff :size="13" aria-hidden="true" />
            <span>{{ isZh ? '拒绝' : 'Decline' }}</span>
          </button>
        </div>
      </aside>
      <Teleport to="body">
        <div class="shell-corner-dock" data-testid="shell-corner-dock">
          <RtcCallOverlay />
          <P2pTransferTray />
          <UpdateReminderIsland />
        </div>
      </Teleport>
    </div>
  </Transition>
</template>

<style scoped>
.conversation-link-error {
  position: fixed;
  inset: 16px 16px auto auto;
  max-width: calc(100vw - 32px);
  z-index: 90;
  color: var(--text-error);
  background: var(--bg-overlay);
  border: 1px solid var(--border-default);
  border-radius: 8px;
  padding: 12px;
}

.incoming-call-banner {
  position: fixed;
  top: 16px;
  left: 50%;
  transform: translateX(-50%);
  z-index: 80;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 14px;
  max-width: calc(100vw - 32px);
  padding: 10px 14px;
  border-radius: 14px;
  border: 1px solid var(--border-card);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  color: var(--text-primary);
  box-shadow: 0 14px 36px rgba(0, 0, 0, 0.2);
}

.incoming-call-info {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  font-size: 13px;
  font-weight: 600;
  min-width: 0;
}

.incoming-call-info svg,
.incoming-call-btn svg {
  flex-shrink: 0;
}

.incoming-call-copy {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.incoming-call-actions {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.incoming-call-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
  padding: 6px 12px;
  border-radius: 9px;
  border: 1px solid var(--border-card);
  background: var(--surface-button);
  color: var(--text-primary);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}

/* --accent is an HSL triple (shadcn layer), not a colour — the semantic
   success token is what an "accept call" action should read as. */
.incoming-call-btn--accept {
  background: var(--accent-success);
  border-color: var(--accent-success);
  color: #ffffff;
}

.shell-corner-dock {
  position: fixed;
  right: 18px;
  bottom: 18px;
  z-index: 82;
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 10px;
  max-width: calc(100vw - 24px);
  max-height: calc(100dvh - 36px);
  pointer-events: none;
}

.official-portal-return-pill {
  pointer-events: auto;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 7px 12px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--bg-overlay);
  color: var(--text-primary);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
  box-shadow: var(--shadow-panel);
  transition: background-color 140ms ease, border-color 140ms ease;
}

.official-portal-return-pill:hover {
  background: var(--bg-hover);
  border-color: var(--border-default);
}

@media (max-width: 768px) {
  .shell-corner-dock {
    right: 12px;
    bottom: calc(68px + env(safe-area-inset-bottom));
  }
}
</style>
