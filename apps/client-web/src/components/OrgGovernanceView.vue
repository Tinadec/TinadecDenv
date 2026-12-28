<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  Building2,
  Check,
  KeyRound,
  Lock,
  Plus,
  Shield,
  ShieldCheck,
  Sparkles,
  Trash2,
  UserPlus,
  Users,
  Wand2,
} from '@lucide/vue'
import {
  DelegatedCapabilityValues,
  DepartmentMemberRoleValues,
  DepartmentVisibilityModeValues,
  type DelegatedCapability,
  type DepartmentMemberRole,
  type DepartmentVisibilityMode,
} from '@denv/ui-core/generated/contracts.gen'
import { UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import UnifiedPolicyPanel from './UnifiedPolicyPanel.vue'
import { useWorkspaceStore } from '../stores/workspace'
import {
  activeDepartment,
  activeDepartmentId,
  applyOrgDelegation,
  assignDepartmentMember,
  compileOrgDelegation,
  createDelegatedRole,
  createOrgDepartment,
  delegatedCapabilityLabel,
  delegatedRoles,
  deleteDelegatedRole,
  deleteOrgDepartment,
  departmentTreeRows,
  departments,
  effectivePermissions,
  lastOrgDelegationPlan,
  loadDelegatedRoles,
  loadEffectivePermissions,
  loadOrgDepartments,
  loadPermissionSchemes,
  patchOrgDepartment,
  permissionSchemes,
  removeDepartmentMember,
} from '../lib/org'

const props = withDefaults(
  defineProps<{
    locale?: string
  }>(),
  {
    locale: 'zh-CN',
  },
)

const isZh = computed(() => props.locale.toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)
const workspace = useWorkspaceStore()

const directoryMemberOptions = computed(() =>
  workspace.directoryMembers.map((m) => ({
    value: m.user_id,
    label: m.display_name && m.handle ? `${m.display_name} (@${m.handle})` : (m.display_name || m.handle || m.user_id),
  })),
)

function deptRoleLabel(role: string): string {
  if (role === 'head') return copy('部门负责人', 'Dept Head')
  if (role === 'sub_admin') return copy('部门子管理员', 'Sub-Admin')
  return copy('普通成员', 'Member')
}

function baseRoleLabel(role?: string): string {
  const r = (role || '').toLowerCase()
  if (r === 'owner') return copy('拥有者', 'Owner')
  if (r === 'admin') return copy('管理员', 'Admin')
  if (r === 'guest') return copy('访客', 'Guest')
  return copy('正式成员', 'Member')
}

// New department form
const newDeptName = ref('')
const newDeptParentId = ref('')
const newDeptVisibility = ref<DepartmentVisibilityMode>('standard')
const newDeptInherit = ref(true)

// Add member to department
const memberUserId = ref('')
const memberRole = ref<DepartmentMemberRole>('member')
const memberTitle = ref('')
const memberIsPrimary = ref(true)

// New delegated admin role
const roleName = ref('')
const roleMemberIdsRaw = ref('')
const roleParentId = ref('')
const roleIncludeSub = ref(true)
const selectedCapabilities = ref<DelegatedCapability[]>(['dept.manage_members', 'dept.manage_projects'])

// NL Org delegation instruction
const nlInstruction = ref('')
const statusNotice = ref('')

const parentDeptOptions = computed(() => [
  { value: '', label: copy('无（顶级部门）', 'None (Root Department)') },
  ...departmentTreeRows.value.map((r) => ({
    value: r.dept.id,
    label: `${'  '.repeat(r.depth)}${r.dept.name}`,
  })),
])

const parentRoleOptions = computed(() => [
  { value: '', label: copy('直属组织 Owner 下放', 'Direct from Org Owner') },
  ...delegatedRoles.value.map((r) => ({
    value: r.id,
    label: r.name,
  })),
])

const visibilityOptions = computed(() =>
  DepartmentVisibilityModeValues.map((v) => ({
    value: v,
    label: v === 'confidential' ? copy('机密部门（平级不可见）', 'Confidential (Hidden from siblings)') : copy('常规部门', 'Standard'),
  })),
)

const memberRoleOptions = computed(() =>
  DepartmentMemberRoleValues.map((v) => ({
    value: v,
    label: v === 'head' ? copy('部门负责人', 'Dept Head') : v === 'sub_admin' ? copy('部门子管理员', 'Dept Sub-Admin') : copy('普通成员', 'Member'),
  })),
)

onMounted(async () => {
  await Promise.all([
    workspace.refreshDirectory(),
    loadOrgDepartments(),
    loadDelegatedRoles(),
    loadPermissionSchemes(),
    loadEffectivePermissions(),
  ])
})

function toggleCapability(cap: DelegatedCapability): void {
  if (selectedCapabilities.value.includes(cap)) {
    selectedCapabilities.value = selectedCapabilities.value.filter((c) => c !== cap)
  } else {
    selectedCapabilities.value = [...selectedCapabilities.value, cap]
  }
}

async function submitCreateDept(): Promise<void> {
  if (!newDeptName.value.trim()) return
  await createOrgDepartment({
    name: newDeptName.value.trim(),
    parent_id: newDeptParentId.value || undefined,
    visibility_mode: newDeptVisibility.value,
    allow_parent_lead_inherit: newDeptInherit.value,
  })
  newDeptName.value = ''
  statusNotice.value = copy('部门已创建', 'Department created')
  await loadEffectivePermissions()
}

async function toggleActiveDeptConfidential(): Promise<void> {
  const dept = activeDepartment.value
  if (!dept) return
  const nextVis: DepartmentVisibilityMode = dept.visibility_mode === 'confidential' ? 'standard' : 'confidential'
  await patchOrgDepartment(dept.id, { visibility_mode: nextVis })
  statusNotice.value =
    nextVis === 'confidential'
      ? copy(`已将「${dept.name}」设为机密部门`, `Marked ${dept.name} confidential`)
      : copy(`已恢复「${dept.name}」为常规可见`, `Restored ${dept.name} to standard visibility`)
}

async function submitAssignMember(): Promise<void> {
  const dept = activeDepartment.value
  if (!dept || !memberUserId.value.trim()) return
  await assignDepartmentMember(dept.id, {
    user_id: memberUserId.value.trim(),
    role: memberRole.value,
    title: memberTitle.value.trim() || undefined,
    is_primary: memberIsPrimary.value,
  })
  memberUserId.value = ''
  memberTitle.value = ''
  await loadEffectivePermissions()
}

async function submitCreateDelegatedRole(): Promise<void> {
  const dept = activeDepartment.value
  if (!dept || !roleName.value.trim() || selectedCapabilities.value.length === 0) return
  const memberIds = roleMemberIdsRaw.value
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
  await createDelegatedRole({
    name: roleName.value.trim(),
    parent_role_id: roleParentId.value || undefined,
    capabilities: selectedCapabilities.value,
    scope_department_ids: [dept.id],
    include_sub_departments: roleIncludeSub.value,
    member_user_ids: memberIds,
  })
  roleName.value = ''
  roleMemberIdsRaw.value = ''
  statusNotice.value = copy('分级管理员角色已下放生效', 'Delegated admin role created')
  await loadEffectivePermissions()
}

async function submitNlCompile(): Promise<void> {
  if (!nlInstruction.value.trim()) return
  await compileOrgDelegation({ instruction: nlInstruction.value.trim() })
}

async function confirmNlApply(): Promise<void> {
  const plan = lastOrgDelegationPlan.value
  if (!plan) return
  await applyOrgDelegation({
    plan_id: plan.plan_id,
    proposed_role: plan.proposed_role,
    confidential_department_ids: plan.confidential_department_ids,
  })
  nlInstruction.value = ''
  statusNotice.value = copy('自然语言分权方案已生效', 'Delegation plan applied')
}

function deptNameById(id: string): string {
  return departments.value.find((d) => d.id === id)?.name ?? id
}
</script>

<template>
  <section class="org-root" data-testid="org-governance-view">
    <div class="org-shell">
      <!-- Left Column: Visual Department Hierarchy Tree -->
      <aside class="org-tree-col" data-testid="org-dept-tree">
        <header class="org-head">
          <div class="org-title">
            <Building2 :size="15" aria-hidden="true" />
            <strong>{{ copy('组织部门树', 'Organization Tree') }}</strong>
          </div>
          <span class="org-pill">{{ departments.length }}</span>
        </header>

        <form class="org-form" data-testid="org-create-dept-form" @submit.prevent="submitCreateDept">
          <UiInput v-model="newDeptName" data-testid="org-dept-name-input" :placeholder="copy('新建部门名称（如：研发中心 / 后端组）', 'New department name')" />
          <UiSelectField :value="newDeptParentId" :options="parentDeptOptions" data-testid="org-dept-parent-select" @change="newDeptParentId = $event" />
          <UiSelectField :value="newDeptVisibility" :options="visibilityOptions" data-testid="org-dept-vis-select" @change="newDeptVisibility = $event as DepartmentVisibilityMode" />
          <label class="org-check">
            <input v-model="newDeptInherit" type="checkbox" />
            <span>{{ copy('允许上级主管穿透管理本子部门', 'Allow parent lead inheritance') }}</span>
          </label>
          <UiButton type="submit" variant="default" size="xs" data-testid="org-dept-create-btn" :disabled="!newDeptName.trim()">
            <Plus :size="12" aria-hidden="true" />
            <span>{{ copy('创建部门', 'Create Department') }}</span>
          </UiButton>
        </form>

        <div class="org-tree-list">
          <button
            v-for="row in departmentTreeRows"
            :key="row.dept.id"
            type="button"
            class="org-tree-item"
            :class="{ 'is-active': activeDepartmentId === row.dept.id }"
            :style="{ paddingLeft: `${10 + row.depth * 16}px` }"
            :data-testid="`org-dept-node-${row.dept.id}`"
            @click="activeDepartmentId = row.dept.id"
          >
            <div class="org-tree-row">
              <Lock v-if="row.dept.visibility_mode === 'confidential'" :size="12" aria-hidden="true" />
              <Building2 v-else :size="12" aria-hidden="true" />
              <span class="org-tree-name">{{ row.dept.name }}</span>
            </div>
            <span class="org-pill">{{ row.dept.members.length }}</span>
          </button>
          <p v-if="departmentTreeRows.length === 0" class="org-muted">
            {{ copy('尚未建立部门层级，请在上方创建第一个根部门。', 'No departments yet. Create a root department above.') }}
          </p>
        </div>
      </aside>

      <!-- Right Column: Members, Delegated Admin Chain, NL Delegation, Schemes & Audit -->
      <div class="org-main-col">
        <p v-if="statusNotice" class="org-notice" data-testid="org-status-notice">{{ statusNotice }}</p>

        <!-- Active Department Details & Multi-Dept Member Assignment -->
        <section v-if="activeDepartment" class="org-card" data-testid="org-active-dept-panel">
          <header class="org-head">
            <div class="org-title">
              <Users :size="15" aria-hidden="true" />
              <strong>{{ activeDepartment.name }}</strong>
              <span v-if="activeDepartment.visibility_mode === 'confidential'" class="org-pill">
                <Lock :size="10" aria-hidden="true" />
                <span>{{ copy('机密隔离', 'Confidential') }}</span>
              </span>
            </div>
            <div class="org-actions">
              <UiButton variant="outline" size="xs" data-testid="org-toggle-confidential-btn" @click="toggleActiveDeptConfidential">
                <span>{{ activeDepartment.visibility_mode === 'confidential' ? copy('取消机密', 'Make Standard') : copy('设为机密部门', 'Mark Confidential') }}</span>
              </UiButton>
              <UiButton variant="ghost" size="xs" @click="deleteOrgDepartment(activeDepartment.id)">
                <Trash2 :size="12" aria-hidden="true" />
              </UiButton>
            </div>
          </header>

          <form class="org-inline-row" data-testid="org-assign-member-form" @submit.prevent="submitAssignMember">
            <UiSelectField
              v-if="directoryMemberOptions.length > 0"
              v-model="memberUserId"
              :options="directoryMemberOptions"
              :placeholder="copy('选择成员…', 'Select member…')"
              data-testid="org-member-uid-input"
            />
            <UiInput v-else v-model="memberUserId" data-testid="org-member-uid-input" :placeholder="copy('成员 ID (如 usr_alice)', 'User ID')" />
            <UiSelectField v-model="memberRole" :options="memberRoleOptions" data-testid="org-member-role-select" />
            <UiInput v-model="memberTitle" :placeholder="copy('岗位/头衔 (可选)', 'Title (optional)')" />
            <UiButton type="submit" variant="default" size="xs" data-testid="org-member-add-btn" :disabled="!memberUserId.trim()">
              <UserPlus :size="12" aria-hidden="true" />
              <span>{{ copy('加入部门', 'Assign') }}</span>
            </UiButton>
          </form>

          <div class="org-chip-list">
            <div v-for="m in activeDepartment.members" :key="m.user_id" class="org-member-row">
              <strong>{{ directoryMemberOptions.find((o) => o.value === m.user_id)?.label ?? m.user_id }}</strong>
              <span class="org-pill">{{ deptRoleLabel(m.role) }}</span>
              <span v-if="m.title" class="org-muted">{{ m.title }}</span>
              <span v-if="m.is_primary" class="org-pill">{{ copy('主部门', 'Primary') }}</span>
              <button type="button" class="org-icon-btn" :aria-label="copy('移除成员', 'Remove member')" @click="removeDepartmentMember(activeDepartment.id, m.user_id)">
                <Trash2 :size="11" aria-hidden="true" />
              </button>
            </div>
            <p v-if="activeDepartment.members.length === 0" class="org-muted">{{ copy('本部门暂无成员。', 'No members in this department yet.') }}</p>
          </div>
        </section>

        <!-- Feishu-Style Scoped Delegated Admin Roles (Attenuated Subtree Delegation) -->
        <section class="org-card" data-testid="org-delegated-roles-panel">
          <header class="org-head">
            <div class="org-title">
              <KeyRound :size="15" aria-hidden="true" />
              <strong>{{ copy('分级管理员与逐级分权（只收窄不放大）', 'Delegated Admin Roles (Scoped Subtree Attenuation)') }}</strong>
            </div>
            <span class="org-pill">{{ delegatedRoles.length }}</span>
          </header>

          <form v-if="activeDepartment" class="org-form" data-testid="org-create-role-form" @submit.prevent="submitCreateDelegatedRole">
            <div class="org-inline-row org-inline-row--3">
              <UiInput v-model="roleName" data-testid="org-role-name-input" :placeholder="copy('角色名（如：研发管理员）', 'Delegated role name')" />
              <UiInput v-model="roleMemberIdsRaw" data-testid="org-role-members-input" :placeholder="copy('成员 ID（逗号分隔）', 'Member IDs (CSV)')" />
              <UiSelectField v-model="roleParentId" :options="parentRoleOptions" data-testid="org-role-parent-select" />
            </div>

            <div class="org-cap-grid">
              <label v-for="cap in DelegatedCapabilityValues" :key="cap" class="org-check">
                <input type="checkbox" :checked="selectedCapabilities.includes(cap)" @change="toggleCapability(cap)" />
                <span>{{ delegatedCapabilityLabel(cap, isZh) }}</span>
              </label>
            </div>

            <div class="org-form-foot">
              <label class="org-check">
                <input v-model="roleIncludeSub" type="checkbox" />
                <span>{{ copy(`管辖「${activeDepartment.name}」及所有子部门`, `Cover ${activeDepartment.name} and sub-departments`) }}</span>
              </label>
              <UiButton type="submit" variant="default" size="xs" data-testid="org-role-create-btn" :disabled="!roleName.trim() || selectedCapabilities.length === 0">
                <Shield :size="12" aria-hidden="true" />
                <span>{{ copy('下放分级权限', 'Delegate Role') }}</span>
              </UiButton>
            </div>
          </form>

          <div class="org-role-list">
            <article v-for="r in delegatedRoles" :key="r.id" class="org-role-item" :data-testid="`org-role-${r.id}`">
              <div class="org-head">
                <strong>{{ r.name }}</strong>
                <button type="button" class="org-icon-btn" @click="deleteDelegatedRole(r.id)">
                  <Trash2 :size="12" aria-hidden="true" />
                </button>
              </div>
              <div class="org-chip-list">
                <span v-for="did in r.scope_department_ids" :key="did" class="org-pill">
                  {{ deptNameById(did) }}{{ r.include_sub_departments ? ' (+sub)' : '' }}
                </span>
                <span v-for="cap in r.capabilities" :key="cap" class="org-pill">
                  {{ delegatedCapabilityLabel(cap, isZh) }}
                </span>
              </div>
              <p v-if="r.member_user_ids.length > 0" class="org-muted">
                {{ copy('授权成员', 'Assigned') }}: {{ r.member_user_ids.join(', ') }}
              </p>
            </article>
          </div>
        </section>

        <!-- Natural-Language Org Delegation Compiler -->
        <section class="org-card" data-testid="org-nl-delegation-panel">
          <header class="org-head">
            <div class="org-title">
              <Wand2 :size="15" aria-hidden="true" />
              <strong>{{ copy('一句话智能分权（Diff 预览确认）', 'Natural-Language Org Delegation') }}</strong>
            </div>
          </header>
          <form class="org-nl-row" @submit.prevent="submitNlCompile">
            <UiInput
              v-model="nlInstruction"
              data-testid="org-nl-input"
              :placeholder="copy('例：把研发中心的成员管理、项目管理、共享节点和审批权限下放给 @alice；把财务部设为机密部门…', 'e.g. Delegate member and project management for Engineering to @alice…')"
            />
            <UiButton type="submit" variant="default" size="xs" data-testid="org-nl-compile-btn" :disabled="!nlInstruction.trim()">
              <Sparkles :size="12" aria-hidden="true" />
              <span>{{ copy('编译分权 Diff', 'Compile Diff') }}</span>
            </UiButton>
          </form>

          <div v-if="lastOrgDelegationPlan" class="org-diff-box" data-testid="org-nl-diff-preview">
            <p v-for="(d, idx) in lastOrgDelegationPlan.diff_summary" :key="idx" class="org-diff-line">
              <code>[{{ d.op }}]</code> {{ d.summary }}
            </p>
            <p v-for="(w, idx) in lastOrgDelegationPlan.warnings" :key="`w_${idx}`" class="org-muted">{{ w }}</p>
            <div class="org-actions">
              <UiButton variant="ghost" size="xs" @click="lastOrgDelegationPlan = null">{{ copy('取消', 'Cancel') }}</UiButton>
              <UiButton variant="default" size="xs" data-testid="org-nl-apply-btn" @click="confirmNlApply">
                <Check :size="12" aria-hidden="true" />
                <span>{{ copy('确认下放生效', 'Confirm & Apply') }}</span>
              </UiButton>
            </div>
          </div>
        </section>

        <!-- Standard Permission Schemes (Jira / QwenWork) & Effective Permissions Traceability -->
        <div class="org-bottom-grid">
          <section class="org-card" data-testid="org-permission-schemes-panel">
            <header class="org-head">
              <div class="org-title">
                <ShieldCheck :size="15" aria-hidden="true" />
                <strong>{{ copy('标准权限方案 (Permission Schemes)', 'Standard Permission Schemes') }}</strong>
              </div>
              <span class="org-pill">{{ permissionSchemes.length }}</span>
            </header>
            <div class="org-role-list">
              <article v-for="sc in permissionSchemes" :key="sc.id" class="org-role-item" :data-testid="`org-scheme-${sc.key}`">
                <div class="org-head">
                  <strong>{{ sc.name }}</strong>
                  <span v-if="sc.is_builtin" class="org-pill">{{ copy('内置', 'Built-in') }}</span>
                </div>
                <p class="org-muted">{{ sc.description }}</p>
              </article>
            </div>
          </section>

          <section v-if="effectivePermissions" class="org-card" data-testid="org-effective-permissions-panel">
            <header class="org-head">
              <div class="org-title">
                <Shield :size="15" aria-hidden="true" />
                <strong>{{ copy('我的有效权限溯源', 'My Effective Permissions') }}</strong>
              </div>
              <span class="org-pill">{{ baseRoleLabel(effectivePermissions.base_role) }}</span>
            </header>
            <p class="org-muted">
              {{ copy('管辖部门数', 'Governed Depts') }}: {{ effectivePermissions.governed_department_ids.length }}
            </p>
            <div class="org-chip-list">
              <span v-for="c in effectivePermissions.effective_capabilities" :key="c" class="org-pill">
                {{ delegatedCapabilityLabel(c, isZh) }}
              </span>
            </div>
          </section>
        </div>
      </div>
    </div>

    <p class="org-muted" style="margin: 0 2px">
      {{ copy('提示：频道角色、临时制裁、策略覆写、封禁审计与决策链排查现已统一收口至「频道管理 → 权限与策略」，本页保留部门树与组织委派视图。', 'Tip: channel roles, sanctions, policies, audits, and the permission tracer are unified inside Channel Management → Permissions. This view focuses on departments and delegation.') }}
    </p>
    <UnifiedPolicyPanel :locale="props.locale" />
  </section>
</template>

<style scoped>
.org-root {
  display: flex;
  flex-direction: column;
  gap: 12px;
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  padding: 4px 2px 24px;
  container-type: inline-size;
}

.org-shell {
  display: grid;
  grid-template-columns: 224px minmax(0, 1fr);
  gap: 12px;
  width: 100%;
  align-items: start;
}

.org-tree-col,
.org-card {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.org-main-col {
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-width: 0;
}

.org-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.org-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
}

.org-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.org-form {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
}

.org-tree-list,
.org-role-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.org-tree-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 7px 10px;
  border-radius: 8px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-primary);
  font-size: 12px;
  cursor: pointer;
}

.org-tree-item:hover {
  background: var(--surface-hover);
}

.org-tree-item.is-active {
  background: var(--surface-raised);
  border-color: var(--border-card);
  font-weight: 600;
}

.org-tree-row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.org-tree-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.org-inline-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 150px minmax(0, 1fr) auto;
  gap: 6px;
  align-items: center;
}

.org-inline-row--3 {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.org-nl-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 6px;
}

.org-cap-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px;
}

.org-form-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.org-check {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.org-chip-list {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.org-member-row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 11.5px;
}

.org-role-item {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 12px;
}

.org-diff-box {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--accent-primary);
  background: var(--surface-raised);
  font-size: 11.5px;
}

.org-diff-line {
  margin: 0;
}

.org-bottom-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.org-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 10.5px;
  color: var(--text-secondary);
}

.org-icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--text-secondary);
  cursor: pointer;
}

.org-icon-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.org-muted {
  margin: 0;
  font-size: 11.5px;
  color: var(--text-muted);
}

.org-notice {
  margin: 0;
  font-size: 12px;
  color: var(--accent-primary);
}

@container (max-width: 820px) {
  .org-shell,
  .org-inline-row,
  .org-inline-row--3,
  .org-cap-grid,
  .org-bottom-grid {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 960px) {
  .org-shell,
  .org-inline-row,
  .org-inline-row--3,
  .org-cap-grid,
  .org-bottom-grid {
    grid-template-columns: 1fr;
  }
}
</style>
