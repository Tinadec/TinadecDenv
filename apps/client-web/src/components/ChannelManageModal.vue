<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Check,
  Copy,
  Laptop,
  MessageSquare,
  RefreshCw,
  Settings,
  Ticket,
  Trash2,
  Users,
  X,
} from '@lucide/vue'
import { DenvAvatar } from '@denv/chat-kit'
import { UiButton, UiInput, UiSelectField, UiTextarea } from '@denv/tinadec-ui/ui'
import AvatarUrlEditor from './settings/AvatarUrlEditor.vue'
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
} from '../lib/realApi'

interface AdmissionItem {
  id: string
  user_id?: string
  handle?: string
  display_name?: string
  email?: string
  note?: string
  requested_role?: string
  status: string
}
import { currentBaseRole } from '../lib/sessionBoot'
import { useWorkspaceStore } from '../stores/workspace'

type TabKey = 'general' | 'members' | 'groups' | 'invites'

const props = defineProps<{
  open: boolean
  channelName?: string
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const workspace = useWorkspaceStore()

const isOwner = computed(() => currentBaseRole.value === 'owner')
const isAdminOrOwner = computed(
  () => currentBaseRole.value === 'owner' || currentBaseRole.value === 'admin',
)

const activeTab = ref<TabKey>('general')
const loading = ref(false)
const busy = ref(false)
const notice = ref('')
const error = ref('')

// Tab 1: General
const channel = ref<ChannelDto | null>(null)
const nameDraft = ref('')
const descDraft = ref('')
const regPolicy = ref<RegistrationPolicy>('open')
const transferTargetId = ref('')

// Tab 2: Members & Admissions
const members = ref<Array<Record<string, unknown>>>([])
const admissions = ref<AdmissionItem[]>([])

// Tab 3: Groups
const groups = ref<Array<Record<string, unknown>>>([])
const editingGroupId = ref<string | null>(null)
const editingGroupTitle = ref('')
const editingGroupAvatar = ref('')

// Tab 4: Invites & Nodes
const invites = ref<Array<Record<string, unknown>>>([])
const nodes = ref<Array<Record<string, unknown>>>([])
const newInviteRole = ref<'member' | 'guest' | 'admin'>('member')
const copiedCode = ref('')

function setFlash(msg: string): void {
  notice.value = msg
  error.value = ''
  setTimeout(() => {
    if (notice.value === msg) notice.value = ''
  }, 2400)
}

async function loadAll(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const chRes = await getPrimaryChannel()
    channel.value = chRes.channel
    nameDraft.value = chRes.channel.name || ''
    descDraft.value = chRes.channel.description || ''
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }

  if (isAdminOrOwner.value) {
    await Promise.allSettled([
      requestJson<{ policy?: RegistrationPolicy }>('/api/v1/admin/registration-policy').then((r) => {
        if (r?.policy) regPolicy.value = r.policy
      }),
      requestJson<{ items?: Array<Record<string, unknown>> }>('/api/v1/admin/members').then((r) => {
        members.value = r.items ?? []
      }),
      requestJson<{ items?: AdmissionItem[] }>('/api/v1/admin/admissions').then((r) => {
        admissions.value = r.items ?? []
      }),
      requestJson<{ items?: Array<Record<string, unknown>> }>('/api/v1/admin/conversations').then((r) => {
        groups.value = (r.items ?? []).filter((g) => g.kind !== 'agent_dm' && g.kind !== 'member_dm')
      }),
      listInvites().then((r) => {
        invites.value = (r.items ?? []) as unknown as Array<Record<string, unknown>>
      }),
      requestJson<{ items?: Array<Record<string, unknown>> }>('/api/v1/admin/office-bridge/nodes').then((r) => {
        nodes.value = r.items ?? []
      }),
    ])
  }
  loading.value = false
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      notice.value = ''
      error.value = ''
      void loadAll()
    }
  },
)

async function saveGeneral(): Promise<void> {
  if (busy.value || !nameDraft.value.trim()) return
  busy.value = true
  error.value = ''
  try {
    const res = await patchChannelProfile({
      name: nameDraft.value.trim(),
      description: descDraft.value.trim(),
    })
    channel.value = res.channel
    workspace.applyChannelDtoUpdate(res.channel)
    if (isAdminOrOwner.value) {
      await requestJson('/api/v1/admin/registration-policy', {
        method: 'PUT',
        body: { policy: regPolicy.value },
      })
    }
    setFlash(copy('频道设置已保存', 'Channel settings saved'))
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function saveChannelAvatarUrl(url: string): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    const res = await patchChannelProfile({ avatar_url: url })
    channel.value = res.channel
    workspace.applyChannelDtoUpdate(res.channel)
    setFlash(copy('频道图标已更新', 'Channel icon updated'))
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function handleChannelAvatarFile(file: File): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await workspace.uploadActiveChannelIcon(file, file.type)
    const chRes = await getPrimaryChannel()
    channel.value = chRes.channel
    setFlash(copy('频道图标已上传', 'Channel icon uploaded'))
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function transferOwnership(): Promise<void> {
  if (!transferTargetId.value || busy.value) return
  if (!window.confirm(copy('确认将频道所有权转让给该成员？你将变为管理员。', 'Transfer channel ownership to this member? You will become an admin.'))) {
    return
  }
  busy.value = true
  error.value = ''
  try {
    await requestJson('/api/v1/channel/transfer-ownership', {
      method: 'POST',
      body: { new_owner_user_id: transferTargetId.value },
    })
    transferTargetId.value = ''
    setFlash(copy('所有权已转让', 'Ownership transferred'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function changeMemberRole(userId: string, role: string): Promise<void> {
  error.value = ''
  try {
    await requestJson(`/api/v1/admin/members/${encodeURIComponent(userId)}`, {
      method: 'PATCH',
      body: { base_role: role },
    })
    setFlash(copy('成员角色已更新', 'Member role updated'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

async function kickMemberDevices(userId: string): Promise<void> {
  error.value = ''
  try {
    await requestJson(`/api/v1/admin/members/${encodeURIComponent(userId)}/kick-devices`, {
      method: 'POST',
    })
    setFlash(copy('已强制下线该成员设备', 'Member devices disconnected'))
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

async function handleAdmission(id: string, approve: boolean): Promise<void> {
  error.value = ''
  try {
    await requestJson(
      `/api/v1/admin/admissions/${encodeURIComponent(id)}/${approve ? 'approve' : 'reject'}`,
      { method: 'POST' },
    )
    setFlash(approve ? copy('已批准加入', 'Approved') : copy('已拒绝申请', 'Rejected'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

function startEditGroup(g: Record<string, unknown>): void {
  editingGroupId.value = String(g.id)
  editingGroupTitle.value = String(g.title || '')
  editingGroupAvatar.value = String(g.avatar_url || '')
}

async function saveGroupEdit(groupId: string): Promise<void> {
  error.value = ''
  try {
    await patchConversation(groupId, {
      title: editingGroupTitle.value.trim(),
      avatar_url: editingGroupAvatar.value.trim(),
    })
    editingGroupId.value = null
    setFlash(copy('群聊已更新', 'Group updated'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

async function toggleGroupArchive(g: Record<string, unknown>): Promise<void> {
  error.value = ''
  const next = !Boolean(g.archived)
  try {
    await requestJson(`/api/v1/conversations/${encodeURIComponent(String(g.id))}`, {
      method: 'PATCH',
      body: { archived: next },
    })
    setFlash(next ? copy('群聊已归档', 'Group archived') : copy('群聊已恢复', 'Group restored'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

async function deleteGroup(g: Record<string, unknown>): Promise<void> {
  if (!window.confirm(copy(`确认解散并删除群聊「${g.title}」？此操作不可恢复。`, `Delete group "${g.title}"? This cannot be undone.`))) {
    return
  }
  error.value = ''
  try {
    await requestJson(`/api/v1/conversations/${encodeURIComponent(String(g.id))}`, {
      method: 'DELETE',
    })
    setFlash(copy('群聊已解散', 'Group deleted'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

async function createInvite(): Promise<void> {
  error.value = ''
  try {
    await apiCreateInvite({ default_role: newInviteRole.value })
    setFlash(copy('邀请码已生成', 'Invite created'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

async function revokeInvite(id: string): Promise<void> {
  error.value = ''
  try {
    await apiRevokeInvite(id)
    setFlash(copy('邀请码已撤销', 'Invite revoked'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
}

async function copyInvite(code: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(code)
    copiedCode.value = code
    setTimeout(() => {
      if (copiedCode.value === code) copiedCode.value = ''
    }, 1500)
  } catch {
    // ignore
  }
}

async function revokeNode(nodeId: string): Promise<void> {
  if (!window.confirm(copy('确认撤销该 Office 桌面节点？', 'Revoke this Office desktop node?'))) return
  error.value = ''
  try {
    await requestJson(`/api/v1/admin/office-bridge/nodes/${encodeURIComponent(nodeId)}/revoke`, {
      method: 'POST',
    })
    setFlash(copy('节点已撤销', 'Node revoked'))
    await loadAll()
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err)
  }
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
    disabled: m.base_role === 'owner' || m.base_role === 'guest',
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

function onKeydown(e: KeyboardEvent): void {
  if (e.key === 'Escape' && props.open) {
    if (document.querySelector('[role="listbox"]')) return
    emit('close')
  }
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))

function gVisibilityLabel(vis: unknown): string {
  const v = String(vis || 'members').toLowerCase()
  if (v === 'public') return copy('公开', 'Public')
  if (v === 'private') return copy('私有', 'Private')
  return copy('成员可见', 'Members')
}

const pendingAdmissions = computed(() => admissions.value.filter((a) => a.status === 'pending'))
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      class="cmm-backdrop"
      data-testid="channel-manage-modal"
      @click.self="emit('close')"
    >
      <div class="cmm-dialog" role="dialog" aria-modal="true">
        <header class="cmm-head">
          <div class="cmm-title-row">
            <Settings :size="16" aria-hidden="true" />
            <h2>{{ copy('频道管理', 'Channel Management') }}</h2>
            <span v-if="channel?.name || channelName" class="cmm-sub">{{ channel?.name || channelName }}</span>
          </div>
          <div class="cmm-head-actions">
            <UiButton variant="ghost" size="xs" :disabled="loading" :aria-label="copy('刷新', 'Refresh')" @click="loadAll">
              <RefreshCw :size="13" :class="{ 'animate-spin': loading }" />
            </UiButton>
            <UiButton variant="ghost" size="xs" :aria-label="copy('关闭', 'Close')" @click="emit('close')">
              <X :size="15" />
            </UiButton>
          </div>
        </header>

        <nav class="cmm-tabs" role="tablist">
          <button type="button" class="cmm-tab" :class="{ 'is-active': activeTab === 'general' }" @click="activeTab = 'general'">
            <Settings :size="13" /><span>{{ copy('概览与设置', 'General') }}</span>
          </button>
          <button v-if="isAdminOrOwner" type="button" class="cmm-tab" :class="{ 'is-active': activeTab === 'members' }" @click="activeTab = 'members'">
            <Users :size="13" /><span>{{ copy('成员与审批', 'Members') }}</span>
            <span v-if="pendingAdmissions.length" class="cmm-badge">{{ pendingAdmissions.length }}</span>
          </button>
          <button v-if="isAdminOrOwner" type="button" class="cmm-tab" :class="{ 'is-active': activeTab === 'groups' }" @click="activeTab = 'groups'">
            <MessageSquare :size="13" /><span>{{ copy('群聊治理', 'Groups') }}</span>
          </button>
          <button v-if="isAdminOrOwner" type="button" class="cmm-tab" :class="{ 'is-active': activeTab === 'invites' }" @click="activeTab = 'invites'">
            <Ticket :size="13" /><span>{{ copy('邀请与节点', 'Invites & Nodes') }}</span>
          </button>
        </nav>

        <div class="cmm-body">
          <div v-if="error" class="cmm-alert cmm-alert--error" role="alert">{{ error }}</div>
          <div v-else-if="notice" class="cmm-alert cmm-alert--ok" role="status">{{ notice }}</div>

          <div v-if="!isAdminOrOwner" class="cmm-alert cmm-alert--muted">
            {{ copy('当前身份非频道管理员，仅可查看基本信息。', 'You do not have channel admin permissions.') }}
          </div>

          <!-- Tab 1: General -->
          <section v-if="activeTab === 'general'" class="cmm-section">
            <AvatarUrlEditor
              :id="channel?.id || 'channel'"
              :name="channel?.name || channelName || 'Channel'"
              :avatar-url="channel?.avatar_url || ''"
              kind="channel"
              rounded="rounded"
              :size="48"
              :busy="busy"
              @save-url="saveChannelAvatarUrl"
              @upload-file="handleChannelAvatarFile"
            />
            <div class="cmm-field">
              <label class="cmm-label">{{ copy('频道名称', 'Channel name') }}</label>
              <UiInput v-model="nameDraft" :disabled="!isAdminOrOwner || busy" />
            </div>
            <div class="cmm-field">
              <label class="cmm-label">{{ copy('频道简介', 'Description') }}</label>
              <UiTextarea v-model="descDraft" :rows="2" :disabled="!isAdminOrOwner || busy" />
            </div>
            <div v-if="isAdminOrOwner" class="cmm-field">
              <label class="cmm-label">{{ copy('加入策略', 'Join policy') }}</label>
              <UiSelectField v-model="regPolicy" :options="regPolicyOptions" />
            </div>
            <div v-if="isAdminOrOwner" class="cmm-actions">
              <UiButton size="sm" :disabled="busy" @click="saveGeneral">
                {{ copy('保存设置', 'Save settings') }}
              </UiButton>
            </div>

            <div v-if="isOwner && members.length > 1" class="cmm-danger-box">
              <div class="cmm-label">{{ copy('转让频道所有权', 'Transfer ownership') }}</div>
              <div class="cmm-row">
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
          <section v-else-if="activeTab === 'members'" class="cmm-section">
            <div v-if="pendingAdmissions.length" class="cmm-subcard">
              <div class="cmm-label">{{ copy('待审批加入申请', 'Pending Admissions') }}</div>
              <div v-for="adm in pendingAdmissions" :key="adm.id" class="cmm-list-row">
                <div class="cmm-row-meta">
                  <strong>{{ adm.display_name || adm.handle || adm.user_id }}</strong>
                  <span class="cmm-muted">{{ adm.email || adm.note || adm.requested_role }}</span>
                </div>
                <div class="cmm-row-actions">
                  <UiButton size="xs" @click="handleAdmission(adm.id, true)">{{ copy('批准', 'Approve') }}</UiButton>
                  <UiButton variant="outline" size="xs" @click="handleAdmission(adm.id, false)">{{ copy('拒绝', 'Reject') }}</UiButton>
                </div>
              </div>
            </div>

            <div v-for="m in members" :key="String(m.user_id)" class="cmm-list-row">
              <div class="cmm-row-left">
                <DenvAvatar
                  :id="String(m.user_id)"
                  :name="String(m.display_name || m.handle || m.user_id)"
                  :avatar="m.avatar_url ? String(m.avatar_url) : null"
                  kind="user"
                  rounded="circle"
                  :size="28"
                />
                <div class="cmm-row-meta">
                  <strong>{{ m.display_name || m.handle || m.user_id }}</strong>
                  <span class="cmm-muted">@{{ m.handle || m.user_id }}</span>
                </div>
              </div>
              <div class="cmm-row-actions">
                <div style="min-width: 112px;">
                  <UiSelectField
                    :value="String(m.base_role || 'member')"
                    :disabled="m.base_role === 'owner'"
                    :options="memberRoleSelectOptions"
                    @change="(val: string) => changeMemberRole(String(m.user_id), val)"
                  />
                </div>
                <UiButton
                  v-if="m.base_role !== 'owner'"
                  variant="ghost"
                  size="xs"
                  :title="copy('强制下线所有设备', 'Kick devices')"
                  @click="kickMemberDevices(String(m.user_id))"
                >
                  {{ copy('下线', 'Kick') }}
                </UiButton>
              </div>
            </div>
          </section>

          <!-- Tab 3: Groups -->
          <section v-else-if="activeTab === 'groups'" class="cmm-section">
            <div v-if="groups.length === 0" class="cmm-muted">{{ copy('暂无群聊', 'No groups yet') }}</div>
            <article v-for="g in groups" :key="String(g.id)" class="cmm-subcard">
              <div class="cmm-list-row">
                <div class="cmm-row-left">
                  <DenvAvatar
                    :id="String(g.id)"
                    :name="String(g.title || 'Group')"
                    :avatar="g.avatar_url ? String(g.avatar_url) : null"
                    kind="channel"
                    rounded="rounded"
                    :size="30"
                  />
                  <div class="cmm-row-meta">
                    <strong>{{ g.title || g.id }}</strong>
                    <span class="cmm-muted">
                      {{ gVisibilityLabel(g.visibility) }}
                      {{ g.archived ? ` · ${copy('已归档', 'archived')}` : '' }}
                      {{ g.member_count != null ? ` · ${g.member_count} ${copy('人', 'members')}` : '' }}
                    </span>
                  </div>
                </div>
                <div class="cmm-row-actions">
                  <UiButton variant="outline" size="xs" @click="startEditGroup(g)">{{ copy('编辑', 'Edit') }}</UiButton>
                  <UiButton variant="outline" size="xs" @click="toggleGroupArchive(g)">
                    {{ g.archived ? copy('恢复', 'Restore') : copy('归档', 'Archive') }}
                  </UiButton>
                  <UiButton variant="ghost" size="xs" @click="deleteGroup(g)">
                    <Trash2 :size="13" />
                  </UiButton>
                </div>
              </div>

              <div v-if="editingGroupId === String(g.id)" class="cmm-inline-edit">
                <UiInput v-model="editingGroupTitle" :placeholder="copy('群名称', 'Group title')" />
                <UiInput v-model="editingGroupAvatar" type="url" :placeholder="copy('群头像图片链接（https://...）', 'Group avatar URL')" />
                <div class="cmm-row-actions">
                  <UiButton size="xs" @click="saveGroupEdit(String(g.id))">{{ copy('保存', 'Save') }}</UiButton>
                  <UiButton variant="ghost" size="xs" @click="editingGroupId = null">{{ copy('取消', 'Cancel') }}</UiButton>
                </div>
              </div>
            </article>
          </section>

          <!-- Tab 4: Invites & Office Nodes -->
          <section v-else-if="activeTab === 'invites'" class="cmm-section">
            <div class="cmm-subcard">
              <div class="cmm-row">
                <span class="cmm-label">{{ copy('生成邀请码', 'Create invite') }}</span>
                <div style="min-width: 120px;">
                  <UiSelectField v-model="newInviteRole" :options="inviteRoleOptions" />
                </div>
                <UiButton size="xs" @click="createInvite">{{ copy('生成', 'Generate') }}</UiButton>
              </div>
              <div v-for="inv in invites" :key="String(inv.id)" class="cmm-list-row">
                <div class="cmm-row-meta">
                  <code class="cmm-code">{{ inv.code || inv.token }}</code>
                  <span class="cmm-muted">{{ inv.default_role || 'member' }}</span>
                </div>
                <div class="cmm-row-actions">
                  <UiButton variant="ghost" size="xs" @click="copyInvite(String(inv.code || inv.token))">
                    <Check v-if="copiedCode === String(inv.code || inv.token)" :size="12" />
                    <Copy v-else :size="12" />
                  </UiButton>
                  <UiButton variant="ghost" size="xs" @click="revokeInvite(String(inv.id))">
                    <Trash2 :size="12" />
                  </UiButton>
                </div>
              </div>
            </div>

            <div class="cmm-subcard">
              <div class="cmm-row">
                <Laptop :size="13" />
                <span class="cmm-label">{{ copy('已绑定的 Office 桌面节点', 'Bound Office Nodes') }}</span>
              </div>
              <div v-if="nodes.length === 0" class="cmm-muted">{{ copy('暂无绑定节点', 'No Office nodes bound') }}</div>
              <div v-for="n in nodes" :key="String(n.node_id)" class="cmm-list-row">
                <div class="cmm-row-meta">
                  <strong>{{ n.node_name || n.host_label || n.node_id }}</strong>
                  <span class="cmm-muted">{{ n.node_id }} {{ n.online ? copy('在线', 'online') : copy('离线', 'offline') }}</span>
                </div>
                <UiButton variant="ghost" size="xs" @click="revokeNode(String(n.node_id))">
                  {{ copy('撤销', 'Revoke') }}
                </UiButton>
              </div>
            </div>
          </section>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.cmm-backdrop {
  position: fixed;
  inset: 0;
  z-index: 980;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(0, 0, 0, 0.56);
  backdrop-filter: blur(8px);
  padding: 16px;
}
.cmm-dialog {
  width: 100%;
  max-width: 720px;
  max-height: 86vh;
  display: flex;
  flex-direction: column;
  background: var(--bg-primary);
  color: var(--text-primary);
  border: 1px solid var(--border-default, var(--border-card));
  border-radius: 12px;
  box-shadow: 0 24px 64px rgba(0, 0, 0, 0.35);
  overflow: hidden;
}
.cmm-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 14px 18px;
  border-bottom: 1px solid var(--border-card);
}
.cmm-title-row {
  display: flex;
  align-items: center;
  gap: 8px;
}
.cmm-title-row h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}
.cmm-sub {
  font-size: 12px;
  color: var(--text-muted);
}
.cmm-head-actions {
  display: flex;
  gap: 4px;
}
.cmm-tabs {
  display: flex;
  gap: 4px;
  padding: 8px 14px;
  border-bottom: 1px solid var(--border-card);
  overflow-x: auto;
}
.cmm-tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  border-radius: 6px;
  border: 0;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12.5px;
  cursor: pointer;
  white-space: nowrap;
}
.cmm-tab.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  font-weight: 600;
}
.cmm-badge {
  background: var(--accent-primary, #0d64f4);
  color: #fff;
  border-radius: 999px;
  font-size: 10px;
  padding: 1px 6px;
}
.cmm-body {
  flex: 1;
  overflow-y: auto;
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.cmm-section {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.cmm-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.cmm-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary);
}
.cmm-actions {
  display: flex;
  justify-content: flex-end;
}
.cmm-danger-box,
.cmm-subcard {
  border: 1px solid var(--border-default, var(--border-card));
  background: var(--bg-secondary);
  border-radius: 8px;
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.cmm-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.cmm-list-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 6px 0;
  border-bottom: 1px solid var(--border-card);
}
.cmm-list-row:last-child {
  border-bottom: 0;
}
.cmm-row-left {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.cmm-row-meta {
  display: flex;
  flex-direction: column;
  min-width: 0;
  font-size: 13px;
}
.cmm-row-actions {
  display: flex;
  align-items: center;
  gap: 6px;
}
.cmm-inline-edit {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-top: 8px;
  border-top: 1px dashed var(--border-card);
}
.cmm-muted {
  font-size: 12px;
  color: var(--text-muted);
}
.cmm-code {
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
  font-size: 12.5px;
}
.cmm-alert {
  padding: 8px 12px;
  border-radius: 6px;
  font-size: 12.5px;
}
.cmm-alert--error {
  background: rgba(220, 38, 38, 0.12);
  color: var(--accent-danger, #dc2626);
}
.cmm-alert--ok {
  background: color-mix(in srgb, var(--accent-primary, #0d64f4) 12%, transparent);
  color: var(--accent-primary, #0d64f4);
}
.cmm-alert--muted {
  background: var(--surface-raised);
  color: var(--text-secondary);
}
</style>
