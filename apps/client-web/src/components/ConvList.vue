<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import ArchivedGroupsDrawer from './ArchivedGroupsDrawer.vue'
import PermCategoriesBar from './PermCategoriesBar.vue'
import { useI18n } from 'vue-i18n'
import {
  Archive,
  ArchiveRestore,
  Bell,
  BellOff,
  Bot,
  CheckCheck,
  ChevronDown,
  ChevronRight,
  ContactRound,
  Cpu,
  Hash,
  Kanban,
  LayoutDashboard,
  LayoutGrid,
  Link2,
  LogOut,
  MessageSquare,
  MoreHorizontal,
  Pencil,
  Pin,
  PinOff,
  Plus,
  Search,
  SquarePen,
  Terminal,
  UserPlus,
  Users,
  X,
} from '@lucide/vue'
import type {
  ConversationDto,
  ConversationKind,
  ConversationVisibility,
} from '@denv/ui-core/generated/contracts.gen'
import {
  UiButton,
  UiInput,
  UiLabel,
  UiResizeHandle,
  UiSelectField,
  UiSeparator,
} from '@denv/tinadec-ui/ui'
import { DenvAvatar } from '@denv/chat-kit'
import {
  SHELL_LEFT_DEFAULT_WIDTH,
  SHELL_LEFT_MAX_WIDTH,
  SHELL_LEFT_MIN_WIDTH,
  useShellLayout,
} from '../composables/useShellLayout'
import {
  avatarKindForConversation,
  conversationUnreadCount,
  conversationVisibilityOptions,
  formatBadgeCount,
  groupConversations,
  type ConvGroupKey,
} from '../lib/chrome'
import { syncedCompanions } from '../lib/officeBridge'
import { isGlobalDmConversationId } from '../lib/realApi'
import { readonly } from '../lib/perm'
import {
  activeThreadsForConversation,
  activeWorkThreadId,
  allWorkThreads,
  archiveConversationWorkThread,
  archivedThreadsForConversation,
  formatExecutorBadge,
  interactionGates,
  loadConversationWorkThreads,
  unarchiveConversationWorkThread,
} from '../lib/workThreads'
import { useWorkspaceStore } from '../stores/workspace'

const emit = defineEmits<{
  (event: 'open-invite'): void
  (event: 'open-create-group'): void
  (event: 'open-new-companion'): void
}>()

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const shell = useShellLayout()

const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
function copy(zh: string, en: string): string {
  return isZh.value ? zh : en
}

const timeFormat = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' })

const activeSpace = computed(
  () => workspace.spaces.find((s) => s.id === workspace.activeSpaceId) ?? null,
)

const headerTitle = computed(() => {
  if (!activeSpace.value) return t('shell.conversations')
  return activeSpace.value.kind === 'home' ? t('shell.home') : activeSpace.value.name
})

const collapsedGroups = reactive<Record<ConvGroupKey, boolean>>({
  pinned: false,
  channels: false,
  groups: false,
  dms: false,
})

function toggleGroup(key: ConvGroupKey): void {
  collapsedGroups[key] = !collapsedGroups[key]
}

function groupLabel(key: ConvGroupKey): string {
  switch (key) {
    case 'pinned':
      return copy('置顶', 'Pinned')
    case 'channels':
      return copy('频道', 'Channels')
    case 'groups':
      return copy('群聊', 'Groups')
    case 'dms':
      return copy('私聊与智能体', 'Direct & Agents')
  }
}

interface ConvRowView {
  conv: ConversationDto
  preview: string
  time: string
  unread: number
  mentions: number
  avatarKind: ReturnType<typeof avatarKindForConversation>
}

interface ConvGroupView {
  key: ConvGroupKey
  label: string
  rows: ConvRowView[]
  unreadTotal: number
}

const groupedRows = computed<ConvGroupView[]>(() =>
  groupConversations(workspace.visibleConversations).map((group) => {
    let unreadTotal = 0
    const rows: ConvRowView[] = group.conversations.map((conv) => {
      const unread = conversationUnreadCount(conv)
      const mentions = Math.max(0, conv.mention_unread ?? 0)
      if (!conv.muted) unreadTotal += unread
      return {
        conv,
        preview: conv.last_preview_text ?? '',
        time: conv.last_message_at ? timeFormat.format(new Date(conv.last_message_at)) : '',
        unread,
        mentions,
        avatarKind: avatarKindForConversation(conv.kind),
      }
    })
    return {
      key: group.key,
      label: groupLabel(group.key),
      rows,
      unreadTotal,
    }
  }),
)

const channelContactsCount = computed(
  () => workspace.directoryMembers.length + syncedCompanions.value.length,
)

const channelBoardLiveCount = computed(() => {
  const running = allWorkThreads.value.filter(
    (t) => !t.archived && (t.status === 'running' || t.status === 'active' || t.status === 'awaiting_gate'),
  ).length
  const gates = interactionGates.value.filter((g) => g.decision === 'pending').length
  return running + gates
})

function selectConv(conv: ConversationDto): void {
  workspace.selectConversation(conv.id)
  shell.setChannelStageMode('chat')
  if (shell.isMobileViewport.value) {
    shell.enterMobileChat()
  }
  if (conv.kind === 'group' || conv.kind === 'announcement') {
    void loadConversationWorkThreads(conv.id)
  }
}

// ---- Collapsible & Archivable Work Threads per Group Conversation ----
const expandedWorkDrawerByConvId = reactive<Record<string, boolean>>({})
const expandedArchivedByConvId = reactive<Record<string, boolean>>({})

function isGroupWithThreads(conv: ConversationDto): boolean {
  return conv.kind === 'group' || conv.kind === 'announcement'
}

function activeThreadsOf(convId: string) {
  return activeThreadsForConversation(convId)
}

function archivedThreadsOf(convId: string) {
  return archivedThreadsForConversation(convId)
}

function isWorkDrawerOpen(convId: string): boolean {
  if (convId in expandedWorkDrawerByConvId) {
    return Boolean(expandedWorkDrawerByConvId[convId])
  }
  return activeThreadsOf(convId).length > 0 && workspace.activeConvId === convId
}

function toggleWorkDrawer(convId: string): void {
  const next = !isWorkDrawerOpen(convId)
  expandedWorkDrawerByConvId[convId] = next
  if (next) {
    void loadConversationWorkThreads(convId)
  }
}

function toggleArchivedSection(convId: string): void {
  expandedArchivedByConvId[convId] = !expandedArchivedByConvId[convId]
}

function openWorkThread(convId: string, threadId: string): void {
  workspace.openWorkThreadInChat(convId, threadId)
  shell.setChannelStageMode('chat')
  if (shell.isMobileViewport.value) {
    shell.enterMobileChat()
  }
}

async function handleArchiveThread(convId: string, threadId: string): Promise<void> {
  await archiveConversationWorkThread(convId, threadId)
}

async function handleUnarchiveThread(convId: string, threadId: string): Promise<void> {
  await unarchiveConversationWorkThread(convId, threadId)
}

function clearFilter(): void {
  workspace.convFilter = ''
}

// ---- Conversation Context / Action Menu ----
const menuConvId = shell.convMenuOpenId
const menuPos = ref<{ left: string; top: string }>({ left: '120px', top: '120px' })
const menuPopoverRef = ref<HTMLElement | null>(null)
const copiedConvId = ref<string | null>(null)
let copiedTimer: ReturnType<typeof setTimeout> | null = null

const menuConv = computed(() => {
  if (!menuConvId.value) return null
  return workspace.conversations.find((c) => c.id === menuConvId.value) ?? null
})

const canLeave = computed(() => {
  const conv = menuConv.value
  if (!conv || (conv.kind !== 'group' && conv.kind !== 'announcement')) return false
  const member = workspace.selfMembership(conv)
  return member && member.role !== 'owner'
})

function positionMenuAt(clientX: number, clientY: number): void {
  if (typeof window === 'undefined') return
  const menuW = 196
  const menuH = 320
  const left = Math.max(8, Math.min(clientX, window.innerWidth - menuW - 8))
  const top = Math.max(8, Math.min(clientY, window.innerHeight - menuH - 8))
  menuPos.value = { left: `${Math.round(left)}px`, top: `${Math.round(top)}px` }
}

function openConvMenuFromContext(event: MouseEvent, conv: ConversationDto): void {
  positionMenuAt(event.clientX, event.clientY)
  menuConvId.value = conv.id
}

function openConvMenuFromButton(event: MouseEvent, conv: ConversationDto): void {
  event.stopPropagation()
  if (menuConvId.value === conv.id) {
    menuConvId.value = null
    return
  }
  const target = event.currentTarget as HTMLElement | null
  if (target) {
    const rect = target.getBoundingClientRect()
    positionMenuAt(rect.right + 4, rect.top)
  } else {
    positionMenuAt(event.clientX, event.clientY)
  }
  menuConvId.value = conv.id
}

function closeConvMenu(): void {
  menuConvId.value = null
}

const menuError = ref('')
const menuBusy = ref(false)
let menuGeneration = 0
watch(menuConvId, (id) => {
  menuGeneration++
  menuError.value = ''
  menuBusy.value = false
  if (id && !isGlobalDmConversationId(id) && !workspace.conversationMembersByConvId[id]) void workspace.loadConversationDetails(id)
}, { flush: 'sync' })
watch(menuConv, (conv) => { if (!conv) closeConvMenu() })

async function runMenuAction(action: () => Promise<boolean>, error: string): Promise<void> {
  if (menuBusy.value) return
  const generation = menuGeneration
  menuBusy.value = true
  menuError.value = ''
  const ok = await action()
  if (generation !== menuGeneration) return
  menuBusy.value = false
  if (ok) closeConvMenu()
  else menuError.value = error
}

function handleTogglePin(conv: ConversationDto): void {
  void runMenuAction(() => workspace.togglePinConversation(conv.id), copy('未能保存置顶设置', 'Could not save pin'))
}

function handleSetNotifPref(conv: ConversationDto, pref: 'all' | 'mentions' | 'muted'): void {
  void runMenuAction(() => workspace.setConversationNotificationPref(conv.id, pref), copy('未能保存通知设置', 'Could not save notifications'))
}

function nextNotifPref(conv: ConversationDto): 'all' | 'mentions' | 'muted' {
  const cur = conv.muted ? 'muted' : (conv.notification_pref ?? 'all')
  if (cur === 'all') return 'mentions'
  if (cur === 'mentions') return 'muted'
  return 'all'
}

function notifMenuLabel(conv: ConversationDto): string {
  const cur = conv.muted ? 'muted' : (conv.notification_pref ?? 'all')
  if (cur === 'all') return copy('通知：全部消息（切至仅@）', 'Notify: All (→ @mentions)')
  if (cur === 'mentions') return copy('通知：仅@提及（切至静音）', 'Notify: @mentions (→ Mute)')
  return copy('通知：已静音（切至全部）', 'Notify: Muted (→ All)')
}

function handleMarkRead(conv: ConversationDto): void {
  workspace.markConversationRead(conv.id)
  closeConvMenu()
}

async function handleCopyLink(conv: ConversationDto): Promise<void> {
  const base = window.location.origin + window.location.pathname
  const link = `${base}#/space/${encodeURIComponent(conv.channel_id)}/conv/${encodeURIComponent(conv.id)}`
  const generation = menuGeneration
  try {
    await navigator.clipboard.writeText(link)
  } catch {
    if (generation === menuGeneration) menuError.value = copy('复制失败，请检查剪贴板权限', 'Copy failed. Check clipboard permissions.')
    return
  }
  if (generation !== menuGeneration) return
  copiedConvId.value = conv.id
  if (copiedTimer) clearTimeout(copiedTimer)
  copiedTimer = setTimeout(() => { copiedConvId.value = null }, 1500)
  closeConvMenu()
}

function handleLeaveConv(conv: ConversationDto): void {
  if (!window.confirm(copy(`退出“${conv.title}”并清除本机未发送的内容？`, `Leave “${conv.title}” and discard local unsent messages?`))) return
  void runMenuAction(() => workspace.leaveConversation(conv.id), copy('退出失败，请重试', 'Could not leave. Try again.'))
}

function handleDissolve(conv: ConversationDto): void {
  if (!window.confirm(copy(`为所有人解散“${conv.title}”？此操作无法撤销。`, `Dissolve “${conv.title}” for everyone? This cannot be undone.`))) return
  void runMenuAction(() => workspace.dissolveConversation(conv.id), copy('解散失败，请重试', 'Could not dissolve the group. Try again.'))
}

// ---- Rename Conversation Dialog ----
const renameDialogOpen = ref(false)
const renameTargetId = ref<string | null>(null)
const renameTitle = ref('')
const renameError = ref('')
const renaming = ref(false)
let dialogGeneration = 0
const renameInputWrapperRef = ref<HTMLElement | null>(null)

function openRenameDialog(conv: ConversationDto): void {
  closeConvMenu()
  renameTargetId.value = conv.id
  renameTitle.value = conv.title
  renameError.value = ''
  renameDialogOpen.value = true
  void nextTick(() => {
    const input = renameInputWrapperRef.value?.querySelector<HTMLInputElement>('input')
    input?.focus()
    input?.select()
  })
}

function closeRenameDialog(): void {
  if (renaming.value) return
  renameDialogOpen.value = false
  renameTargetId.value = null
  renameError.value = ''
}

async function submitRenameConversation(): Promise<void> {
  if (renaming.value) return
  const id = renameTargetId.value
  const trimmed = renameTitle.value.trim()
  if (!id) return
  if (trimmed === '') {
    renameError.value = copy('会话名称不能为空', 'Conversation title cannot be empty')
    return
  }
  const generation = dialogGeneration
  renaming.value = true
  renameError.value = ''
  const saved = await workspace.renameConversation(id, trimmed)
  if (generation !== dialogGeneration || id !== renameTargetId.value) return
  renaming.value = false
  if (saved) closeRenameDialog()
  else renameError.value = copy('未能保存会话名称，请检查权限后重试', 'Could not rename. Check your permissions and retry.')
}

// ---- Create Conversation Dialog ----
const createDialogOpen = ref(false)
const newConvTitle = ref('')
const newConvKind = ref<ConversationKind>('group')
const newConvVisibility = ref<ConversationVisibility>('private')
const createError = ref('')
const creating = ref(false)
const createTitleWrapperRef = ref<HTMLElement | null>(null)

watch(createDialogOpen, (open, prev) => {
  if (open && !prev) shell.activeDialogCount.value += 1
  else if (!open && prev) shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
})

watch(renameDialogOpen, (open, prev) => {
  if (open && !prev) shell.activeDialogCount.value += 1
  else if (!open && prev) shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
})

const convKindOptions = computed(() => [
  { value: 'group', label: copy('群聊', 'Group chat') },
  { value: 'announcement', label: copy('公告频道', 'Announcement channel') },
])

const visibilityOptions = computed(() => conversationVisibilityOptions(copy))

watch([() => workspace.activeChannelId, () => workspace.activeSpaceId, () => workspace.selfUserId], () => {
  dialogGeneration++
  creating.value = false
  renaming.value = false
  closeRenameDialog()
  closeCreateDialog()
  closeConvMenu()
  copiedConvId.value = null
}, { flush: 'sync' })

watch(() => workspace.conversations.some((conv) => conv.id === renameTargetId.value), (exists) => {
  if (renameTargetId.value && !exists) {
    dialogGeneration++
    renaming.value = false
    closeRenameDialog()
  }
})

// ---- "+" create menu ----
const createMenuOpen = ref(false)
const createMenuWrapRef = ref<HTMLElement | null>(null)

function runCreate(action: () => void): void {
  createMenuOpen.value = false
  action()
}

function openCreateDialog(): void {
  closeConvMenu()
  newConvTitle.value = ''
  newConvKind.value = 'group'
  newConvVisibility.value = 'private'
  createError.value = ''
  createDialogOpen.value = true
  void nextTick(() => {
    createTitleWrapperRef.value?.querySelector<HTMLInputElement>('input')?.focus()
  })
}

function closeCreateDialog(): void {
  if (creating.value) return
  createDialogOpen.value = false
  createError.value = ''
}

function onKindChanged(next: string): void {
  if (next === 'group' || next === 'announcement') newConvKind.value = next
}

async function submitCreateConversation(): Promise<void> {
  if (creating.value) return
  const generation = dialogGeneration
  const trimmed = newConvTitle.value.trim()
  if (trimmed === '') {
    createError.value = copy('请输入会话名称', 'Please enter a conversation title')
    return
  }

  creating.value = true
  createError.value = ''
  try {
    await workspace.createRealConversation({
      title: trimmed,
      kind: newConvKind.value,
      visibility: newConvVisibility.value,
    })
    if (generation === dialogGeneration) createDialogOpen.value = false
  } catch (err: unknown) {
    if (generation === dialogGeneration) createError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === dialogGeneration) creating.value = false
  }
}

function onPointerDownOutside(event: PointerEvent): void {
  const target = event.target as HTMLElement | null
  if (!target) return
  if (createMenuOpen.value && !createMenuWrapRef.value?.contains(target)) {
    createMenuOpen.value = false
  }
  if (!menuConvId.value) return
  if (menuPopoverRef.value?.contains(target)) return
  if (target.closest('[data-conv-more-trigger]')) return
  closeConvMenu()
}

function onWindowKeydown(event: KeyboardEvent): void {
  if (event.key !== 'Escape') return
  if (createMenuOpen.value) {
    createMenuOpen.value = false
    return
  }
  if (renameDialogOpen.value) {
    event.preventDefault()
    closeRenameDialog()
    return
  }
  if (createDialogOpen.value) {
    event.preventDefault()
    closeCreateDialog()
  }
}

onMounted(() => {
  window.addEventListener('pointerdown', onPointerDownOutside, true)
  window.addEventListener('keydown', onWindowKeydown)
})

onBeforeUnmount(() => {
  dialogGeneration++
  menuGeneration++
  if (createDialogOpen.value) {
    shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
  }
  if (renameDialogOpen.value) {
    shell.activeDialogCount.value = Math.max(0, shell.activeDialogCount.value - 1)
  }
  if (copiedTimer) clearTimeout(copiedTimer)
  window.removeEventListener('pointerdown', onPointerDownOutside, true)
  window.removeEventListener('keydown', onWindowKeydown)
})
</script>

<template>
  <aside
    class="region region-conv-list shell-island"
    :class="{
      'is-collapsed': shell.leftCollapsed.value,
      'is-resizing': shell.isResizing.value,
    }"
    :data-collapsed="shell.leftCollapsed.value ? 'true' : 'false'"
    :aria-hidden="shell.leftCollapsed.value || undefined"
    data-testid="conv-list"
    :aria-label="t('shell.conversations')"
  >
    <UiResizeHandle
      v-if="!shell.leftCollapsed.value && !shell.isMobileViewport.value"
      edge="right"
      :value="shell.effectiveLeftWidth.value"
      :min="SHELL_LEFT_MIN_WIDTH"
      :max="SHELL_LEFT_MAX_WIDTH"
      :default-value="SHELL_LEFT_DEFAULT_WIDTH"
      :ariaLabel="copy('调整会话列表宽度', 'Resize conversation list')"
      data-testid="conv-list-resize-handle"
      @resize-start="shell.setResizing(true)"
      @resize="shell.setLeftWidth"
      @resize-end="shell.setResizing(false)"
      @reset="shell.resetLeftWidth"
    />
    <div class="conv-list-inner">
      <div class="conv-header">
        <button
          v-if="shell.isMobileViewport.value"
          type="button"
          class="conv-mobile-channel-trigger ui-pressable"
          data-testid="mobile-conv-channel-trigger"
          @click="shell.openMobileChannelSheet"
        >
          <span class="conv-header-title" :title="headerTitle">{{ headerTitle }}</span>
          <ChevronDown :size="15" aria-hidden="true" />
        </button>
        <span v-else class="conv-header-title" :title="headerTitle">{{ headerTitle }}</span>
        <!-- One create entry: new conversation, group, companion and invite
             all live behind this "+" instead of three icon buttons plus a
             nav row that was really an action. -->
        <div ref="createMenuWrapRef" class="conv-create-wrap">
          <button
            type="button"
            class="conv-create-trigger ui-pressable"
            :class="{ 'is-open': createMenuOpen }"
            data-testid="conv-create-menu-trigger"
            :title="copy('新建', 'New')"
            :aria-label="copy('新建', 'New')"
            :aria-expanded="createMenuOpen"
            aria-haspopup="menu"
            @click="createMenuOpen = !createMenuOpen"
          >
            <Plus :size="15" aria-hidden="true" />
          </button>
          <Transition name="conv-menu-pop">
            <div v-if="createMenuOpen" class="conv-create-menu" role="menu" data-testid="conv-create-menu">
              <button
                v-if="workspace.canCreateConversation && !readonly"
                type="button"
                role="menuitem"
                class="conv-menu-item"
                data-testid="create-conv-btn"
                @click="runCreate(openCreateDialog)"
              >
                <SquarePen :size="14" aria-hidden="true" />
                <span>{{ copy('新建会话', 'New conversation') }}</span>
              </button>
              <button
                v-if="workspace.canCreateConversation && !readonly"
                type="button"
                role="menuitem"
                class="conv-menu-item"
                data-testid="create-group-shuttle-btn"
                @click="runCreate(() => emit('open-create-group'))"
              >
                <Users :size="14" aria-hidden="true" />
                <span>{{ copy('建群并拉人', 'New group with people') }}</span>
              </button>
              <button
                type="button"
                role="menuitem"
                class="conv-menu-item"
                data-testid="new-companion-nav-entry"
                @click="runCreate(() => emit('open-new-companion'))"
              >
                <Bot :size="14" aria-hidden="true" />
                <span>{{ copy('新建 AI 伙伴', 'New AI companion') }}</span>
              </button>
              <UiSeparator class="conv-menu-sep" />
              <button
                type="button"
                role="menuitem"
                class="conv-menu-item"
                data-testid="space-invite-btn"
                @click="runCreate(() => emit('open-invite'))"
              >
                <UserPlus :size="14" aria-hidden="true" />
                <span>{{ copy('邀请成员加入频道', 'Invite people to channel') }}</span>
              </button>
            </div>
          </Transition>
        </div>
      </div>

      <div class="conv-search-wrap">
        <Search class="conv-search-icon" aria-hidden="true" />
        <UiInput
          v-model="workspace.convFilter"
          class="conv-search-field"
          data-testid="conv-search"
          :placeholder="t('shell.filterConversations')"
        />
        <button
          v-if="workspace.convFilter"
          type="button"
          class="conv-search-clear"
          :aria-label="copy('清空筛选', 'Clear filter')"
          @click="clearFilter"
        >
          <X :size="12" />
        </button>
      </div>

      <!-- 4-Anchor Primary Sub-Nav (Chat / Projects / Canvas / Automation & Nodes) -->
      <nav
        class="conv-subnav-anchors"
        data-testid="subnav-4-anchors"
        :aria-label="copy('工作台导航', 'Workbench navigation')"
      >
        <button
          type="button"
          class="conv-anchor-btn ui-pressable"
          :class="{ 'is-active': workspace.mainView === 'chat' }"
          data-testid="subnav-anchor-chat"
          :aria-current="workspace.mainView === 'chat' ? 'page' : undefined"
          @click="workspace.openChatView"
        >
          <MessageSquare :size="13" aria-hidden="true" />
          <span>{{ copy('聊天', 'Chat') }}</span>
        </button>
        <button
          type="button"
          class="conv-anchor-btn ui-pressable"
          :class="{ 'is-active': workspace.mainView === 'work' }"
          data-testid="work-center-entry"
          data-anchor="projects"
          :aria-current="workspace.mainView === 'work' ? 'page' : undefined"
          @click="workspace.openWorkCenter"
        >
          <LayoutGrid :size="13" aria-hidden="true" />
          <span>{{ copy('项目', 'Projects') }}</span>
        </button>
        <button
          type="button"
          class="conv-anchor-btn ui-pressable"
          :class="{ 'is-active': workspace.mainView === 'canvas' }"
          data-testid="subnav-anchor-canvas"
          :aria-current="workspace.mainView === 'canvas' ? 'page' : undefined"
          @click="workspace.openCanvasView()"
        >
          <LayoutDashboard :size="13" aria-hidden="true" />
          <span>{{ copy('画布', 'Canvas') }}</span>
        </button>
        <button
          type="button"
          class="conv-anchor-btn ui-pressable"
          :class="{ 'is-active': workspace.mainView === 'automation' }"
          data-testid="subnav-anchor-automation"
          :aria-current="workspace.mainView === 'automation' ? 'page' : undefined"
          @click="workspace.openAutomationView"
        >
          <Cpu :size="13" aria-hidden="true" />
          <span>{{ copy('自动化与节点', 'Automation & Nodes') }}</span>
        </button>
      </nav>

      <div v-if="workspace.activeSpaceId !== 'home'" class="conv-quick-shortcuts">
        <button
          type="button"
          class="conv-nav-entry conv-nav-entry--prominent ui-pressable"
          :class="{ 'is-active': workspace.mainView === 'members' }"
          data-testid="channel-members-entry"
          @click="workspace.openChannelMembers"
        >
          <ContactRound class="ui-icon-sm conv-nav-icon" aria-hidden="true" />
          <span class="conv-nav-label">{{ copy('通讯录与 AI 伙伴', 'Contacts & AI') }}</span>
          <span v-if="channelContactsCount > 0" class="conv-nav-pill">{{ channelContactsCount }}</span>
        </button>
        <button
          type="button"
          class="conv-nav-entry conv-nav-entry--prominent ui-pressable"
          :class="{ 'is-active': workspace.mainView === 'board' }"
          data-testid="channel-board-entry"
          @click="workspace.openChannelBoard"
        >
          <Kanban class="ui-icon-sm conv-nav-icon" aria-hidden="true" />
          <span class="conv-nav-label">{{ copy('频道 Agent 看板', 'Channel Board') }}</span>
          <span v-if="channelBoardLiveCount > 0" class="conv-nav-pill conv-nav-pill--live">
            {{ channelBoardLiveCount }}
          </span>
        </button>
      </div>

      <div class="conv-groups-scroll">
        <section
          v-for="group in groupedRows"
          :key="group.key"
          class="conv-group"
          :data-testid="`conv-group-${group.key}`"
        >
          <button
            type="button"
            class="conv-group-header"
            :aria-expanded="!collapsedGroups[group.key]"
            :data-testid="`conv-group-toggle-${group.key}`"
            @click="toggleGroup(group.key)"
          >
            <ChevronRight
              class="conv-group-chevron"
              :class="{ 'is-expanded': !collapsedGroups[group.key] }"
              aria-hidden="true"
            />
            <Pin v-if="group.key === 'pinned'" class="conv-group-kind-icon" aria-hidden="true" />
            <span class="conv-group-label">{{ group.label }}</span>
            <span
              v-if="collapsedGroups[group.key] && group.unreadTotal > 0"
              class="conv-group-unread-pill"
            >
              {{ formatBadgeCount(group.unreadTotal) }}
            </span>
          </button>

          <div
            class="conv-group-collapse"
            :class="{ 'is-collapsed': collapsedGroups[group.key] }"
          >
            <div class="conv-group-items">
              <div
                v-for="row in group.rows"
                :key="row.conv.id"
                class="conv-item-wrap"
                :class="{
                  'is-menu-open': menuConvId === row.conv.id,
                  'is-mention': row.mentions > 0,
                }"
                @contextmenu.prevent="openConvMenuFromContext($event, row.conv)"
              >
                <button
                  type="button"
                  class="conv-item"
                  :class="{
                    'is-unread': row.unread > 0 || row.mentions > 0,
                    'is-muted': row.conv.muted,
                    'is-pinned': row.conv.pinned,
                    'is-mention': row.mentions > 0,
                  }"
                  :data-testid="`conv-item-${row.conv.id}`"
                  :aria-current="workspace.activeConvId === row.conv.id && workspace.mainView === 'chat'"
                  @click="selectConv(row.conv)"
                >
                  <div class="conv-avatar-wrap">
                    <DenvAvatar
                      :id="row.conv.id"
                      :name="row.conv.title"
                      :avatar="row.conv.avatar_url"
                      :kind="row.avatarKind"
                      :rounded="row.conv.kind === 'member_dm' ? 'circle' : 'rounded'"
                      :size="36"
                    />
                    <span
                      v-if="row.conv.kind === 'agent_dm'"
                      class="conv-avatar-tag"
                      :title="copy('智能体', 'Agent')"
                      aria-hidden="true"
                    >
                      <Bot :size="10" />
                    </span>
                  </div>

                  <div class="conv-item-body">
                    <div class="conv-item-top">
                      <span class="conv-item-name">
                        <Hash
                          v-if="row.conv.kind === 'announcement'"
                          class="conv-inline-hash"
                          aria-hidden="true"
                        />
                        <span class="conv-item-title-text">{{ row.conv.title }}</span>
                        <Pin
                          v-if="row.conv.pinned"
                          class="conv-pinned-icon"
                          :data-testid="`conv-pinned-icon-${row.conv.id}`"
                          :aria-label="copy('已置顶', 'Pinned')"
                        />
                        <BellOff
                          v-if="row.conv.muted"
                          class="conv-muted-icon"
                          :data-testid="`conv-muted-icon-${row.conv.id}`"
                          :aria-label="copy('已静音', 'Muted')"
                        />
                        <Bell
                          v-else-if="row.conv.notification_pref === 'mentions'"
                          class="conv-muted-icon"
                          :data-testid="`conv-mentions-icon-${row.conv.id}`"
                          :title="copy('仅@提及提醒', '@mentions only')"
                          :aria-label="copy('仅@提及提醒', '@mentions only')"
                        />
                      </span>
                      <span v-if="row.time" class="conv-item-time">{{ row.time }}</span>
                    </div>

                    <div class="conv-item-bottom">
                      <span class="conv-item-preview">
                        <span v-if="copiedConvId === row.conv.id" class="conv-copied-hint">
                          {{ copy('已复制链接', 'Link copied') }}
                        </span>
                        <template v-else>
                          {{ row.preview || (row.conv.last_seq ? copy('查看历史消息', 'View history') : copy('暂无消息', 'No messages yet')) }}
                        </template>
                      </span>
                      <span
                        v-if="row.mentions > 0"
                        class="conv-badge conv-badge--mention"
                        data-testid="conv-mention-badge"
                      >
                        @{{ formatBadgeCount(row.mentions) }}
                      </span>
                      <span
                        v-else-if="row.unread > 0 && row.conv.muted"
                        class="conv-unread-dot"
                        data-testid="conv-unread-dot"
                        aria-hidden="true"
                      />
                      <span
                        v-else-if="row.unread > 0"
                        class="conv-badge conv-badge--unread"
                        data-testid="conv-unread-badge"
                      >
                        {{ formatBadgeCount(row.unread) }}
                      </span>
                    </div>
                  </div>
                </button>

                <button
                  type="button"
                  class="conv-more-btn"
                  data-conv-more-trigger="true"
                  :data-testid="`conv-more-${row.conv.id}`"
                  :title="copy('更多操作', 'More actions')"
                  :aria-label="copy('更多操作', 'More actions')"
                  :aria-expanded="menuConvId === row.conv.id"
                  aria-haspopup="menu"
                  @click="openConvMenuFromButton($event, row.conv)"
                >
                  <MoreHorizontal :size="14" aria-hidden="true" />
                </button>

                <!-- Collapsible & Archivable Work Threads Drawer under Group Conversation -->
                <div
                  v-if="isGroupWithThreads(row.conv) && (activeThreadsOf(row.conv.id).length > 0 || archivedThreadsOf(row.conv.id).length > 0)"
                  class="conv-wt-drawer"
                  :data-testid="`conv-work-threads-${row.conv.id}`"
                >
                  <button
                    type="button"
                    class="conv-wt-toggle"
                    :data-testid="`conv-work-threads-toggle-${row.conv.id}`"
                    :aria-expanded="isWorkDrawerOpen(row.conv.id)"
                    @click.stop="toggleWorkDrawer(row.conv.id)"
                  >
                    <ChevronRight
                      :size="11"
                      class="conv-wt-chevron"
                      :class="{ 'is-expanded': isWorkDrawerOpen(row.conv.id) }"
                      aria-hidden="true"
                    />
                    <span>
                      {{
                        isZh
                          ? `${activeThreadsOf(row.conv.id).length} 个活跃工作会话`
                          : `${activeThreadsOf(row.conv.id).length} active work threads`
                      }}
                    </span>
                  </button>

                  <div v-if="isWorkDrawerOpen(row.conv.id)" class="conv-wt-list">
                    <div
                      v-for="wt in activeThreadsOf(row.conv.id)"
                      :key="wt.thread_id"
                      class="conv-wt-row"
                      :class="{ 'is-active': activeWorkThreadId === wt.thread_id }"
                      :data-testid="`work-thread-item-${wt.thread_id}`"
                    >
                      <button
                        type="button"
                        class="conv-wt-main"
                        @click.stop="openWorkThread(row.conv.id, wt.thread_id)"
                      >
                        <span class="conv-wt-dot" :data-status="wt.status" />
                        <span class="conv-wt-badge">
                          <Terminal v-if="wt.executor_kind === 'external_cli'" :size="10" aria-hidden="true" />
                          <span>{{ formatExecutorBadge(wt) }}</span>
                        </span>
                        <span class="conv-wt-title">{{ wt.title }}</span>
                      </button>
                      <button
                        type="button"
                        class="conv-wt-action"
                        :data-testid="`work-thread-archive-${wt.thread_id}`"
                        :title="copy('归档工作会话', 'Archive work thread')"
                        :aria-label="copy('归档工作会话', 'Archive work thread')"
                        @click.stop="handleArchiveThread(row.conv.id, wt.thread_id)"
                      >
                        <Archive :size="11" aria-hidden="true" />
                      </button>
                    </div>

                    <!-- Expandable Archived Work Threads Section -->
                    <div
                      v-if="archivedThreadsOf(row.conv.id).length > 0"
                      class="conv-wt-archived-wrap"
                    >
                      <button
                        type="button"
                        class="conv-wt-archived-toggle"
                        :data-testid="`conv-work-threads-archived-toggle-${row.conv.id}`"
                        :aria-expanded="Boolean(expandedArchivedByConvId[row.conv.id])"
                        @click.stop="toggleArchivedSection(row.conv.id)"
                      >
                        <ChevronRight
                          :size="10"
                          class="conv-wt-chevron"
                          :class="{ 'is-expanded': Boolean(expandedArchivedByConvId[row.conv.id]) }"
                          aria-hidden="true"
                        />
                        <span>
                          {{
                            isZh
                              ? `已归档子会话 (${archivedThreadsOf(row.conv.id).length})`
                              : `Archived (${archivedThreadsOf(row.conv.id).length})`
                          }}
                        </span>
                      </button>

                      <div
                        v-if="expandedArchivedByConvId[row.conv.id]"
                        class="conv-wt-archived-list"
                        :data-testid="`conv-work-threads-archived-list-${row.conv.id}`"
                      >
                        <div
                          v-for="wt in archivedThreadsOf(row.conv.id)"
                          :key="wt.thread_id"
                          class="conv-wt-row is-archived"
                          :data-testid="`work-thread-archived-item-${wt.thread_id}`"
                        >
                          <button
                            type="button"
                            class="conv-wt-main"
                            @click.stop="openWorkThread(row.conv.id, wt.thread_id)"
                          >
                            <span class="conv-wt-badge">{{ formatExecutorBadge(wt) }}</span>
                            <span class="conv-wt-title">{{ wt.title }}</span>
                          </button>
                          <button
                            type="button"
                            class="conv-wt-action"
                            :data-testid="`work-thread-unarchive-${wt.thread_id}`"
                            :title="copy('取消归档', 'Unarchive')"
                            :aria-label="copy('取消归档', 'Unarchive')"
                            @click.stop="handleUnarchiveThread(row.conv.id, wt.thread_id)"
                          >
                            <ArchiveRestore :size="11" aria-hidden="true" />
                          </button>
                        </div>
                      </div>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </section>

        <PermCategoriesBar v-if="workspace.activeSpaceId !== 'home'" />
        <ArchivedGroupsDrawer v-if="workspace.activeSpaceId !== 'home'" />

        <div v-if="groupedRows.length === 0" class="conv-empty" data-testid="conv-empty">
          <p class="conv-empty-text">
            {{
              workspace.convFilter.trim()
                ? copy('没有匹配的会话', 'No matching conversations')
                : copy('当前空间还没有会话', 'No conversations in this space yet')
            }}
          </p>
          <UiButton
            v-if="!workspace.convFilter.trim()"
            variant="secondary"
            size="xs"
            @click="openCreateDialog"
          >
            <Plus :size="13" />
            {{ copy('新建会话', 'New conversation') }}
          </UiButton>
        </div>
      </div>
    </div>

    <!-- Conversation Item Context / Actions Menu (Teleported) -->
    <Teleport to="body">
      <Transition name="conv-menu-pop">
        <div
          v-if="menuConv"
          ref="menuPopoverRef"
          class="conv-context-menu"
          role="menu"
          data-testid="conv-context-menu"
          :inert="menuBusy"
          :aria-busy="menuBusy"
          :style="menuPos"
        >
          <button
            v-if="!isGlobalDmConversationId(menuConv.id)"
            type="button"
            role="menuitem"
            class="conv-menu-item"
            data-testid="conv-menu-pin"
            @click="handleTogglePin(menuConv)"
          >
            <PinOff v-if="menuConv.pinned" :size="13" aria-hidden="true" />
            <Pin v-else :size="13" aria-hidden="true" />
            <span>{{ menuConv.pinned ? copy('取消置顶', 'Unpin') : copy('置顶会话', 'Pin') }}</span>
          </button>

          <button
            v-if="!isGlobalDmConversationId(menuConv.id)"
            type="button"
            role="menuitem"
            class="conv-menu-item"
            data-testid="conv-menu-mute"
            @click="handleSetNotifPref(menuConv, nextNotifPref(menuConv))"
          >
            <BellOff v-if="menuConv.muted" :size="13" aria-hidden="true" />
            <Bell v-else :size="13" aria-hidden="true" />
            <span>{{ notifMenuLabel(menuConv) }}</span>
          </button>

          <button
            type="button"
            role="menuitem"
            class="conv-menu-item"
            data-testid="conv-menu-read"
            @click="handleMarkRead(menuConv)"
          >
            <CheckCheck :size="13" aria-hidden="true" />
            <span>{{ copy('标为已读', 'Mark as read') }}</span>
          </button>

          <button
            v-if="!isGlobalDmConversationId(menuConv.id)"
            type="button"
            role="menuitem"
            class="conv-menu-item"
            data-testid="conv-menu-copy-link"
            @click="handleCopyLink(menuConv)"
          >
            <Link2 :size="13" aria-hidden="true" />
            <span>{{ copy('复制链接', 'Copy link') }}</span>
          </button>

          <button
            v-if="workspace.canManageGroup(menuConv) && !readonly"
            type="button"
            role="menuitem"
            class="conv-menu-item"
            data-testid="conv-menu-rename"
            @click="openRenameDialog(menuConv)"
          >
            <Pencil :size="13" aria-hidden="true" />
            <span>{{ copy('重命名', 'Rename') }}</span>
          </button>

          <UiSeparator v-if="!readonly && (canLeave || workspace.canManageGroup(menuConv))" class="conv-menu-sep" />

          <button
            v-if="canLeave && !readonly"
            type="button"
            role="menuitem"
            class="conv-menu-item conv-menu-item--danger"
            data-testid="conv-menu-leave"
            @click="handleLeaveConv(menuConv)"
          >
            <LogOut :size="13" aria-hidden="true" />
            <span>{{ copy('离开会话', 'Leave conversation') }}</span>
          </button>
          <button
            v-if="workspace.canManageGroup(menuConv) && !readonly"
            type="button"
            role="menuitem"
            class="conv-menu-item conv-menu-item--danger"
            data-testid="conv-menu-dissolve"
            @click="handleDissolve(menuConv)"
          >
            <X :size="13" aria-hidden="true" />
            <span>{{ copy('解散会话', 'Dissolve conversation') }}</span>
          </button>
          <p v-if="menuError" class="chrome-form-error" role="alert">{{ menuError }}</p>
        </div>
      </Transition>
    </Teleport>

    <!-- Rename Conversation Modal -->
    <Teleport to="body">
      <Transition name="conv-pop">
        <div
          v-if="renameDialogOpen"
          class="chrome-modal-backdrop"
          data-testid="rename-conv-backdrop"
          @click.self="closeRenameDialog"
        >
          <div
            class="chrome-modal-card"
            role="dialog"
            aria-modal="true"
            aria-labelledby="rename-conv-dialog-title"
            data-testid="rename-conv-dialog"
          >
            <div class="chrome-modal-header">
              <div>
                <h2 id="rename-conv-dialog-title" class="chrome-modal-title">
                  {{ copy('重命名会话', 'Rename conversation') }}
                </h2>
                <p class="chrome-modal-subtitle">
                  {{ copy('输入新的会话显示名称。', 'Enter a new display title for this conversation.') }}
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                class="chrome-modal-close"
                :aria-label="t('common.close')"
                @click="closeRenameDialog"
              >
                <X :size="15" />
              </UiButton>
            </div>

            <form class="chrome-modal-form" :inert="renaming" @submit.prevent="submitRenameConversation">
              <div ref="renameInputWrapperRef" class="chrome-form-field">
                <UiLabel for="rename-conv-title">
                  {{ copy('会话名称', 'Conversation title') }}
                </UiLabel>
                <UiInput
                  id="rename-conv-title"
                  v-model="renameTitle"
                  data-testid="rename-conv-input"
                  :placeholder="copy('请输入新名称…', 'Enter new title…')"
                />
                <p v-if="renameError" class="chrome-form-error" role="alert">
                  {{ renameError }}
                </p>
              </div>

              <div class="chrome-modal-actions">
                <UiButton type="button" variant="ghost" @click="closeRenameDialog">
                  {{ copy('取消', 'Cancel') }}
                </UiButton>
                <UiButton
                  type="submit"
                  variant="default"
                  data-testid="rename-conv-submit"
                  :disabled="renameTitle.trim() === ''"
                >
                  {{ copy('保存', 'Save') }}
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Create Conversation Modal Dialog -->
    <Teleport to="body">
      <Transition name="conv-pop">
        <div
          v-if="createDialogOpen"
          class="chrome-modal-backdrop"
          data-testid="create-conv-backdrop"
          @click.self="closeCreateDialog"
        >
          <div
            class="chrome-modal-card"
            role="dialog"
            aria-modal="true"
            aria-labelledby="create-conv-dialog-title"
            data-testid="create-conv-dialog"
          >
            <div class="chrome-modal-header">
              <div>
                <h2 id="create-conv-dialog-title" class="chrome-modal-title">
                  {{ copy('新建会话', 'New conversation') }}
                </h2>
                <p class="chrome-modal-subtitle">
                  {{
                    copy(
                      '创建群聊、公告频道或与成员 / 智能体的私聊会话。',
                      'Start a group chat, announcement channel, or direct conversation.',
                    )
                  }}
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                class="chrome-modal-close"
                :aria-label="t('common.close')"
                @click="closeCreateDialog"
              >
                <X :size="15" />
              </UiButton>
            </div>

            <form class="chrome-modal-form" :inert="creating" @submit.prevent="submitCreateConversation">
              <div ref="createTitleWrapperRef" class="chrome-form-field">
                <UiLabel for="create-conv-title">
                  {{ copy('会话名称', 'Conversation title') }}
                </UiLabel>
                <UiInput
                  id="create-conv-title"
                  v-model="newConvTitle"
                  data-testid="create-conv-title-input"
                  :placeholder="copy('例如：前端同步、发布公告、代码助手…', 'e.g. Frontend Sync, Releases…')"
                />
                <p v-if="createError" class="chrome-form-error" role="alert">
                  {{ createError }}
                </p>
              </div>

              <div class="chrome-form-field">
                <UiLabel>{{ copy('会话类型', 'Conversation type') }}</UiLabel>
                <UiSelectField
                  :model-value="newConvKind"
                  data-testid="create-conv-kind-select"
                  :aria-label="copy('会话类型', 'Conversation type')"
                  :options="convKindOptions"
                  @update:model-value="onKindChanged"
                />
              </div>

              <div class="chrome-form-field">
                <UiLabel>{{ copy('可见范围', 'Visibility') }}</UiLabel>
                <UiSelectField
                  v-model="newConvVisibility"
                  data-testid="create-conv-visibility-select"
                  :aria-label="copy('可见范围', 'Visibility')"
                  :options="visibilityOptions"
                />
              </div>

              <div class="chrome-modal-actions">
                <UiButton type="button" variant="ghost" @click="closeCreateDialog">
                  {{ copy('取消', 'Cancel') }}
                </UiButton>
                <UiButton
                  type="submit"
                  variant="default"
                  data-testid="create-conv-submit"
                  :disabled="creating || newConvTitle.trim() === ''"
                >
                  {{ copy('创建会话', 'Create') }}
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>
  </aside>
</template>

<style scoped>
.conv-list-inner {
  display: flex;
  flex-direction: column;
  gap: 2px;
  width: 100%;
  height: 100%;
  min-width: 0;
  min-height: 0;
  flex: 1 1 auto;
  overflow: hidden;
}

.region-conv-list.is-collapsed .conv-list-inner {
  min-width: 180px;
}

.conv-header {
  position: relative;
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 2px 2px 8px 4px;
}

.conv-header-title {
  min-width: 0;
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.conv-create-wrap {
  position: relative;
  flex: none;
}

.conv-create-trigger {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  padding: 0;
  border: 1px solid var(--border-card);
  border-radius: 7px;
  background: transparent;
  color: var(--text-primary);
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) ease;
}

.conv-create-trigger:hover,
.conv-create-trigger.is-open {
  background: var(--surface-hover);
}

.conv-create-trigger:focus-visible {
  outline: none;
  box-shadow: var(--shadow-focus);
}

.conv-create-menu {
  position: absolute;
  top: calc(100% + 6px);
  right: 0;
  z-index: 40;
  display: flex;
  flex-direction: column;
  gap: 2px;
  width: max-content;
  min-width: 180px;
  padding: 5px;
  border-radius: 10px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 97%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  transform-origin: top right;
}

.conv-create-menu .conv-menu-item {
  padding: 7px 9px;
  font-size: 13px;
}

.conv-create-menu .conv-menu-item svg {
  color: var(--text-secondary);
}

.conv-search-wrap {
  position: relative;
  flex: none;
  display: flex;
  align-items: center;
  margin-bottom: 6px;
}

.conv-search-icon {
  position: absolute;
  left: 9px;
  width: 14px;
  height: 14px;
  color: var(--text-muted);
  pointer-events: none;
}

.conv-search-field {
  height: 30px;
  padding-left: 29px;
  padding-right: 26px;
  font-size: 12.5px;
  border-radius: 8px;
}

.conv-search-clear {
  position: absolute;
  right: 6px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.conv-search-clear:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.conv-nav-entry {
  flex: none;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  width: 100%;
  height: 32px;
  padding: 0 9px;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12.5px;
  font-weight: 500;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    border-color var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.conv-nav-entry svg {
  flex-shrink: 0;
}

.conv-nav-entry:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.conv-nav-entry.is-active {
  background: var(--surface-selected);
  border-color: var(--border-card);
  color: var(--text-primary);
}

.conv-nav-icon {
  color: var(--text-muted);
}

.conv-nav-entry.is-active .conv-nav-icon {
  color: var(--text-primary);
}

.conv-nav-label {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.conv-groups-scroll {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 8px;
  overflow-y: auto;
  padding-right: 2px;
}

.conv-group {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.conv-group-header {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  width: 100%;
  padding: 3px 4px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-muted);
  font: inherit;
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.02em;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition: color var(--duration-tap, 120ms) ease, background-color var(--duration-tap, 120ms) ease;
}

.conv-group-header svg {
  flex-shrink: 0;
}

.conv-group-header:hover {
  background: var(--surface-hover);
  color: var(--text-secondary);
}

.conv-group-chevron {
  width: 12px;
  height: 12px;
  flex: none;
  transition: transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.conv-group-chevron.is-expanded {
  transform: rotate(90deg);
}

.conv-group-kind-icon {
  width: 11px;
  height: 11px;
  flex: none;
  opacity: 0.8;
}

.conv-group-label {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.conv-group-unread-pill {
  padding: 0 5px;
  min-width: 16px;
  height: 16px;
  border-radius: 999px;
  background: var(--accent-primary);
  color: var(--text-on-primary);
  font-size: 10px;
  line-height: 16px;
  text-align: center;
}

/* Smooth CSS grid-template-rows collapse animation */
.conv-group-collapse {
  display: grid;
  grid-template-rows: 1fr;
  opacity: 1;
  transition:
    grid-template-rows var(--duration-panel, 240ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    opacity var(--duration-pop, 180ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1));
}

.conv-group-collapse.is-collapsed {
  grid-template-rows: 0fr;
  opacity: 0;
  pointer-events: none;
}

.conv-group-items {
  min-height: 0;
  overflow: hidden;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.conv-item-wrap {
  position: relative;
  display: flex;
  align-items: center;
}

.conv-item-wrap.is-mention .conv-item {
  border-color: color-mix(in srgb, var(--accent-danger) 28%, transparent);
}

.conv-more-btn {
  position: absolute;
  right: 6px;
  top: 50%;
  transform: translateY(-50%);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 1px solid var(--border-card);
  border-radius: 6px;
  background: var(--surface-raised);
  color: var(--text-secondary);
  cursor: pointer;
  opacity: 0;
  pointer-events: none;
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-snappy, cubic-bezier(0.2, 0, 0, 1)),
    background-color var(--duration-tap, 120ms) ease,
    color var(--duration-tap, 120ms) ease;
}

.conv-item-wrap:hover .conv-more-btn,
.conv-item-wrap:has(:focus-visible) .conv-more-btn,
.conv-item-wrap.is-menu-open .conv-more-btn {
  opacity: 1;
  pointer-events: auto;
}

/* The ⋯ button takes the timestamp's slot on hover rather than sitting on
   top of it. Keyboard focus only (:focus-visible) — a mouse click leaves
   focus on the row, and the active row must keep showing its time. */
.conv-item-wrap:hover :deep(.conv-item-time),
.conv-item-wrap:has(:focus-visible) :deep(.conv-item-time),
.conv-item-wrap.is-menu-open :deep(.conv-item-time) {
  visibility: hidden;
}

.conv-more-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.conv-avatar-wrap {
  position: relative;
  flex: none;
  display: inline-flex;
}

.conv-avatar-tag {
  position: absolute;
  right: -2px;
  bottom: -2px;
  display: inline-grid;
  place-items: center;
  width: 15px;
  height: 15px;
  border-radius: 999px;
  background: var(--surface-section);
  border: 1px solid var(--border-default);
  color: var(--text-secondary);
}

.conv-item-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}

.conv-item-name {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 3px;
  min-width: 0;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-primary);
  white-space: nowrap;
}

.conv-item.is-unread .conv-item-name {
  font-weight: 600;
}

.conv-item.is-muted .conv-item-name {
  color: var(--text-secondary);
}

.conv-item-title-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.conv-inline-hash {
  width: 12px;
  height: 12px;
  flex: none;
  color: var(--text-muted);
}

.conv-pinned-icon {
  width: 11px;
  height: 11px;
  flex: none;
  color: var(--accent-primary);
  opacity: 0.78;
}

.conv-muted-icon {
  width: 11px;
  height: 11px;
  flex: none;
  color: var(--text-muted);
  opacity: 0.7;
}

.conv-item-bottom {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}

.conv-item-preview {
  flex: 1 1 auto;
  min-width: 0;
}

.conv-copied-hint {
  color: var(--accent-success);
  font-weight: 500;
}

.conv-item.is-unread .conv-item-preview {
  color: var(--text-secondary);
}

.conv-badge {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 999px;
  font-size: 10.5px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  line-height: 1;
}

.conv-badge--unread {
  background: var(--bg-primary-button, var(--accent-primary));
  color: var(--text-on-primary, #ffffff);
}

.conv-badge--mention {
  background: var(--accent-danger);
  color: #ffffff;
}

.conv-unread-dot {
  flex: none;
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: var(--text-muted);
}

.conv-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 20px 10px;
  text-align: center;
}

.conv-empty-text {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}

/* ---- Context / Action Menu Popover ---- */
.conv-context-menu {
  position: fixed;
  z-index: 85;
  width: 188px;
  max-height: calc(100dvh - 16px);
  overflow-y: auto;
  padding: 5px;
  border-radius: 10px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.conv-menu-item {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 6px 9px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-size: 12.5px;
  text-align: left;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color var(--duration-tap, 120ms) ease, color var(--duration-tap, 120ms) ease;
}

.conv-menu-item svg {
  flex-shrink: 0;
}

.conv-menu-item:hover {
  background: var(--surface-hover);
}

.conv-menu-item--danger {
  color: var(--text-error);
}

.conv-menu-item--danger:hover {
  background: color-mix(in srgb, var(--accent-danger) 10%, transparent);
}

.conv-menu-sep {
  margin: 3px 0;
  opacity: 0.7;
}

/* ---- Create & Rename Conversation Modals ---- */
.chrome-modal-backdrop {
  position: fixed;
  inset: 0;
  z-index: 80;
  display: grid;
  place-items: center;
  padding: 16px;
  background: color-mix(in srgb, #000000 36%, transparent);
  backdrop-filter: blur(4px);
}

.chrome-modal-card {
  width: min(420px, 100%);
  padding: 18px 20px;
  border-radius: 14px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
}

.chrome-modal-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 14px;
}

.chrome-modal-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--text-primary);
}

.chrome-modal-subtitle {
  margin: 3px 0 0;
  font-size: 12px;
  color: var(--text-muted);
}

.chrome-modal-close {
  width: 28px;
  height: 28px;
  flex: none;
}

.chrome-modal-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.chrome-form-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.chrome-form-error {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-error);
}

.chrome-modal-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 4px;
}

.conv-pop-enter-active {
  transition:
    opacity var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1)),
    transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.conv-pop-leave-active {
  transition:
    opacity var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1)),
    transform var(--duration-tap, 120ms) var(--ease-exit, cubic-bezier(0.4, 0, 1, 1));
}

.conv-pop-enter-from,
.conv-pop-leave-to {
  opacity: 0;
  transform: translateY(4px) scale(0.97);
}

@media (prefers-reduced-motion: reduce) {
  .conv-group-collapse,
  .conv-group-chevron {
    transition: none !important;
  }
}

:root[data-reduced-motion='true'] .conv-group-collapse,
:root[data-reduced-motion='true'] .conv-group-chevron {
  transition: none !important;
}

.conv-subnav-anchors {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 4px;
  padding: 4px;
  border-radius: 10px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  margin: 0 2px 4px;
}

.conv-anchor-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 28px;
  padding: 0 6px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.conv-anchor-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.conv-anchor-btn.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.08);
}

.conv-wt-drawer {
  margin: 2px 6px 4px 20px;
  padding-left: 8px;
  border-left: 1.5px solid var(--border-card);
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.conv-wt-toggle,
.conv-wt-archived-toggle {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 4px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--text-muted);
  font-size: 11px;
  cursor: pointer;
  text-align: left;
}

.conv-wt-toggle:hover,
.conv-wt-archived-toggle:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}

.conv-wt-chevron {
  transition: transform 140ms ease;
  flex-shrink: 0;
}

.conv-wt-chevron.is-expanded {
  transform: rotate(90deg);
}

.conv-wt-list,
.conv-wt-archived-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.conv-wt-row {
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 3px 5px;
  border-radius: 6px;
}

.conv-wt-row:hover,
.conv-wt-row.is-active {
  background: var(--surface-hover);
}

.conv-wt-row.is-archived {
  opacity: 0.72;
}

.conv-wt-main {
  flex: 1 1 auto;
  min-width: 0;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  border: 0;
  background: transparent;
  color: var(--text-primary);
  font-size: 11.5px;
  cursor: pointer;
  text-align: left;
  padding: 0;
}

.conv-wt-dot {
  width: 6px;
  height: 6px;
  border-radius: 999px;
  flex-shrink: 0;
  background: var(--text-muted);
}

.conv-wt-dot[data-status='running'] {
  background: var(--accent-success);
}

.conv-wt-dot[data-status='awaiting_gate'] {
  background: var(--accent-warning, #d97706);
}

.conv-wt-dot[data-status='failed'] {
  background: var(--accent-danger);
}

.conv-wt-badge {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 0 5px;
  height: 16px;
  border-radius: 4px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
  font-size: 10px;
  font-weight: 600;
  color: var(--text-secondary);
  flex-shrink: 0;
}

.conv-wt-title {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.conv-wt-action {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
  flex-shrink: 0;
}

.conv-wt-action:hover {
  background: var(--surface-raised);
  color: var(--text-primary);
}

.conv-mobile-channel-trigger {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  border: 0;
  padding: 4px 6px;
  border-radius: 8px;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  cursor: pointer;
}

.conv-mobile-channel-trigger:hover {
  background: var(--surface-hover);
}

.conv-quick-shortcuts {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin-bottom: 4px;
}

.conv-nav-entry--prominent {
  border: 1px solid var(--border-card);
  background: var(--bg-primary);
}

.conv-nav-pill {
  margin-left: auto;
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--surface-section);
  color: var(--text-secondary);
  font-size: 10.5px;
  font-weight: 600;
}

.conv-nav-pill--live {
  background: var(--accent-primary);
  color: var(--bg-primary);
}

@media (max-width: 768px) {
  .conv-subnav-anchors,
  .conv-quick-shortcuts {
    display: none;
  }
}
</style>
