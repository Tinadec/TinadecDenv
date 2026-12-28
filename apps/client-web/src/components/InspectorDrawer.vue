<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  ArrowUpRight,
  Bot,
  Check,
  ChevronRight,
  Hash,
  Info,
  ListTodo,
  MessageSquare,
  PanelRight,
  RotateCcw,
  Shield,
  SlidersHorizontal,
  Trash2,
  UserPlus,
} from '@lucide/vue'
import { UiBadge, UiButton, UiInput, UiResizeHandle, UiSelectField, UiTabs } from '@denv/tinadec-ui/ui'
import {
  SHELL_RIGHT_DEFAULT_WIDTH,
  SHELL_RIGHT_MAX_WIDTH,
  SHELL_RIGHT_MIN_WIDTH,
  useShellLayout,
} from '../composables/useShellLayout'
import { openBusinessCard } from '../lib/businessCard'
import { formatWorkPriorityLabel, formatWorkStatusLabel } from '../lib/labels'
import { syncedCompanions } from '../lib/officeBridge'
import { readonly } from '../lib/perm'
import { usePrefs } from '../lib/prefs'
import { downloadAuthenticatedAttachment, isGlobalDmConversationId, resolveAuthenticatedAttachmentUrl, type CompanionPolicy, type ConversationDetailDto } from '../lib/realApi'
import {
  activeRtcCall,
  joinRtcCall,
  openMeetingNoteById,
} from '../lib/rtcClient'
import { useUserProfile } from '../lib/userProfile'
import { loadWorkViews, workItems } from '../lib/work'
import { useWorkspaceStore } from '../stores/workspace'
import AgentPermPanel from './AgentPermPanel.vue'
import AvatarUrlEditor from './settings/AvatarUrlEditor.vue'
import GroupP1Controls from './GroupP1Controls.vue'
import SemanticCard from './SemanticCard.vue'
import AgentDispatchStatus from './AgentDispatchStatus.vue'
import WorkItemDetailPanel from './WorkItemDetailPanel.vue'
import {
  DenvAvatar,
  DenvTopicPanel,
  stripMarkdownPreview,
  type ChatTopicSummary,
  type DenvCallCardPayload,
  type DenvTopicReplySubmitPayload,
} from '@denv/chat-kit'

const emit = defineEmits<{
  (event: 'open-add-members'): void
  (event: 'open-new-companion'): void
}>()

const { t, locale } = useI18n()
const workspace = useWorkspaceStore()
const channelReadonly = computed(() => readonly.value && !isGlobalDmConversationId(workspace.activeConvId))
const shell = useShellLayout()
const { prefs } = usePrefs()
const { userProfile } = useUserProfile()

type InspectorTab = 'info' | 'permissions' | 'work'
const activeTab = ref<InspectorTab>('info')

const isZh = computed(() => locale.value.startsWith('zh'))

const activeTopics = computed<ChatTopicSummary[]>(() =>
  Object.values(workspace.topicSummariesByMsgId),
)

const canManageGroup = computed(() => !readonly.value && !!workspace.activeConversation && workspace.canManageGroup(workspace.activeConversation))

interface GroupSettingsSnapshot {
  title: string
  topic: string
  description: string
  companionPolicy: CompanionPolicy
  allowedCompanions: string[]
}

type GroupSettingsPatch = {
  title?: string
  topic?: string
  description?: string
  companion_policy?: CompanionPolicy
  allowed_companion_ids?: string[]
}

// Group settings form state
const groupTitleDraft = ref('')
const groupTopicDraft = ref('')
const groupDescriptionDraft = ref('')
const groupCompanionPolicy = ref<CompanionPolicy>('all')
const groupAllowedCompanions = ref<string[]>([])
const groupBaseline = ref<GroupSettingsSnapshot>({
  title: '',
  topic: '',
  description: '',
  companionPolicy: 'all',
  allowedCompanions: [],
})
const savingGroupSettings = ref(false)
const uploadingGroupAvatar = ref(false)
const groupSettingsSavedMsg = ref('')

const groupAvatarError = ref('')

const groupSettingsError = ref('')
let groupGeneration = 0
let groupFormConvId = ''
let groupNoticeTimer: ReturnType<typeof setTimeout> | undefined

function showGroupNotice(message: string): void {
  clearTimeout(groupNoticeTimer)
  groupSettingsSavedMsg.value = message
  groupNoticeTimer = setTimeout(() => { groupSettingsSavedMsg.value = '' }, 2000)
}

onBeforeUnmount(() => {
  groupGeneration++
  clearTimeout(groupNoticeTimer)
})

function normalizeCompanionIds(ids: readonly string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const id of ids) {
    const trimmed = id.trim()
    if (!trimmed || seen.has(trimmed)) continue
    seen.add(trimmed)
    out.push(trimmed)
  }
  return out
}

function sameCompanionSet(left: readonly string[], right: readonly string[]): boolean {
  const a = normalizeCompanionIds(left)
  const b = normalizeCompanionIds(right)
  if (a.length !== b.length) return false
  const rightSet = new Set(b)
  return a.every((id) => rightSet.has(id))
}

function emptyGroupSnapshot(): GroupSettingsSnapshot {
  return {
    title: '',
    topic: '',
    description: '',
    companionPolicy: 'all',
    allowedCompanions: [],
  }
}

function groupSnapshotFromConversation(conv: ConversationDetailDto): GroupSettingsSnapshot {
  return {
    title: conv.title ?? '',
    topic: conv.topic ?? '',
    description: conv.description ?? '',
    companionPolicy: conv.companion_policy ?? 'all',
    allowedCompanions: normalizeCompanionIds(conv.allowed_companion_ids ?? []),
  }
}

function applyGroupSnapshot(snapshot: GroupSettingsSnapshot): void {
  groupTitleDraft.value = snapshot.title
  groupTopicDraft.value = snapshot.topic
  groupDescriptionDraft.value = snapshot.description
  groupCompanionPolicy.value = snapshot.companionPolicy
  groupAllowedCompanions.value = [...snapshot.allowedCompanions]
}

function resetGroupForm(conv: ConversationDetailDto | null | undefined): void {
  const snapshot = conv ? groupSnapshotFromConversation(conv) : emptyGroupSnapshot()
  groupFormConvId = conv?.id ?? ''
  groupBaseline.value = { ...snapshot, allowedCompanions: [...snapshot.allowedCompanions] }
  applyGroupSnapshot(snapshot)
}

// A conversation refresh (avatar, membership, metadata) must update untouched
// fields without discarding local uncommitted edits.
function reconcileGroupConversation(conv: ConversationDetailDto): void {
  const base = groupBaseline.value
  const incoming = groupSnapshotFromConversation(conv)
  const next: GroupSettingsSnapshot = { ...base, allowedCompanions: [...base.allowedCompanions] }

  if (groupTitleDraft.value.trim() === base.title) {
    next.title = incoming.title
    groupTitleDraft.value = incoming.title
  }
  if (groupTopicDraft.value.trim() === base.topic) {
    next.topic = incoming.topic
    groupTopicDraft.value = incoming.topic
  }
  if (groupDescriptionDraft.value.trim() === base.description) {
    next.description = incoming.description
    groupDescriptionDraft.value = incoming.description
  }

  const policyDirty = groupCompanionPolicy.value !== base.companionPolicy
  const allowedDirty = groupCompanionPolicy.value === 'allowlist' &&
    !sameCompanionSet(groupAllowedCompanions.value, base.allowedCompanions)
  if (!policyDirty && !allowedDirty) {
    next.companionPolicy = incoming.companionPolicy
    groupCompanionPolicy.value = incoming.companionPolicy
  }
  if (!allowedDirty) {
    next.allowedCompanions = [...incoming.allowedCompanions]
    groupAllowedCompanions.value = [...incoming.allowedCompanions]
  }
  groupBaseline.value = next
}

function buildGroupSettingsPatch(): GroupSettingsPatch | null {
  const base = groupBaseline.value
  const patch: GroupSettingsPatch = {}

  const title = groupTitleDraft.value.trim()
  if (title !== base.title) {
    if (!title) return null
    patch.title = title
  }
  const topic = groupTopicDraft.value.trim()
  if (topic !== base.topic) patch.topic = topic
  const description = groupDescriptionDraft.value.trim()
  if (description !== base.description) patch.description = description

  const policyChanged = groupCompanionPolicy.value !== base.companionPolicy
  if (policyChanged) patch.companion_policy = groupCompanionPolicy.value
  if (groupCompanionPolicy.value === 'allowlist') {
    const allowed = normalizeCompanionIds(groupAllowedCompanions.value)
    if (policyChanged || !sameCompanionSet(allowed, base.allowedCompanions)) {
      patch.allowed_companion_ids = allowed
    }
  } else if (policyChanged) {
    patch.allowed_companion_ids = []
  }
  return patch
}

// Clear only the fields this save submitted; other unsaved drafts stay intact.
function commitSavedGroupSettings(patch: GroupSettingsPatch, updated: ConversationDetailDto): void {
  const server = groupSnapshotFromConversation(updated)
  const base = groupBaseline.value
  const next: GroupSettingsSnapshot = { ...base, allowedCompanions: [...base.allowedCompanions] }

  if (patch.title !== undefined) {
    next.title = server.title
    if (groupTitleDraft.value.trim() === patch.title) groupTitleDraft.value = server.title
  }
  if (patch.topic !== undefined) {
    next.topic = server.topic
    if (groupTopicDraft.value.trim() === patch.topic) groupTopicDraft.value = server.topic
  }
  if (patch.description !== undefined) {
    next.description = server.description
    if (groupDescriptionDraft.value.trim() === patch.description) groupDescriptionDraft.value = server.description
  }
  if (patch.companion_policy !== undefined) {
    next.companionPolicy = server.companionPolicy
    if (groupCompanionPolicy.value === patch.companion_policy) groupCompanionPolicy.value = server.companionPolicy
  }
  if (patch.allowed_companion_ids !== undefined) {
    next.allowedCompanions = [...server.allowedCompanions]
    if (sameCompanionSet(groupAllowedCompanions.value, patch.allowed_companion_ids)) {
      groupAllowedCompanions.value = [...server.allowedCompanions]
    }
  }
  groupBaseline.value = next
}

async function saveGroupAvatar(save: (id: string) => Promise<unknown>): Promise<void> {
  const id = workspace.activeConvId
  if (!id || !canManageGroup.value || uploadingGroupAvatar.value || savingGroupSettings.value) return
  const generation = groupGeneration
  uploadingGroupAvatar.value = true
  groupAvatarError.value = ''
  groupSettingsSavedMsg.value = ''
  try {
    await save(id)
    if (generation === groupGeneration) showGroupNotice(isZh.value ? '群头像已更新' : 'Group avatar updated')
  } catch (err: unknown) {
    if (generation === groupGeneration) groupAvatarError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === groupGeneration) uploadingGroupAvatar.value = false
  }
}

function handleGroupAvatarUrlSave(url: string): Promise<void> {
  return saveGroupAvatar((id) => workspace.updateConversationSettings(id, { avatar_url: url }))
}

function handleGroupAvatarFile(file: File): Promise<void> {
  return saveGroupAvatar((id) => workspace.uploadGroupAvatar(id, file, file.type))
}

const removingMember = ref('')
const memberError = ref('')
const groupSettingsOpen = ref(false)
watch([() => workspace.activeConvId, () => workspace.activeSpaceId, () => workspace.activeChannelId,
  () => workspace.activeBackendSpaceId, () => workspace.selfUserId, canManageGroup], () => {
  groupGeneration++
  clearTimeout(groupNoticeTimer)
  removingMember.value = ''
  memberError.value = ''
  groupSettingsOpen.value = false
  savingGroupSettings.value = false
  uploadingGroupAvatar.value = false
  groupAvatarError.value = ''
  groupSettingsError.value = ''
  groupSettingsSavedMsg.value = ''
  resetGroupForm(workspace.activeConversation)
}, { flush: 'sync' })

const companionPolicyOptions = computed(() => [
  { value: 'all', label: isZh.value ? '允许所有同步 AI 伙伴' : 'Allow all synced companions' },
  { value: 'allowlist', label: isZh.value ? '仅允许指定 AI 伙伴' : 'Allow selected companions only' },
  { value: 'none', label: isZh.value ? '禁用群内 AI 伙伴' : 'Disable AI companions' },
])

watch(
  () => workspace.activeConversation,
  (conv) => {
    if (!conv) {
      resetGroupForm(null)
      return
    }
    if (conv.id !== groupFormConvId) {
      resetGroupForm(conv)
      return
    }
    reconcileGroupConversation(conv)
  },
  { immediate: true },
)

function toggleAllowedCompanion(companionId: string): void {
  if (groupAllowedCompanions.value.includes(companionId)) {
    groupAllowedCompanions.value = groupAllowedCompanions.value.filter((id) => id !== companionId)
  } else {
    groupAllowedCompanions.value = [...groupAllowedCompanions.value, companionId]
  }
}

async function saveGroupSettings(): Promise<void> {
  const conv = workspace.activeConversation
  if (!conv || !canManageGroup.value || savingGroupSettings.value || uploadingGroupAvatar.value) return
  const generation = groupGeneration
  const patch = buildGroupSettingsPatch()
  groupSettingsError.value = ''
  if (!patch) {
    groupSettingsError.value = isZh.value ? '群名称不能为空' : 'Group name is required'
    return
  }
  if (!Object.keys(patch).length) return
  savingGroupSettings.value = true
  groupSettingsSavedMsg.value = ''
  try {
    const updated = await workspace.updateConversationSettings(conv.id, patch)
    if (generation !== groupGeneration) return
    if (!updated || updated.id !== conv.id) throw new Error(isZh.value ? '群设置未获确认' : 'Group settings not confirmed')
    commitSavedGroupSettings(patch, updated)
    showGroupNotice(isZh.value ? '群设置已保存' : 'Group settings saved')
  } catch (err: unknown) {
    if (generation === groupGeneration) groupSettingsError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === groupGeneration) savingGroupSettings.value = false
  }
}

type GroupMember = {
  key: string
  id: string
  name: string
  avatar: string | null
  kind: 'user' | 'agent'
  memberKind?: 'user' | 'agent' | 'companion'
  role?: string
  online?: boolean
}

function removable(member: GroupMember): boolean {
  return canManageGroup.value && !!member.memberKind && member.role !== 'owner' && member.role !== 'guest' &&
    !(member.memberKind === 'user' && member.id === workspace.selfUserId)
}

async function removeMember(member: GroupMember): Promise<void> {
  const conv = workspace.activeConversation
  if (!conv || !member.memberKind || !removable(member) || removingMember.value) return
  const scope = groupGeneration
  const label = member.memberKind === 'companion' ? (isZh.value ? '伙伴' : 'Companion') :
    member.memberKind === 'agent' ? 'Worker' : (isZh.value ? '成员' : 'Member')
  const note = conv.visibility === 'members' && member.memberKind === 'user'
    ? (isZh.value ? ' 频道正式成员仍可以阅读该群。' : ' Channel members may still read this group.') : ''
  if (!window.confirm((isZh.value
    ? `从「${conv.title}」移除${label}「${member.name}」？`
    : `Remove ${label} “${member.name}” from “${conv.title}”?`) + note)) return
  memberError.value = ''
  removingMember.value = member.key
  try {
    await workspace.removeMemberFromConversation(conv.id, member.id, member.memberKind)
  } catch (err) {
    if (scope === groupGeneration) memberError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (scope === groupGeneration) removingMember.value = ''
  }
}

const conversationMembers = computed(() => {
  const seen = new Set<string>()
  const list: GroupMember[] = []

  for (const m of workspace.activeConversationMembers) {
    const mid = m.member_id || m.user_id || m.companion_id || m.id
    const mKind = m.member_kind ?? m.kind ?? (m.user_id ? 'user' : m.companion_id ? 'companion' : undefined)
    const key = `${mKind ?? 'user'}:${mid}`
    if (!mid || seen.has(key)) continue
    seen.add(key)
    list.push({
      key, id: mid,
      name: m.display_name || workspace.principalName(mid),
      avatar: m.avatar_url || workspace.principalAvatar(mid),
      kind: mKind === 'agent' || mKind === 'companion' ? 'agent' : 'user',
      memberKind: mKind,
      role: m.role,
      online: m.online,
    })
  }

  // Only infer from senders if there is no authoritative member list yet.
  if (workspace.conversationMembersByConvId[workspace.activeConvId] || workspace.activeConversation?.members) return list
  for (const msg of workspace.activeMessages) {
    const key = `${msg.sender_kind}:${msg.sender_id}`
    if (msg.sender_kind === 'system' || seen.has(key)) continue
    seen.add(key)
    const profile = workspace.resolveAuthorProfile(msg)
    list.push({
      key, id: profile.id,
      name: profile.name,
      avatar: profile.avatar ?? null,
      kind: profile.kind === 'agent' || profile.kind === 'bot' ? 'agent' : 'user',
    })
  }
  return list
})

function openMemberCard(
  member: GroupMember,
  event: MouseEvent,
): void {
  if (member.kind === 'agent') {
    const kind = member.memberKind ?? workspace.agentSenderKind(member.id)
    if (!kind) {
      memberError.value = isZh.value ? '请在通讯录选择目标以确认身份。' : 'Choose this member in the directory to confirm their identity.'
      return
    }
    const synced = kind === 'companion' ? syncedCompanions.value.find((c) => c.companion_id === member.id) : undefined
    openBusinessCard(
      {
        id: member.id,
        kind,
        name: synced?.name || member.name,
        avatar: synced?.avatar || member.avatar,
        roleSummary: synced?.role_summary,
        online: synced ? Boolean(synced.online && !synced.paused) : member.online,
        capabilities: synced?.capabilities,
        nodeName: synced?.node_name,
        hostLabel: synced?.host_label,
        nodeId: synced?.node_id,
      },
      event.currentTarget as HTMLElement | null,
    )
    return
  }
  const dir = workspace.directoryMembers.find((d) => d.user_id === member.id)
  openBusinessCard(
    {
      id: member.id,
      kind: 'user',
      name: dir?.display_name || member.name,
      handle: dir?.handle,
      avatar: dir?.avatar_url || member.avatar,
      role: dir?.base_role,
      bio: dir?.status_text || dir?.note,
      online: dir ? Boolean(dir.online) : member.online,
      starred: dir?.starred,
      dmConversationId: dir?.dm_conversation_id,
    },
    event.currentTarget as HTMLElement | null,
  )
}

const linkedWorkList = computed(() => {
  const threadItems = workspace.activeTopicLinkedWorkItems
  if (threadItems.length > 0) return threadItems
  return workItems.value.slice(0, 8)
})

function openTopicFromList(summary: ChatTopicSummary): void {
  void workspace.openThread(summary.rootMessageId)
}

function handleTopicReply(payload: DenvTopicReplySubmitPayload): void {
  const rootId = workspace.threadRootId
  if (!rootId || channelReadonly.value) return
  workspace.sendThreadReply(rootId, payload.body, {
    alsoSendToMain: payload.alsoSendToMain,
    mentionedIds: payload.mentionedIds,
    quotedMessage: payload.quotedMessage,
    attachments: payload.attachments,
  })
}

function handleTopicTitle(title: string): void {
  const rootId = workspace.threadRootId
  if (!rootId) return
  workspace.setTopicTitle(rootId, title)
}

function handleTopicReact(payload: { message: { id: string }; emoji: string }): void {
  workspace.toggleReaction(payload.message.id, payload.emoji)
}

function handleTopicEditStart(message: { id: string }): void {
  workspace.startEditingMessage(message.id)
}

function handleTopicEditSave(payload: { message: { id: string }; body: string }): void {
  workspace.editMessage(payload.message.id, payload.body)
}

function handleTopicDelete(message: { id: string }): void {
  workspace.deleteMessage(message.id)
}

function handleTopicEditLastOwn(): void {
  const lastReply = workspace.lastOwnTopicReply
  if (lastReply) {
    workspace.startEditingMessage(lastReply.id)
  }
}

async function handleTopicJoinCall(card: DenvCallCardPayload): Promise<void> {
  const conv = workspace.activeConversation
  if (!conv) return
  await joinRtcCall({
    roomId: card.room_id,
    conversationId: conv.id,
    conversationTitle: conv.title,
    mode: card.mode,
    meetingId: card.meeting_id,
    selfUserId: workspace.selfUserId || undefined,
    selfDisplayName: userProfile.value.displayName || workspace.principalName(workspace.selfUserId) || 'Me',
  })
}

async function handleTopicOpenMeetingNote(card: DenvCallCardPayload): Promise<void> {
  const convId = workspace.activeConvId
  if (!convId) return
  await openMeetingNoteById(convId, card.note_id, card.meeting_id)
}

onMounted(() => {
  void loadWorkViews()
})
</script>

<template>
  <aside
    class="region region-inspector-drawer shell-island"
    :class="{
      'is-collapsed': shell.rightCollapsed.value,
      'is-resizing': shell.isResizing.value,
    }"
    :data-collapsed="shell.rightCollapsed.value ? 'true' : 'false'"
    :aria-hidden="shell.rightCollapsed.value || undefined"
    :inert="shell.rightCollapsed.value"
    data-testid="inspector-drawer"
    :data-mode="workspace.isWorkItemDrawerOpen ? 'work-detail' : workspace.isTopicDrawerOpen ? 'topic' : 'inspector'"
    :aria-label="t('shell.inspector')"
  >
    <UiResizeHandle
      v-if="!shell.rightCollapsed.value && !shell.isMobileViewport.value"
      edge="left"
      :value="shell.effectiveRightWidth.value"
      :min="SHELL_RIGHT_MIN_WIDTH"
      :max="SHELL_RIGHT_MAX_WIDTH"
      :default-value="SHELL_RIGHT_DEFAULT_WIDTH"
      :ariaLabel="isZh ? '调整检视抽屉宽度' : 'Resize inspector drawer'"
      data-testid="inspector-resize-handle"
      @resize-start="shell.setResizing(true)"
      @resize="shell.setRightWidth"
      @resize-end="shell.setResizing(false)"
      @reset="shell.resetRightWidth"
    />
    <div class="inspector-inner">
      <Transition name="inspector-view" mode="out-in">
        <!-- Work-Item Split Drawer mode -->
        <WorkItemDetailPanel
          v-if="workspace.isWorkItemDrawerOpen && workspace.activeWorkItem"
          :key="`work-${workspace.activeWorkItem.id}`"
          :item="workspace.activeWorkItem"
          mode="drawer"
          :locale="locale"
          @close="workspace.closeWorkItemDetail"
          @expand-focus="workspace.expandWorkItemToFocus"
        />

        <!-- Replyable Topic Panel mode (when a topic is opened in drawer) -->
        <div
          v-else-if="workspace.isTopicDrawerOpen && workspace.threadRootId"
          :key="`topic-${workspace.threadRootId}`"
          class="inspector-topic-wrap"
        >
          <DenvTopicPanel
            :topic-id="workspace.threadRootId"
            :draft-key="workspace.conversationDraftKey(workspace.activeConvId, workspace.threadRootId)"
            :title="workspace.activeTopicTitle"
            :root-message="workspace.activeTopicRootMessage"
            :replies="workspace.activeTopicReplies"
            :can-mark-read="!shell.rightCollapsed.value && !shell.hasOpenOverlay.value"
            @reply-seen="workspace.markVisibleRead"
            :linked-work-items="workspace.activeTopicLinkedWorkItems"
            :has-more="workspace.thread?.has_more ?? false"
            :error="workspace.threadError"
            mode="drawer"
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
            @expand-focus="workspace.expandTopicToFocus"
            @update-title="handleTopicTitle"
            @submit-reply="handleTopicReply"
            @react="handleTopicReact"
            @edit-start="handleTopicEditStart"
            @edit-save="handleTopicEditSave"
            @edit-cancel="workspace.cancelEditingMessage"
            @delete="handleTopicDelete"
            @edit-last-own="handleTopicEditLastOwn"
            @open-work-item="(item) => workspace.openWorkItemDetail(item.id)"
            @join-call="handleTopicJoinCall"
            @open-meeting-note="handleTopicOpenMeetingNote"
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
            class="inspector-failed-dock"
            data-testid="inspector-topic-delivery-failed"
            role="alert"
          >
            <div
              v-for="item in workspace.failedActiveTopicReplies"
              :key="item.messageId"
              class="inspector-failed-row"
            >
              <AlertCircle :size="13" aria-hidden="true" />
              <span class="inspector-failed-text">{{ item.error || (isZh ? '发送失败' : 'Failed') }}</span>
              <UiButton
                variant="outline"
                size="xs"
                class="inspector-inline-btn"
                :disabled="channelReadonly"
                @click="workspace.retryFailedMessage(item.messageId)"
              >
                <RotateCcw :size="11" aria-hidden="true" />
                <span>{{ isZh ? '重试' : 'Retry' }}</span>
              </UiButton>
              <UiButton
                variant="ghost"
                size="xs"
                class="inspector-inline-btn"
                @click="workspace.discardFailedMessage(item.messageId)"
              >
                <Trash2 :size="11" aria-hidden="true" />
                <span>{{ isZh ? '删除' : 'Delete' }}</span>
              </UiButton>
            </div>
          </div>
        </div>

        <!-- Multi-tab Inspector mode (default & when Topic is expanded to center MainStage) -->
        <div v-else key="inspector-tabs" class="inspector-tabs-shell" data-testid="inspector-multi-tab">
          <header v-if="shell.isMobileViewport.value || workspace.isTopicFocusMode" class="inspector-top-head">
            <UiBadge v-if="workspace.isTopicFocusMode" variant="secondary" class="inspector-focus-badge">
              {{ isZh ? '话题已聚焦' : 'Topic focused' }}
            </UiBadge>
            <UiButton v-if="shell.isMobileViewport.value" variant="ghost" size="sm" @click="shell.setRightCollapsed(true)">
              {{ isZh ? '关闭详情' : 'Close details' }}
            </UiButton>
          </header>

          <UiTabs v-model="activeTab" class="inspector-tabs">
            <template #default="{ activeTab: current, setTab }">
              <button
                type="button"
                role="tab"
                class="inspector-tab-btn"
                :title="isZh ? '会话信息' : 'Conversation info'"
                :aria-selected="current === 'info'"
                :data-state="current === 'info' ? 'active' : 'inactive'"
                data-testid="inspector-tab-info"
                @click="setTab('info')"
              >
                <Info :size="12" aria-hidden="true" />
                <span>{{ isZh ? '信息' : 'Info' }}</span>
              </button>
              <button
                type="button"
                role="tab"
                class="inspector-tab-btn"
                :title="isZh ? 'Agent 权限' : 'Agent permissions'"
                :aria-selected="current === 'permissions'"
                :data-state="current === 'permissions' ? 'active' : 'inactive'"
                data-testid="inspector-tab-permissions"
                @click="setTab('permissions')"
              >
                <Shield :size="12" aria-hidden="true" />
                <span>{{ isZh ? '权限' : 'Perms' }}</span>
              </button>
              <button
                type="button"
                role="tab"
                class="inspector-tab-btn"
                :title="isZh ? '关联工作项' : 'Linked work items'"
                :aria-selected="current === 'work'"
                :data-state="current === 'work' ? 'active' : 'inactive'"
                data-testid="inspector-tab-work"
                @click="setTab('work')"
              >
                <ListTodo :size="12" aria-hidden="true" />
                <span>{{ isZh ? '工作项' : 'Work' }}</span>
              </button>
            </template>
          </UiTabs>

          <div class="inspector-tab-body">
            <Transition name="inspector-tab-fade" mode="out-in">
              <!-- Tab 1: 会话信息 -->
              <section v-if="activeTab === 'info'" key="info" class="inspector-section" data-testid="inspector-panel-info">
                <!-- The title already lives in the chat header; only the
                     group topic (if any) earns a line here. -->
                <p
                  v-if="workspace.activeConversation?.topic"
                  class="inspector-conv-topic"
                  data-testid="inspector-conv-topic"
                >
                  {{ workspace.activeConversation.topic }}
                </p>

                <!-- Participants -->
                <div class="inspector-group">
                  <div class="inspector-work-head">
                    <h3 class="inspector-subhead">{{ isZh ? '成员' : 'Members' }}</h3>
                    <UiButton
                      v-if="canManageGroup"
                      variant="ghost"
                      size="xs"
                      class="inspector-inline-btn"
                      data-testid="inspector-add-members-btn"
                      :disabled="!!removingMember"
                      @click="emit('open-add-members')"
                    >
                      <UserPlus :size="12" aria-hidden="true" />
                      <span>{{ isZh ? '拉人' : 'Add' }}</span>
                    </UiButton>
                  </div>
                  <p v-if="memberError" role="alert" class="inspector-member-error">{{ memberError }}</p>
                  <ul v-if="conversationMembers.length > 0" class="inspector-member-list">
                    <li
                      v-for="member in conversationMembers"
                      :key="member.key"
                      class="inspector-member-row is-clickable"
                      :data-testid="`inspector-member-${member.id}`"
                      @click="openMemberCard(member, $event)"
                    >
                      <DenvAvatar
                        :id="member.id"
                        :name="member.name"
                        :avatar="member.avatar"
                        :kind="member.kind"
                        :rounded="member.kind === 'user' ? 'circle' : 'rounded'"
                        :size="24"
                      />
                      <span class="inspector-member-name">{{ member.name }}</span>
                      <span v-if="member.memberKind && member.memberKind !== 'user'" class="inspector-member-tag">
                        {{ member.memberKind === 'agent' ? 'Worker' : (isZh ? '伙伴' : 'Companion') }}
                      </span>
                      <span v-else-if="member.role === 'owner'" class="inspector-member-tag">{{ isZh ? '群主' : 'Owner' }}</span>
                      <span v-else-if="member.role === 'admin'" class="inspector-member-tag">{{ isZh ? '管理员' : 'Admin' }}</span>
                      <span v-else-if="member.role === 'guest'" class="inspector-member-tag" :title="isZh ? '在访客可见范围中管理' : 'Managed in guest visibility settings'">{{ isZh ? '访客' : 'Guest' }}</span>
                      <UiButton
                        v-if="removable(member)" variant="ghost" size="xs"
                        :data-testid="`inspector-remove-${member.key}`"
                        :aria-label="(isZh ? '移除 ' : 'Remove ') + member.name"
                        :disabled="!!removingMember"
                        @click.stop="removeMember(member)"
                      >{{ isZh ? '移除' : 'Remove' }}</UiButton>
                    </li>
                  </ul>
                  <p v-else class="inspector-empty">
                    {{ isZh ? '暂无成员信息' : 'No members listed yet' }}
                  </p>
                  <GroupP1Controls
                    v-if="workspace.activeConversation && (workspace.activeConversation.kind === 'group' || workspace.activeConversation.kind === 'announcement')"
                    :conv-id="workspace.activeConversation.id"
                    :description="workspace.activeConversation.description"
                    :visibility="workspace.activeConversation.visibility"
                    :can-manage="canManageGroup"
                    :is-owner="conversationMembers.some((m) => m.id === workspace.selfUserId && m.role === 'owner')"
                    :self-user-id="workspace.selfUserId || ''"
                    :members="workspace.activeConversation.members ?? []"
                    @refresh="workspace.loadConversationDetails(workspace.activeConversation.id)"
                  />
                  <button
                    v-if="workspace.activeSpaceId !== 'home'"
                    type="button"
                    class="inspector-link-btn"
                    data-testid="inspector-view-all-members-btn"
                    @click="workspace.openChannelMembers"
                  >
                    {{ isZh ? '查看频道全部成员' : 'All channel members' }}
                    <ArrowUpRight :size="12" aria-hidden="true" />
                  </button>
                </div>

                <!-- Active Topics in this conversation -->
                <div class="inspector-group">
                  <h3 class="inspector-subhead">{{ isZh ? '话题' : 'Topics' }}</h3>
                  <ul v-if="activeTopics.length > 0" class="inspector-topic-list" data-testid="inspector-topic-list">
                    <li v-for="topic in activeTopics" :key="topic.topicId">
                      <button
                        type="button"
                        class="inspector-topic-card"
                        @click="openTopicFromList(topic)"
                      >
                        <strong class="inspector-topic-title">
                          {{ topic.title || (isZh ? '话题讨论' : 'Topic discussion') }}
                        </strong>
                        <span class="inspector-topic-meta">
                          {{ isZh ? `${topic.replyCount} 条回复` : `${topic.replyCount} replies` }}
                          <template v-if="stripMarkdownPreview(topic.lastReplyPreview)">{{ isZh ? '，' : ', ' }}{{ stripMarkdownPreview(topic.lastReplyPreview) }}</template>
                        </span>
                      </button>
                    </li>
                  </ul>
                  <p v-else class="inspector-empty" data-testid="inspector-empty">
                    {{ isZh ? '在任意消息上「回复为话题」，讨论就会出现在这里' : 'Reply to any message as a topic and it shows up here' }}
                  </p>
                </div>

                <!-- Group Settings (Name, Topic, Allowed AI Companions):
                     folded by default — an always-open form made the info
                     tab heavier than the conversation itself. -->
                <div v-if="canManageGroup && workspace.activeConversation" class="inspector-group" data-testid="inspector-group-settings">
                  <button
                    type="button"
                    class="inspector-disclosure"
                    :aria-expanded="groupSettingsOpen"
                    data-testid="inspector-group-settings-toggle"
                    @click="groupSettingsOpen = !groupSettingsOpen"
                  >
                    <SlidersHorizontal :size="13" aria-hidden="true" />
                    <span class="inspector-disclosure-label">{{ isZh ? '群设置' : 'Group settings' }}</span>
                    <ChevronRight class="inspector-disclosure-chevron" :class="{ 'is-open': groupSettingsOpen }" :size="13" aria-hidden="true" />
                  </button>
                  <div :hidden="!groupSettingsOpen" data-testid="inspector-group-form" class="group-settings-card" :inert="savingGroupSettings">
                    <div class="group-field">
                      <label class="group-field-label">{{ isZh ? '群头像' : 'Group icon' }}</label>
                      <AvatarUrlEditor
                        :id="workspace.activeConversation?.id || 'group'"
                        :name="workspace.activeConversation?.title || 'Group'"
                        :avatar-url="workspace.activeConversation?.avatar_url || ''"
                        kind="channel"
                        rounded="rounded"
                        :size="36"
                        :busy="uploadingGroupAvatar"
                        :error="groupAvatarError"
                        @save-url="handleGroupAvatarUrlSave"
                        @upload-file="handleGroupAvatarFile"
                      />
                    </div>
                    <div class="group-field">
                      <label class="group-field-label" for="insp-group-title">{{ isZh ? '群名称' : 'Group name' }}</label>
                      <UiInput
                        id="insp-group-title"
                        v-model="groupTitleDraft"
                        data-testid="inspector-group-title-input"
                      />
                    </div>
                    <div class="group-field">
                      <label class="group-field-label" for="insp-group-topic">{{ isZh ? '群主题' : 'Group topic' }}</label>
                      <UiInput
                        id="insp-group-topic"
                        v-model="groupTopicDraft"
                        data-testid="inspector-group-topic-input"
                        :placeholder="isZh ? '填写群主题或公告…' : 'Set a topic…'"
                      />
                    </div>
                    <div class="group-field">
                      <label class="group-field-label" for="insp-group-description">{{ isZh ? '群描述' : 'Group description' }}</label>
                      <UiInput
                        id="insp-group-description"
                        v-model="groupDescriptionDraft"
                        data-testid="inspector-group-description-input"
                        :placeholder="isZh ? '填写群描述…' : 'Describe this group…'"
                      />
                    </div>
                    <div class="group-field">
                      <label class="group-field-label">{{ isZh ? '允许的 AI 伙伴' : 'Allowed AI companions' }}</label>
                      <UiSelectField
                        v-model="groupCompanionPolicy"
                        :options="companionPolicyOptions"
                        data-testid="inspector-companion-policy"
                      />
                    </div>
                    <div
                      v-if="groupCompanionPolicy === 'allowlist' && workspace.chatAgents.length > 0"
                      class="group-companion-allowlist"
                    >
                      <button
                        v-for="comp in workspace.chatAgents"
                        :key="`${'member_kind' in comp ? comp.member_kind : 'companion'}:${comp.companion_id}`"
                        type="button"
                        class="group-companion-chip"
                        :class="{ 'is-selected': groupAllowedCompanions.includes(comp.companion_id) }"
                        @click="toggleAllowedCompanion(comp.companion_id)"
                      >
                        <Bot :size="11" aria-hidden="true" />
                        <span>{{ comp.name }}</span>
                        <Check v-if="groupAllowedCompanions.includes(comp.companion_id)" :size="11" aria-hidden="true" />
                      </button>
                    </div>
                    <p v-if="groupSettingsError" role="alert">{{ groupSettingsError }}</p>
                    <div class="group-settings-actions">
                      <span v-if="groupSettingsSavedMsg" class="group-saved-msg">{{ groupSettingsSavedMsg }}</span>
                      <UiButton
                        variant="outline"
                        size="xs"
                        class="inspector-inline-btn"
                        data-testid="inspector-save-group-btn"
                        :disabled="savingGroupSettings || uploadingGroupAvatar || !groupTitleDraft.trim()"
                        @click="saveGroupSettings"
                      >
                        <span>{{ savingGroupSettings ? (isZh ? '保存中…' : 'Saving…') : (isZh ? '保存' : 'Save') }}</span>
                      </UiButton>
                    </div>
                  </div>
                </div>
              </section>

              <!-- Tab 2: Agent 权限 -->
              <section v-else-if="activeTab === 'permissions'" key="permissions" class="inspector-section" data-testid="inspector-panel-permissions">
                <AgentPermPanel />
              </section>

              <!-- Tab 3: 关联工作项 -->
              <section v-else key="work" class="inspector-section" data-testid="inspector-panel-work">
                <div class="inspector-work-head">
                  <h3 class="inspector-subhead">{{ t('thread.linkedWork') }}</h3>
                  <UiButton
                    variant="ghost"
                    size="xs"
                    data-testid="inspector-open-work-center"
                    @click="workspace.openWorkCenter"
                  >
                    <span>{{ t('shell.workCenter') }}</span>
                    <ArrowUpRight :size="12" aria-hidden="true" />
                  </UiButton>
                </div>

                <ul v-if="linkedWorkList.length > 0" class="inspector-work-list" data-testid="inspector-work-list">
                  <li v-for="item in linkedWorkList" :key="item.id">
                    <button
                      type="button"
                      class="inspector-work-card"
                      :data-testid="`inspector-work-item-${item.id}`"
                      @click="workspace.openWorkItemDetail(item.id)"
                    >
                      <div class="inspector-work-row">
                        <UiBadge variant="secondary">{{ formatWorkStatusLabel(item.status, isZh) }}</UiBadge>
                        <span class="inspector-work-priority">{{ formatWorkPriorityLabel(item.priority, isZh) }}</span>
                      </div>
                      <strong class="inspector-work-title">{{ item.title }}</strong>
                    </button>
                  </li>
                </ul>
                <p v-else class="inspector-empty" data-testid="inspector-work-empty">
                  {{ isZh ? '当前会话暂无关联工作项。' : 'No linked work items yet.' }}
                </p>
              </section>
            </Transition>
          </div>
        </div>
      </Transition>
    </div>
  </aside>
</template>

<style scoped>
.inspector-inner {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  width: 100%;
  height: 100%;
  min-height: 0;
  min-width: 0;
  overflow-y: auto;
  overflow-x: hidden;
}

.inspector-topic-wrap {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  height: 100%;
}

.inspector-failed-dock {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 6px 0 2px;
}

.inspector-failed-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border-radius: 8px;
  border: 1px solid color-mix(in srgb, var(--accent-danger) 35%, var(--border-card));
  background: color-mix(in srgb, var(--accent-danger) 10%, var(--surface-raised));
  font-size: 11.5px;
  color: var(--text-error);
}

.inspector-failed-row svg {
  flex-shrink: 0;
}

.inspector-failed-text {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.region-inspector-drawer.is-collapsed .inspector-inner {
  min-width: 240px;
}

.region-heading {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  margin: 0;
  white-space: nowrap;
}

.region-heading svg {
  flex-shrink: 0;
}

.inspector-tabs-shell {
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-height: 0;
  height: 100%;
}

.inspector-top-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-shrink: 0;
}

.inspector-focus-badge {
  font-size: 10px;
}

.inspector-tabs {
  flex-shrink: 0;
}

.inspector-tabs :deep([data-slot='tabs-list']) {
  width: 100%;
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.inspector-tabs :deep([role='tab']),
.inspector-tab-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  min-width: 0;
  padding: 0 5px;
  font-size: 11px;
  gap: 4px;
  white-space: nowrap;
  overflow: hidden;
}

.inspector-tab-btn svg {
  flex-shrink: 0;
}

.inspector-tab-btn span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inspector-tab-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow-x: hidden;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
}

.inspector-section {
  display: flex;
  flex-direction: column;
  gap: 18px;
  min-height: 0;
  padding-top: 2px;
}

.inspector-conv-topic {
  margin: 0;
  font-size: 12.5px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.inspector-link-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  align-self: flex-start;
  margin-top: 2px;
  padding: 3px 6px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}

.inspector-link-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.inspector-disclosure {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  height: 34px;
  padding: 0 10px;
  border: 1px solid var(--border-card);
  border-radius: 8px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12.5px;
  text-align: left;
  cursor: pointer;
}

.inspector-disclosure:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.inspector-disclosure:focus-visible,
.inspector-link-btn:focus-visible {
  outline: none;
  box-shadow: var(--shadow-focus);
}

.inspector-disclosure-label {
  flex: 1 1 auto;
  min-width: 0;
}

.inspector-disclosure-chevron {
  flex: none;
  color: var(--text-muted);
  transition: transform var(--duration-pop, 180ms) var(--ease-spring-soft, cubic-bezier(0.16, 1, 0.3, 1));
}

.inspector-disclosure-chevron.is-open {
  transform: rotate(90deg);
}

.inspector-group {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.inspector-subhead {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  margin: 0;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-muted);
  white-space: nowrap;
}

.inspector-subhead svg {
  flex-shrink: 0;
}

.inspector-empty {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-muted);
}

.inspector-empty svg {
  flex-shrink: 0;
}

.inspector-topic-list,
.inspector-member-list,
.inspector-work-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.inspector-topic-card {
  display: flex;
  flex-direction: column;
  gap: 3px;
  width: 100%;
  padding: 8px 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card, 10px);
  background: var(--surface-raised);
  text-align: left;
  cursor: pointer;
  transition: background-color 120ms ease, border-color 120ms ease;
}

.inspector-topic-card:hover {
  background: var(--surface-hover);
  border-color: color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
}

.inspector-topic-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inspector-topic-meta {
  font-size: 11px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inspector-member-list {
  gap: 1px;
}

.inspector-member-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 4px 6px;
  border-radius: 8px;
  font-size: 13px;
}

.inspector-member-row.is-clickable {
  cursor: pointer;
}

.inspector-member-row.is-clickable:hover {
  background: var(--surface-hover);
}

.inspector-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  white-space: nowrap;
}

.inspector-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.inspector-view-all-members-btn {
  width: 100%;
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  white-space: nowrap;
}

.group-settings-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 2px 2px;
}

.group-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.group-field-label {
  font-size: 11px;
  font-weight: 500;
  color: var(--text-secondary);
}

.group-companion-allowlist {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
}

.group-companion-chip {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  padding: 3px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  white-space: nowrap;
  cursor: pointer;
}

.group-companion-chip svg {
  flex-shrink: 0;
}

.group-companion-chip.is-selected {
  border-color: var(--accent-primary);
  background: var(--surface-selected);
  color: var(--text-primary);
  font-weight: 600;
}

.group-settings-actions {
  display: flex;
  flex-direction: row;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
}

.group-saved-msg {
  font-size: 11px;
  color: var(--text-secondary);
}

.inspector-member-name {
  flex: 1;
  min-width: 0;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inspector-member-tag {
  font-size: 10px;
  color: var(--text-muted);
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
}

.inspector-work-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.inspector-work-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  width: 100%;
  padding: 8px 10px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-card, 10px);
  background: var(--surface-raised);
  text-align: left;
  font: inherit;
  cursor: pointer;
  transition: background-color 120ms ease, border-color 120ms ease;
}

.inspector-work-card:hover {
  background: var(--surface-hover);
  border-color: color-mix(in srgb, var(--accent-primary) 34%, var(--border-card));
}

.inspector-work-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.inspector-work-priority {
  font-size: 10.5px;
  color: var(--text-muted);
  text-transform: uppercase;
}

.inspector-work-title {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-primary);
}

.group-avatar-row {
  display: flex;
  align-items: center;
  gap: 10px;
}

.inspector-member-error {
  color: var(--text-danger, var(--text-primary));
}
.group-settings-card[hidden] {
  display: none;
}
</style>
