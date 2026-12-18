<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  ClipboardCheck,
  KeyRound,
  LogOut,
  Plus,
  RefreshCw,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Tag,
  UserPlus,
  Users,
  X,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiCheckbox,
  UiInput,
  UiSelectField,
  UiSwitch,
  UiTabs,
} from '@denv/tinadec-ui/ui'
import type { BaseRole, RoleTagDto } from '@denv/ui-core/generated/contracts.gen'
import {
  formatApiError,
  type AdminMemberItem,
  type AdmissionItem,
  type RegistrationPolicyMode,
} from '@/lib/api'
import { settlePanelLoads, shouldShowEmptyState } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const activeTab = ref<'roster' | 'admissions'>('roster')
const loading = ref(false)
const membersLoaded = ref(false)
const membersLoadFailed = ref(false)
const admissionsLoaded = ref(false)
const admissionsLoadFailed = ref(false)
const savingPolicy = ref(false)
const creatingMember = ref(false)
const patchingMemberId = ref<string | null>(null)
const kickingMemberId = ref<string | null>(null)
const savingTagsMemberId = ref<string | null>(null)
const decidingAdmissionId = ref<string | null>(null)

const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const members = ref<AdminMemberItem[]>([])
const roles = ref<RoleTagDto[]>([])
const admissions = ref<AdmissionItem[]>([])
const registrationPolicy = ref<RegistrationPolicyMode>('invite_only')
const policyUpdatedAt = ref<number | undefined>(undefined)

// Roster filters
const searchQuery = ref('')
const roleFilter = ref('all')
const statusFilter = ref('all')

// Admissions filter & per-item approval role/reason
const admissionStatusFilter = ref<'pending' | 'approved' | 'rejected' | 'all'>('pending')
const approvalRoles = ref<Record<string, BaseRole>>({})
const decisionReasons = ref<Record<string, string>>({})

// Create member modal
const createModalOpen = ref(false)
const newHandle = ref('')
const newDisplayName = ref('')
const newEmail = ref('')
const newPassword = ref('')
const newBaseRole = ref<BaseRole>('member')
const newRoleTagIds = ref<string[]>([])

// Assign role tags modal
const tagsModalMember = ref<AdminMemberItem | null>(null)
const editingTagIds = ref<string[]>([])

// Kick devices confirmation modal
const kickModalMember = ref<AdminMemberItem | null>(null)

const roleFilterOptions = [
  { value: 'all', label: '全部基础角色' },
  { value: 'owner', label: 'Owner' },
  { value: 'admin', label: 'Admin' },
  { value: 'member', label: 'Member' },
  { value: 'guest', label: 'Guest' },
] as const

const statusFilterOptions = [
  { value: 'all', label: '全部状态' },
  { value: 'active', label: '正常启用 (active)' },
  { value: 'suspended', label: '已停用 (suspended)' },
] as const

const assignableRoleOptions = [
  { value: 'admin', label: '管理员 (admin)' },
  { value: 'member', label: '正式成员 (member)' },
  { value: 'guest', label: '受限访客 (guest)' },
] as const

const admissionStatusOptions = [
  { value: 'pending', label: '待审批 (pending)' },
  { value: 'approved', label: '已通过 (approved)' },
  { value: 'rejected', label: '已拒绝 (rejected)' },
  { value: 'all', label: '全部记录' },
] as const

const POLICY_OPTIONS: ReadonlyArray<{
  value: RegistrationPolicyMode
  title: string
  desc: string
}> = [
  {
    value: 'open',
    title: '开放注册',
    desc: '任何人可直接注册并立即加入当前自托管组织。',
  },
  {
    value: 'invite_only',
    title: '仅限邀请',
    desc: '必须持有有效邀请链接或 6 位邀请码才可注册加入。',
  },
  {
    value: 'approval_required',
    title: '需管理员审批',
    desc: '新成员提交注册申请后进入准入队列，需管理员人工通过。',
  },
]

const pendingCount = computed(
  () => admissions.value.filter((a) => a.status === 'pending').length,
)

const filteredMembers = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return members.value.filter((m) => {
    if (roleFilter.value !== 'all' && m.base_role !== roleFilter.value) return false
    const st = m.status ?? 'active'
    if (statusFilter.value !== 'all' && st !== statusFilter.value) return false
    if (!q) return true
    return (
      (m.display_name || '').toLowerCase().includes(q) ||
      (m.handle || '').toLowerCase().includes(q) ||
      (m.email || '').toLowerCase().includes(q) ||
      m.user_id.toLowerCase().includes(q)
    )
  })
})

const filteredAdmissions = computed(() => {
  if (admissionStatusFilter.value === 'all') return admissions.value
  return admissions.value.filter((a) => a.status === admissionStatusFilter.value)
})

function setStatus(ok: string | null, err: string | null): void {
  feedbackOk.value = ok
  feedbackError.value = err
}

function formatTime(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

function roleTagName(roleId: string): string {
  return roles.value.find((r) => r.id === roleId)?.name ?? roleId.slice(0, 10)
}

function roleTagColor(roleId: string): string {
  return roles.value.find((r) => r.id === roleId)?.color_hex || '#71717a'
}

async function loadAll(): Promise<void> {
  loading.value = true
  feedbackError.value = null
  let membersOk = false
  let admissionsOk = false
  try {
    const outcome = await settlePanelLoads([
      {
        label: '组织成员名录',
        run: () => store.api.listMembers(),
        onSuccess: (membersRes) => {
          members.value = membersRes.items ?? []
          membersLoaded.value = true
          membersOk = true
        },
      },
      {
        label: '角色标签列表',
        run: () => store.api.listRoles(),
        onSuccess: (rolesRes) => {
          roles.value = rolesRes.items ?? []
        },
      },
      {
        label: '注册准入策略',
        run: () => store.api.getRegistrationPolicy(),
        onSuccess: (policyRes) => {
          registrationPolicy.value = policyRes.policy ?? 'invite_only'
          policyUpdatedAt.value = policyRes.updated_at
        },
      },
      {
        label: '入站准入审批队列',
        run: () => store.api.listAdmissions(),
        onSuccess: (admissionsRes) => {
          admissions.value = admissionsRes.items ?? []
          admissionsLoaded.value = true
          admissionsOk = true
          const nextRoles: Record<string, BaseRole> = { ...approvalRoles.value }
          for (const adm of admissions.value) {
            if (!nextRoles[adm.id]) {
              nextRoles[adm.id] =
                adm.requested_role && adm.requested_role !== 'owner'
                  ? adm.requested_role
                  : 'member'
            }
          }
          approvalRoles.value = nextRoles
          store.pendingAdmissionsCount = admissions.value.filter(
            (a) => a.status === 'pending',
          ).length
        },
      },
    ])
    membersLoadFailed.value = !membersOk
    admissionsLoadFailed.value = !admissionsOk
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
  } finally {
    loading.value = false
  }
}

const showMembersEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: membersLoaded.value,
    hasError: membersLoadFailed.value,
    itemCount: filteredMembers.value.length,
  }),
)

const showAdmissionsEmpty = computed(() =>
  shouldShowEmptyState({
    loading: loading.value,
    loaded: admissionsLoaded.value,
    hasError: admissionsLoadFailed.value,
    itemCount: filteredAdmissions.value.length,
  }),
)

async function handlePolicyChange(next: RegistrationPolicyMode): Promise<void> {
  if (savingPolicy.value || next === registrationPolicy.value) return
  savingPolicy.value = true
  setStatus(null, null)
  try {
    const res = await store.api.putRegistrationPolicy(next)
    registrationPolicy.value = res.policy
    policyUpdatedAt.value = res.updated_at
    const label = POLICY_OPTIONS.find((p) => p.value === res.policy)?.title ?? res.policy
    setStatus(`组织注册与准入策略已切换为「${label}」。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    savingPolicy.value = false
  }
}

function toggleNewMemberTag(roleId: string, checked: boolean): void {
  const set = new Set(newRoleTagIds.value)
  if (checked) set.add(roleId)
  else set.delete(roleId)
  newRoleTagIds.value = [...set]
}

async function handleCreateMember(): Promise<void> {
  if (!newHandle.value.trim() || !newEmail.value.trim() || !newPassword.value) {
    setStatus(null, '请完整填写成员用户名 (Handle)、邮箱和初始密码。')
    return
  }
  creatingMember.value = true
  setStatus(null, null)
  try {
    const created = await store.api.createMember({
      handle: newHandle.value.trim(),
      email: newEmail.value.trim(),
      password: newPassword.value,
      display_name: newDisplayName.value.trim() || newHandle.value.trim(),
      base_role: newBaseRole.value,
      role_tag_ids: newRoleTagIds.value.length > 0 ? newRoleTagIds.value : undefined,
    })
    members.value = [created, ...members.value]
    newHandle.value = ''
    newDisplayName.value = ''
    newEmail.value = ''
    newPassword.value = ''
    newBaseRole.value = 'member'
    newRoleTagIds.value = []
    createModalOpen.value = false
    setStatus(`已添加成员「${created.display_name || created.handle}」(@${created.handle})。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    creatingMember.value = false
  }
}

async function handleToggleMemberEnabled(member: AdminMemberItem, enabled: boolean): Promise<void> {
  patchingMemberId.value = member.user_id
  setStatus(null, null)
  try {
    const updated = await store.api.patchMember(member.user_id, {
      status: enabled ? 'active' : 'suspended',
      disabled: !enabled,
    })
    members.value = members.value.map((m) =>
      m.user_id === member.user_id ? { ...m, ...updated } : m,
    )
    setStatus(
      enabled
        ? `已恢复成员「${member.display_name || member.handle}」的账号访问。`
        : `已停用成员「${member.display_name || member.handle}」的账号。`,
      null,
    )
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    patchingMemberId.value = null
  }
}

async function handleChangeBaseRole(member: AdminMemberItem, nextRole: string): Promise<void> {
  if (nextRole === member.base_role) return
  patchingMemberId.value = member.user_id
  setStatus(null, null)
  try {
    const updated = await store.api.patchMember(member.user_id, {
      base_role: nextRole as BaseRole,
    })
    members.value = members.value.map((m) =>
      m.user_id === member.user_id ? { ...m, ...updated } : m,
    )
    setStatus(
      `已将成员「${member.display_name || member.handle}」的基础角色调整为 ${nextRole}。`,
      null,
    )
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    patchingMemberId.value = null
  }
}

function openTagsModal(member: AdminMemberItem): void {
  tagsModalMember.value = member
  editingTagIds.value = [...(member.role_tag_ids ?? [])]
}

function toggleEditingTag(roleId: string, checked: boolean): void {
  const set = new Set(editingTagIds.value)
  if (checked) set.add(roleId)
  else set.delete(roleId)
  editingTagIds.value = [...set]
}

async function handleSaveMemberTags(): Promise<void> {
  const member = tagsModalMember.value
  if (!member) return
  savingTagsMemberId.value = member.user_id
  setStatus(null, null)
  try {
    await store.api.assignMemberRoles(member.user_id, editingTagIds.value)
    members.value = members.value.map((m) =>
      m.user_id === member.user_id ? { ...m, role_tag_ids: [...editingTagIds.value] } : m,
    )
    tagsModalMember.value = null
    setStatus(`已保存成员「${member.display_name || member.handle}」的角色标签。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    savingTagsMemberId.value = null
  }
}

async function confirmKickDevices(): Promise<void> {
  const member = kickModalMember.value
  if (!member) return
  kickingMemberId.value = member.user_id
  setStatus(null, null)
  try {
    const res = await store.api.kickMemberDevices(member.user_id)
    members.value = members.value.map((m) =>
      m.user_id === member.user_id ? { ...m, online: false, active_sessions: 0 } : m,
    )
    kickModalMember.value = null
    setStatus(
      `已强制踢出「${member.display_name || member.handle}」的所有设备（吊销 ${res.revoked_sessions} 个会话，断开 ${res.disconnected_ws} 条实时连接）。`,
      null,
    )
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    kickingMemberId.value = null
  }
}

async function handleApproveAdmission(adm: AdmissionItem): Promise<void> {
  decidingAdmissionId.value = adm.id
  setStatus(null, null)
  try {
    const role = approvalRoles.value[adm.id] ?? adm.requested_role ?? 'member'
    const reason = decisionReasons.value[adm.id]?.trim() || undefined
    const updated = await store.api.approveAdmission(adm.id, { role, reason })
    admissions.value = admissions.value.map((a) => (a.id === adm.id ? { ...a, ...updated } : a))
    store.pendingAdmissionsCount = admissions.value.filter((a) => a.status === 'pending').length
    // Refresh member roster so newly approved member appears immediately
    const mRes = await store.api.listMembers()
    members.value = mRes.items ?? []
    setStatus(`已通过「${adm.display_name || adm.handle}」的入站申请，分配角色 ${role}。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    decidingAdmissionId.value = null
  }
}

async function handleRejectAdmission(adm: AdmissionItem): Promise<void> {
  decidingAdmissionId.value = adm.id
  setStatus(null, null)
  try {
    const reason = decisionReasons.value[adm.id]?.trim() || undefined
    const updated = await store.api.rejectAdmission(adm.id, { reason })
    admissions.value = admissions.value.map((a) => (a.id === adm.id ? { ...a, ...updated } : a))
    store.pendingAdmissionsCount = admissions.value.filter((a) => a.status === 'pending').length
    setStatus(`已拒绝「${adm.display_name || adm.handle}」的入站申请。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    decidingAdmissionId.value = null
  }
}

function handleKeydown(e: KeyboardEvent): void {
  if (e.key !== 'Escape') return
  if (createModalOpen.value && !creatingMember.value) createModalOpen.value = false
  if (tagsModalMember.value && !savingTagsMemberId.value) tagsModalMember.value = null
  if (kickModalMember.value && !kickingMemberId.value) kickModalMember.value = null
}

onMounted(() => {
  void loadAll()
  window.addEventListener('keydown', handleKeydown)
})

watch(activeTab, (tab) => {
  if (tab === 'admissions' || tab === 'roster') {
    void loadAll()
  }
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-members">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="members-error-banner">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span>{{ feedbackError }}</span>
            <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
              <RefreshCw :size="12" />
              <span>重试</span>
            </UiButton>
          </div>
        </UiAlert>
      </div>
    </Transition>
    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert>
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Card 1: Registration Policy Selector -->
    <section class="settings-group-card" data-testid="registration-policy-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">
            <ShieldCheck :size="15" />
            <span>组织注册与准入策略</span>
          </h2>
          <p class="settings-group-desc">
            控制新成员加入当前自托管实例的验证方式，立即持久化生效。
          </p>
        </div>
        <UiBadge variant="secondary">
          {{ POLICY_OPTIONS.find((p) => p.value === registrationPolicy)?.title ?? registrationPolicy }}
        </UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-3">
          <button
            v-for="opt in POLICY_OPTIONS"
            :key="opt.value"
            type="button"
            class="policy-option-card"
            :class="{ 'is-selected': registrationPolicy === opt.value }"
            :disabled="savingPolicy"
            :data-testid="`policy-option-${opt.value}`"
            @click="handlePolicyChange(opt.value)"
          >
            <span class="policy-option-title">
              <Check v-if="registrationPolicy === opt.value" :size="14" />
              <KeyRound v-else :size="14" class="opacity-60" />
              <span>{{ opt.title }}</span>
            </span>
            <span class="text-xs text-[var(--text-secondary)] leading-relaxed">
              {{ opt.desc }}
            </span>
          </button>
        </div>
        <div v-if="policyUpdatedAt" class="text-[11px] text-[var(--text-muted)]">
          最近更新时间：{{ formatTime(policyUpdatedAt) }}
        </div>
      </div>
    </section>

    <!-- Tabs: Member Roster vs Pending Admissions -->
    <div class="flex flex-wrap items-center justify-between gap-3">
      <UiTabs v-model="activeTab">
        <template #default="{ activeTab: cur, setTab }">
          <button
            type="button"
            role="tab"
            class="console-tab-btn"
            :aria-selected="cur === 'roster'"
            :data-state="cur === 'roster' ? 'active' : 'inactive'"
            data-testid="members-tab-roster"
            @click="setTab('roster')"
          >
            <Users :size="13" />
            <span>组织成员 ({{ members.length }})</span>
          </button>
          <button
            type="button"
            role="tab"
            class="console-tab-btn"
            :aria-selected="cur === 'admissions'"
            :data-state="cur === 'admissions' ? 'active' : 'inactive'"
            data-testid="members-tab-admissions"
            @click="setTab('admissions')"
          >
            <ClipboardCheck :size="13" />
            <span>入站准入审批</span>
            <UiBadge v-if="pendingCount > 0" variant="default">{{ pendingCount }}</UiBadge>
          </button>
        </template>
      </UiTabs>

      <div class="flex items-center gap-2">
        <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
          <RefreshCw :size="13" />
          <span>刷新</span>
        </UiButton>
        <UiButton
          size="sm"
          data-testid="admin-add-member-btn"
          @click="createModalOpen = true"
        >
          <UserPlus :size="13" />
          <span>添加成员</span>
        </UiButton>
      </div>
    </div>

    <Transition name="console-panel" mode="out-in">
      <!-- TAB 1: Member Roster -->
      <section
        v-if="activeTab === 'roster'"
        key="roster"
        class="settings-group-card"
        data-testid="members-roster-section"
      >
        <div class="settings-group-header">
          <div>
            <h2 class="settings-group-title">成员名录与设备会话治理</h2>
            <p class="settings-group-desc">
              支持按名称/邮箱/Handle 搜索筛选、启停账号、切换角色与一键强制踢出所有设备。
            </p>
          </div>
          <UiBadge variant="secondary">{{ filteredMembers.length }} / {{ members.length }}</UiBadge>
        </div>

        <div class="settings-group-body">
          <div class="console-toolbar">
            <div class="console-toolbar-search">
              <UiInput
                v-model="searchQuery"
                placeholder="搜索姓名、@handle、邮箱或用户 ID..."
                data-testid="members-search-input"
              />
            </div>
            <div class="console-toolbar-filter">
              <UiSelectField
                v-model="roleFilter"
                :options="roleFilterOptions"
                aria-label="按角色筛选"
                data-testid="members-role-filter"
              />
            </div>
            <div class="console-toolbar-filter">
              <UiSelectField
                v-model="statusFilter"
                :options="statusFilterOptions"
                aria-label="按账号状态筛选"
                data-testid="members-status-filter"
              />
            </div>
          </div>

          <div
            v-if="showMembersEmpty"
            class="text-xs text-[var(--text-muted)] py-6 text-center"
          >
            暂无符合条件的成员记录。
          </div>

          <div
            v-else-if="membersLoadFailed && members.length === 0"
            class="text-xs text-[var(--text-secondary)] py-6 text-center flex flex-col items-center gap-2"
            data-testid="members-error-state"
          >
            <span>无法加载成员名录，请检查权限或网络连接后重试。</span>
            <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
              <RefreshCw :size="12" />
              <span>重试</span>
            </UiButton>
          </div>

          <div v-else-if="filteredMembers.length > 0" class="console-table-wrap">
            <table class="console-table" data-testid="members-roster-table">
              <thead>
                <tr>
                  <th>成员</th>
                  <th>基础角色</th>
                  <th>角色标签</th>
                  <th>账号状态</th>
                  <th>在线 / 活跃设备</th>
                  <th class="text-right">操作</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="member in filteredMembers"
                  :key="member.user_id"
                  :data-testid="`member-row-${member.user_id}`"
                >
                  <td>
                    <div class="flex items-center gap-2.5 min-w-0">
                      <div
                        class="h-8 w-8 rounded-lg border border-[var(--border-default)] bg-[var(--surface-raised)] grid place-items-center text-xs font-bold shrink-0 text-[var(--text-primary)]"
                      >
                        {{ (member.display_name || member.handle || 'U').slice(0, 1).toUpperCase() }}
                      </div>
                      <div class="min-w-0">
                        <div class="flex items-center gap-1.5">
                          <span class="font-semibold text-[var(--text-primary)] truncate">
                            {{ member.display_name || member.handle }}
                          </span>
                          <span class="text-xs text-[var(--text-muted)]">@{{ member.handle }}</span>
                        </div>
                        <div class="text-[11px] text-[var(--text-muted)] truncate">
                          {{ member.email || member.user_id }}
                        </div>
                      </div>
                    </div>
                  </td>

                  <td>
                    <div v-if="member.base_role === 'owner'">
                      <UiBadge variant="default">owner</UiBadge>
                    </div>
                    <div v-else class="w-36">
                      <UiSelectField
                        :model-value="member.base_role"
                        :options="assignableRoleOptions"
                        :disabled="patchingMemberId === member.user_id"
                        :aria-label="`调整 ${member.display_name || member.handle} 的基础角色`"
                        @update:model-value="(v) => handleChangeBaseRole(member, v)"
                      />
                    </div>
                  </td>

                  <td>
                    <div class="flex flex-wrap items-center gap-1">
                      <span
                        v-for="rid in member.role_tag_ids"
                        :key="rid"
                        class="console-chip rounded-[var(--radius-control)] border border-[var(--border-default)] bg-[var(--surface-section)] px-2 py-0.5 text-[11px]"
                      >
                        <span
                          class="h-2 w-2 rounded-full shrink-0"
                          :style="{ backgroundColor: roleTagColor(rid) }"
                        />
                        <span>{{ roleTagName(rid) }}</span>
                      </span>
                      <UiButton
                        variant="ghost"
                        size="xs"
                        @click="openTagsModal(member)"
                      >
                        <Tag :size="11" />
                        <span>标签</span>
                      </UiButton>
                    </div>
                  </td>

                  <td>
                    <div class="flex items-center gap-2">
                      <UiSwitch
                        :model-value="(member.status ?? 'active') === 'active'"
                        :disabled="
                          member.base_role === 'owner' ||
                          member.user_id === store.session?.user_id ||
                          patchingMemberId === member.user_id
                        "
                        :aria-label="`启停成员 ${member.display_name || member.handle}`"
                        :data-testid="`member-status-switch-${member.user_id}`"
                        @update:model-value="(val) => handleToggleMemberEnabled(member, val)"
                      />
                      <span
                        class="status-pill"
                        :class="
                          (member.status ?? 'active') === 'active'
                            ? 'status-pill--ok'
                            : 'status-pill--danger'
                        "
                      >
                        <span>{{ (member.status ?? 'active') === 'active' ? '正常' : '已停用' }}</span>
                      </span>
                    </div>
                  </td>

                  <td>
                    <div class="flex items-center gap-1.5">
                      <span
                        class="status-pill"
                        :class="member.online ? 'status-pill--ok' : 'status-pill--neutral'"
                      >
                        <span>{{ member.online ? '在线' : '离线' }}</span>
                      </span>
                      <span class="text-xs text-[var(--text-muted)] mono-code">
                        {{ member.active_sessions ?? 0 }} 会话
                      </span>
                    </div>
                  </td>

                  <td>
                    <div class="flex items-center justify-end gap-1.5">
                      <UiButton
                        v-if="member.base_role === 'guest'"
                        variant="outline"
                        size="xs"
                        @click="store.setModule('guests')"
                      >
                        <Shield :size="12" />
                        <span>可见性</span>
                      </UiButton>
                      <UiButton
                        variant="outline"
                        size="xs"
                        :disabled="kickingMemberId === member.user_id"
                        :data-testid="`member-kick-btn-${member.user_id}`"
                        @click="kickModalMember = member"
                      >
                        <LogOut :size="12" />
                        <span>踢出设备</span>
                      </UiButton>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>

      <!-- TAB 2: Pending Admissions Queue -->
      <section
        v-else
        key="admissions"
        class="settings-group-card"
        data-testid="members-admissions-section"
      >
        <div class="settings-group-header">
          <div>
            <h2 class="settings-group-title">
              <ClipboardCheck :size="15" />
              <span>入站准入审批队列 (Admissions)</span>
            </h2>
            <p class="settings-group-desc">
              审核通过需审批的邀请兑换或注册入站请求，一键通过或拒绝。
            </p>
          </div>
          <div class="w-44">
            <UiSelectField
              v-model="admissionStatusFilter"
              :options="admissionStatusOptions"
              aria-label="筛选审批状态"
              data-testid="admissions-status-filter"
            />
          </div>
        </div>

        <div class="settings-group-body">
          <div
            v-if="showAdmissionsEmpty"
            class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
            data-testid="admissions-empty"
          >
            <ClipboardCheck :size="20" class="text-[var(--text-muted)]" />
            <div class="text-[13px] font-medium text-[var(--text-primary)]">
              当前筛选条件下暂无准入审批记录
            </div>
            <p class="text-xs text-[var(--text-secondary)]">
              当注册策略设为「需管理员审批」或邀请链接开启「需审批」时，新申请将实时出现在此队列中。
            </p>
          </div>

          <div
            v-else-if="admissionsLoadFailed && admissions.length === 0"
            class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
            data-testid="admissions-error-state"
          >
            <AlertTriangle :size="20" class="text-[var(--accent-danger)]" />
            <div class="text-[13px] font-medium text-[var(--text-primary)]">
              无法加载入站准入审批队列
            </div>
            <UiButton variant="outline" size="xs" :disabled="loading" @click="loadAll">
              <RefreshCw :size="12" />
              <span>重试加载</span>
            </UiButton>
          </div>

          <div v-else-if="filteredAdmissions.length > 0" class="flex flex-col divide-y divide-[var(--border-muted)]" data-testid="admissions-list">
            <div
              v-for="adm in filteredAdmissions"
              :key="adm.id"
              class="console-list-row flex flex-col gap-3"
              :data-testid="`admission-item-${adm.id}`"
            >
              <div class="flex flex-wrap items-start justify-between gap-3">
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="text-[14px] font-semibold text-[var(--text-primary)]">
                      {{ adm.display_name || adm.handle }}
                    </span>
                    <span class="text-xs text-[var(--text-muted)]">@{{ adm.handle }}</span>
                    <span v-if="adm.email" class="text-xs text-[var(--text-muted)]">
                      · {{ adm.email }}
                    </span>
                    <span
                      class="status-pill"
                      :class="
                        adm.status === 'pending'
                          ? 'status-pill--warn'
                          : adm.status === 'approved'
                            ? 'status-pill--ok'
                            : 'status-pill--danger'
                      "
                    >
                      <span>
                        {{
                          adm.status === 'pending'
                            ? '待审批'
                            : adm.status === 'approved'
                              ? '已通过'
                              : '已拒绝'
                        }}
                      </span>
                    </span>
                  </div>

                  <div class="flex flex-wrap items-center gap-2 mt-1 text-xs text-[var(--text-secondary)]">
                    <UiBadge variant="outline">
                      申请角色: {{ adm.requested_role || 'member' }}
                    </UiBadge>
                    <UiBadge v-if="adm.invite_code" variant="secondary">
                      邀请码来源: {{ adm.invite_code }}
                    </UiBadge>
                    <UiBadge v-else variant="outline">自主注册申请</UiBadge>
                    <span class="text-[11px] text-[var(--text-muted)]">
                      提交于 {{ formatTime(adm.created_at) }}
                    </span>
                  </div>

                  <p v-if="adm.note" class="text-xs text-[var(--text-secondary)] mt-1.5">
                    申请附言：{{ adm.note }}
                  </p>
                  <p v-if="adm.decision_reason" class="text-xs text-[var(--text-muted)] mt-1">
                    审批备注：{{ adm.decision_reason }} · {{ formatTime(adm.decided_at) }}
                  </p>
                </div>

                <!-- Action controls for pending admissions -->
                <div
                  v-if="adm.status === 'pending'"
                  class="flex flex-wrap items-center gap-2 shrink-0"
                >
                  <div class="w-36">
                    <UiSelectField
                      :model-value="approvalRoles[adm.id] ?? 'member'"
                      :options="assignableRoleOptions"
                      :disabled="decidingAdmissionId === adm.id"
                      aria-label="批准后分配角色"
                      @update:model-value="(v) => (approvalRoles[adm.id] = v as BaseRole)"
                    />
                  </div>
                  <div class="w-40">
                    <UiInput
                      :model-value="decisionReasons[adm.id] ?? ''"
                      placeholder="审批备注（可选）"
                      :disabled="decidingAdmissionId === adm.id"
                      @update:model-value="(v) => (decisionReasons[adm.id] = String(v))"
                    />
                  </div>
                  <UiButton
                    size="sm"
                    :disabled="decidingAdmissionId === adm.id"
                    :data-testid="`admission-approve-btn-${adm.id}`"
                    @click="handleApproveAdmission(adm)"
                  >
                    <Check :size="13" />
                    <span>通过</span>
                  </UiButton>
                  <UiButton
                    variant="destructive"
                    size="sm"
                    :disabled="decidingAdmissionId === adm.id"
                    :data-testid="`admission-reject-btn-${adm.id}`"
                    @click="handleRejectAdmission(adm)"
                  >
                    <X :size="13" />
                    <span>拒绝</span>
                  </UiButton>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>
    </Transition>

    <!-- Modal 1: Add Member Directly -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="createModalOpen"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="直接添加成员"
          data-testid="add-member-modal"
          @click.self="!creatingMember && (createModalOpen = false)"
        >
          <div class="console-modal-surface console-modal-surface--wide">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <UserPlus :size="15" />
                  <span>直接添加组织成员</span>
                </h3>
                <p class="settings-group-desc">
                  由管理员直接创建本地成员账号并加入当前频道。
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="creatingMember"
                @click="createModalOpen = false"
              >
                <X :size="15" />
              </UiButton>
            </div>

            <form @submit.prevent="handleCreateMember">
              <div class="settings-group-body">
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">用户名 (Handle) *</span>
                    <UiInput
                      v-model="newHandle"
                      placeholder="例如：zhangsan"
                      :disabled="creatingMember"
                      data-testid="add-member-handle"
                    />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">显示姓名</span>
                    <UiInput
                      v-model="newDisplayName"
                      placeholder="例如：张三"
                      :disabled="creatingMember"
                      data-testid="add-member-display-name"
                    />
                  </div>
                </div>

                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">企业邮箱 *</span>
                    <UiInput
                      v-model="newEmail"
                      type="email"
                      placeholder="zhangsan@company.com"
                      :disabled="creatingMember"
                      data-testid="add-member-email"
                    />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">初始登录密码 *</span>
                    <UiInput
                      v-model="newPassword"
                      type="password"
                      placeholder="至少 8 位密码"
                      :disabled="creatingMember"
                      data-testid="add-member-password"
                    />
                  </div>
                </div>

                <div class="field-stack">
                  <span class="field-label">基础角色</span>
                  <UiSelectField
                    v-model="newBaseRole"
                    :options="assignableRoleOptions"
                    aria-label="基础角色"
                    :disabled="creatingMember"
                  />
                </div>

                <div v-if="roles.length > 0" class="field-stack">
                  <span class="field-label">附加业务角色标签（可选）</span>
                  <div class="flex flex-wrap gap-3 pt-1">
                    <label
                      v-for="role in roles"
                      :key="role.id"
                      class="inline-flex items-center gap-1.5 text-xs cursor-pointer"
                    >
                      <UiCheckbox
                        :model-value="newRoleTagIds.includes(role.id)"
                        :disabled="creatingMember"
                        :aria-label="`分配角色标签 ${role.name}`"
                        @update:model-value="(v) => toggleNewMemberTag(role.id, v)"
                      />
                      <span>{{ role.name }}</span>
                    </label>
                  </div>
                </div>
              </div>

              <div class="settings-group-footer">
                <UiButton
                  variant="outline"
                  size="sm"
                  :disabled="creatingMember"
                  @click="createModalOpen = false"
                >
                  <span>取消</span>
                </UiButton>
                <UiButton
                  type="submit"
                  size="sm"
                  :disabled="creatingMember"
                  data-testid="add-member-submit"
                >
                  <Plus :size="13" />
                  <span>{{ creatingMember ? '创建中...' : '确认添加成员' }}</span>
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Modal 2: Assign Role Tags -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="tagsModalMember"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="分配成员角色标签"
          @click.self="!savingTagsMemberId && (tagsModalMember = null)"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <Tag :size="15" />
                  <span>分配角色标签</span>
                </h3>
                <p class="settings-group-desc">
                  {{ tagsModalMember.display_name || tagsModalMember.handle }} (@{{ tagsModalMember.handle }})
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="Boolean(savingTagsMemberId)"
                @click="tagsModalMember = null"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <div class="settings-group-body">
              <div v-if="roles.length === 0" class="text-xs text-[var(--text-muted)] py-3 text-center">
                尚未创建自定义角色标签，请先前往「角色与权限矩阵」创建。
              </div>
              <div v-else class="flex flex-col gap-2">
                <label
                  v-for="role in roles"
                  :key="role.id"
                  class="picker-item"
                  :class="{ 'is-selected': editingTagIds.includes(role.id) }"
                >
                  <UiCheckbox
                    :model-value="editingTagIds.includes(role.id)"
                    :disabled="Boolean(savingTagsMemberId)"
                    :aria-label="`分配角色 ${role.name}`"
                    @update:model-value="(v) => toggleEditingTag(role.id, v)"
                  />
                  <span
                    class="h-2.5 w-2.5 rounded-full shrink-0"
                    :style="{ backgroundColor: role.color_hex || '#71717a' }"
                  />
                  <span class="text-xs font-medium">{{ role.name }}</span>
                </label>
              </div>
            </div>
            <div class="settings-group-footer">
              <UiButton
                variant="outline"
                size="sm"
                :disabled="Boolean(savingTagsMemberId)"
                @click="tagsModalMember = null"
              >
                <span>取消</span>
              </UiButton>
              <UiButton
                size="sm"
                :disabled="Boolean(savingTagsMemberId)"
                @click="handleSaveMemberTags"
              >
                <Check :size="13" />
                <span>{{ savingTagsMemberId ? '保存中...' : '保存标签' }}</span>
              </UiButton>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Modal 3: Confirm Kick All Devices -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="kickModalMember"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="强制踢出所有设备"
          data-testid="kick-devices-modal"
          @click.self="!kickingMemberId && (kickModalMember = null)"
        >
          <div class="console-modal-surface">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <ShieldAlert :size="15" class="text-[var(--accent-danger)]" />
                  <span>确认强制踢出所有设备</span>
                </h3>
                <p class="settings-group-desc">
                  将立即吊销该成员全部 JWT 会话与刷新令牌，并断开所有在线 WebSocket 连接。
                </p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="Boolean(kickingMemberId)"
                @click="kickModalMember = null"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <div class="settings-group-body">
              <div class="rounded-[var(--radius-control-md)] border border-[var(--border-muted)] bg-[var(--surface-section)] p-3 flex flex-col gap-1">
                <div class="text-[13px] font-semibold text-[var(--text-primary)]">
                  {{ kickModalMember.display_name || kickModalMember.handle }}
                  <span class="text-xs font-normal text-[var(--text-muted)]">
                    (@{{ kickModalMember.handle }})
                  </span>
                </div>
                <div class="text-[11px] text-[var(--text-muted)] mono-code">
                  当前活跃会话数：{{ kickModalMember.active_sessions ?? 0 }}
                </div>
              </div>
            </div>
            <div class="settings-group-footer">
              <UiButton
                variant="outline"
                size="sm"
                :disabled="Boolean(kickingMemberId)"
                @click="kickModalMember = null"
              >
                <span>取消</span>
              </UiButton>
              <UiButton
                variant="destructive"
                size="sm"
                :disabled="Boolean(kickingMemberId)"
                data-testid="kick-devices-confirm-btn"
                @click="confirmKickDevices"
              >
                <AlertTriangle :size="13" />
                <span>{{ kickingMemberId ? '执行中...' : '确认强制踢出' }}</span>
              </UiButton>
            </div>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
