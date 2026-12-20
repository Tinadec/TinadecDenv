<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Check,
  Copy,
  Download,
  ExternalLink,
  KeyRound,
  Laptop,
  LogOut,
  RefreshCw,
  Search,
  Server,
  Shield,
  ShieldAlert,
  SlidersHorizontal,
  Trash2,
  UserRound,
  Users,
} from '@lucide/vue'
import { UiButton, UiInput, UiSwitch, UiTextarea } from '@denv/tinadec-ui/ui'
import { logout } from '../lib/auth'
import {
  getOfficialMyChannels,
  getOpsChannels,
  getOpsOverview,
  getOpsUsers,
  listAuthSessions,
  patchAuthMeProfile,
  patchOpsUserState,
  postOpsIssueLicenseFile,
  putOpsChannelEntitlement,
  resolveMediaAssetUrl,
  revokeAuthSession,
  type AuthSessionDto,
  type OpsChannelDto,
  type OpsChannelEntitlementPayload,
  type OpsOverviewDto,
  type OpsUserDto,
} from '../lib/realApi'
import {
  currentAuthUser,
  currentIsOpsAdmin,
  setupStatus,
} from '../lib/sessionBoot'
import { useUserProfile } from '../lib/userProfile'

const emit = defineEmits<{
  (e: 'logged-out'): void
}>()

const { locale } = useI18n()
const { userProfile, updateProfile } = useUserProfile()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

type PortalTab = 'account' | 'instances' | 'ops'

function initialTab(): PortalTab {
  if (typeof window !== 'undefined' && window.location.pathname.startsWith('/ops') && currentIsOpsAdmin.value) {
    return 'ops'
  }
  return 'account'
}

const activeTab = ref<PortalTab>(initialTab())

watch(currentIsOpsAdmin, (isAdmin) => {
  if (isAdmin && typeof window !== 'undefined' && window.location.pathname.startsWith('/ops')) {
    activeTab.value = 'ops'
  }
  if (!isAdmin && activeTab.value === 'ops') {
    activeTab.value = 'account'
  }
})

const officialServerUrl = computed(() => {
  if (setupStatus.value?.server_url) return setupStatus.value.server_url.replace(/\/+$/, '')
  if (typeof window !== 'undefined') return window.location.origin
  return 'https://denv.lincube.top'
})

const displayHandle = computed(() => {
  const raw = currentAuthUser.value?.handle || 'user'
  return raw.startsWith('@') ? raw : `@${raw}`
})

const avatarSrc = computed(() =>
  resolveMediaAssetUrl(currentAuthUser.value?.avatar_url || userProfile.value.avatar || ''),
)

// ---- Toast banner ----
const toastMsg = ref('')
const toastKind = ref<'ok' | 'err'>('ok')
let toastTimer: ReturnType<typeof setTimeout> | null = null

function notify(msg: string, kind: 'ok' | 'err' = 'ok'): void {
  toastMsg.value = msg
  toastKind.value = kind
  if (toastTimer) clearTimeout(toastTimer)
  toastTimer = setTimeout(() => {
    toastMsg.value = ''
  }, 3600)
}

async function copyText(text: string, label: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    notify(copy(`已复制 ${label}`, `Copied ${label}`))
  } catch {
    notify(copy('复制失败，请手动复制', 'Copy failed'), 'err')
  }
}

// ---- Account profile (avatar is strictly read-only from GitHub) ----
const displayNameDraft = ref(
  currentAuthUser.value?.display_name || userProfile.value.displayName || '',
)
const bioDraft = ref(
  (currentAuthUser.value as { status_text?: string } | null)?.status_text ?? userProfile.value.bio ?? '',
)
const profileSaving = ref(false)

watch(currentAuthUser, (u) => {
  if (!u) return
  displayNameDraft.value = u.display_name || u.handle || ''
  bioDraft.value = (u as { status_text?: string }).status_text ?? ''
})

async function saveOfficialProfile(): Promise<void> {
  const dn = displayNameDraft.value.trim()
  if (!dn) {
    notify(copy('显示名称不能为空', 'Display name cannot be empty'), 'err')
    return
  }
  profileSaving.value = true
  try {
    const res = await patchAuthMeProfile({
      display_name: dn,
      status_text: bioDraft.value.trim(),
    })
    currentAuthUser.value = res.user
    updateProfile({
      displayName: res.user.display_name || dn,
      avatar: res.user.avatar_url || userProfile.value.avatar,
      bio: (res.user as { status_text?: string }).status_text ?? bioDraft.value.trim(),
    })
    notify(copy('官方账号资料已保存', 'Official profile updated'))
  } catch (err: unknown) {
    notify(err instanceof Error ? err.message : String(err), 'err')
  } finally {
    profileSaving.value = false
  }
}

// ---- Sessions ----
const sessions = ref<AuthSessionDto[]>([])
const currentSessionId = ref('')
const sessionsLoading = ref(false)
const revokingId = ref('')

async function loadSessions(): Promise<void> {
  sessionsLoading.value = true
  try {
    const res = await listAuthSessions()
    currentSessionId.value = res.current_session_id ?? ''
    sessions.value = res.sessions ?? res.items ?? []
  } catch {
    sessions.value = []
  } finally {
    sessionsLoading.value = false
  }
}

async function handleRevokeSession(sid: string): Promise<void> {
  if (!sid || revokingId.value) return
  revokingId.value = sid
  try {
    await revokeAuthSession(sid)
    sessions.value = sessions.value.filter((s) => (s.id || s.session_id) !== sid)
    notify(copy('已吊销该设备会话', 'Session revoked'))
  } catch (err: unknown) {
    notify(err instanceof Error ? err.message : String(err), 'err')
  } finally {
    revokingId.value = ''
  }
}

// ---- My Self-Hosted Instances ----
const myChannels = ref<OpsChannelDto[]>([])
const myChannelsLoading = ref(false)
const myChannelsError = ref('')

async function loadMyChannels(): Promise<void> {
  myChannelsLoading.value = true
  myChannelsError.value = ''
  try {
    const res = await getOfficialMyChannels()
    myChannels.value = res.channels ?? []
  } catch (err: unknown) {
    myChannelsError.value = err instanceof Error ? err.message : String(err)
  } finally {
    myChannelsLoading.value = false
  }
}

const selfhostDockerSnippet = computed(
  () =>
    `docker run -d --name denv-selfhost -p 8090:8090 \\\n  -e DENV_PUBLIC_URL=https://chat.your-domain.com \\\n  -e DENV_OFFICIAL_URL=${officialServerUrl.value} \\\n  -v denv-data:/data \\\n  ghcr.io/tinadec/denv-selfhost:latest`,
)

// ---- Super Admin Console (/ops) ----
const opsLoading = ref(false)
const opsError = ref('')
const opsOverview = ref<OpsOverviewDto | null>(null)
const opsUsers = ref<OpsUserDto[]>([])
const opsChannels = ref<OpsChannelDto[]>([])
const userSearchQuery = ref('')
const togglingUserId = ref('')

// Entitlement editor modal/inline panel
const editingChannel = ref<OpsChannelDto | null>(null)
const entitlementSaving = ref(false)
const issuingLicenseId = ref('')
const entitlementDraft = ref<OpsChannelEntitlementPayload>({
  plan_tier: 'free',
  max_members: 10,
  max_worker_devices: 3,
  relay_enabled: false,
  allow_local_auth: false,
  grace_days: 7,
})

async function loadOpsData(): Promise<void> {
  if (!currentIsOpsAdmin.value) return
  opsLoading.value = true
  opsError.value = ''
  try {
    const [ov, us, ch] = await Promise.all([
      getOpsOverview(),
      getOpsUsers(userSearchQuery.value),
      getOpsChannels(),
    ])
    opsOverview.value = ov
    opsUsers.value = us.users ?? []
    opsChannels.value = ch.channels ?? []
  } catch (err: unknown) {
    opsError.value = err instanceof Error ? err.message : String(err)
  } finally {
    opsLoading.value = false
  }
}

async function searchOpsUsers(): Promise<void> {
  if (!currentIsOpsAdmin.value) return
  try {
    const res = await getOpsUsers(userSearchQuery.value)
    opsUsers.value = res.users ?? []
  } catch (err: unknown) {
    notify(err instanceof Error ? err.message : String(err), 'err')
  }
}

async function toggleUserState(u: OpsUserDto): Promise<void> {
  if (togglingUserId.value || u.id === currentAuthUser.value?.id) return
  const nextState: 'active' | 'suspended' = u.state === 'active' ? 'suspended' : 'active'
  togglingUserId.value = u.id
  try {
    const res = await patchOpsUserState(u.id, nextState)
    opsUsers.value = opsUsers.value.map((item) => (item.id === u.id ? res.user : item))
    notify(
      nextState === 'suspended'
        ? copy(`已停用账号 @${u.handle}`, `Suspended @${u.handle}`)
        : copy(`已恢复账号 @${u.handle}`, `Reactivated @${u.handle}`),
    )
    if (opsOverview.value) {
      const active = opsUsers.value.filter((x) => x.state === 'active').length
      opsOverview.value.stats.active_users = active
      opsOverview.value.stats.suspended_users = opsUsers.value.length - active
    }
  } catch (err: unknown) {
    notify(err instanceof Error ? err.message : String(err), 'err')
  } finally {
    togglingUserId.value = ''
  }
}

function openEntitlementEditor(ch: OpsChannelDto): void {
  editingChannel.value = ch
  const tier =
    ch.plan_tier === 'pro_expanded' || ch.plan_tier === 'enterprise_custom'
      ? ch.plan_tier
      : 'free'
  entitlementDraft.value = {
    plan_tier: tier,
    max_members: ch.max_members > 0 ? ch.max_members : 10,
    max_worker_devices: ch.max_worker_devices > 0 ? ch.max_worker_devices : 3,
    relay_enabled: Boolean(ch.relay_enabled),
    allow_local_auth: Boolean(ch.allow_local_auth),
    grace_days: ch.grace_days > 0 ? ch.grace_days : 7,
    license_expires_at: ch.license_expires_at ?? null,
  }
}

async function saveEntitlement(): Promise<void> {
  const target = editingChannel.value
  if (!target || entitlementSaving.value) return
  entitlementSaving.value = true
  try {
    const res = await putOpsChannelEntitlement(target.id, entitlementDraft.value)
    opsChannels.value = opsChannels.value.map((c) =>
      c.id === target.id
        ? {
            ...c,
            ...res.channel,
            owner_handle: c.owner_handle,
            owner_display_name: c.owner_display_name,
            owner_email: c.owner_email,
          }
        : c,
    )
    editingChannel.value = null
    notify(copy(`已更新实例 ${target.name} 配额授权`, `Entitlement updated for ${target.name}`))
  } catch (err: unknown) {
    notify(err instanceof Error ? err.message : String(err), 'err')
  } finally {
    entitlementSaving.value = false
  }
}

async function downloadOfflineLicense(ch: OpsChannelDto): Promise<void> {
  if (issuingLicenseId.value) return
  issuingLicenseId.value = ch.id
  try {
    const pol = await postOpsIssueLicenseFile(ch.id, ch.instance_pubkey_hex)
    const blob = new Blob([JSON.stringify(pol, null, 2)], { type: 'application/json' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `${ch.id}.denv-license`
    document.body.appendChild(a)
    a.click()
    a.remove()
    setTimeout(() => URL.revokeObjectURL(url), 3000)
    notify(copy(`已签发离线 License: ${ch.id}.denv-license`, `Issued ${ch.id}.denv-license`))
  } catch (err: unknown) {
    notify(err instanceof Error ? err.message : String(err), 'err')
  } finally {
    issuingLicenseId.value = ''
  }
}

function selectTab(tab: PortalTab): void {
  activeTab.value = tab
  if (typeof window !== 'undefined') {
    const targetPath = tab === 'ops' ? '/ops/' : '/'
    if (window.location.pathname !== targetPath) {
      window.history.replaceState({}, '', targetPath)
    }
  }
  if (tab === 'instances') {
    void loadMyChannels()
  } else if (tab === 'ops') {
    void loadOpsData()
  }
}

async function handleSignOut(): Promise<void> {
  await logout()
  emit('logged-out')
}

function formatPlanLabel(tier: string): string {
  if (tier === 'pro_expanded') return 'Pro'
  if (tier === 'enterprise_custom') return 'Enterprise'
  return 'Free'
}

function formatTime(ms?: number | null): string {
  if (!ms) return copy('从未', 'Never')
  try {
    return new Date(ms).toLocaleString()
  } catch {
    return String(ms)
  }
}

onMounted(() => {
  void loadSessions()
  void loadMyChannels()
  if (currentIsOpsAdmin.value) {
    void loadOpsData()
  }
})
</script>

<template>
  <div class="official-portal" data-testid="official-hub-portal">
    <header class="portal-header">
      <div class="portal-brand">
        <div class="portal-logo" aria-hidden="true">T</div>
        <div class="portal-brand-text">
          <strong class="portal-brand-title">Tinadec Official Hub</strong>
          <span class="portal-brand-sub">
            {{ copy('统一账号来源 / 自部署实例控制面', 'Unified Identity Source / Self-Host Control Plane') }}
          </span>
        </div>
      </div>

      <nav class="portal-nav" role="tablist">
        <button
          type="button"
          role="tab"
          class="portal-nav-btn"
          :class="{ active: activeTab === 'account' }"
          :aria-selected="activeTab === 'account'"
          data-testid="portal-tab-account"
          @click="selectTab('account')"
        >
          <UserRound :size="15" aria-hidden="true" />
          <span>{{ copy('我的官方账号', 'Official Account') }}</span>
        </button>
        <button
          type="button"
          role="tab"
          class="portal-nav-btn"
          :class="{ active: activeTab === 'instances' }"
          :aria-selected="activeTab === 'instances'"
          data-testid="portal-tab-instances"
          @click="selectTab('instances')"
        >
          <Server :size="15" aria-hidden="true" />
          <span>{{ copy('我的自部署实例', 'My Self-Host Instances') }}</span>
        </button>
        <button
          v-if="currentIsOpsAdmin"
          type="button"
          role="tab"
          class="portal-nav-btn portal-nav-btn--ops"
          :class="{ active: activeTab === 'ops' }"
          :aria-selected="activeTab === 'ops'"
          data-testid="portal-tab-ops"
          @click="selectTab('ops')"
        >
          <Shield :size="15" aria-hidden="true" />
          <span>{{ copy('超级管理员控制台', 'Super Admin Console') }}</span>
        </button>
      </nav>

      <div class="portal-user-actions">
        <div class="portal-user-chip">
          <img
            v-if="avatarSrc"
            :src="avatarSrc"
            :alt="displayNameDraft || displayHandle"
            class="portal-avatar-sm"
          />
          <span v-else class="portal-avatar-fallback">
            {{ (displayNameDraft || displayHandle).slice(0, 1).toUpperCase() }}
          </span>
          <div class="portal-user-chip-text">
            <span class="portal-user-name">{{ currentAuthUser?.display_name || displayHandle }}</span>
            <span class="portal-user-handle">{{ displayHandle }}</span>
          </div>
          <span
            v-if="currentIsOpsAdmin"
            class="portal-badge portal-badge--admin"
            data-testid="portal-super-admin-badge"
          >
            {{ copy('最高管理员', 'Super Admin') }}
          </span>
        </div>
        <UiButton variant="outline" size="sm" data-testid="portal-logout-btn" @click="handleSignOut">
          <LogOut :size="14" />
          {{ copy('退出', 'Sign out') }}
        </UiButton>
      </div>
    </header>

    <div
      v-if="toastMsg"
      class="portal-toast"
      :class="toastKind === 'err' ? 'portal-toast--err' : 'portal-toast--ok'"
      role="status"
    >
      <Check v-if="toastKind === 'ok'" :size="14" aria-hidden="true" />
      <ShieldAlert v-else :size="14" aria-hidden="true" />
      <span>{{ toastMsg }}</span>
    </div>

    <main class="portal-main">
      <!-- TAB 1: Official Account Center -->
      <section v-if="activeTab === 'account'" class="portal-grid" data-testid="portal-section-account">
        <div class="portal-card portal-card--hero">
          <div class="portal-profile-row">
            <div class="portal-avatar-lg-wrap">
              <img
                v-if="avatarSrc"
                :src="avatarSrc"
                :alt="displayNameDraft || displayHandle"
                class="portal-avatar-lg"
                data-testid="portal-github-avatar"
              />
              <span v-else class="portal-avatar-lg portal-avatar-fallback">
                {{ (displayNameDraft || displayHandle).slice(0, 1).toUpperCase() }}
              </span>
            </div>
            <div class="portal-profile-info">
              <div class="portal-profile-title-row">
                <h2>{{ currentAuthUser?.display_name || displayHandle }}</h2>
                <span class="portal-badge">{{ displayHandle }}</span>
                <span v-if="currentIsOpsAdmin" class="portal-badge portal-badge--admin">
                  {{ copy('平台最高管理员', 'Platform Super Admin') }}
                </span>
              </div>
              <p class="portal-muted">
                {{ currentAuthUser?.email || copy('未公开邮箱', 'No email') }}
              </p>
              <div class="portal-pill-row">
                <span class="portal-pill portal-pill--locked" data-testid="portal-avatar-locked-pill">
                  {{ copy('头像由 GitHub 原始外链自动同步，不支持手动修改', 'Avatar synced from GitHub (read-only)') }}
                </span>
                <button
                  type="button"
                  class="portal-copy-id"
                  @click="copyText(currentAuthUser?.id || '', 'User ID')"
                >
                  <Copy :size="12" aria-hidden="true" />
                  <span>{{ currentAuthUser?.id }}</span>
                </button>
              </div>
            </div>
          </div>

          <div class="portal-form-grid">
            <label class="portal-field">
              <span>{{ copy('显示名称', 'Display Name') }}</span>
              <UiInput v-model="displayNameDraft" :maxlength="80" />
            </label>
            <label class="portal-field">
              <span>{{ copy('签名状态', 'Status') }}</span>
              <UiTextarea v-model="bioDraft" :rows="2" :maxlength="200" />
            </label>
            <div class="portal-form-actions">
              <UiButton :disabled="profileSaving" @click="saveOfficialProfile">
                {{ profileSaving ? copy('保存中...', 'Saving...') : copy('保存资料', 'Save Profile') }}
              </UiButton>
            </div>
          </div>
        </div>

        <div class="portal-card">
          <div class="portal-card-head">
            <div>
              <h3>{{ copy('官方中枢与自部署 / Office 的关系', 'Official Hub, Self-Host, and TinadecOffice') }}</h3>
              <p class="portal-muted">
                {{
                  copy(
                    '此站点是 Tinadec 统一账号中心与实例注册表，不直接承载团队聊天数据。',
                    'This portal is Tinadec unified identity & instance control plane, not a single-team chat server.',
                  )
                }}
              </p>
            </div>
          </div>
          <div class="portal-arch-list">
            <div class="portal-arch-item">
              <Server :size="18" aria-hidden="true" />
              <div>
                <strong>{{ copy('自部署工作区 (denv-selfhost)', 'Self-Hosted Workspace (denv-selfhost)') }}</strong>
                <p>
                  {{
                    copy(
                      '团队聊天、项目管理、文件与 Agent 节点全部留在你自己部署的服务器中；登录与账号身份统一跳转回本官方中枢验证。',
                      'Chats, projects, files, and agent workers stay on your own server while delegating user authentication to this Official Hub.',
                    )
                  }}
                </p>
              </div>
            </div>
            <div class="portal-arch-item">
              <Laptop :size="18" aria-hidden="true" />
              <div>
                <strong>{{ copy('TinadecOffice 桌面端', 'TinadecOffice Desktop') }}</strong>
                <p>
                  {{
                    copy(
                      '在桌面端点击「使用 GitHub 登录 Tinadec 账号」即可直接复用当前官方身份与头像，跨设备无缝加入任意自部署工作区。',
                      'Sign in on TinadecOffice Desktop with GitHub to reuse this unified Tinadec account across all your self-hosted workspaces.',
                    )
                  }}
                </p>
              </div>
            </div>
          </div>
        </div>

        <div class="portal-card">
          <div class="portal-card-head">
            <div>
              <h3>{{ copy('已登录设备与会话', 'Active Sessions & Devices') }}</h3>
              <p class="portal-muted">
                {{ copy('查看当前使用此官方账号的浏览器和桌面端会话。', 'Inspect and revoke active browser and desktop sessions.') }}
              </p>
            </div>
            <UiButton variant="outline" size="sm" :disabled="sessionsLoading" @click="loadSessions">
              <RefreshCw :size="13" />
              {{ copy('刷新', 'Refresh') }}
            </UiButton>
          </div>
          <div v-if="sessions.length === 0" class="portal-empty">
            {{ copy('暂无其他活跃会话记录', 'No active sessions found') }}
          </div>
          <div v-else class="portal-session-list">
            <div v-for="s in sessions" :key="s.id || s.session_id" class="portal-session-row">
              <div class="portal-session-meta">
                <strong>{{ s.device_name || s.client_kind || 'Web Session' }}</strong>
                <span class="portal-muted">
                  {{ s.client_kind || 'web' }} / {{ s.ip_address || copy('未知 IP', 'Unknown IP') }}
                </span>
              </div>
              <div class="portal-session-actions">
                <span
                  v-if="(s.id || s.session_id) === currentSessionId"
                  class="portal-badge portal-badge--ok"
                >
                  {{ copy('当前会话', 'Current') }}
                </span>
                <UiButton
                  v-else
                  variant="outline"
                  size="sm"
                  :disabled="revokingId === (s.id || s.session_id)"
                  @click="handleRevokeSession(s.id || s.session_id || '')"
                >
                  <Trash2 :size="13" />
                  {{ copy('吊销', 'Revoke') }}
                </UiButton>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- TAB 2: My Self-Hosted Instances -->
      <section v-else-if="activeTab === 'instances'" class="portal-stack" data-testid="portal-section-instances">
        <div class="portal-card">
          <div class="portal-card-head">
            <div>
              <h2>{{ copy('我注册的自部署工作区', 'My Registered Self-Host Workspaces') }}</h2>
              <p class="portal-muted">
                {{
                  copy(
                    '所有绑定到当前官方账号的自部署 denv-selfhost 实例都会出现在这里，可直接进入工作区。',
                    'Every self-hosted denv-selfhost instance bound to your Official account appears here.',
                  )
                }}
              </p>
            </div>
            <UiButton variant="outline" size="sm" :disabled="myChannelsLoading" @click="loadMyChannels">
              <RefreshCw :size="14" />
              {{ copy('刷新实例', 'Refresh') }}
            </UiButton>
          </div>

          <p v-if="myChannelsError" class="portal-error">{{ myChannelsError }}</p>

          <div v-if="!myChannelsLoading && myChannels.length === 0" class="portal-empty-box">
            <strong>{{ copy('你还没有绑定自部署工作区', 'No self-hosted workspaces bound yet') }}</strong>
            <p class="portal-muted">
              {{
                copy(
                  '在你自己的服务器启动 denv-selfhost 并打开首次初始化页面，系统会自动跳转回此官方中枢完成绑定。',
                  'Start denv-selfhost on your server and open its first-run setup page to bind it to your Official account.',
                )
              }}
            </p>
          </div>

          <div v-else class="portal-instance-grid">
            <article v-for="ch in myChannels" :key="ch.id" class="portal-instance-card">
              <div class="portal-instance-top">
                <div>
                  <h3>{{ ch.name }}</h3>
                  <code class="portal-code-inline">{{ ch.id }}</code>
                </div>
                <div class="portal-pill-row">
                  <span class="portal-badge" :class="ch.online ? 'portal-badge--ok' : ''">
                    {{ ch.online ? copy('心跳在线', 'Online') : copy('未上报心跳', 'Idle') }}
                  </span>
                  <span class="portal-badge portal-badge--tier">{{ formatPlanLabel(ch.plan_tier) }}</span>
                </div>
              </div>
              <p v-if="ch.description" class="portal-muted">{{ ch.description }}</p>
              <div class="portal-kv-row">
                <span>{{ copy('成员', 'Members') }}: {{ ch.reported_members }} / {{ ch.max_members || 10 }}</span>
                <span>{{ copy('节点', 'Workers') }}: {{ ch.reported_workers }} / {{ ch.max_worker_devices || 3 }}</span>
                <span>{{ copy('最近心跳', 'Last heartbeat') }}: {{ formatTime(ch.last_heartbeat_at) }}</span>
              </div>
              <div class="portal-instance-footer">
                <span class="portal-muted">{{ ch.endpoint_url || copy('未配置公网地址', 'No endpoint URL') }}</span>
                <a
                  v-if="ch.endpoint_url"
                  :href="ch.endpoint_url"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="portal-link-btn"
                >
                  <span>{{ copy('打开工作区', 'Open Workspace') }}</span>
                  <ExternalLink :size="13" aria-hidden="true" />
                </a>
              </div>
            </article>
          </div>
        </div>

        <div class="portal-card">
          <div class="portal-card-head">
            <div>
              <h3>{{ copy('快速部署一个新的自部署实例', 'Deploy a New Self-Host Instance') }}</h3>
              <p class="portal-muted">
                {{
                  copy(
                    '默认指向当前官方中枢，强制通过 GitHub 统一账号登录并自动同步头像。',
                    'Points to this Official Hub by default with unified GitHub authentication.',
                  )
                }}
              </p>
            </div>
            <UiButton
              variant="outline"
              size="sm"
              @click="copyText(selfhostDockerSnippet, 'Docker 命令')"
            >
              <Copy :size="13" />
              {{ copy('复制命令', 'Copy') }}
            </UiButton>
          </div>
          <pre class="portal-code-block">{{ selfhostDockerSnippet }}</pre>
        </div>
      </section>

      <!-- TAB 3: Super Admin Console (/ops) -->
      <section
        v-else-if="activeTab === 'ops' && currentIsOpsAdmin"
        class="portal-stack"
        data-testid="portal-section-ops"
      >
        <div class="portal-card">
          <div class="portal-card-head">
            <div>
              <h2>{{ copy('官方平台超级管理员控制台', 'Official Platform Super Admin Console') }}</h2>
              <p class="portal-muted">
                {{
                  copy(
                    '管理全部官方 GitHub 账号、自部署实例注册表、套餐配额授权与离线 Ed25519 License 签发。',
                    'Manage all Official GitHub accounts, self-hosted instance registry, plan entitlements, and offline Ed25519 licenses.',
                  )
                }}
              </p>
            </div>
            <UiButton variant="outline" size="sm" :disabled="opsLoading" @click="loadOpsData">
              <RefreshCw :size="14" />
              {{ copy('刷新全部', 'Refresh All') }}
            </UiButton>
          </div>

          <p v-if="opsError" class="portal-error">{{ opsError }}</p>

          <div v-if="opsOverview" class="portal-kpi-grid" data-testid="ops-kpi-grid">
            <div class="portal-kpi">
              <span class="portal-kpi-label">{{ copy('总官方账号', 'Total Users') }}</span>
              <strong class="portal-kpi-val">{{ opsOverview.stats.total_users }}</strong>
              <span class="portal-muted">
                {{ copy(`活跃 ${opsOverview.stats.active_users} / 停用 ${opsOverview.stats.suspended_users}`, `Active ${opsOverview.stats.active_users} / Suspended ${opsOverview.stats.suspended_users}`) }}
              </span>
            </div>
            <div class="portal-kpi">
              <span class="portal-kpi-label">{{ copy('已注册实例', 'Registered Channels') }}</span>
              <strong class="portal-kpi-val">{{ opsOverview.stats.total_channels }}</strong>
              <span class="portal-muted">
                {{ copy(`在线 ${opsOverview.stats.online_channels} / 付费授权 ${opsOverview.stats.paid_channels}`, `Online ${opsOverview.stats.online_channels} / Paid ${opsOverview.stats.paid_channels}`) }}
              </span>
            </div>
            <div class="portal-kpi">
              <span class="portal-kpi-label">{{ copy('登录与头像策略', 'Auth & Avatar Policy') }}</span>
              <strong class="portal-kpi-val">{{ opsOverview.official_auth_mode }}</strong>
              <span class="portal-muted">
                {{
                  opsOverview.avatar_locked
                    ? copy('头像已锁定为 GitHub 同步', 'Avatars locked to GitHub')
                    : copy('允许自定义头像', 'Custom avatars allowed')
                }}
              </span>
            </div>
            <div class="portal-kpi">
              <span class="portal-kpi-label">{{ copy('官方 License 公钥', 'License Ed25519 Pubkey') }}</span>
              <code class="portal-code-inline portal-code-truncate">
                {{ opsOverview.license_pubkey_hex || 'N/A' }}
              </code>
              <button
                v-if="opsOverview.license_pubkey_hex"
                type="button"
                class="portal-copy-id"
                @click="copyText(opsOverview.license_pubkey_hex, 'License Pubkey')"
              >
                <KeyRound :size="12" aria-hidden="true" />
                <span>{{ copy('复制公钥', 'Copy Pubkey') }}</span>
              </button>
            </div>
          </div>
        </div>

        <!-- Users Management -->
        <div class="portal-card">
          <div class="portal-card-head">
            <div class="portal-title-with-icon">
              <Users :size="18" aria-hidden="true" />
              <div>
                <h3>{{ copy('官方账号管理', 'Official Accounts') }}</h3>
                <p class="portal-muted">
                  {{ copy('所有通过 GitHub 注册的 Tinadec 统一账号。', 'All Tinadec accounts registered via GitHub.') }}
                </p>
              </div>
            </div>
            <div class="portal-search-row">
              <UiInput
                v-model="userSearchQuery"
                :placeholder="copy('搜索 handle / 邮箱 / usr_ID', 'Search handle / email / usr_ID')"
                @keyup.enter="searchOpsUsers"
              />
              <UiButton variant="outline" size="sm" @click="searchOpsUsers">
                <Search :size="14" />
                {{ copy('搜索', 'Search') }}
              </UiButton>
            </div>
          </div>

          <div class="portal-table-wrap">
            <table class="portal-table" data-testid="ops-users-table">
              <thead>
                <tr>
                  <th>{{ copy('用户', 'User') }}</th>
                  <th>{{ copy('邮箱 / ID', 'Email / ID') }}</th>
                  <th>{{ copy('身份', 'Role') }}</th>
                  <th>{{ copy('实例数', 'Channels') }}</th>
                  <th>{{ copy('状态', 'State') }}</th>
                  <th>{{ copy('操作', 'Action') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="u in opsUsers" :key="u.id">
                  <td>
                    <div class="portal-user-cell">
                      <img v-if="u.avatar_url" :src="u.avatar_url" :alt="u.handle" class="portal-avatar-sm" />
                      <span v-else class="portal-avatar-fallback">{{ u.handle.slice(0, 1).toUpperCase() }}</span>
                      <div>
                        <strong>{{ u.display_name }}</strong>
                        <div class="portal-muted">@{{ u.handle }}</div>
                      </div>
                    </div>
                  </td>
                  <td>
                    <div>{{ u.email }}</div>
                    <code class="portal-code-inline">{{ u.id }}</code>
                  </td>
                  <td>
                    <div class="portal-pill-row">
                      <span v-if="u.is_ops_admin" class="portal-badge portal-badge--admin">
                        {{ copy('最高管理员', 'Super Admin') }}
                      </span>
                      <span v-if="u.github_linked" class="portal-badge">GitHub</span>
                    </div>
                  </td>
                  <td>{{ u.owned_channels }}</td>
                  <td>
                    <span
                      class="portal-badge"
                      :class="u.state === 'active' ? 'portal-badge--ok' : 'portal-badge--danger'"
                    >
                      {{ u.state === 'active' ? copy('正常', 'Active') : copy('已停用', 'Suspended') }}
                    </span>
                  </td>
                  <td>
                    <UiButton
                      variant="outline"
                      size="sm"
                      :disabled="u.id === currentAuthUser?.id || togglingUserId === u.id"
                      @click="toggleUserState(u)"
                    >
                      {{
                        u.id === currentAuthUser?.id
                          ? copy('当前账号', 'Current')
                          : u.state === 'active'
                            ? copy('停用', 'Suspend')
                            : copy('恢复', 'Activate')
                      }}
                    </UiButton>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- Registered Channels & Entitlements -->
        <div class="portal-card">
          <div class="portal-card-head">
            <div class="portal-title-with-icon">
              <Server :size="18" aria-hidden="true" />
              <div>
                <h3>{{ copy('自部署实例与 License 授权管理', 'Registered Instances & License Entitlements') }}</h3>
                <p class="portal-muted">
                  {{ copy('查看每个实例的心跳配额、调整套餐权限并签发离线 License 文件。', 'Inspect heartbeats, edit plan entitlements, and issue offline license files.') }}
                </p>
              </div>
            </div>
          </div>

          <div v-if="opsChannels.length === 0" class="portal-empty">
            {{ copy('当前还没有自部署实例向此官方中枢注册。', 'No self-hosted instances registered yet.') }}
          </div>

          <div v-else class="portal-table-wrap">
            <table class="portal-table" data-testid="ops-channels-table">
              <thead>
                <tr>
                  <th>{{ copy('实例', 'Channel') }}</th>
                  <th>{{ copy('归属账号', 'Owner') }}</th>
                  <th>{{ copy('套餐 / 配额', 'Plan / Quota') }}</th>
                  <th>{{ copy('心跳状态', 'Heartbeat') }}</th>
                  <th>{{ copy('操作', 'Actions') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="ch in opsChannels" :key="ch.id">
                  <td>
                    <strong>{{ ch.name }}</strong>
                    <div><code class="portal-code-inline">{{ ch.id }}</code></div>
                    <div v-if="ch.endpoint_url" class="portal-muted">{{ ch.endpoint_url }}</div>
                  </td>
                  <td>
                    <div>{{ ch.owner_display_name || ch.owner_handle || ch.owner_user_id }}</div>
                    <div class="portal-muted">{{ ch.owner_email || ch.owner_user_id }}</div>
                  </td>
                  <td>
                    <span class="portal-badge portal-badge--tier">{{ formatPlanLabel(ch.plan_tier) }}</span>
                    <div class="portal-muted">
                      {{ copy('成员', 'Members') }} {{ ch.reported_members }}/{{ ch.max_members || 10 }}
                    </div>
                    <div class="portal-muted">
                      {{ copy('节点', 'Workers') }} {{ ch.reported_workers }}/{{ ch.max_worker_devices || 3 }}
                    </div>
                  </td>
                  <td>
                    <span class="portal-badge" :class="ch.online ? 'portal-badge--ok' : ''">
                      {{ ch.online ? copy('在线', 'Online') : copy('离线/未上报', 'Idle') }}
                    </span>
                    <div class="portal-muted">{{ formatTime(ch.last_heartbeat_at) }}</div>
                  </td>
                  <td>
                    <div class="portal-action-row">
                      <UiButton variant="outline" size="sm" @click="openEntitlementEditor(ch)">
                        <SlidersHorizontal :size="13" />
                        {{ copy('调整授权', 'Entitle') }}
                      </UiButton>
                      <UiButton
                        variant="outline"
                        size="sm"
                        :disabled="ch.plan_tier === 'free' || issuingLicenseId === ch.id"
                        @click="downloadOfflineLicense(ch)"
                      >
                        <Download :size="13" />
                        {{ copy('离线 License', 'License') }}
                      </UiButton>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <!-- Inline Entitlement Editor Drawer -->
          <div v-if="editingChannel" class="portal-editor-box" data-testid="ops-entitlement-editor">
            <div class="portal-card-head">
              <div>
                <h4>{{ copy(`编辑实例授权: ${editingChannel.name}`, `Edit Entitlement: ${editingChannel.name}`) }}</h4>
                <code class="portal-code-inline">{{ editingChannel.id }}</code>
              </div>
              <UiButton variant="outline" size="sm" @click="editingChannel = null">
                {{ copy('取消', 'Cancel') }}
              </UiButton>
            </div>
            <div class="portal-editor-grid">
              <div class="portal-field">
                <span>{{ copy('套餐等级', 'Plan Tier') }}</span>
                <div class="portal-tier-group" role="radiogroup">
                  <button
                    type="button"
                    class="portal-tier-btn"
                    :class="{ active: entitlementDraft.plan_tier === 'free' }"
                    @click="entitlementDraft.plan_tier = 'free'"
                  >
                    Free
                  </button>
                  <button
                    type="button"
                    class="portal-tier-btn"
                    :class="{ active: entitlementDraft.plan_tier === 'pro_expanded' }"
                    @click="entitlementDraft.plan_tier = 'pro_expanded'"
                  >
                    Pro
                  </button>
                  <button
                    type="button"
                    class="portal-tier-btn"
                    :class="{ active: entitlementDraft.plan_tier === 'enterprise_custom' }"
                    @click="entitlementDraft.plan_tier = 'enterprise_custom'"
                  >
                    Enterprise
                  </button>
                </div>
              </div>
              <label class="portal-field">
                <span>{{ copy('最大成员数', 'Max Members') }}</span>
                <input v-model.number="entitlementDraft.max_members" type="number" min="1" class="portal-select" />
              </label>
              <label class="portal-field">
                <span>{{ copy('最大 Worker 节点数', 'Max Worker Devices') }}</span>
                <input v-model.number="entitlementDraft.max_worker_devices" type="number" min="1" class="portal-select" />
              </label>
              <label class="portal-field">
                <span>{{ copy('离线宽限天数', 'Grace Days') }}</span>
                <input v-model.number="entitlementDraft.grace_days" type="number" min="1" class="portal-select" />
              </label>
            </div>
            <div class="portal-switch-row">
              <label class="portal-switch-item">
                <UiSwitch v-model="entitlementDraft.relay_enabled" />
                <span>{{ copy('开启官方中继 Relay', 'Enable Official Relay') }}</span>
              </label>
              <label class="portal-switch-item">
                <UiSwitch v-model="entitlementDraft.allow_local_auth" />
                <span>{{ copy('允许本地密码回退 (仅企业私网)', 'Allow Local Auth Fallback') }}</span>
              </label>
            </div>
            <div class="portal-form-actions">
              <UiButton :disabled="entitlementSaving" @click="saveEntitlement">
                {{ entitlementSaving ? copy('保存中...', 'Saving...') : copy('保存授权', 'Save Entitlement') }}
              </UiButton>
            </div>
          </div>
        </div>
      </section>
    </main>
  </div>
</template>

<style scoped>
.official-portal {
  min-height: 100dvh;
  background: var(--bg-canvas, #0d1117);
  color: var(--text-primary, #e6edf3);
  display: flex;
  flex-direction: column;
}

.portal-header {
  position: sticky;
  top: 0;
  z-index: 30;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 14px 24px;
  border-bottom: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.1));
  background: color-mix(in srgb, var(--bg-surface, #161b22) 92%, transparent);
  backdrop-filter: blur(12px);
}

.portal-brand {
  display: flex;
  align-items: center;
  gap: 12px;
}

.portal-logo {
  width: 34px;
  height: 34px;
  border-radius: 10px;
  background: linear-gradient(135deg, #2563eb, #0ea5e9);
  color: #ffffff;
  font-weight: 800;
  font-size: 16px;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.portal-brand-text {
  display: flex;
  flex-direction: column;
}

.portal-brand-title {
  font-size: 15px;
  line-height: 1.2;
}

.portal-brand-sub {
  font-size: 12px;
  color: var(--text-muted, #8b949e);
}

.portal-nav {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.portal-nav-btn {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 8px 14px;
  border-radius: 10px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-secondary, #adbac7);
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease, border-color 0.15s ease;
}

.portal-nav-btn:hover {
  background: var(--surface-hover, rgba(255, 255, 255, 0.06));
  color: var(--text-primary);
}

.portal-nav-btn.active {
  background: var(--surface-selected, rgba(56, 139, 253, 0.16));
  border-color: var(--border-accent, rgba(56, 139, 253, 0.45));
  color: var(--text-primary);
}

.portal-nav-btn--ops.active {
  background: rgba(245, 158, 11, 0.16);
  border-color: rgba(245, 158, 11, 0.5);
}

.portal-user-actions {
  display: flex;
  align-items: center;
  gap: 12px;
}

.portal-user-chip {
  display: flex;
  align-items: center;
  gap: 9px;
}

.portal-user-chip-text {
  display: flex;
  flex-direction: column;
  line-height: 1.2;
}

.portal-user-name {
  font-size: 13px;
  font-weight: 600;
}

.portal-user-handle {
  font-size: 11px;
  color: var(--text-muted, #8b949e);
}

.portal-avatar-sm {
  width: 30px;
  height: 30px;
  border-radius: 50%;
  object-fit: cover;
  flex-shrink: 0;
}

.portal-avatar-lg-wrap {
  flex-shrink: 0;
}

.portal-avatar-lg {
  width: 72px;
  height: 72px;
  border-radius: 50%;
  object-fit: cover;
  border: 2px solid var(--border-card, rgba(255, 255, 255, 0.15));
}

.portal-avatar-fallback {
  width: 30px;
  height: 30px;
  border-radius: 50%;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  background: var(--surface-button, #21262d);
  color: var(--text-primary);
  font-weight: 700;
}

.portal-toast {
  position: fixed;
  top: 72px;
  right: 24px;
  z-index: 60;
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 10px 14px;
  border-radius: 10px;
  font-size: 13px;
  font-weight: 600;
  box-shadow: 0 12px 30px rgba(0, 0, 0, 0.28);
}

.portal-toast--ok {
  background: #14532d;
  color: #dcfce7;
  border: 1px solid #22c55e;
}

.portal-toast--err {
  background: #7f1d1d;
  color: #fee2e2;
  border: 1px solid #ef4444;
}

.portal-main {
  width: 100%;
  max-width: 1160px;
  margin: 0 auto;
  padding: 24px;
  flex: 1;
}

.portal-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 18px;
}

.portal-stack {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.portal-card {
  background: var(--bg-surface, #161b22);
  border: 1px solid var(--border-card, rgba(255, 255, 255, 0.1));
  border-radius: 14px;
  padding: 20px;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.portal-card--hero {
  grid-column: 1 / -1;
}

.portal-card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.portal-card-head h2,
.portal-card-head h3,
.portal-card-head h4 {
  margin: 0 0 4px;
}

.portal-title-with-icon {
  display: flex;
  align-items: flex-start;
  gap: 10px;
}

.portal-profile-row {
  display: flex;
  align-items: center;
  gap: 18px;
  flex-wrap: wrap;
}

.portal-profile-info {
  flex: 1;
  min-width: 240px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.portal-profile-title-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.portal-profile-title-row h2 {
  margin: 0;
  font-size: 20px;
}

.portal-pill-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.portal-badge {
  display: inline-flex;
  align-items: center;
  padding: 2px 9px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 700;
  background: var(--surface-button, rgba(255, 255, 255, 0.08));
  color: var(--text-primary);
}

.portal-badge--admin {
  background: rgba(245, 158, 11, 0.2);
  color: #fbbf24;
  border: 1px solid rgba(245, 158, 11, 0.45);
}

.portal-badge--ok {
  background: rgba(34, 197, 94, 0.18);
  color: #4ade80;
}

.portal-badge--danger {
  background: rgba(239, 68, 68, 0.2);
  color: #f87171;
}

.portal-badge--tier {
  background: rgba(59, 130, 246, 0.2);
  color: #60a5fa;
}

.portal-pill {
  display: inline-flex;
  align-items: center;
  padding: 4px 10px;
  border-radius: 8px;
  font-size: 12px;
  background: var(--surface-button, rgba(255, 255, 255, 0.06));
  color: var(--text-secondary, #adbac7);
}

.portal-pill--locked {
  border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.12));
}

.portal-copy-id {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 9px;
  border-radius: 8px;
  border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.12));
  background: transparent;
  color: var(--text-muted, #8b949e);
  font-size: 12px;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  cursor: pointer;
}

.portal-copy-id:hover {
  color: var(--text-primary);
}

.portal-form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px;
}

.portal-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
}

.portal-form-actions {
  grid-column: 1 / -1;
  display: flex;
  justify-content: flex-end;
}

.portal-muted {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted, #8b949e);
}

.portal-error {
  margin: 0;
  padding: 10px 12px;
  border-radius: 10px;
  background: rgba(239, 68, 68, 0.14);
  color: #fca5a5;
  font-size: 13px;
}

.portal-arch-list {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.portal-arch-item {
  display: flex;
  align-items: flex-start;
  gap: 12px;
  padding: 12px;
  border-radius: 10px;
  background: var(--bg-subtle, rgba(255, 255, 255, 0.03));
  border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
}

.portal-arch-item p {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--text-muted, #8b949e);
  line-height: 1.5;
}

.portal-session-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.portal-session-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
}

.portal-session-meta {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.portal-empty,
.portal-empty-box {
  padding: 20px;
  border-radius: 12px;
  border: 1px dashed var(--border-subtle, rgba(255, 255, 255, 0.14));
  text-align: center;
  color: var(--text-muted, #8b949e);
}

.portal-empty-box strong {
  display: block;
  color: var(--text-primary);
  margin-bottom: 6px;
}

.portal-instance-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px;
}

.portal-instance-card {
  padding: 16px;
  border-radius: 12px;
  border: 1px solid var(--border-card, rgba(255, 255, 255, 0.1));
  background: var(--bg-subtle, rgba(255, 255, 255, 0.02));
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.portal-instance-top {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
}

.portal-instance-top h3 {
  margin: 0 0 4px;
  font-size: 16px;
}

.portal-kv-row {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  font-size: 12px;
  color: var(--text-secondary);
}

.portal-instance-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding-top: 8px;
  border-top: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
}

.portal-link-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  border-radius: 8px;
  background: #2563eb;
  color: #ffffff;
  font-size: 12px;
  font-weight: 600;
  text-decoration: none;
}

.portal-code-inline {
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 11px;
  color: var(--text-muted, #8b949e);
}

.portal-code-truncate {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.portal-code-block {
  margin: 0;
  padding: 14px;
  border-radius: 10px;
  background: rgba(0, 0, 0, 0.35);
  border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.1));
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 12px;
  overflow-x: auto;
  color: #e2e8f0;
}

.portal-kpi-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
}

.portal-kpi {
  padding: 14px;
  border-radius: 12px;
  border: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.1));
  background: var(--bg-subtle, rgba(255, 255, 255, 0.02));
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.portal-kpi-label {
  font-size: 12px;
  color: var(--text-muted, #8b949e);
}

.portal-kpi-val {
  font-size: 22px;
  line-height: 1.1;
}

.portal-search-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.portal-table-wrap {
  overflow-x: auto;
}

.portal-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 13px;
}

.portal-table th,
.portal-table td {
  text-align: left;
  padding: 10px 12px;
  border-bottom: 1px solid var(--border-subtle, rgba(255, 255, 255, 0.08));
  vertical-align: middle;
}

.portal-table th {
  font-size: 11px;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--text-muted, #8b949e);
}

.portal-user-cell {
  display: flex;
  align-items: center;
  gap: 10px;
}

.portal-action-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.portal-editor-box {
  margin-top: 8px;
  padding: 16px;
  border-radius: 12px;
  border: 1px solid var(--border-accent, rgba(56, 139, 253, 0.45));
  background: var(--bg-subtle, rgba(56, 139, 253, 0.06));
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.portal-editor-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
}

.portal-tier-group {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.portal-tier-btn {
  height: 36px;
  padding: 0 11px;
  border-radius: 8px;
  border: 1px solid var(--border-card, rgba(255, 255, 255, 0.16));
  background: var(--bg-surface, #161b22);
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}

.portal-tier-btn.active {
  background: rgba(56, 139, 253, 0.22);
  border-color: rgba(56, 139, 253, 0.6);
  color: var(--text-primary);
}

.portal-select {
  height: 36px;
  border-radius: 8px;
  border: 1px solid var(--border-card, rgba(255, 255, 255, 0.16));
  background: var(--bg-surface, #161b22);
  color: var(--text-primary);
  padding: 0 10px;
  font-size: 13px;
}

.portal-switch-row {
  display: flex;
  align-items: center;
  gap: 20px;
  flex-wrap: wrap;
}

.portal-switch-item {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
}

@media (max-width: 900px) {
  .portal-grid,
  .portal-instance-grid,
  .portal-kpi-grid,
  .portal-editor-grid,
  .portal-form-grid {
    grid-template-columns: 1fr;
  }
}
</style>
