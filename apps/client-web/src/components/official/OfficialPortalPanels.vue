<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  Bot,
  Cloud,
  Compass,
  Copy,
  Download,
  ExternalLink,
  Globe,
  KeyRound,
  Laptop,
  Lock,
  Pause,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Server,
  Shield,
  Terminal,
  Trash2,
  UserRound,
} from '@lucide/vue'
import { UiButton, UiInput, UiSwitch, UiTextarea } from '@denv/tinadec-ui/ui'
import {
  createOfficialPersonalToken,
  deleteOfficialMyChannel,
  getOfficialMyChannelLicense,
  getOfficialMyChannels,
  getOfficialReleases,
  listAuthSessions,
  listOfficialAuthorizedInstances,
  listOfficialPersonalTokens,
  patchAuthMeProfile,
  patchOfficialMyChannel,
  postOfficialCloudWorkspace,
  postOfficialRotateChannelSecret,
  postOfficialSyncGitHub,
  resolveMediaAssetUrl,
  revokeAuthSession,
  revokeOfficialAuthorizedInstance,
  revokeOfficialPersonalToken,
  revokeOtherAuthSessions,
  searchPublicDirectory,
  type AuthSessionDto,
  type CloudWorkspaceQuotaDto,
  type OfficialPersonalTokenDto,
  type OfficialReleasesConfigDto,
  type OpsChannelDto,
  type PublicDirectoryResponseDto,
} from '../../lib/realApi'
import { currentAuthUser } from '../../lib/sessionBoot'
import { useUserProfile } from '../../lib/userProfile'

export type PortalPanelKey =
  | 'cloud-workspaces'
  | 'selfhost-fleet'
  | 'account-security'
  | 'directory'

const props = defineProps<{
  activePanel: PortalPanelKey
  officialServerUrl: string
  isZh: boolean
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, kind?: 'ok' | 'err'): void
  (e: 'enter-workspace', payload: { id: string; name: string; description?: string }): void
}>()

const copy = (zh: string, en: string) => (props.isZh ? zh : en)
const { userProfile, updateProfile } = useUserProfile()

// ---- Shared Channels & Quota ----
const channels = ref<OpsChannelDto[]>([])
const cloudQuota = ref<CloudWorkspaceQuotaDto>({
  used: 0,
  limit: 3,
  unlimited: false,
  default_max_members: 20,
  default_max_workers: 5,
})
const loadingChannels = ref(false)

const cloudWorkspaces = computed(() =>
  channels.value.filter((c) => c.host_mode === 'official_cloud' || c.host_mode === 'official'),
)
const selfhostInstances = computed(() =>
  channels.value.filter((c) => c.host_mode === 'selfhost'),
)

async function loadMyChannels(): Promise<void> {
  loadingChannels.value = true
  try {
    const res = await getOfficialMyChannels()
    channels.value = res.channels ?? []
    if (res.cloud_quota) cloudQuota.value = res.cloud_quota
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    loadingChannels.value = false
  }
}

// ---- Cloud Workspace Creation & Lifecycle ----
const newWsName = ref('')
const newWsDesc = ref('')
const newWsPublic = ref(false)
const newWsStyle = ref<'bubble' | 'compact'>('bubble')
const creatingWs = ref(false)
const busyChannelId = ref('')
const rotatedSecretBanner = ref<{ channelId: string; secret: string } | null>(null)

async function handleCreateCloudWorkspace(): Promise<void> {
  const name = newWsName.value.trim()
  if (!name) {
    emit('notify', copy('请输入云工作区名称', 'Workspace name is required'), 'err')
    return
  }
  creatingWs.value = true
  try {
    const res = await postOfficialCloudWorkspace({
      name,
      description: newWsDesc.value.trim(),
      is_public_listed: newWsPublic.value,
      default_chat_style: newWsStyle.value,
    })
    newWsName.value = ''
    newWsDesc.value = ''
    newWsPublic.value = false
    emit('notify', copy(`云工作区「${res.registered_channel.name}」已开通`, `Workspace "${res.registered_channel.name}" provisioned`))
    await loadMyChannels()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    creatingWs.value = false
  }
}

async function handleToggleChannelStatus(ch: OpsChannelDto): Promise<void> {
  busyChannelId.value = ch.id
  const nextStatus = ch.status === 'paused' ? 'active' : 'paused'
  try {
    await patchOfficialMyChannel(ch.id, { status: nextStatus })
    emit(
      'notify',
      nextStatus === 'paused'
        ? copy('工作区已暂停', 'Workspace paused')
        : copy('工作区已恢复运行', 'Workspace resumed'),
    )
    await loadMyChannels()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    busyChannelId.value = ''
  }
}

async function handleToggleChannelPublic(ch: OpsChannelDto, nextVal: boolean): Promise<void> {
  busyChannelId.value = ch.id
  try {
    await patchOfficialMyChannel(ch.id, { is_public_listed: nextVal })
    emit(
      'notify',
      nextVal
        ? copy('已上架到公共发现目录', 'Listed in public directory')
        : copy('已从公共目录隐藏', 'Hidden from public directory'),
    )
    await loadMyChannels()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    busyChannelId.value = ''
  }
}

async function handleDeleteChannel(ch: OpsChannelDto): Promise<void> {
  const ok = window.confirm(
    copy(
      `确认销毁/注销「${ch.name}」(${ch.id})？该操作不可恢复。`,
      `Delete "${ch.name}" (${ch.id})? This action cannot be undone.`,
    ),
  )
  if (!ok) return
  busyChannelId.value = ch.id
  try {
    await deleteOfficialMyChannel(ch.id)
    emit('notify', copy('已销毁工作区记录', 'Workspace deleted'))
    await loadMyChannels()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    busyChannelId.value = ''
  }
}

async function handleRotateSecret(ch: OpsChannelDto): Promise<void> {
  busyChannelId.value = ch.id
  try {
    const res = await postOfficialRotateChannelSecret(ch.id)
    rotatedSecretBanner.value = { channelId: ch.id, secret: res.channel_secret }
    emit('notify', copy('已轮换 channel_secret，请立即复制保存', 'Channel secret rotated. Copy it now.'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    busyChannelId.value = ''
  }
}

async function handleDownloadLicense(ch: OpsChannelDto): Promise<void> {
  busyChannelId.value = ch.id
  try {
    const lic = await getOfficialMyChannelLicense(ch.id, ch.instance_pubkey_hex)
    downloadJsonFile(`${ch.id}.denv-license`, lic)
    emit('notify', copy('已下载 .denv-license 离线授权文件', 'Downloaded .denv-license file'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    busyChannelId.value = ''
  }
}

// ---- Self-Host Deploy Wizard ----
type DeployPresetKey = 'docker' | 'linux' | 'cloudflare' | 'tailscale'
const deployPreset = ref<DeployPresetKey>('docker')
const wizardDomain = ref('https://denv.example.com')
const wizardPort = ref('8090')
const wizardTunnelToken = ref('eyJhIjoiWU9VUl9DTE9VREZMQVJFX1RVTk5FTF9UT0tFTiJ9')
const wizardTsAuthKey = ref('tskey-auth-xxxxxxxx')
const releases = ref<OfficialReleasesConfigDto | null>(null)

const deploySnippet = computed(() => {
  const pubUrl = wizardDomain.value.trim() || 'https://denv.example.com'
  const port = wizardPort.value.trim() || '8090'
  const official = props.officialServerUrl
  if (deployPreset.value === 'docker') {
    return `services:
  denv-selfhost:
    image: ghcr.io/tinadec/denv-selfhost:latest
    restart: unless-stopped
    ports:
      - "${port}:8090"
    volumes:
      - denv_data:/data
    environment:
      DENV_LISTEN_ADDR: ":8090"
      DENV_DATA_DIR: "/data"
      DENV_PUBLIC_URL: "${pubUrl}"
      DENV_OFFICIAL_URL: "${official}"

volumes:
  denv_data:`
  }
  if (deployPreset.value === 'linux') {
    return `curl -fsSL https://github.com/Tinadec/TinadecDenv/releases/latest/download/denv-selfhost-linux-amd64 -o denv-selfhost
chmod +x denv-selfhost
DENV_LISTEN_ADDR=":${port}" \\
DENV_DATA_DIR="./denv-data" \\
DENV_PUBLIC_URL="${pubUrl}" \\
DENV_OFFICIAL_URL="${official}" \\
./denv-selfhost`
  }
  if (deployPreset.value === 'cloudflare') {
    return `# 1. Save as .env alongside deploy/docker-compose.selfhost.yml
DENV_PUBLIC_URL=${pubUrl}
DENV_OFFICIAL_URL=${official}
CLOUDFLARE_TUNNEL_TOKEN=${wizardTunnelToken.value.trim() || '<your-token>'}

# 2. Launch denv-selfhost + built-in cloudflared sidecar (Zero public IP needed)
docker compose -f deploy/docker-compose.selfhost.yml --profile cloudflare up -d`
  }
  return `# Run denv-selfhost with built-in Tailscale tsnet mesh (zero port forwarding)
DENV_LISTEN_ADDR=":${port}" \\
DENV_DATA_DIR="./denv-data" \\
DENV_PUBLIC_URL="${pubUrl}" \\
DENV_OFFICIAL_URL="${official}" \\
DENV_TSNET_ENABLED=true \\
DENV_TSNET_HOSTNAME="tinadec-denv" \\
TS_AUTHKEY="${wizardTsAuthKey.value.trim() || '<tskey-auth-...>'}" \\
./denv-selfhost`
})

// ---- Account & Security Center ----
const displayNameDraft = ref(currentAuthUser.value?.display_name || userProfile.value.displayName || '')
const bioDraft = ref((currentAuthUser.value as { status_text?: string } | null)?.status_text ?? userProfile.value.bio ?? '')
const profileSaving = ref(false)
const githubSyncing = ref(false)

watch(currentAuthUser, (u) => {
  if (!u) return
  displayNameDraft.value = u.display_name || u.handle || ''
  bioDraft.value = (u as { status_text?: string }).status_text ?? ''
})

const avatarSrc = computed(() =>
  resolveMediaAssetUrl(currentAuthUser.value?.avatar_url || userProfile.value.avatar || ''),
)

async function saveProfile(): Promise<void> {
  const dn = displayNameDraft.value.trim()
  if (!dn) {
    emit('notify', copy('显示名称不能为空', 'Display name cannot be empty'), 'err')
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
    emit('notify', copy('官方账号资料已保存', 'Official profile saved'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    profileSaving.value = false
  }
}

async function handleSyncGitHub(): Promise<void> {
  githubSyncing.value = true
  try {
    const res = await postOfficialSyncGitHub()
    currentAuthUser.value = res.user
    updateProfile({
      displayName: res.user.display_name || res.user.handle,
      avatar: res.user.avatar_url || userProfile.value.avatar,
      bio: (res.user as { status_text?: string }).status_text ?? '',
    })
    emit('notify', copy('已从 GitHub 同步最新资料与头像', 'Synced latest profile & avatar from GitHub'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    githubSyncing.value = false
  }
}

// Sessions
const sessions = ref<AuthSessionDto[]>([])
const currentSessionId = ref('')
const loadingSessions = ref(false)
const revokingSessionId = ref('')
const revokingOthers = ref(false)

async function loadSessions(): Promise<void> {
  loadingSessions.value = true
  try {
    const res = await listAuthSessions()
    currentSessionId.value = res.current_session_id ?? ''
    sessions.value = res.sessions ?? res.items ?? []
  } catch {
    sessions.value = []
  } finally {
    loadingSessions.value = false
  }
}

async function handleRevokeSession(sid: string): Promise<void> {
  if (!sid) return
  revokingSessionId.value = sid
  try {
    await revokeAuthSession(sid)
    sessions.value = sessions.value.filter((s) => (s.id || s.session_id) !== sid)
    emit('notify', copy('已吊销该设备会话', 'Session revoked'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    revokingSessionId.value = ''
  }
}

async function handleRevokeOtherSessions(): Promise<void> {
  revokingOthers.value = true
  try {
    await revokeOtherAuthSessions()
    emit('notify', copy('已下线其他所有设备', 'All other devices signed out'))
    await loadSessions()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    revokingOthers.value = false
  }
}

// Authorized instances
const authorizedInstances = ref<OpsChannelDto[]>([])
async function loadAuthorizedInstances(): Promise<void> {
  try {
    const res = await listOfficialAuthorizedInstances()
    authorizedInstances.value = res.instances ?? []
  } catch {
    authorizedInstances.value = []
  }
}

async function handleRevokeAuthorized(ch: OpsChannelDto): Promise<void> {
  try {
    await revokeOfficialAuthorizedInstance(ch.id)
    emit('notify', copy(`已撤销「${ch.name}」的联邦凭据授权`, `Revoked authorization for "${ch.name}"`))
    await loadAuthorizedInstances()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

// Personal Access Tokens (PAT / CLI Token)
const tokens = ref<OfficialPersonalTokenDto[]>([])
const newPatName = ref('')
const newPatScopes = ref('cli,channels:read,channels:write')
const newPatExpiryDays = ref(90)
const creatingPat = ref(false)
const latestPlaintextPat = ref('')

async function loadTokens(): Promise<void> {
  try {
    const res = await listOfficialPersonalTokens()
    tokens.value = res.tokens ?? []
  } catch {
    tokens.value = []
  }
}

async function handleCreatePat(): Promise<void> {
  if (!newPatName.value.trim()) {
    emit('notify', copy('请输入令牌名称', 'Token name is required'), 'err')
    return
  }
  creatingPat.value = true
  try {
    const res = await createOfficialPersonalToken({
      name: newPatName.value.trim(),
      scopes: newPatScopes.value.trim() || 'cli,channels:read,channels:write',
      expires_in_days: Number(newPatExpiryDays.value) || 0,
    })
    latestPlaintextPat.value = res.plaintext
    newPatName.value = ''
    emit('notify', copy('PAT 个人访问令牌已创建，仅展示一次请妥善保存', 'Personal access token created. Copy it now.'))
    await loadTokens()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    creatingPat.value = false
  }
}

async function handleRevokePat(id: string): Promise<void> {
  try {
    await revokeOfficialPersonalToken(id)
    tokens.value = tokens.value.filter((t) => t.id !== id)
    emit('notify', copy('令牌已吊销', 'Token revoked'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

// ---- Public Directory ----
const dirQuery = ref('')
const dirKind = ref<'all' | 'channel' | 'agent'>('all')
const dirLoading = ref(false)
const dirData = ref<PublicDirectoryResponseDto>({ channels: [], agents: [] })

async function loadDirectory(): Promise<void> {
  dirLoading.value = true
  try {
    dirData.value = await searchPublicDirectory(dirQuery.value, dirKind.value)
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    dirLoading.value = false
  }
}

// ---- Helpers ----
async function copyText(text: string, label: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    emit('notify', copy(`已复制 ${label}`, `Copied ${label}`))
  } catch {
    emit('notify', copy('复制失败，请手动复制', 'Copy failed'), 'err')
  }
}

function downloadJsonFile(filename: string, obj: unknown): void {
  const blob = new Blob([JSON.stringify(obj, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function formatTs(ms?: number | null): string {
  if (!ms) return copy('从未', 'Never')
  try {
    return new Date(ms).toLocaleString()
  } catch {
    return String(ms)
  }
}

function formatPlanLabel(plan: string): string {
  if (plan === 'pro_expanded') return 'Pro'
  if (plan === 'enterprise_custom') return 'Enterprise'
  return 'Free'
}

async function refreshActivePanel(): Promise<void> {
  await loadMyChannels()
  if (props.activePanel === 'cloud-workspaces') {
    try {
      releases.value = await getOfficialReleases()
    } catch {
      // optional
    }
  } else if (props.activePanel === 'account-security') {
    await Promise.all([loadSessions(), loadAuthorizedInstances(), loadTokens()])
  } else if (props.activePanel === 'directory') {
    await loadDirectory()
  }
}

watch(
  () => props.activePanel,
  () => {
    void refreshActivePanel()
  },
)

onMounted(() => {
  void refreshActivePanel()
})

defineExpose({ refreshActivePanel })
</script>

<template>
  <div class="hub-stack">
    <!-- =================================================================== -->
    <!-- PANEL 1: Cloud Hosted Workspaces & Server One-Click Deployment      -->
    <!-- =================================================================== -->
    <template v-if="activePanel === 'cloud-workspaces'">
      <section class="hub-card" data-testid="portal-cloud-create-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Cloud :size="16" aria-hidden="true" />
              <span>{{ copy('开通官方云托管工作区', 'Provision Official Cloud Workspace') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{
                copy(
                  '由 Tinadec 官方多租户集群即时托管，开箱即用聊天、工作项看板与 AI 伙伴协作，无需自备服务器。',
                  'Instantly hosted on Tinadec Official multi-tenant cloud with chat, boards, and AI companions.',
                )
              }}
            </p>
          </div>
          <span class="hub-pill hub-pill--info">
            {{
              cloudQuota.unlimited
                ? copy(`已开通 ${cloudQuota.used} 个（超管无上限）`, `${cloudQuota.used} active (Unlimited)`)
                : copy(`免费云配额 ${cloudQuota.used} / ${cloudQuota.limit}`, `Cloud Quota ${cloudQuota.used} / ${cloudQuota.limit}`)
            }}
          </span>
        </div>

        <div v-if="!cloudQuota.unlimited" class="hub-quota-bar">
          <div
            class="hub-quota-fill"
            :style="{ width: `${Math.min(100, (cloudQuota.used / Math.max(1, cloudQuota.limit)) * 100)}%` }"
          />
        </div>

        <div class="hub-grid-2">
          <div class="hub-field">
            <label class="hub-label">{{ copy('工作区名称', 'Workspace Name') }}</label>
            <UiInput
              v-model="newWsName"
              data-testid="cloud-ws-name-input"
              :placeholder="copy('例如：产品研发协作空间', 'e.g. Product Engineering Space')"
            />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('默认聊天样式', 'Default Chat Style') }}</label>
            <div class="hub-seg-group">
              <button
                type="button"
                class="hub-seg-btn"
                :class="{ 'is-active': newWsStyle === 'bubble' }"
                @click="newWsStyle = 'bubble'"
              >
                {{ copy('气泡流（Bubble）', 'Bubble') }}
              </button>
              <button
                type="button"
                class="hub-seg-btn"
                :class="{ 'is-active': newWsStyle === 'compact' }"
                @click="newWsStyle = 'compact'"
              >
                {{ copy('紧凑信息流（Compact）', 'Compact') }}
              </button>
            </div>
          </div>
        </div>

        <div class="hub-field">
          <label class="hub-label">{{ copy('工作区简介', 'Description') }}</label>
          <UiTextarea
            v-model="newWsDesc"
            :rows="2"
            :placeholder="copy('描述该工作区的团队用途或协作目标…', 'Describe what your team collaborates on...')"
          />
        </div>

        <div class="hub-row-between">
          <label class="hub-row" style="cursor: pointer">
            <UiSwitch v-model="newWsPublic" />
            <span class="hub-label">{{ copy('公开上架至 Tinadec 社区发现目录', 'List publicly in Tinadec Discovery Directory') }}</span>
          </label>
          <UiButton
            variant="default"
            size="sm"
            data-testid="cloud-ws-create-btn"
            :disabled="creatingWs"
            @click="handleCreateCloudWorkspace"
          >
            <Plus :size="14" aria-hidden="true" />
            <span>{{ creatingWs ? copy('开通中…', 'Provisioning...') : copy('一键开通云工作区', 'Provision Workspace') }}</span>
          </UiButton>
        </div>
      </section>

      <section class="hub-card" data-testid="portal-cloud-list-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Server :size="16" aria-hidden="true" />
              <span>{{ copy('我的官方云工作区', 'My Cloud Hosted Workspaces') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('管理云工作区生命周期，点击「进入工作区」即可直接进入实时聊天与项目协作界面。', 'Manage lifecycle and jump straight into chat and project collaboration.') }}
            </p>
          </div>
          <UiButton variant="secondary" size="sm" :disabled="loadingChannels" @click="loadMyChannels">
            <RefreshCw :size="13" aria-hidden="true" />
            <span>{{ copy('刷新', 'Refresh') }}</span>
          </UiButton>
        </div>

        <div v-if="cloudWorkspaces.length === 0" class="hub-empty">
          {{ copy('暂未开通官方云工作区，可在上方一键创建。', 'No cloud workspaces yet. Provision one above.') }}
        </div>

        <div v-else class="hub-grid-2">
          <article v-for="ws in cloudWorkspaces" :key="ws.id" class="hub-card-subtle">
            <div class="hub-row-between">
              <div>
                <div class="hub-card-title">{{ ws.name }}</div>
                <div class="hub-mono">{{ ws.id }}</div>
              </div>
              <div class="hub-row">
                <span class="hub-pill" :class="ws.status === 'paused' ? 'hub-pill--warn' : 'hub-pill--ok'">
                  {{ ws.status === 'paused' ? copy('已暂停', 'Paused') : copy('运行中', 'Active') }}
                </span>
                <span class="hub-pill hub-pill--info">{{ formatPlanLabel(ws.plan_tier) }}</span>
              </div>
            </div>

            <p v-if="ws.description" class="hub-card-sub">{{ ws.description }}</p>

            <div class="hub-row">
              <span class="hub-pill">{{ copy(`成员 ${ws.reported_members}/${ws.max_members}`, `Members ${ws.reported_members}/${ws.max_members}`) }}</span>
              <span class="hub-pill">{{ copy(`Worker ${ws.reported_workers}/${ws.max_worker_devices}`, `Workers ${ws.reported_workers}/${ws.max_worker_devices}`) }}</span>
              <span class="hub-pill">{{ ws.is_public_listed ? copy('目录公开', 'Public') : copy('私有空间', 'Private') }}</span>
            </div>

            <div class="hub-row-between" style="padding-top: 6px; border-top: 1px solid var(--border-muted)">
              <div class="hub-row">
                <UiButton
                  variant="default"
                  size="sm"
                  :disabled="ws.status === 'paused'"
                  :data-testid="`enter-cloud-ws-${ws.id}`"
                  @click="emit('enter-workspace', { id: ws.id, name: ws.name, description: ws.description })"
                >
                  <ExternalLink :size="13" aria-hidden="true" />
                  <span>{{ copy('进入工作区', 'Open Workspace') }}</span>
                </UiButton>
                <UiButton
                  variant="secondary"
                  size="sm"
                  :disabled="busyChannelId === ws.id"
                  @click="handleToggleChannelStatus(ws)"
                >
                  <Play v-if="ws.status === 'paused'" :size="13" aria-hidden="true" />
                  <Pause v-else :size="13" aria-hidden="true" />
                  <span>{{ ws.status === 'paused' ? copy('恢复', 'Resume') : copy('暂停', 'Pause') }}</span>
                </UiButton>
              </div>
              <div class="hub-row">
                <UiButton
                  variant="ghost"
                  size="sm"
                  :disabled="busyChannelId === ws.id"
                  @click="handleToggleChannelPublic(ws, !ws.is_public_listed)"
                >
                  <Globe :size="13" aria-hidden="true" />
                  <span>{{ ws.is_public_listed ? copy('设为私有', 'Make Private') : copy('公开目录', 'Publish') }}</span>
                </UiButton>
                <UiButton
                  variant="ghost"
                  size="sm"
                  :disabled="busyChannelId === ws.id"
                  @click="handleDeleteChannel(ws)"
                >
                  <Trash2 :size="13" aria-hidden="true" />
                </UiButton>
              </div>
            </div>
          </article>
        </div>
      </section>

      <!-- Self-Host One-Click Deployment Generator -->
      <section class="hub-card" data-testid="portal-deploy-wizard-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Terminal :size="16" aria-hidden="true" />
              <span>{{ copy('自部署服务器一键配置生成器', 'Self-Host Server Deployment Wizard') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('自动绑定官方统一身份中心，生成 Docker Compose、Linux 单文件、Cloudflare Tunnel 或 Tailscale 打洞模板。', 'Generate ready-to-run templates pre-bound to Tinadec Official Identity.') }}
            </p>
          </div>
          <div class="hub-seg-group">
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': deployPreset === 'docker' }" @click="deployPreset = 'docker'">Docker Compose</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': deployPreset === 'linux' }" @click="deployPreset = 'linux'">Linux Binary</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': deployPreset === 'cloudflare' }" @click="deployPreset = 'cloudflare'">Cloudflare Tunnel</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': deployPreset === 'tailscale' }" @click="deployPreset = 'tailscale'">Tailscale</button>
          </div>
        </div>

        <div class="hub-grid-3">
          <div class="hub-field">
            <label class="hub-label">{{ copy('自部署公网域名（DENV_PUBLIC_URL）', 'Public URL') }}</label>
            <UiInput v-model="wizardDomain" placeholder="https://denv.example.com" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('监听端口', 'Listen Port') }}</label>
            <UiInput v-model="wizardPort" placeholder="8090" />
          </div>
          <div v-if="deployPreset === 'cloudflare'" class="hub-field">
            <label class="hub-label">Cloudflare Tunnel Token</label>
            <UiInput v-model="wizardTunnelToken" placeholder="eyJ..." />
          </div>
          <div v-else-if="deployPreset === 'tailscale'" class="hub-field">
            <label class="hub-label">Tailscale Auth Key</label>
            <UiInput v-model="wizardTsAuthKey" placeholder="tskey-auth-..." />
          </div>
          <div v-else class="hub-field">
            <label class="hub-label">{{ copy('官方身份中心地址', 'Official Hub URL') }}</label>
            <UiInput :model-value="officialServerUrl" disabled />
          </div>
        </div>

        <pre class="hub-code-block">{{ deploySnippet }}</pre>

        <div class="hub-row-between">
          <div v-if="releases?.artifacts?.length" class="hub-row">
            <span v-for="art in releases.artifacts" :key="art.component" class="hub-pill">
              {{ art.component }} {{ art.version }}
            </span>
          </div>
          <UiButton variant="secondary" size="sm" @click="copyText(deploySnippet, copy('部署配置', 'deployment snippet'))">
            <Copy :size="13" aria-hidden="true" />
            <span>{{ copy('复制部署模板', 'Copy Template') }}</span>
          </UiButton>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- PANEL 2: My Self-Host Fleet                                         -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'selfhost-fleet'">
      <section v-if="rotatedSecretBanner" class="hub-card">
        <div class="hub-row-between">
          <div>
            <h3 class="hub-card-title">
              <KeyRound :size="15" aria-hidden="true" />
              <span>{{ copy('新 channel_secret 已生成（仅展示一次）', 'New channel_secret generated (shown once)') }}</span>
            </h3>
            <div class="hub-mono" style="margin-top: 4px">{{ rotatedSecretBanner.secret }}</div>
          </div>
          <div class="hub-row">
            <UiButton variant="default" size="sm" @click="copyText(rotatedSecretBanner.secret, 'channel_secret')">
              <Copy :size="13" aria-hidden="true" />
              <span>{{ copy('复制密钥', 'Copy Secret') }}</span>
            </UiButton>
            <UiButton variant="ghost" size="sm" @click="rotatedSecretBanner = null">
              {{ copy('关闭', 'Dismiss') }}
            </UiButton>
          </div>
        </div>
      </section>

      <section class="hub-card" data-testid="portal-selfhost-fleet-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Server :size="16" aria-hidden="true" />
              <span>{{ copy('我的自部署实例舰队', 'My Self-Hosted Fleet') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('实时查看已绑定至官方账号的 denv-selfhost 实例心跳、配额、离线 License 与通信密钥。', 'Monitor heartbeats, quotas, licenses, and secrets for your denv-selfhost nodes.') }}
            </p>
          </div>
          <UiButton variant="secondary" size="sm" :disabled="loadingChannels" @click="loadMyChannels">
            <RefreshCw :size="13" aria-hidden="true" />
            <span>{{ copy('刷新心跳', 'Refresh') }}</span>
          </UiButton>
        </div>

        <div v-if="selfhostInstances.length === 0" class="hub-empty">
          {{ copy('暂无已注册的自部署实例。部署 denv-selfhost 并在初始化向导绑定本官方账号后将自动出现在这里。', 'No self-hosted instances registered yet.') }}
        </div>

        <div v-else class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('实例 / Channel ID', 'Instance') }}</th>
                <th>{{ copy('在线与心跳', 'Heartbeat') }}</th>
                <th>{{ copy('成员 / Worker', 'Usage') }}</th>
                <th>{{ copy('套餐', 'Plan') }}</th>
                <th>{{ copy('目录', 'Directory') }}</th>
                <th>{{ copy('操作', 'Actions') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="inst in selfhostInstances" :key="inst.id">
                <td>
                  <div style="font-weight: 600">{{ inst.name }}</div>
                  <div class="hub-mono">{{ inst.id }}</div>
                  <div v-if="inst.endpoint_url" class="hub-mono">{{ inst.endpoint_url }}</div>
                </td>
                <td>
                  <span class="hub-pill" :class="inst.online ? 'hub-pill--ok' : 'hub-pill--neutral'">
                    {{ inst.online ? copy('在线', 'Online') : copy('离线', 'Offline') }}
                  </span>
                  <div class="hub-mono" style="margin-top: 4px">{{ formatTs(inst.last_heartbeat_at) }}</div>
                </td>
                <td>
                  <div>{{ inst.reported_members }} / {{ inst.max_members }} {{ copy('人', 'members') }}</div>
                  <div class="hub-mono">{{ inst.reported_workers }} / {{ inst.max_worker_devices }} Worker</div>
                </td>
                <td>
                  <span class="hub-pill hub-pill--info">{{ formatPlanLabel(inst.plan_tier) }}</span>
                </td>
                <td>
                  <UiButton
                    variant="ghost"
                    size="sm"
                    :disabled="busyChannelId === inst.id"
                    @click="handleToggleChannelPublic(inst, !inst.is_public_listed)"
                  >
                    {{ inst.is_public_listed ? copy('已公开', 'Public') : copy('私有', 'Private') }}
                  </UiButton>
                </td>
                <td>
                  <div class="hub-row">
                    <a
                      v-if="inst.endpoint_url"
                      :href="inst.endpoint_url"
                      target="_blank"
                      rel="noopener noreferrer"
                      style="text-decoration: none"
                    >
                      <UiButton variant="secondary" size="sm">
                        <ExternalLink :size="12" aria-hidden="true" />
                        <span>{{ copy('打开', 'Open') }}</span>
                      </UiButton>
                    </a>
                    <UiButton
                      variant="secondary"
                      size="sm"
                      :disabled="busyChannelId === inst.id"
                      @click="handleRotateSecret(inst)"
                    >
                      <RotateCcw :size="12" aria-hidden="true" />
                      <span>{{ copy('轮换密钥', 'Rotate Secret') }}</span>
                    </UiButton>
                    <UiButton
                      variant="secondary"
                      size="sm"
                      :disabled="busyChannelId === inst.id"
                      @click="handleDownloadLicense(inst)"
                    >
                      <Download :size="12" aria-hidden="true" />
                      <span>.denv-license</span>
                    </UiButton>
                    <UiButton
                      variant="ghost"
                      size="sm"
                      :disabled="busyChannelId === inst.id"
                      @click="handleDeleteChannel(inst)"
                    >
                      <Trash2 :size="12" aria-hidden="true" />
                    </UiButton>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- PANEL 3: Unified Account & Security Center                          -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'account-security'">
      <section class="hub-card" data-testid="portal-account-profile-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <UserRound :size="16" aria-hidden="true" />
              <span>{{ copy('GitHub 统一身份与资料', 'GitHub Unified Identity') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('头像由 GitHub 原始外链自动托管并强制锁定，禁止手动修改或上传，以确保全网身份真实一致。', 'Avatar is permanently locked to your GitHub identity URL and synced automatically.') }}
            </p>
          </div>
          <UiButton variant="secondary" size="sm" :disabled="githubSyncing" @click="handleSyncGitHub">
            <RefreshCw :size="13" aria-hidden="true" />
            <span>{{ githubSyncing ? copy('同步中…', 'Syncing...') : copy('立即同步 GitHub 资料', 'Sync GitHub Now') }}</span>
          </UiButton>
        </div>

        <div class="hub-row" style="gap: 16px; align-items: flex-start">
          <img
            v-if="avatarSrc"
            :src="avatarSrc"
            alt="GitHub Avatar"
            class="hub-avatar-lg"
            referrerpolicy="no-referrer"
          />
          <div style="flex: 1; min-width: 240px; display: flex; flex-direction: column; gap: 10px">
            <div class="hub-row">
              <span class="hub-pill hub-pill--info">
                <Lock :size="11" aria-hidden="true" />
                <span>{{ copy('GitHub 头像已锁定', 'GitHub Avatar Locked') }}</span>
              </span>
              <span class="hub-mono">{{ currentAuthUser?.id }}</span>
              <span v-if="currentAuthUser?.email" class="hub-mono">{{ currentAuthUser.email }}</span>
            </div>

            <div class="hub-grid-2">
              <div class="hub-field">
                <label class="hub-label">{{ copy('显示名称', 'Display Name') }}</label>
                <UiInput v-model="displayNameDraft" data-testid="official-profile-display-name" />
              </div>
              <div class="hub-field">
                <label class="hub-label">{{ copy('个性签名 / 状态', 'Bio / Status') }}</label>
                <UiInput v-model="bioDraft" :placeholder="copy('填写一句话简介…', 'Short status bio...')" />
              </div>
            </div>

            <div class="hub-row">
              <UiButton variant="default" size="sm" :disabled="profileSaving" @click="saveProfile">
                {{ profileSaving ? copy('保存中…', 'Saving...') : copy('保存资料', 'Save Profile') }}
              </UiButton>
            </div>
          </div>
        </div>
      </section>

      <!-- All-Device Sessions -->
      <section class="hub-card" data-testid="portal-sessions-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Laptop :size="16" aria-hidden="true" />
              <span>{{ copy('全端设备与活跃会话', 'Active Devices & Sessions') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('覆盖 Web、TinadecOffice 桌面端与 TinadecTerminal，可按单台设备吊销或一键下线其他全部设备。', 'Manage Web, TinadecOffice, and TinadecTerminal sessions.') }}
            </p>
          </div>
          <div class="hub-row">
            <UiButton variant="secondary" size="sm" :disabled="loadingSessions" @click="loadSessions">
              <RefreshCw :size="13" aria-hidden="true" />
              <span>{{ copy('刷新', 'Refresh') }}</span>
            </UiButton>
            <UiButton variant="destructive" size="sm" :disabled="revokingOthers || sessions.length <= 1" @click="handleRevokeOtherSessions">
              <span>{{ revokingOthers ? copy('处理中…', 'Revoking...') : copy('一键下线其他所有设备', 'Sign Out Other Devices') }}</span>
            </UiButton>
          </div>
        </div>

        <div v-if="sessions.length === 0" class="hub-empty">
          {{ copy('暂无其他活跃会话记录。', 'No active sessions found.') }}
        </div>
        <div v-else class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('设备 / 客户端', 'Device') }}</th>
                <th>{{ copy('IP 与最近活跃', 'IP & Last Seen') }}</th>
                <th>{{ copy('状态', 'Status') }}</th>
                <th>{{ copy('操作', 'Action') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in sessions" :key="s.id || s.session_id">
                <td>
                  <div style="font-weight: 600">{{ s.device_name || s.client_kind || 'Web Client' }}</div>
                  <div class="hub-mono">{{ s.client_kind || 'web' }}</div>
                </td>
                <td>
                  <div class="hub-mono">{{ s.ip_addr || '-' }}</div>
                  <div class="hub-mono">{{ formatTs(s.last_seen_at || s.created_at) }}</div>
                </td>
                <td>
                  <span
                    class="hub-pill"
                    :class="(s.id || s.session_id) === currentSessionId ? 'hub-pill--ok' : 'hub-pill--neutral'"
                  >
                    {{ (s.id || s.session_id) === currentSessionId ? copy('当前设备', 'Current') : copy('已登录', 'Active') }}
                  </span>
                </td>
                <td>
                  <UiButton
                    v-if="(s.id || s.session_id) !== currentSessionId"
                    variant="ghost"
                    size="sm"
                    :disabled="revokingSessionId === (s.id || s.session_id)"
                    @click="handleRevokeSession(s.id || s.session_id || '')"
                  >
                    {{ copy('吊销', 'Revoke') }}
                  </UiButton>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <!-- Personal Access Tokens (PAT / CLI Token) -->
      <section class="hub-card" data-testid="portal-pat-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <KeyRound :size="16" aria-hidden="true" />
              <span>{{ copy('个人访问令牌（PAT / CLI Token）', 'Personal Access Tokens (PAT / CLI)') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('用于 TinadecTerminal、CI/CD 自动化或外部脚本调用官方 API。明文令牌仅在创建瞬间展示一次。', 'Use for TinadecTerminal, CI automation, and official API access.') }}
            </p>
          </div>
        </div>

        <div v-if="latestPlaintextPat" class="hub-card-subtle">
          <div class="hub-row-between">
            <div>
              <div class="hub-label">{{ copy('新创建的明文令牌（请立即复制保存）', 'New Personal Access Token (copy now)') }}</div>
              <div class="hub-mono" style="margin-top: 4px">{{ latestPlaintextPat }}</div>
            </div>
            <div class="hub-row">
              <UiButton variant="default" size="sm" @click="copyText(latestPlaintextPat, 'PAT')">
                <Copy :size="13" aria-hidden="true" />
                <span>{{ copy('复制令牌', 'Copy Token') }}</span>
              </UiButton>
              <UiButton variant="ghost" size="sm" @click="latestPlaintextPat = ''">{{ copy('关闭', 'Dismiss') }}</UiButton>
            </div>
          </div>
        </div>

        <div class="hub-grid-3">
          <div class="hub-field">
            <label class="hub-label">{{ copy('令牌备注名', 'Token Name') }}</label>
            <UiInput v-model="newPatName" :placeholder="copy('例如：MacBook Terminal CLI', 'e.g. MacBook Terminal CLI')" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('权限范围（Scopes）', 'Scopes') }}</label>
            <UiInput v-model="newPatScopes" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('有效期（天，0 表示永不过期）', 'Expires (days, 0=never)') }}</label>
            <div class="hub-row">
              <UiInput :model-value="String(newPatExpiryDays)" @update:model-value="(v) => (newPatExpiryDays = Number(v) || 0)" />
              <UiButton variant="default" size="sm" :disabled="creatingPat" @click="handleCreatePat">
                <Plus :size="13" aria-hidden="true" />
                <span>{{ copy('生成', 'Create') }}</span>
              </UiButton>
            </div>
          </div>
        </div>

        <div v-if="tokens.length > 0" class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('名称', 'Name') }}</th>
                <th>{{ copy('前缀', 'Prefix') }}</th>
                <th>{{ copy('范围', 'Scopes') }}</th>
                <th>{{ copy('过期时间', 'Expires') }}</th>
                <th>{{ copy('操作', 'Action') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="tok in tokens" :key="tok.id">
                <td style="font-weight: 600">{{ tok.name }}</td>
                <td class="hub-mono">{{ tok.token_prefix }}…</td>
                <td class="hub-mono">{{ tok.scopes }}</td>
                <td class="hub-mono">{{ tok.expires_at ? formatTs(tok.expires_at) : copy('永不过期', 'Never') }}</td>
                <td>
                  <UiButton variant="ghost" size="sm" @click="handleRevokePat(tok.id)">
                    {{ copy('吊销', 'Revoke') }}
                  </UiButton>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <!-- Authorized Self-Host Instances -->
      <section class="hub-card" data-testid="portal-authorized-instances-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Shield :size="16" aria-hidden="true" />
              <span>{{ copy('已授权的自部署实例', 'Authorized Self-Host Instances') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('撤权后将立即轮换该自部署实例的通信密钥并切断旧联邦会话。', 'Revoking immediately rotates the instance federation credential.') }}
            </p>
          </div>
        </div>
        <div v-if="authorizedInstances.length === 0" class="hub-empty">
          {{ copy('暂无已授权的自部署实例。', 'No authorized self-host instances.') }}
        </div>
        <div v-else class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('实例', 'Instance') }}</th>
                <th>{{ copy('访问地址', 'Endpoint') }}</th>
                <th>{{ copy('操作', 'Action') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="inst in authorizedInstances" :key="inst.id">
                <td>
                  <div style="font-weight: 600">{{ inst.name }}</div>
                  <div class="hub-mono">{{ inst.id }}</div>
                </td>
                <td class="hub-mono">{{ inst.endpoint_url || '-' }}</td>
                <td>
                  <UiButton variant="destructive" size="sm" @click="handleRevokeAuthorized(inst)">
                    {{ copy('撤销授权', 'Revoke') }}
                  </UiButton>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- PANEL 4: Public Community & Agent Discovery Directory               -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'directory'">
      <section class="hub-card" data-testid="portal-directory-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Compass :size="16" aria-hidden="true" />
              <span>{{ copy('公共社区与 Agent 发现目录', 'Public Community & Agent Directory') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('浏览全网已公开的 Tinadec 云工作区、自部署社区与公开 AI 伙伴。', 'Discover public Tinadec workspaces and open AI agents.') }}
            </p>
          </div>
          <div class="hub-seg-group">
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': dirKind === 'all' }" @click="dirKind = 'all'; loadDirectory()">{{ copy('全部', 'All') }}</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': dirKind === 'channel' }" @click="dirKind = 'channel'; loadDirectory()">{{ copy('工作区', 'Workspaces') }}</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': dirKind === 'agent' }" @click="dirKind = 'agent'; loadDirectory()">{{ copy('AI 伙伴', 'Agents') }}</button>
          </div>
        </div>

        <div class="hub-row">
          <div style="flex: 1; min-width: 220px">
            <UiInput
              v-model="dirQuery"
              :placeholder="copy('搜索公开工作区名称、描述或 Agent 句柄…', 'Search public workspaces or agents...')"
              @keyup.enter="loadDirectory"
            />
          </div>
          <UiButton variant="default" size="sm" :disabled="dirLoading" @click="loadDirectory">
            <Search :size="13" aria-hidden="true" />
            <span>{{ copy('搜索', 'Search') }}</span>
          </UiButton>
        </div>

        <div v-if="dirData.channels.length === 0 && dirData.agents.length === 0" class="hub-empty">
          {{ copy('暂无匹配的公开工作区或 Agent。你可以在「云托管工作区」或「自部署实例」中开启公开上架。', 'No matching public entries yet.') }}
        </div>

        <div v-if="dirData.channels.length > 0" class="hub-grid-2">
          <article v-for="ch in dirData.channels" :key="ch.id" class="hub-card-subtle">
            <div class="hub-row-between">
              <div class="hub-card-title">{{ ch.name }}</div>
              <span class="hub-pill hub-pill--info">
                {{ ch.host_mode === 'selfhost' ? copy('自部署', 'Self-Host') : copy('官方云', 'Official Cloud') }}
              </span>
            </div>
            <p class="hub-card-sub">{{ ch.description || copy('暂无简介', 'No description') }}</p>
            <div class="hub-row-between">
              <span class="hub-pill">{{ copy(`${ch.member_count} 位成员`, `${ch.member_count} members`) }}</span>
              <UiButton
                v-if="ch.host_mode !== 'selfhost'"
                variant="secondary"
                size="sm"
                @click="emit('enter-workspace', { id: ch.id, name: ch.name, description: ch.description })"
              >
                <ExternalLink :size="12" aria-hidden="true" />
                <span>{{ copy('进入', 'Open') }}</span>
              </UiButton>
              <a
                v-else-if="ch.endpoint_url"
                :href="ch.endpoint_url"
                target="_blank"
                rel="noopener noreferrer"
                style="text-decoration: none"
              >
                <UiButton variant="secondary" size="sm">
                  <ExternalLink :size="12" aria-hidden="true" />
                  <span>{{ copy('访问实例', 'Visit') }}</span>
                </UiButton>
              </a>
            </div>
          </article>
        </div>

        <div v-if="dirData.agents.length > 0" class="hub-grid-3">
          <article v-for="ag in dirData.agents" :key="ag.id || ag.handle" class="hub-card-subtle">
            <div class="hub-row">
              <Bot :size="16" aria-hidden="true" />
              <div style="font-weight: 600">{{ ag.display_name || ag.handle }}</div>
            </div>
            <p class="hub-card-sub">{{ ag.description || ag.handle }}</p>
          </article>
        </div>
      </section>
    </template>
  </div>
</template>
