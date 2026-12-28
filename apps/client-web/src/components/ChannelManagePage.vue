<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch, type Component } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  ArrowLeft,
  Check,
  Copy,
  Laptop,
  MessageSquare,
  RefreshCw,
  Settings,
  Shield,
  ShieldCheck,
  Ticket,
  Trash2,
  Users,
} from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiButton, UiInput, UiSelectField, UiTextarea } from '@denv/tinadec-ui/ui'
import AvatarUrlEditor from './settings/AvatarUrlEditor.vue'
import ChannelP1Controls from './ChannelP1Controls.vue'
import UnifiedPolicyPanel from './UnifiedPolicyPanel.vue'
import type { ChannelDto } from '@denv/ui-core/generated/contracts.gen'
import {
  createInvite as apiCreateInvite,
  getPrimaryChannel,
  listInvites,
  patchChannelProfile,
  patchConversation,
  requestJson,
  revokeInvite as apiRevokeInvite,
  type RegistrationPolicy,
  type SocialInviteDto,
} from '../lib/realApi'
import type {
  AdminConversationDto,
  AdminMemberDto,
  AdmissionDto,
  KickDevicesResponse,
  PatchConversationRequest,
} from '@denv/ui-core/socialAdminClient'
import { activeChannelEntry, channelScope } from '../lib/channelRegistry'
import type { OfficeNodeDto } from '../lib/officeBridge'
import { readonly as channelReadOnly } from '../lib/perm'
import { currentBaseRole } from '../lib/sessionBoot'
import { useWorkspaceStore, type ChannelManageTabKey } from '../stores/workspace'

const emit = defineEmits<{
  (e: 'close'): void
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const workspace = useWorkspaceStore()

const isAdminOrOwner = computed(() => !channelReadOnly.value && ['owner', 'admin'].includes(currentBaseRole.value))
const isOwner = computed(() => isAdminOrOwner.value && currentBaseRole.value === 'owner')

const activeTab = ref<ChannelManageTabKey>(workspace.manageInitialTab || 'general')
const loading = ref(false)
const busy = ref(false)
const notice = ref('')
const error = ref('')

// Channel & admin data
const channel = ref<ChannelDto | null>(null)
const nameDraft = ref('')
const descDraft = ref('')
const regPolicy = ref<RegistrationPolicy>('open')
const transferTargetId = ref('')
const basePolicy = ref<RegistrationPolicy | null>(null)
const members = ref<AdminMemberDto[]>([])
const admissions = ref<AdmissionDto[]>([])
const groups = ref<AdminConversationDto[]>([])
const editingGroup = ref<AdminConversationDto | null>(null)
const editingGroupTitle = ref('')
const editingGroupAvatar = ref('')
const invites = ref<SocialInviteDto[]>([])
const nodes = ref<OfficeNodeDto[]>([])
const newInviteRole = ref<'member' | 'guest' | 'admin'>('member')
const copiedCode = ref('')
let generation = 0
let flashTimer: ReturnType<typeof setTimeout> | undefined
let copyTimer: ReturnType<typeof setTimeout> | undefined

const pendingAdmissions = computed(() => admissions.value.filter((a) => a.status === 'pending'))

interface NavItem {
  key: ChannelManageTabKey
  label: string
  icon: Component
  adminOnly?: boolean
  badge?: number
}

const navGroups = computed<Array<{ title: string; items: NavItem[] }>>(() => [
  {
    title: copy('基础管理', 'Channel'),
    items: [
      { key: 'general' as ChannelManageTabKey, label: copy('概览与设置', 'General'), icon: Settings },
      { key: 'members' as ChannelManageTabKey, label: copy('成员与审批', 'Members'), icon: Users, adminOnly: true, badge: pendingAdmissions.value.length },
      { key: 'groups' as ChannelManageTabKey, label: copy('群聊治理', 'Groups'), icon: MessageSquare, adminOnly: true },
      { key: 'invites' as ChannelManageTabKey, label: copy('邀请与节点', 'Invites & Nodes'), icon: Ticket, adminOnly: true },
    ].filter((it) => !it.adminOnly || isAdminOrOwner.value),
  },
  {
    title: copy('权限与安全', 'Permissions & Safety'),
    items: [
      { key: 'permissions' as ChannelManageTabKey, label: copy('权限与策略', 'Permissions'), icon: Shield, adminOnly: true },
      { key: 'governance' as ChannelManageTabKey, label: copy('封禁 / 审计 / 退出', 'Governance'), icon: ShieldCheck },
    ].filter((it) => !it.adminOnly || isAdminOrOwner.value),
  },
].filter((g) => g.items.length > 0))

const allNavItems = computed(() => navGroups.value.flatMap((g) => g.items))

const activeChannelName = computed(
  () => channel.value?.name || activeChannelEntry.value?.name || workspace.channels[0]?.name || copy('当前频道', 'Channel'),
)

function resetState(): void {
  generation++
  clearTimeout(flashTimer)
  clearTimeout(copyTimer)
  busy.value = loading.value = false
  notice.value = error.value = copiedCode.value = ''
  channel.value = editingGroup.value = null
  nameDraft.value = descDraft.value = transferTargetId.value = ''
  editingGroupTitle.value = editingGroupAvatar.value = ''
  basePolicy.value = null
  newInviteRole.value = 'member'
  members.value = []
  admissions.value = []
  groups.value = []
  invites.value = []
  nodes.value = []
}

function goBack(): void {
  if (!busy.value) emit('close')
}

function requireReceipt(matched: boolean): void {
  if (!matched) throw new Error(copy('服务端未确认该操作，请刷新后核对。', 'Unexpected response. Refresh to verify the change.'))
}

async function loadAll(): Promise<void> {
  if (busy.value || loading.value) return
  const epoch = generation
  loading.value = true
  error.value = notice.value = ''
  try {
    const { channel: next } = await getPrimaryChannel()
    if (epoch !== generation) return
    requireReceipt(!!next?.id && next.id === workspace.activeChannelId)
    if (!channel.value || nameDraft.value === channel.value.name) nameDraft.value = next.name
    if (!channel.value || descDraft.value === channel.value.description) descDraft.value = next.description ?? ''
    channel.value = next
    if (!isAdminOrOwner.value) return
    const [policy, people, pending, catalog, codes, devices] = await Promise.allSettled([
      requestJson<{ policy: RegistrationPolicy }>('/api/v1/admin/registration-policy'),
      requestJson<{ items: AdminMemberDto[] }>('/api/v1/admin/members'),
      requestJson<{ items: AdmissionDto[] }>('/api/v1/admin/admissions'),
      requestJson<{ items: AdminConversationDto[] }>('/api/v1/admin/conversations'),
      listInvites(),
      requestJson<{ items: OfficeNodeDto[] }>('/api/v1/admin/office-bridge/nodes'),
    ])
    if (epoch !== generation) return
    if (policy.status === 'fulfilled' && policy.value.policy) {
      if (!basePolicy.value || regPolicy.value === basePolicy.value) regPolicy.value = policy.value.policy
      basePolicy.value = policy.value.policy
    } else basePolicy.value = null
    members.value = people.status === 'fulfilled' ? people.value.items ?? [] : []
    admissions.value = pending.status === 'fulfilled' ? pending.value.items ?? [] : []
    groups.value = catalog.status === 'fulfilled'
      ? (catalog.value.items ?? []).filter((g) => g.channel_id === next.id && (g.kind === 'group' || g.kind === 'announcement'))
      : []
    invites.value = codes.status === 'fulfilled' ? codes.value.items ?? [] : []
    nodes.value = devices.status === 'fulfilled' ? devices.value.items ?? [] : []
    if ([policy, people, pending, catalog, codes, devices].some((r) => r.status === 'rejected')) {
      error.value = copy('部分管理信息未能加载，请刷新重试。', 'Some settings failed to load. Refresh to retry.')
    }
  } catch (err) {
    if (epoch === generation) error.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (epoch === generation) loading.value = false
  }
}

watch(() => workspace.manageInitialTab, (next) => {
  if (next) activeTab.value = next
})

watch([() => channelScope(activeChannelEntry.value), () => workspace.activeChannelId, () => workspace.selfUserId], () => {
  resetState()
  if (workspace.activeChannelId) void loadAll()
}, { flush: 'sync' })

async function writeChange(action: (isCurrent: () => boolean) => Promise<string>): Promise<void> {
  if (!isAdminOrOwner.value || !channel.value || loading.value || busy.value) return
  const epoch = generation
  const isCurrent = () => generation === epoch && isAdminOrOwner.value
  busy.value = true
  error.value = notice.value = ''
  clearTimeout(flashTimer)
  try {
    const message = await action(isCurrent)
    if (!isCurrent()) return
    notice.value = message
    if (message) flashTimer = setTimeout(() => { notice.value = '' }, 2400)
  } catch (err) {
    if (isCurrent()) error.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (isCurrent()) busy.value = false
  }
}

function saveGeneral(): void {
  const original = channel.value
  if (!original || !nameDraft.value.trim()) return
  const patch: Parameters<typeof patchChannelProfile>[0] = {}
  if (nameDraft.value.trim() !== original.name) patch.name = nameDraft.value.trim()
  if (descDraft.value.trim() !== original.description) patch.description = descDraft.value.trim()
  const policy = basePolicy.value && regPolicy.value !== basePolicy.value ? regPolicy.value : null
  if (!Object.keys(patch).length && !policy) return
  void writeChange(async (current) => {
    if (patch.name !== undefined || patch.description !== undefined) {
      const { channel: saved } = await patchChannelProfile(patch)
      if (!current()) return ''
      requireReceipt(saved?.id === original.id && (patch.name === undefined || saved.name === patch.name) &&
        (patch.description === undefined || saved.description === patch.description))
      channel.value = saved
      nameDraft.value = saved.name
      descDraft.value = saved.description
      workspace.applyChannelDtoUpdate(saved)
    }
    if (policy) {
      const saved = await requestJson<{ policy: RegistrationPolicy }>('/api/v1/admin/registration-policy', {
        method: 'PUT', body: { policy },
      })
      if (!current()) return ''
      requireReceipt(saved?.policy === policy)
      basePolicy.value = policy
    }
    return copy('频道设置已保存', 'Channel settings saved')
  })
}

function setChannelAvatar(value: File | string): void {
  void writeChange(async (current) => {
    const url = typeof value === 'string' ? await workspace.updateActiveChannelIconUrl(value)
      : await workspace.uploadActiveChannelIcon(value, value.type)
    if (current() && channel.value) channel.value.avatar_url = url
    return copy('频道图标已更新', 'Channel icon updated')
  })
}

function transferOwnership(): void {
  const id = transferTargetId.value
  if (!isOwner.value || !members.value.some((m) => m.user_id === id && m.status === 'active' &&
      m.base_role !== 'owner' && m.base_role !== 'guest')) return
  if (!window.confirm(copy('转让频道所有权后，你将变为管理员。确认转让？', 'Transfer ownership and become an admin?'))) return
  void writeChange(async (current) => {
    const ack = await requestJson<{ transferred: boolean; channel_id: string; previous_owner_id: string; new_owner_user_id: string }>(
      '/api/v1/channel/transfer-ownership', { method: 'POST', body: { new_owner_user_id: id } },
    )
    if (!current()) return ''
    requireReceipt(ack?.transferred === true && ack.channel_id === workspace.activeChannelId &&
      ack.previous_owner_id === workspace.selfUserId && ack.new_owner_user_id === id)
    if (channel.value) workspace.applyChannelDtoUpdate({ ...channel.value, owner_user_id: id })
    currentBaseRole.value = 'admin'
    void workspace.refreshDirectory()
    return ''
  })
}

function changeMemberRole(userId: string, role: string): void {
  const member = members.value.find((m) => m.user_id === userId)
  if (!member || member.base_role === 'owner' || userId === workspace.selfUserId ||
      member.base_role === role || !['member', 'admin', 'guest'].includes(role)) return
  void writeChange(async (current) => {
    const saved = await requestJson<AdminMemberDto>(`/api/v1/admin/members/${encodeURIComponent(userId)}`, {
      method: 'PATCH', body: { base_role: role },
    })
    if (!current()) return ''
    requireReceipt(saved?.channel_id === workspace.activeChannelId && saved.user_id === userId && saved.base_role === role)
    Object.assign(member, saved)
    void workspace.refreshDirectory()
    return copy('成员角色已更新', 'Member role updated')
  })
}

function kickMemberDevices(userId: string): void {
  if (userId === workspace.selfUserId || !members.value.some((m) => m.user_id === userId && m.base_role !== 'owner')) return
  if (!window.confirm(copy('确认让该成员的所有设备下线？', 'Disconnect all devices for this member?'))) return
  void writeChange(async () => {
    const ack = await requestJson<KickDevicesResponse>(`/api/v1/admin/members/${encodeURIComponent(userId)}/kick-devices`, { method: 'POST' })
    requireReceipt(ack?.user_id === userId)
    return copy('已强制下线该成员设备', 'Member devices disconnected')
  })
}

function handleAdmission(id: string, approve: boolean): void {
  void writeChange(async (current) => {
    const ack = await requestJson<AdmissionDto>(
      `/api/v1/admin/admissions/${encodeURIComponent(id)}/${approve ? 'approve' : 'reject'}`, { method: 'POST', body: {} },
    )
    if (!current()) return ''
    requireReceipt(ack?.id === id && ack.channel_id === workspace.activeChannelId && ack.status === (approve ? 'approved' : 'rejected'))
    admissions.value = admissions.value.filter((a) => a.id !== id)
    if (approve) {
      void workspace.refreshDirectory()
      const res = await requestJson<{ items: AdminMemberDto[] }>('/api/v1/admin/members')
      if (current()) members.value = res.items ?? []
    }
    return approve ? copy('已批准加入', 'Approved') : copy('已拒绝申请', 'Rejected')
  })
}

function startEditGroup(group: AdminConversationDto): void {
  if (!isAdminOrOwner.value || loading.value || busy.value || editingGroup.value) return
  editingGroup.value = group
  editingGroupTitle.value = group.title
  editingGroupAvatar.value = group.avatar_url ?? ''
  error.value = notice.value = ''
}

function saveGroupEdit(groupId: string): void {
  const group = editingGroup.value
  if (!group || group.id !== groupId || !editingGroupTitle.value.trim()) return
  const patch: PatchConversationRequest = {}
  if (editingGroupTitle.value.trim() !== group.title) patch.title = editingGroupTitle.value.trim()
  if (editingGroupAvatar.value.trim() !== (group.avatar_url ?? '')) patch.avatar_url = editingGroupAvatar.value.trim()
  if (!Object.keys(patch).length) {
    editingGroup.value = null
    return
  }
  updateGroup(group, patch)
}

function setGroupAvatar(group: AdminConversationDto, value: File | string): void {
  if (group.channel_id !== workspace.activeChannelId || !groups.value.includes(group)) return
  void writeChange(async (current) => {
    let url = ''
    if (typeof value === 'string') {
      const updated = await patchConversation(group.id, { avatar_url: value })
      if (!current()) return ''
      requireReceipt(updated.id === group.id && updated.channel_id === group.channel_id)
      Object.assign(group, updated, { avatar_url: updated.avatar_url ?? '' })
      workspace.applyConversationSignal(updated)
      url = updated.avatar_url ?? ''
    } else {
      url = await workspace.uploadGroupAvatar(group.id, value, value.type)
      if (!current()) return ''
      group.avatar_url = url
    }
    if (editingGroup.value?.id === group.id) editingGroupAvatar.value = url
    return url ? copy('群聊头像已更新', 'Group avatar updated') : copy('群聊头像已清除', 'Group avatar cleared')
  })
}

function updateGroup(group: AdminConversationDto, patch: PatchConversationRequest): void {
  if (group.channel_id !== workspace.activeChannelId || !groups.value.includes(group)) return
  void writeChange(async (current) => {
    const updated = await patchConversation(group.id, patch)
    if (!current()) return ''
    requireReceipt(updated.channel_id === group.channel_id && updated.kind === group.kind && updated.updated_at >= group.updated_at)
    Object.assign(group, updated, { avatar_url: updated.avatar_url ?? '' })
    workspace.applyConversationSignal(updated)
    if (patch.archived !== undefined) {
      return patch.archived ? copy('群聊已归档', 'Group archived') : copy('群聊已恢复', 'Group restored')
    }
    editingGroup.value = null
    return copy('群聊已更新', 'Group updated')
  })
}

function deleteGroup(group: AdminConversationDto): void {
  if (editingGroup.value || busy.value || !isAdminOrOwner.value || group.channel_id !== workspace.activeChannelId) return
  if (!window.confirm(copy(`确认解散群聊「${group.title}」？此操作不可恢复。`, `Delete group "${group.title}"? This cannot be undone.`))) return
  void writeChange(async (current) => {
    const deleted = await workspace.dissolveConversation(group.id)
    if (!current()) return ''
    requireReceipt(deleted)
    groups.value = groups.value.filter((item) => item.id !== group.id)
    return copy('群聊已解散', 'Group deleted')
  })
}

function createInvite(): void {
  const role = newInviteRole.value
  void writeChange(async (current) => {
    const invite = await apiCreateInvite({ default_role: role })
    if (!current()) return ''
    requireReceipt(!!invite?.id && invite.channel_id === workspace.activeChannelId && invite.default_role === role)
    invites.value.unshift(invite)
    return copy('邀请码已生成', 'Invite created')
  })
}

function revokeInvite(id: string): void {
  void writeChange(async (current) => {
    const ack = await apiRevokeInvite(id)
    if (!current()) return ''
    requireReceipt(ack?.revoked === true && ack.id === id)
    invites.value = invites.value.filter((invite) => invite.id !== id)
    return copy('邀请码已撤销', 'Invite revoked')
  })
}

async function copyInvite(code: string): Promise<void> {
  const epoch = generation
  try {
    await navigator.clipboard.writeText(code)
    if (epoch !== generation) return
    copiedCode.value = code
    clearTimeout(copyTimer)
    copyTimer = setTimeout(() => { copiedCode.value = '' }, 1500)
  } catch {
    if (epoch === generation) error.value = copy('复制失败，请手动复制。', 'Copy failed. Copy the code manually.')
  }
}

function revokeNode(nodeId: string): void {
  if (!window.confirm(copy('确认撤销该 Office 桌面节点？', 'Revoke this Office desktop node?'))) return
  void writeChange(async (current) => {
    const ack = await requestJson<{ node: OfficeNodeDto }>(`/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}/revoke`, { method: 'POST' })
    if (!current()) return ''
    requireReceipt(ack?.node?.node_id === nodeId)
    nodes.value = nodes.value.filter((node) => node.node_id !== nodeId)
    return copy('节点已撤销', 'Node revoked')
  })
}

const regPolicyOptions = computed(() => [
  { value: 'open', label: copy('开放加入', 'Open') },
  { value: 'invite_only', label: copy('仅限邀请', 'Invite only') },
  { value: 'approval_required', label: copy('需要管理员审批', 'Approval required') },
])

const transferMemberOptions = computed(() => [
  { value: '', label: copy('选择目标成员…', 'Select member…') },
  ...members.value.map((m) => ({
    value: String(m.user_id),
    label: `${String(m.display_name || m.handle || m.user_id)} (${String(m.base_role || 'member')})`,
    disabled: m.base_role === 'owner' || m.base_role === 'guest' || m.status !== 'active',
  })),
])

const memberRoleSelectOptions = computed(() => [
  { value: 'owner', label: copy('拥有者', 'Owner'), disabled: true },
  { value: 'admin', label: copy('管理员', 'Admin') },
  { value: 'member', label: copy('正式成员', 'Member') },
  { value: 'guest', label: copy('访客', 'Guest') },
])

const inviteRoleOptions = computed(() => [
  { value: 'member', label: copy('正式成员', 'Member') },
  { value: 'guest', label: copy('访客', 'Guest') },
  { value: 'admin', label: copy('管理员', 'Admin') },
])

function gVisibilityLabel(vis: unknown): string {
  const v = String(vis || 'members').toLowerCase()
  if (v === 'public') return copy('公开', 'Public')
  if (v === 'private') return copy('私有', 'Private')
  return copy('成员可见', 'Members')
}

onMounted(() => {
  void loadAll()
})

onBeforeUnmount(() => {
  resetState()
})
</script>

<template>
  <section class="cmp-page" data-testid="channel-manage-page">
    <header class="cmp-topbar">
      <div class="cmp-topbar-left">
        <UiButton variant="ghost" size="sm" data-testid="cmp-back-btn" :disabled="busy" @click="goBack">
          <ArrowLeft :size="15" aria-hidden="true" />
          <span>{{ copy('返回', 'Back') }}</span>
        </UiButton>
        <div class="cmp-title-wrap">
          <DenvAvatar
            :id="channel?.id || 'channel'"
            :name="activeChannelName"
            :avatar="channel?.avatar_url || null"
            kind="channel"
            rounded="rounded"
            :size="28"
          />
          <div class="cmp-title-text">
            <h1>{{ copy('频道管理中心', 'Channel Management') }}</h1>
            <span class="cmp-subtitle">{{ activeChannelName }}</span>
          </div>
        </div>
      </div>
      <UiButton variant="outline" size="xs" :disabled="loading || busy || !!editingGroup" @click="loadAll">
        <RefreshCw :size="13" :class="{ 'animate-spin': loading }" aria-hidden="true" />
        <span>{{ copy('刷新', 'Refresh') }}</span>
      </UiButton>
    </header>

    <!-- Mobile horizontal scrollable pill tabs -->
    <nav class="cmp-mobile-tabs" role="tablist" :aria-label="copy('频道管理分区', 'Channel management sections')">
      <button
        v-for="item in allNavItems"
        :key="item.key"
        type="button"
        role="tab"
        :aria-selected="activeTab === item.key"
        class="cmp-mobile-pill"
        :class="{ 'is-active': activeTab === item.key }"
        @click="activeTab = item.key"
      >
        <component :is="item.icon" :size="13" aria-hidden="true" />
        <span>{{ item.label }}</span>
        <span v-if="item.badge" class="cmp-badge">{{ item.badge }}</span>
      </button>
    </nav>

    <div class="cmp-body">
      <!-- Desktop left sidebar navigation -->
      <aside class="cmp-sidebar" :aria-label="copy('频道管理导航', 'Channel management navigation')">
        <div v-for="group in navGroups" :key="group.title" class="cmp-nav-group">
          <div class="cmp-nav-group-title">{{ group.title }}</div>
          <button
            v-for="item in group.items"
            :key="item.key"
            type="button"
            class="cmp-nav-item"
            :class="{ 'is-active': activeTab === item.key }"
            :data-testid="`cmp-tab-${item.key}`"
            @click="activeTab = item.key"
          >
            <component :is="item.icon" :size="14" aria-hidden="true" />
            <span class="cmp-nav-label">{{ item.label }}</span>
            <span v-if="item.badge" class="cmp-badge">{{ item.badge }}</span>
          </button>
        </div>
      </aside>

      <!-- Main content pane -->
      <div class="cmp-content" :aria-busy="loading || busy">
        <div class="cmp-content-inner" :class="{ 'is-wide': activeTab === 'permissions' }">
          <div v-if="error" class="cmp-alert cmp-alert--error" role="alert">{{ error }}</div>
          <div v-else-if="notice" class="cmp-alert cmp-alert--ok" role="status">{{ notice }}</div>

          <div v-if="!isAdminOrOwner" class="cmp-alert cmp-alert--muted">
            {{ copy('当前身份非频道管理员，仅可查看基本信息与管理自己的频道昵称/退出频道。', 'You are not a channel admin. Only basic info, channel nickname, and leaving are available.') }}
          </div>

          <!-- Tab 1: General -->
          <section v-show="activeTab === 'general'" class="cmp-card" :inert="loading || busy || !channel">
            <h2 class="cmp-card-title">{{ copy('概览与基础设置', 'Overview & Settings') }}</h2>
            <div class="cmp-field">
              <label class="cmp-label">{{ copy('频道头像', 'Channel avatar') }}</label>
              <DenvAvatar
                v-if="!isAdminOrOwner"
                :id="channel?.id || 'channel'"
                :name="activeChannelName"
                :avatar="channel?.avatar_url || null"
                kind="channel"
                rounded="rounded"
                :size="56"
              />
              <AvatarUrlEditor
                v-else
                :id="channel?.id || 'channel'"
                :name="activeChannelName"
                :avatar-url="channel?.avatar_url || ''"
                kind="channel"
                rounded="rounded"
                :size="56"
                :busy="busy"
                @save-url="setChannelAvatar"
                @upload-file="setChannelAvatar"
              />
            </div>
            <div class="cmp-field">
              <label class="cmp-label">{{ copy('频道名称', 'Channel name') }}</label>
              <UiInput v-model="nameDraft" :disabled="!isAdminOrOwner || busy" />
            </div>
            <div class="cmp-field">
              <label class="cmp-label">{{ copy('频道简介', 'Description') }}</label>
              <UiTextarea v-model="descDraft" :rows="3" :disabled="!isAdminOrOwner || busy" />
            </div>
            <div v-if="isAdminOrOwner" class="cmp-field">
              <label class="cmp-label">{{ copy('加入策略', 'Join policy') }}</label>
              <UiSelectField v-model="regPolicy" :disabled="!basePolicy || busy" :options="regPolicyOptions" />
            </div>
            <div v-if="isAdminOrOwner" class="cmp-actions">
              <UiButton size="sm" :disabled="busy || !nameDraft.trim()" @click="saveGeneral">
                {{ copy('保存设置', 'Save settings') }}
              </UiButton>
            </div>

            <div v-if="isOwner && members.length > 1" class="cmp-danger-box">
              <div class="cmp-label">{{ copy('转让频道所有权', 'Transfer ownership') }}</div>
              <div class="cmp-row">
                <div style="flex: 1; min-width: 180px;">
                  <UiSelectField v-model="transferTargetId" :options="transferMemberOptions" />
                </div>
                <UiButton variant="outline" size="sm" :disabled="!transferTargetId || busy" @click="transferOwnership">
                  {{ copy('确认转让', 'Transfer') }}
                </UiButton>
              </div>
            </div>
          </section>

          <!-- Tab 2: Members & Admissions -->
          <section v-if="isAdminOrOwner && activeTab === 'members'" :inert="busy || loading" class="cmp-stack">
            <div v-if="pendingAdmissions.length" class="cmp-card">
              <h2 class="cmp-card-title">{{ copy('待审批加入申请', 'Pending Admissions') }} ({{ pendingAdmissions.length }})</h2>
              <div v-for="adm in pendingAdmissions" :key="adm.id" class="cmp-list-row">
                <div class="cmp-row-meta">
                  <strong>{{ adm.display_name || adm.handle || adm.user_id }}</strong>
                  <span class="cmp-muted">{{ adm.email || adm.note || adm.requested_role }}</span>
                </div>
                <div class="cmp-row-actions">
                  <UiButton size="xs" @click="handleAdmission(adm.id, true)">{{ copy('批准', 'Approve') }}</UiButton>
                  <UiButton variant="outline" size="xs" @click="handleAdmission(adm.id, false)">{{ copy('拒绝', 'Reject') }}</UiButton>
                </div>
              </div>
            </div>

            <div class="cmp-card">
              <h2 class="cmp-card-title">{{ copy('频道成员', 'Members') }} ({{ members.length }})</h2>
              <div v-for="m in members" :key="String(m.user_id)" class="cmp-list-row">
                <div class="cmp-row-left">
                  <DenvAvatar
                    :id="String(m.user_id)"
                    :name="String(m.display_name || m.handle || m.user_id)"
                    :avatar="m.avatar_url ? String(m.avatar_url) : null"
                    kind="user"
                    rounded="circle"
                    :size="30"
                  />
                  <div class="cmp-row-meta">
                    <strong>{{ m.display_name || m.handle || m.user_id }}</strong>
                    <span class="cmp-muted">@{{ m.handle || m.user_id }}</span>
                  </div>
                </div>
                <div class="cmp-row-actions">
                  <div style="min-width: 112px;">
                    <UiSelectField
                      :model-value="m.base_role"
                      :disabled="busy || m.base_role === 'owner' || m.user_id === workspace.selfUserId"
                      :options="memberRoleSelectOptions"
                      @update:model-value="(val: string) => changeMemberRole(m.user_id, val)"
                    />
                  </div>
                  <UiButton
                    v-if="m.base_role !== 'owner' && m.user_id !== workspace.selfUserId"
                    variant="ghost"
                    size="xs"
                    :title="copy('强制下线所有设备', 'Kick devices')"
                    @click="kickMemberDevices(String(m.user_id))"
                  >
                    {{ copy('下线', 'Kick') }}
                  </UiButton>
                </div>
              </div>
            </div>
          </section>

          <!-- Tab 3: Groups -->
          <section v-else-if="isAdminOrOwner && activeTab === 'groups'" :inert="busy || loading" class="cmp-stack">
            <div v-if="groups.length === 0" class="cmp-card cmp-muted">{{ copy('暂无群聊', 'No groups yet') }}</div>
            <article v-for="g in groups" :key="g.id" class="cmp-card">
              <div class="cmp-list-row">
                <div class="cmp-row-left">
                  <DenvAvatar
                    :id="String(g.id)"
                    :name="String(g.title || 'Group')"
                    :avatar="g.avatar_url ? String(g.avatar_url) : null"
                    kind="channel"
                    rounded="rounded"
                    :size="32"
                  />
                  <div class="cmp-row-meta">
                    <strong>{{ g.title || g.id }}</strong>
                    <span class="cmp-muted">
                      {{ gVisibilityLabel(g.visibility) }}
                      <template v-if="g.archived"> ({{ copy('已归档', 'archived') }})</template>
                      <template v-if="g.member_count != null"> / {{ g.member_count }} {{ copy('人', 'members') }}</template>
                    </span>
                  </div>
                </div>
                <div class="cmp-row-actions">
                  <UiButton variant="outline" size="xs" :disabled="!!editingGroup || busy" @click="startEditGroup(g)">{{ copy('编辑', 'Edit') }}</UiButton>
                  <UiButton variant="outline" size="xs" :disabled="!!editingGroup || busy" @click="updateGroup(g, { archived: !g.archived })">
                    {{ g.archived ? copy('恢复', 'Restore') : copy('归档', 'Archive') }}
                  </UiButton>
                  <UiButton variant="ghost" size="xs" :disabled="!!editingGroup || busy" :aria-label="copy('解散', 'Delete') + ' ' + g.title" @click="deleteGroup(g)">
                    <Trash2 :size="13" />
                  </UiButton>
                </div>
              </div>

              <div v-if="editingGroup?.id === g.id" class="cmp-inline-edit">
                <div class="cmp-field">
                  <label class="cmp-label">{{ copy('群聊头像', 'Group avatar') }}</label>
                  <AvatarUrlEditor
                    :id="String(g.id)"
                    :name="editingGroupTitle || String(g.title || 'Group')"
                    :avatar-url="editingGroupAvatar"
                    kind="channel"
                    rounded="rounded"
                    :size="40"
                    :busy="busy"
                    @save-url="(url) => setGroupAvatar(g, url)"
                    @upload-file="(file) => setGroupAvatar(g, file)"
                  />
                </div>
                <div class="cmp-field">
                  <label class="cmp-label">{{ copy('群聊名称', 'Group name') }}</label>
                  <UiInput v-model="editingGroupTitle" :placeholder="copy('群名称', 'Group title')" />
                </div>
                <div class="cmp-row-actions">
                  <UiButton size="xs" :disabled="busy || !editingGroupTitle.trim()" @click="saveGroupEdit(g.id)">{{ copy('保存名称', 'Save name') }}</UiButton>
                  <UiButton variant="ghost" size="xs" :disabled="busy" @click="editingGroup = null">{{ copy('完成', 'Done') }}</UiButton>
                </div>
              </div>
            </article>
          </section>

          <!-- Tab 4: Invites & Office Nodes -->
          <section v-else-if="isAdminOrOwner && activeTab === 'invites'" :inert="busy || loading" class="cmp-stack">
            <div class="cmp-card">
              <div class="cmp-row-between">
                <h2 class="cmp-card-title" style="margin:0">{{ copy('生成邀请码', 'Create Invite') }}</h2>
                <div class="cmp-row">
                  <div style="min-width: 120px;">
                    <UiSelectField v-model="newInviteRole" :options="inviteRoleOptions" />
                  </div>
                  <UiButton size="xs" @click="createInvite">{{ copy('生成', 'Generate') }}</UiButton>
                </div>
              </div>
              <div v-for="inv in invites" :key="String(inv.id)" class="cmp-list-row">
                <div class="cmp-row-meta">
                  <code class="cmp-code">{{ inv.code || inv.token }}</code>
                  <span class="cmp-muted">{{ inv.default_role || 'member' }}</span>
                </div>
                <div class="cmp-row-actions">
                  <UiButton variant="ghost" size="xs" :disabled="inv.status !== 'active'" :aria-label="copy('复制邀请码', 'Copy invite')" @click="copyInvite(inv.code || inv.token)">
                    <Check v-if="copiedCode === String(inv.code || inv.token)" :size="12" />
                    <Copy v-else :size="12" />
                  </UiButton>
                  <UiButton v-if="inv.status === 'active'" variant="ghost" size="xs" :aria-label="copy('撤销邀请码', 'Revoke invite')" @click="revokeInvite(inv.id)">
                    <Trash2 :size="12" />
                  </UiButton>
                </div>
              </div>
            </div>

            <div class="cmp-card">
              <div class="cmp-row">
                <Laptop :size="14" aria-hidden="true" />
                <h2 class="cmp-card-title" style="margin:0">{{ copy('已绑定的 Office 桌面节点', 'Bound Office Nodes') }}</h2>
              </div>
              <div v-if="nodes.length === 0" class="cmp-muted">{{ copy('暂无绑定节点', 'No Office nodes bound') }}</div>
              <div v-for="n in nodes" :key="String(n.node_id)" class="cmp-list-row">
                <div class="cmp-row-meta">
                  <strong>{{ n.node_name || n.host_label || n.node_id }}</strong>
                  <span class="cmp-muted">{{ n.node_id }} {{ n.online ? copy('在线', 'online') : copy('离线', 'offline') }}</span>
                </div>
                <UiButton variant="ghost" size="xs" @click="revokeNode(String(n.node_id))">
                  {{ copy('撤销', 'Revoke') }}
                </UiButton>
              </div>
            </div>
          </section>

          <!-- Tab 5: Unified Permissions & Policies (full spacious width) -->
          <section v-if="isAdminOrOwner && activeTab === 'permissions'" class="cmp-stack" data-testid="cmp-permissions-panel">
            <UnifiedPolicyPanel :locale="locale" />
          </section>

          <!-- Tab 6: Governance (Nickname, Kick/Ban, Audit, Leave/Dissolve, Policy Tracer) -->
          <section v-show="activeTab === 'governance'" class="cmp-stack">
            <ChannelP1Controls
              :channel-name="activeChannelName"
              :is-admin="isAdminOrOwner"
              :is-owner="isOwner"
              :members="members"
              @refresh="loadAll"
              @left-or-deleted="goBack"
            />
          </section>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.cmp-page {
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  height: 100%;
  display: flex;
  flex-direction: column;
  background: var(--bg-primary);
  color: var(--text-primary);
  overflow: hidden;
}

.cmp-topbar {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 16px;
  border-bottom: 1px solid var(--border-muted);
  background: var(--surface-section);
}

.cmp-topbar-left {
  display: flex;
  align-items: center;
  gap: 12px;
  min-width: 0;
}

.cmp-title-wrap {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.cmp-title-text {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.cmp-title-text h1 {
  margin: 0;
  font-size: 14px;
  font-weight: 700;
  line-height: 1.25;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.cmp-subtitle {
  font-size: 11.5px;
  color: var(--text-secondary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.cmp-mobile-tabs {
  display: none;
}

.cmp-body {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  overflow: hidden;
}

.cmp-sidebar {
  flex: none;
  width: 216px;
  padding: 14px 10px;
  border-right: 1px solid var(--border-muted);
  background: var(--surface-section);
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.cmp-nav-group {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.cmp-nav-group-title {
  padding: 0 10px 4px;
  font-size: 10.5px;
  font-weight: 700;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--text-muted);
}

.cmp-nav-item {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 8px 10px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12.5px;
  font-weight: 500;
  text-align: left;
  cursor: pointer;
  transition: background-color 120ms ease, color 120ms ease;
}

.cmp-nav-item:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.cmp-nav-item.is-active {
  background: var(--surface-selected);
  color: var(--text-primary);
  font-weight: 600;
}

.cmp-nav-label {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.cmp-badge {
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 10.5px;
  font-weight: 600;
  background: color-mix(in srgb, var(--accent-primary) 18%, transparent);
  color: var(--accent-primary);
}

.cmp-content {
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  overflow-y: auto;
  padding: 20px 24px 40px;
}

.cmp-content-inner {
  max-width: 780px;
  margin: 0 auto;
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.cmp-content-inner.is-wide {
  max-width: 1120px;
}

.cmp-stack {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.cmp-card {
  border: 1px solid var(--border-card);
  border-radius: 12px;
  padding: 16px 18px;
  background: var(--surface-section);
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.cmp-card-title {
  margin: 0;
  font-size: 14px;
  font-weight: 650;
  color: var(--text-primary);
}

.cmp-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.cmp-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
}

.cmp-muted {
  font-size: 12px;
  color: var(--text-secondary);
}

.cmp-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.cmp-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.cmp-row-between {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}

.cmp-list-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 0;
  border-top: 1px solid var(--border-muted);
  flex-wrap: wrap;
}

.cmp-list-row:first-of-type {
  border-top: 0;
  padding-top: 2px;
}

.cmp-row-left {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.cmp-row-meta {
  display: flex;
  flex-direction: column;
  min-width: 0;
  gap: 2px;
}

.cmp-row-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.cmp-inline-edit {
  margin-top: 8px;
  padding: 12px;
  border-radius: 9px;
  border: 1px solid var(--border-muted);
  background: var(--bg-primary);
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.cmp-danger-box {
  margin-top: 8px;
  padding: 12px;
  border-radius: 9px;
  border: 1px solid color-mix(in srgb, var(--accent-danger) 35%, var(--border-muted));
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.cmp-code {
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 12.5px;
  color: var(--text-primary);
}

.cmp-alert {
  padding: 9px 12px;
  border-radius: 9px;
  font-size: 12.5px;
  border: 1px solid var(--border-muted);
}

.cmp-alert--error {
  border-color: color-mix(in srgb, var(--accent-danger) 40%, transparent);
  background: color-mix(in srgb, var(--accent-danger) 10%, transparent);
  color: var(--text-error);
}

.cmp-alert--ok {
  border-color: color-mix(in srgb, var(--accent-primary) 35%, transparent);
  background: color-mix(in srgb, var(--accent-primary) 10%, transparent);
  color: var(--text-primary);
}

.cmp-alert--muted {
  color: var(--text-secondary);
  background: var(--surface-section);
}

@media (max-width: 768px) {
  .cmp-topbar {
    padding: 10px 12px;
  }

  .cmp-sidebar {
    display: none;
  }

  .cmp-mobile-tabs {
    flex: none;
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 8px 12px;
    overflow-x: auto;
    border-bottom: 1px solid var(--border-muted);
    background: var(--surface-section);
    -webkit-overflow-scrolling: touch;
  }

  .cmp-mobile-pill {
    flex: none;
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 6px 11px;
    border-radius: 999px;
    border: 1px solid var(--border-card);
    background: var(--bg-primary);
    color: var(--text-secondary);
    font: inherit;
    font-size: 12px;
    white-space: nowrap;
    cursor: pointer;
  }

  .cmp-mobile-pill.is-active {
    border-color: var(--accent-primary);
    background: color-mix(in srgb, var(--accent-primary) 14%, transparent);
    color: var(--text-primary);
    font-weight: 600;
  }

  .cmp-content {
    padding: 12px 12px 72px;
  }

  .cmp-card {
    padding: 13px 14px;
  }
}
</style>
