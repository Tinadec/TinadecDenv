<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  CheckCircle2,
  Copy,
  KeyRound,
  Link2,
  Plus,
  RefreshCw,
  Save,
  Shield,
  Users,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiCheckbox,
  UiInput,
  UiProgress,
  UiSelectField,
  UiTextarea,
} from '@denv/tinadec-ui/ui'
import type {
  ChannelDto,
  ChatStyle,
  EffectivePolicy,
  InviteResponse,
  InviteRole,
  LicensePolicy,
  RoleTagDto,
} from '@denv/ui-core/generated/contracts.gen'
import { formatApiError, type AdminMemberItem } from '@/lib/api'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const loading = ref(false)
const savingChannel = ref(false)
const syncingHeartbeat = ref(false)
const importingLicense = ref(false)
const creatingInvite = ref(false)
const creatingRole = ref(false)
const savingMemberId = ref<string | null>(null)

const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const channel = ref<ChannelDto | null>(null)
const policy = ref<EffectivePolicy | null>(null)
const roles = ref<RoleTagDto[]>([])
const members = ref<AdminMemberItem[]>([])

// Channel form state
const editName = ref('')
const editDesc = ref('')
const editChatStyle = ref<ChatStyle>('bubble')

// Offline license import
const licenseJsonText = ref('')

// Invite form state
const inviteRole = ref<InviteRole>('member')
const inviteMaxUses = ref('10')
const inviteExpiresHours = ref('72')
const latestInvite = ref<InviteResponse | null>(null)
const copiedInvite = ref(false)

// New Role form state
const newRoleName = ref('')
const newRoleColor = ref('#71717a')
const newRolePermSpaceAdmin = ref(false)
const newRolePermChatWrite = ref(true)
const newRolePermWorkManage = ref(true)
const newRolePermAgentInvoke = ref(true)

const chatStyleOptions = [
  { value: 'bubble', label: '气泡模式 (bubble)' },
  { value: 'compact', label: '紧凑模式 (compact)' },
] as const

const inviteRoleOptions = [
  { value: 'member', label: '正式成员 (member)' },
  { value: 'guest', label: '受限访客 (guest)' },
] as const

const memberQuotaPct = computed(() => {
  if (!policy.value || policy.value.max_members <= 0) return 0
  return Math.min(100, Math.round((policy.value.current_members / policy.value.max_members) * 100))
})

const workerQuotaPct = computed(() => {
  if (!policy.value || policy.value.max_worker_devices <= 0) return 0
  return Math.min(
    100,
    Math.round((policy.value.current_workers / policy.value.max_worker_devices) * 100),
  )
})

const policyStateClass = computed(() => {
  const st = policy.value?.state
  if (st === 'active') return 'status-pill--ok'
  if (st === 'grace') return 'status-pill--warn'
  if (st === 'readonly_expired') return 'status-pill--danger'
  return 'status-pill--neutral'
})

function setStatus(ok: string | null, err: string | null): void {
  feedbackOk.value = ok
  feedbackError.value = err
}

async function loadAll(): Promise<void> {
  loading.value = true
  setStatus(null, null)
  try {
    const [chRes, roleRes, memberRes] = await Promise.all([
      store.api.getChannel(),
      store.api.listRoles(),
      store.api.listMembers(),
    ])
    channel.value = chRes.channel
    policy.value = chRes.policy
    editName.value = chRes.channel.name
    editDesc.value = chRes.channel.description
    editChatStyle.value = chRes.channel.default_chat_style
    roles.value = roleRes.items ?? []
    members.value = memberRes.items ?? []
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    loading.value = false
  }
}

async function handleSaveChannel(): Promise<void> {
  if (!editName.value.trim()) {
    setStatus(null, '频道名称不能为空。')
    return
  }
  savingChannel.value = true
  setStatus(null, null)
  try {
    const res = await store.api.patchChannel({
      name: editName.value.trim(),
      description: editDesc.value.trim(),
      default_chat_style: editChatStyle.value,
    })
    channel.value = res.channel
    setStatus('频道基础配置已保存。', null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    savingChannel.value = false
  }
}

async function handleHeartbeatSync(): Promise<void> {
  syncingHeartbeat.value = true
  setStatus(null, null)
  try {
    const res = await store.api.heartbeatSync()
    policy.value = res.policy
    setStatus('已与 Official Hub 完成心跳配额同步。', null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    syncingHeartbeat.value = false
  }
}

async function handleImportLicense(): Promise<void> {
  if (!licenseJsonText.value.trim()) {
    setStatus(null, '请粘贴离线 .denv-license JSON。')
    return
  }
  let parsed: LicensePolicy
  try {
    parsed = JSON.parse(licenseJsonText.value.trim()) as LicensePolicy
  } catch {
    setStatus(null, 'License JSON 格式无效，请检查语法。')
    return
  }
  importingLicense.value = true
  setStatus(null, null)
  try {
    const res = await store.api.importLicense({ offline_license: parsed })
    policy.value = res.policy
    licenseJsonText.value = ''
    setStatus(`离线 License 导入成功，当前套餐：${res.policy.plan_tier} (${res.policy.state})。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    importingLicense.value = false
  }
}

async function handleCreateInvite(): Promise<void> {
  creatingInvite.value = true
  setStatus(null, null)
  try {
    const maxUsesNum = Number.parseInt(inviteMaxUses.value, 10)
    const expHoursNum = Number.parseInt(inviteExpiresHours.value, 10)
    const socialInv = await store.api.createSocialInvite({
      space_id: store.setupStatus?.channel_id || store.session?.channel_id || undefined,
      default_role: inviteRole.value === 'guest' ? 'guest' : 'member',
      max_uses: Number.isFinite(maxUsesNum) && maxUsesNum > 0 ? maxUsesNum : undefined,
      expires_in_hours: Number.isFinite(expHoursNum) && expHoursNum > 0 ? expHoursNum : undefined,
      label: 'ChannelLicensePanel',
    })
    latestInvite.value = {
      invite_id: socialInv.id,
      invite_code: socialInv.code,
      invite_url: socialInv.invite_url || '',
      base_role: inviteRole.value,
      expires_at: socialInv.expires_at ?? null,
    }
    setStatus(`已生成 ${inviteRole.value} 邀请码：${socialInv.code}`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    creatingInvite.value = false
  }
}

async function copyInviteCode(): Promise<void> {
  if (!latestInvite.value || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(latestInvite.value.invite_code)
    copiedInvite.value = true
    window.setTimeout(() => {
      copiedInvite.value = false
    }, 1800)
  } catch {
    // ignore
  }
}

async function handleCreateRole(): Promise<void> {
  if (!newRoleName.value.trim()) {
    setStatus(null, '请输入角色标签名称。')
    return
  }
  creatingRole.value = true
  setStatus(null, null)
  try {
    const created = await store.api.createRole({
      name: newRoleName.value.trim(),
      color_hex: newRoleColor.value.trim() || '#71717a',
      permissions: {
        space_admin: newRolePermSpaceAdmin.value ? ['manage_channel', 'manage_roles'] : [],
        chat_access: newRolePermChatWrite.value ? ['read', 'write'] : ['read'],
        work_scm: newRolePermWorkManage.value ? ['read', 'write'] : ['read'],
        agent_device: newRolePermAgentInvoke.value ? ['invoke'] : [],
      },
    })
    roles.value = [...roles.value, created]
    newRoleName.value = ''
    setStatus(`角色标签 "${created.name}" 已创建。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    creatingRole.value = false
  }
}

async function toggleMemberRole(member: AdminMemberItem, roleId: string, enabled: boolean): Promise<void> {
  const nextSet = new Set(member.role_tag_ids)
  if (enabled) nextSet.add(roleId)
  else nextSet.delete(roleId)
  const nextIds = [...nextSet]

  savingMemberId.value = member.user_id
  setStatus(null, null)
  try {
    await store.api.assignMemberRoles(member.user_id, nextIds)
    members.value = members.value.map((m) =>
      m.user_id === member.user_id ? { ...m, role_tag_ids: nextIds } : m,
    )
    setStatus(`已更新成员 ${member.display_name || member.handle} 的角色标签。`, null)
  } catch (err) {
    setStatus(null, formatApiError(err))
  } finally {
    savingMemberId.value = null
  }
}

function formatDateTime(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

onMounted(() => {
  void loadAll()
})
</script>

<template>
  <div class="console-container" data-testid="module-channel">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive">
          <div>{{ feedbackError }}</div>
        </UiAlert>
      </div>
    </Transition>
    <Transition name="console-banner">
      <div v-if="feedbackOk">
        <UiAlert>
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Card 1: Channel Metadata -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">频道基础配置</h2>
          <p class="settings-group-desc">修改当前单频道实例的展示名称、简介与默认会话样式。</p>
        </div>
        <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
          <RefreshCw :size="13" />
          刷新
        </UiButton>
      </div>

      <form @submit.prevent="handleSaveChannel">
        <div class="settings-group-body">
          <div class="field-grid-2">
            <div class="field-stack">
              <span class="field-label">频道名称</span>
              <UiInput v-model="editName" placeholder="企业频道名称" :disabled="savingChannel" />
            </div>

            <div class="field-stack">
              <span class="field-label">默认消息样式</span>
              <UiSelectField
                v-model="editChatStyle"
                :options="chatStyleOptions"
                aria-label="默认消息样式"
                :disabled="savingChannel"
              />
            </div>
          </div>

          <div class="field-stack">
            <span class="field-label">频道简介</span>
            <UiTextarea
              v-model="editDesc"
              :rows="2"
              placeholder="简要描述该企业协作频道的用途"
              :disabled="savingChannel"
            />
          </div>
        </div>

        <div class="settings-group-footer">
          <span class="text-xs text-[var(--text-muted)]">
            频道 ID：<code class="mono-code">{{ channel?.id ?? '—' }}</code>
          </span>
          <UiButton type="submit" size="sm" :disabled="savingChannel" data-testid="save-channel-btn">
            <Save :size="13" />
            {{ savingChannel ? '保存中...' : '保存频道配置' }}
          </UiButton>
        </div>
      </form>
    </section>

    <!-- Card 2: License & Quotas -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">License 授权与配额状态</h2>
          <p class="settings-group-desc">实时监控成员/Worker 配额、宽限期边界并支持离线 .denv-license 热解锁。</p>
        </div>
        <div class="flex items-center gap-2">
          <span class="status-pill" :class="policyStateClass">
            {{ policy?.state ?? 'unknown' }}
          </span>
          <UiBadge variant="secondary">{{ policy?.plan_tier ?? 'free' }}</UiBadge>
        </div>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-2">
          <div class="metric-tile">
            <div class="flex items-center justify-between text-xs">
              <span class="font-semibold">成员配额</span>
              <span class="mono-code">
                {{ policy?.current_members ?? 0 }} / {{ (policy?.max_members ?? 0) > 0 ? policy?.max_members : '不限' }}
              </span>
            </div>
            <UiProgress :model-value="memberQuotaPct" class="mt-2" />
            <span class="field-hint mt-1">
              {{ (policy?.max_members ?? 0) > 0 ? `已占用 ${memberQuotaPct}%` : '免费自部署不限人数' }}
            </span>
          </div>

          <div class="metric-tile">
            <div class="flex items-center justify-between text-xs">
              <span class="font-semibold">Worker 设备配额</span>
              <span class="mono-code">
                {{ policy?.current_workers ?? 0 }} / {{ (policy?.max_worker_devices ?? 0) > 0 ? policy?.max_worker_devices : '不限' }}
              </span>
            </div>
            <UiProgress :model-value="workerQuotaPct" class="mt-2" />
            <span class="field-hint mt-1">
              {{ (policy?.max_worker_devices ?? 0) > 0 ? `已占用 ${workerQuotaPct}%` : '免费自部署不限设备' }}
            </span>
          </div>
        </div>

        <div class="settings-row">
          <div>
            <div class="field-label">授权来源与能力开关</div>
            <div class="field-hint">
              来源：<code>{{ policy?.source ?? '—' }}</code> · 到期时间：{{ formatDateTime(policy?.expires_at) }}
            </div>
          </div>
          <div class="flex items-center gap-2">
            <UiBadge :variant="policy?.allow_local_auth ? 'default' : 'outline'">
              本地认证: {{ policy?.allow_local_auth ? '开启' : '关闭' }}
            </UiBadge>
            <UiBadge :variant="policy?.relay_enabled ? 'default' : 'outline'">
              中继转发: {{ policy?.relay_enabled ? '开启' : '关闭' }}
            </UiBadge>
          </div>
        </div>

        <div class="field-stack">
          <span class="field-label flex items-center gap-1.5">
            <KeyRound :size="13" />
            导入离线 License (.denv-license JSON)
          </span>
          <UiTextarea
            v-model="licenseJsonText"
            :rows="3"
            placeholder='粘贴签名的 .denv-license JSON 内容以热更新配额或解除只读锁定'
            :disabled="importingLicense"
          />
        </div>
      </div>

      <div class="settings-group-footer">
        <UiButton variant="outline" size="sm" :disabled="syncingHeartbeat" @click="handleHeartbeatSync">
          <RefreshCw :size="13" />
          {{ syncingHeartbeat ? '同步中...' : '立即同步 Official 心跳' }}
        </UiButton>
        <UiButton size="sm" :disabled="importingLicense || !licenseJsonText.trim()" @click="handleImportLicense">
          <KeyRound :size="13" />
          {{ importingLicense ? '校验导入中...' : '导入离线 License' }}
        </UiButton>
      </div>
    </section>

    <!-- Card 3: Invite Generator -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">生成成员 / 访客邀请</h2>
          <p class="settings-group-desc">签发带有角色与有效期限制的频道邀请码。</p>
        </div>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-3">
          <div class="field-stack">
            <span class="field-label">邀请角色</span>
            <UiSelectField
              v-model="inviteRole"
              :options="inviteRoleOptions"
              aria-label="邀请角色"
              :disabled="creatingInvite"
            />
          </div>
          <div class="field-stack">
            <span class="field-label">最大使用次数</span>
            <UiInput v-model="inviteMaxUses" type="number" placeholder="10" :disabled="creatingInvite" />
          </div>
          <div class="field-stack">
            <span class="field-label">有效期（小时）</span>
            <UiInput v-model="inviteExpiresHours" type="number" placeholder="72" :disabled="creatingInvite" />
          </div>
        </div>

        <Transition name="console-card">
          <div
            v-if="latestInvite"
            :key="latestInvite.invite_code"
            class="flex items-center justify-between gap-3 rounded-[var(--radius-control-md)] border border-[var(--border-default)] bg-[var(--surface-section)] px-3.5 py-2.5"
          >
            <div class="min-w-0">
              <div class="text-xs font-semibold">
                最新邀请码（{{ latestInvite.base_role }}）
              </div>
              <code class="mono-code text-[var(--text-primary)]">{{ latestInvite.invite_code }}</code>
            </div>
            <UiButton variant="outline" size="sm" @click="copyInviteCode">
              <Copy :size="13" />
              {{ copiedInvite ? '已复制' : '复制邀请码' }}
            </UiButton>
          </div>
        </Transition>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">调用 <code>POST /api/v1/channel/invites</code></span>
        <UiButton size="sm" :disabled="creatingInvite" @click="handleCreateInvite">
          <Link2 :size="13" />
          {{ creatingInvite ? '生成中...' : '生成邀请码' }}
        </UiButton>
      </div>
    </section>

    <!-- Card 4: Role Tags -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title">角色标签与权限集 (Role Tags)</h2>
          <p class="settings-group-desc">创建细分业务角色并在下方成员列表中勾选分配。</p>
        </div>
        <UiBadge variant="secondary">{{ roles.length }} 个角色</UiBadge>
      </div>

      <div class="settings-group-body">
        <div class="field-grid-2">
          <div class="field-stack">
            <span class="field-label">新建角色名称</span>
            <UiInput v-model="newRoleName" placeholder="例如：核心研发 / 安全审计" :disabled="creatingRole" />
          </div>
          <div class="field-stack">
            <span class="field-label">标签颜色 Hex</span>
            <UiInput v-model="newRoleColor" placeholder="#71717a" :disabled="creatingRole" />
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-4 pt-1">
          <label class="inline-flex items-center gap-2 text-xs cursor-pointer">
            <UiCheckbox v-model="newRolePermSpaceAdmin" aria-label="空间管理权限" />
            <span>空间管理 (space_admin)</span>
          </label>
          <label class="inline-flex items-center gap-2 text-xs cursor-pointer">
            <UiCheckbox v-model="newRolePermChatWrite" aria-label="会话发言权限" />
            <span>会话读写 (chat_access)</span>
          </label>
          <label class="inline-flex items-center gap-2 text-xs cursor-pointer">
            <UiCheckbox v-model="newRolePermWorkManage" aria-label="工作项管理权限" />
            <span>工作项协作 (work_scm)</span>
          </label>
          <label class="inline-flex items-center gap-2 text-xs cursor-pointer">
            <UiCheckbox v-model="newRolePermAgentInvoke" aria-label="Agent 调用权限" />
            <span>Agent 调用 (agent_device)</span>
          </label>
        </div>

        <div v-if="roles.length > 0" class="flex flex-wrap gap-2 pt-2 border-t border-[var(--border-muted)]">
          <div
            v-for="role in roles"
            :key="role.id"
            class="inline-flex items-center gap-2 rounded-[var(--radius-control)] border border-[var(--border-default)] bg-[var(--surface-section)] px-2.5 py-1 text-xs"
          >
            <span
              class="h-2.5 w-2.5 rounded-full shrink-0"
              :style="{ backgroundColor: role.color_hex || '#71717a' }"
            />
            <span class="font-medium">{{ role.name }}</span>
            <span class="text-[10px] text-[var(--text-muted)] mono-code">{{ role.id.slice(0, 10) }}</span>
          </div>
        </div>
        <div v-else class="text-xs text-[var(--text-muted)]">
          尚未创建自定义角色标签。
        </div>
      </div>

      <div class="settings-group-footer">
        <span class="text-xs text-[var(--text-muted)]">调用 <code>POST /api/v1/roles</code></span>
        <UiButton size="sm" :disabled="creatingRole || !newRoleName.trim()" @click="handleCreateRole">
          <Plus :size="13" />
          {{ creatingRole ? '创建中...' : '创建角色标签' }}
        </UiButton>
      </div>
    </section>

    <!-- Card 5: Channel Members & Role Assignment -->
    <section class="settings-group-card">
      <div class="settings-group-header">
        <div>
          <h2 class="settings-group-title flex items-center gap-2">
            <Users :size="15" />
            频道成员与角色分配
          </h2>
          <p class="settings-group-desc">查看当前频道所有成员，直接勾选分配自定义角色标签。</p>
        </div>
        <UiBadge variant="secondary">{{ members.length }} 位成员</UiBadge>
      </div>

      <div class="settings-group-body">
        <div v-if="members.length === 0" class="text-xs text-[var(--text-muted)] py-4 text-center">
          暂无成员记录。
        </div>
        <div v-else class="flex flex-col divide-y divide-[var(--border-muted)]">
          <div
            v-for="member in members"
            :key="member.user_id"
            class="console-list-row flex flex-col gap-2"
          >
            <div class="flex items-center justify-between gap-3">
              <div class="min-w-0">
                <div class="flex items-center gap-2">
                  <span class="text-[13px] font-semibold text-[var(--text-primary)]">
                    {{ member.display_name || member.handle }}
                  </span>
                  <span class="text-xs text-[var(--text-muted)]">@{{ member.handle }}</span>
                  <UiBadge
                    :variant="member.base_role === 'owner' || member.base_role === 'admin' ? 'default' : 'outline'"
                  >
                    {{ member.base_role }}
                  </UiBadge>
                </div>
                <div class="text-[11px] text-[var(--text-muted)] mono-code mt-0.5">
                  {{ member.user_id }} · 加入于 {{ formatDateTime(member.joined_at) }}
                </div>
              </div>
              <UiButton
                v-if="member.base_role === 'guest'"
                variant="outline"
                size="xs"
                @click="store.setModule('guests')"
              >
                <Shield :size="12" />
                配置可见性
              </UiButton>
            </div>

            <div v-if="roles.length > 0" class="flex flex-wrap items-center gap-3 pl-0.5">
              <label
                v-for="role in roles"
                :key="role.id"
                class="inline-flex items-center gap-1.5 text-xs cursor-pointer"
              >
                <UiCheckbox
                  :model-value="member.role_tag_ids.includes(role.id)"
                  :disabled="savingMemberId === member.user_id"
                  :aria-label="`为 ${member.display_name} 分配 ${role.name}`"
                  @update:model-value="(val) => toggleMemberRole(member, role.id, val)"
                />
                <span>{{ role.name }}</span>
              </label>
            </div>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>
