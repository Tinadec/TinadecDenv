<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  Activity,
  Award,
  CheckCircle2,
  Cloud,
  Copy,
  DatabaseBackup,
  Download,
  FileSearch,
  HardDrive,
  KeyRound,
  Network,
  Package,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  Search,
  Server,
  Shield,
  ShieldAlert,
  Trash2,
  UserX,
  Users,
} from '@lucide/vue'
import { UiButton, UiInput, UiSwitch, UiTextarea } from '@denv/tinadec-ui/ui'
import {
  deleteOpsChannel,
  deleteOpsRbacRole,
  getOpsAuditLogs,
  getOpsChannels,
  getOpsDiagnostics,
  getOpsLicenseHistory,
  getOpsOverview,
  getOpsRbac,
  getOpsSettings,
  getOpsUserSessions,
  getOpsUsers,
  patchOpsChannel,
  patchOpsUserState,
  postOpsIssueLicenseFile,
  postOpsPruneSessions,
  postOpsRevokeUserSessions,
  postOpsRotateChannelSecret,
  postOpsTestGitHub,
  postOpsTestStorageMail,
  putOpsChannelEntitlement,
  putOpsRbacRole,
  putOpsSettings,
  type AuthSessionDto,
  type OfficialReleasesConfigDto,
  type OpsAuditLogDto,
  type OpsChannelDto,
  type OpsLicenseIssuanceDto,
  type OpsOverviewDto,
  type OpsRbacAssignmentDto,
  type OpsUserDto,
} from '../../lib/realApi'

export type OpsPanelKey =
  | 'ops-overview'
  | 'ops-cloud'
  | 'ops-fleet'
  | 'ops-licensing'
  | 'ops-users'
  | 'ops-auth'
  | 'ops-network'
  | 'ops-storage'
  | 'ops-releases'
  | 'ops-audit'

const props = defineProps<{
  activePanel: OpsPanelKey
  isZh: boolean
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, kind?: 'ok' | 'err'): void
  (e: 'overview-loaded', overview: OpsOverviewDto): void
}>()

const copy = (zh: string, en: string) => (props.isZh ? zh : en)

// ---- Module 1: Overview ----
const overview = ref<OpsOverviewDto | null>(null)
const loadingOverview = ref(false)
const isReadOnlyAuditor = computed(() => overview.value?.ops_role === 'readonly_auditor')

async function loadOverview(): Promise<void> {
  loadingOverview.value = true
  try {
    overview.value = await getOpsOverview()
    emit('overview-loaded', overview.value)
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    loadingOverview.value = false
  }
}

// ---- Module 2 & 3: Cloud Workspaces + Self-Host Fleet ----
const channels = ref<OpsChannelDto[]>([])
const loadingChannels = ref(false)
const fleetSearch = ref('')
const fleetPlanFilter = ref<'' | 'free' | 'pro_expanded' | 'enterprise_custom'>('')
const fleetOnlineFilter = ref<'' | 'true' | 'false'>('')
const selectedFleetChannel = ref<OpsChannelDto | null>(null)
const rotatedSecretMsg = ref('')

const cloudChannels = computed(() =>
  channels.value.filter((c) => c.host_mode === 'official_cloud' || c.host_mode === 'official'),
)
const selfhostChannels = computed(() =>
  channels.value.filter((c) => c.host_mode === 'selfhost'),
)

const filteredSelfhostChannels = computed(() => {
  const q = fleetSearch.value.trim().toLowerCase()
  return selfhostChannels.value.filter((c) => {
    if (fleetPlanFilter.value && c.plan_tier !== fleetPlanFilter.value) return false
    if (fleetOnlineFilter.value === 'true' && !c.online) return false
    if (fleetOnlineFilter.value === 'false' && c.online) return false
    if (q) {
      const hay = `${c.id} ${c.name} ${c.endpoint_url} ${c.owner_handle ?? ''} ${c.owner_email ?? ''}`.toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })
})

const cloudHostingPolicy = ref({
  free_cloud_workspaces_per_user: 3,
  default_max_members: 20,
  default_max_workers: 5,
  allow_public_directory_self_list: true,
})
const savingCloudPolicy = ref(false)

async function loadChannelsAndCloudPolicy(): Promise<void> {
  loadingChannels.value = true
  try {
    const [chRes, polRes] = await Promise.all([
      getOpsChannels(),
      getOpsSettings<typeof cloudHostingPolicy.value>('cloud-hosting').catch(() => cloudHostingPolicy.value),
    ])
    channels.value = chRes.channels ?? []
    cloudHostingPolicy.value = { ...cloudHostingPolicy.value, ...polRes }
    if (selectedFleetChannel.value) {
      selectedFleetChannel.value = channels.value.find((c) => c.id === selectedFleetChannel.value?.id) ?? null
    }
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    loadingChannels.value = false
  }
}

async function saveCloudPolicy(): Promise<void> {
  savingCloudPolicy.value = true
  try {
    cloudHostingPolicy.value = await putOpsSettings('cloud-hosting', cloudHostingPolicy.value)
    emit('notify', copy('云托管配额策略已保存', 'Cloud hosting policy saved'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    savingCloudPolicy.value = false
  }
}

async function opsToggleChannelPublic(ch: OpsChannelDto): Promise<void> {
  try {
    await patchOpsChannel(ch.id, { is_public_listed: !ch.is_public_listed })
    emit('notify', copy('目录公开状态已更新', 'Directory listing updated'))
    await loadChannelsAndCloudPolicy()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function opsSetChannelStatus(ch: OpsChannelDto, status: 'active' | 'paused' | 'banned'): Promise<void> {
  try {
    await patchOpsChannel(ch.id, { status })
    emit('notify', copy(`实例状态已更新为 ${status}`, `Instance status set to ${status}`))
    await loadChannelsAndCloudPolicy()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function opsRotateSecret(ch: OpsChannelDto): Promise<void> {
  try {
    const res = await postOpsRotateChannelSecret(ch.id)
    rotatedSecretMsg.value = `${ch.id}: ${res.channel_secret}`
    emit('notify', copy('已强制重置 channel_secret', 'Channel secret rotated'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function opsDeleteChannel(ch: OpsChannelDto): Promise<void> {
  if (!window.confirm(copy(`确认永久清理「${ch.name}」(${ch.id})？`, `Permanently delete "${ch.name}" (${ch.id})?`))) {
    return
  }
  try {
    await deleteOpsChannel(ch.id)
    if (selectedFleetChannel.value?.id === ch.id) selectedFleetChannel.value = null
    emit('notify', copy('实例记录已清理', 'Instance removed'))
    await loadChannelsAndCloudPolicy()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

// ---- Module 4: Plans, Entitlements, Licensing & Billing ----
const licTargetChannelId = ref('')
const entPlanTier = ref<'free' | 'pro_expanded' | 'enterprise_custom'>('pro_expanded')
const entMaxMembers = ref(100)
const entMaxWorkers = ref(25)
const entGraceDays = ref(14)
const entRelayEnabled = ref(true)
const entAllowLocalAuth = ref(false)
const entExpiresDate = ref('')
const entPubkeyOverride = ref('')
const savingEntitlement = ref(false)
const issuingLicense = ref(false)
const licenseHistory = ref<OpsLicenseIssuanceDto[]>([])

const billingConfig = ref<{
  billing_enabled: boolean
  webhook_url: string
  coupons: Array<{
    code: string
    plan_tier: string
    max_members: number
    max_worker_devices: number
    duration_days: number
    max_uses: number
    used_count: number
    enabled: boolean
  }>
}>({
  billing_enabled: false,
  webhook_url: '',
  coupons: [],
})
const newCouponCode = ref('')
const newCouponDays = ref(90)
const savingBilling = ref(false)

function selectChannelForLicensing(ch: OpsChannelDto): void {
  licTargetChannelId.value = ch.id
  entPlanTier.value =
    ch.plan_tier === 'enterprise_custom'
      ? 'enterprise_custom'
      : ch.plan_tier === 'pro_expanded'
        ? 'pro_expanded'
        : 'free'
  entMaxMembers.value = ch.max_members || 20
  entMaxWorkers.value = ch.max_worker_devices || 5
  entGraceDays.value = ch.grace_days || 7
  entRelayEnabled.value = Boolean(ch.relay_enabled)
  entAllowLocalAuth.value = Boolean(ch.allow_local_auth)
  entPubkeyOverride.value = ch.instance_pubkey_hex || ''
  if (ch.license_expires_at) {
    entExpiresDate.value = new Date(ch.license_expires_at).toISOString().slice(0, 10)
  } else {
    entExpiresDate.value = ''
  }
}

function applyPlanPreset(tier: 'free' | 'pro_expanded' | 'enterprise_custom'): void {
  entPlanTier.value = tier
  if (tier === 'free') {
    entMaxMembers.value = 20
    entMaxWorkers.value = 5
    entGraceDays.value = 7
    entRelayEnabled.value = false
    entAllowLocalAuth.value = false
  } else if (tier === 'pro_expanded') {
    entMaxMembers.value = 100
    entMaxWorkers.value = 25
    entGraceDays.value = 14
    entRelayEnabled.value = true
    entAllowLocalAuth.value = false
  } else {
    entMaxMembers.value = 1000
    entMaxWorkers.value = 200
    entGraceDays.value = 30
    entRelayEnabled.value = true
    entAllowLocalAuth.value = true
  }
}

async function loadLicensingPanel(): Promise<void> {
  await loadChannelsAndCloudPolicy()
  if (!licTargetChannelId.value && channels.value.length > 0) {
    selectChannelForLicensing(channels.value[0])
  }
  try {
    const [histRes, billRes] = await Promise.all([
      getOpsLicenseHistory(100),
      getOpsSettings<typeof billingConfig.value>('billing').catch(() => billingConfig.value),
    ])
    licenseHistory.value = histRes.items ?? []
    billingConfig.value = { ...billingConfig.value, ...billRes, coupons: billRes.coupons ?? [] }
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function handleSaveEntitlement(): Promise<void> {
  if (!licTargetChannelId.value) {
    emit('notify', copy('请先选择一个目标实例', 'Select a target instance first'), 'err')
    return
  }
  savingEntitlement.value = true
  try {
    let expiresAt: number | null = null
    if (entExpiresDate.value.trim()) {
      const parsed = Date.parse(`${entExpiresDate.value.trim()}T23:59:59Z`)
      if (!Number.isNaN(parsed)) expiresAt = parsed
    }
    await putOpsChannelEntitlement(licTargetChannelId.value, {
      plan_tier: entPlanTier.value,
      max_members: Number(entMaxMembers.value) || 20,
      max_worker_devices: Number(entMaxWorkers.value) || 5,
      relay_enabled: entRelayEnabled.value,
      allow_local_auth: entAllowLocalAuth.value,
      grace_days: Number(entGraceDays.value) || 7,
      license_expires_at: expiresAt,
    })
    emit('notify', copy('套餐配额已热更新', 'Channel entitlement updated'))
    await loadLicensingPanel()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    savingEntitlement.value = false
  }
}

async function handleIssueOfflineLicense(): Promise<void> {
  if (!licTargetChannelId.value) return
  issuingLicense.value = true
  try {
    const lic = await postOpsIssueLicenseFile(licTargetChannelId.value, entPubkeyOverride.value)
    downloadJsonFile(`${licTargetChannelId.value}.denv-license`, lic)
    emit('notify', copy('已签发并下载离线 .denv-license', 'Signed .denv-license downloaded'))
    await loadLicensingPanel()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    issuingLicense.value = false
  }
}

function addCouponDraft(): void {
  const code = newCouponCode.value.trim().toUpperCase()
  if (!code) return
  billingConfig.value.coupons.push({
    code,
    plan_tier: 'pro_expanded',
    max_members: 100,
    max_worker_devices: 25,
    duration_days: Number(newCouponDays.value) || 90,
    max_uses: 50,
    used_count: 0,
    enabled: true,
  })
  newCouponCode.value = ''
}

async function saveBillingConfig(): Promise<void> {
  savingBilling.value = true
  try {
    billingConfig.value = await putOpsSettings('billing', billingConfig.value)
    emit('notify', copy('商业化兑换码与账单配置已保存', 'Billing & coupon configuration saved'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    savingBilling.value = false
  }
}

// ---- Module 5: Users, Sessions & Ops RBAC ----
const users = ref<OpsUserDto[]>([])
const userSearch = ref('')
const userStateFilter = ref<'' | 'active' | 'suspended'>('')
const loadingUsers = ref(false)
const inspectedUser = ref<OpsUserDto | null>(null)
const inspectedSessions = ref<AuthSessionDto[]>([])
const rbacRoots = ref<string[]>([])
const rbacAssignments = ref<OpsRbacAssignmentDto[]>([])

const filteredUsers = computed(() =>
  users.value.filter((u) => {
    if (userStateFilter.value && u.state !== userStateFilter.value) return false
    return true
  }),
)

async function loadUsersAndRbac(): Promise<void> {
  loadingUsers.value = true
  try {
    const [uRes, rRes] = await Promise.all([getOpsUsers(userSearch.value), getOpsRbac()])
    users.value = uRes.users ?? []
    rbacRoots.value = rRes.env_root_identifiers ?? []
    rbacAssignments.value = rRes.assignments ?? []
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    loadingUsers.value = false
  }
}

async function inspectUserSessions(u: OpsUserDto): Promise<void> {
  inspectedUser.value = u
  try {
    const res = await getOpsUserSessions(u.id)
    inspectedSessions.value = res.sessions ?? []
  } catch {
    inspectedSessions.value = []
  }
}

async function handleToggleUserState(u: OpsUserDto): Promise<void> {
  const nextState = u.state === 'suspended' ? 'active' : 'suspended'
  try {
    await patchOpsUserState(u.id, nextState)
    emit('notify', nextState === 'suspended' ? copy('账号已停用并踢下线', 'User suspended') : copy('账号已恢复', 'User reactivated'))
    await loadUsersAndRbac()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function handleForceKickUser(u: OpsUserDto): Promise<void> {
  try {
    const res = await postOpsRevokeUserSessions(u.id)
    emit(
      'notify',
      copy(
        `已强制下线 ${u.handle}（吊销 ${res.revoked_sessions} 个会话，断开 ${res.evicted_connections} 个连接）`,
        `Kicked ${u.handle} (${res.revoked_sessions} sessions, ${res.evicted_connections} sockets)`,
      ),
    )
    if (inspectedUser.value?.id === u.id) inspectedSessions.value = []
    await loadUsersAndRbac()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function handleAssignRbac(u: OpsUserDto, role: 'super_admin' | 'readonly_auditor'): Promise<void> {
  try {
    await putOpsRbacRole(u.id, role)
    emit('notify', copy(`已为 @${u.handle} 授予 ${role}`, `Granted ${role} to @${u.handle}`))
    await loadUsersAndRbac()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function handleRevokeRbac(userId: string): Promise<void> {
  try {
    await deleteOpsRbacRole(userId)
    emit('notify', copy('已移除数据库运维角色', 'Removed database ops role'))
    await loadUsersAndRbac()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

// ---- Module 6: Auth, GitHub App & Federation ----
const authInfo = ref<Record<string, unknown> | null>(null)
const callbackDomainsText = ref('')
const savingAuth = ref(false)
const githubProbeResult = ref('')

async function loadAuthSettings(): Promise<void> {
  try {
    const res = await getOpsSettings<Record<string, unknown>>('auth')
    authInfo.value = res
    const pol = (res.policy as { allowed_callback_domains?: string[] } | undefined) ?? {}
    callbackDomainsText.value = (pol.allowed_callback_domains ?? []).join('\n')
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function saveAuthSettings(): Promise<void> {
  savingAuth.value = true
  try {
    const domains = callbackDomainsText.value
      .split(/\r?\n|,/)
      .map((s) => s.trim())
      .filter(Boolean)
    await putOpsSettings('auth', {
      allowed_callback_domains: domains,
      enforce_github_avatar: true,
    })
    emit('notify', copy('认证回调域名白名单已保存', 'Auth federation policy saved'))
    await loadAuthSettings()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    savingAuth.value = false
  }
}

async function testGitHubConn(): Promise<void> {
  try {
    const res = await postOpsTestGitHub()
    githubProbeResult.value = res.message
    emit('notify', res.message, res.ok ? 'ok' : 'err')
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

// ---- Module 7: Network, Relay, TURN/SFU & Tunnel Presets ----
const netCfg = ref({
  relay_enabled: true,
  relay_url: '',
  turn_urls: [] as string[],
  sfu_provider: 'pion_builtin',
  sfu_url: '',
  cloudflare_tunnel_preset: '',
  tailscale_preset: '',
})
const turnUrlsText = ref('')
const savingNet = ref(false)

async function loadNetworkSettings(): Promise<void> {
  try {
    const res = await getOpsSettings<typeof netCfg.value>('network')
    netCfg.value = { ...netCfg.value, ...res }
    turnUrlsText.value = (res.turn_urls ?? []).join('\n')
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function saveNetworkSettings(): Promise<void> {
  savingNet.value = true
  try {
    netCfg.value.turn_urls = turnUrlsText.value
      .split(/\r?\n|,/)
      .map((s) => s.trim())
      .filter(Boolean)
    netCfg.value = await putOpsSettings('network', netCfg.value)
    emit('notify', copy('中继与打洞基础设施预设已保存', 'Network & tunnel presets saved'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    savingNet.value = false
  }
}

// ---- Module 8: Storage, Mail & WebPush ----
const storageCfg = ref({
  blob_driver: 'local',
  s3_endpoint: '',
  s3_bucket: '',
  s3_region: 'auto',
  s3_access_key_hint: '',
  smtp_host: '',
  smtp_port: 587,
  smtp_from: '',
  smtp_user: '',
  webpush_enabled: false,
  webpush_vapid_public_key: '',
})
const savingStorage = ref(false)
const storageChecks = ref<Array<{ name: string; ok: boolean; detail: string }>>([])

async function loadStorageSettings(): Promise<void> {
  try {
    const res = await getOpsSettings<typeof storageCfg.value>('storage-mail')
    storageCfg.value = { ...storageCfg.value, ...res }
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function saveStorageSettings(): Promise<void> {
  savingStorage.value = true
  try {
    storageCfg.value = await putOpsSettings('storage-mail', storageCfg.value)
    emit('notify', copy('存储、邮件与推送配置已保存', 'Storage, mail & push config saved'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    savingStorage.value = false
  }
}

async function testStorageMail(): Promise<void> {
  try {
    const res = await postOpsTestStorageMail()
    storageChecks.value = res.checks ?? []
    emit('notify', copy('连通性自检已完成', 'Connectivity self-check completed'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

// ---- Module 9: Releases ----
const releaseCfg = ref<OfficialReleasesConfigDto>({ channel: 'stable', artifacts: [] })
const savingReleases = ref(false)

async function loadReleasesSettings(): Promise<void> {
  try {
    releaseCfg.value = await getOpsSettings<OfficialReleasesConfigDto>('releases')
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  }
}

async function saveReleasesSettings(): Promise<void> {
  savingReleases.value = true
  try {
    releaseCfg.value = await putOpsSettings('releases', releaseCfg.value)
    emit('notify', copy('版本发布通道已更新', 'Release channel updated'))
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    savingReleases.value = false
  }
}

// ---- Module 10: Audit Logs, Maintenance & Diagnostics ----
const auditLogs = ref<OpsAuditLogDto[]>([])
const auditSearch = ref('')
const loadingAudit = ref(false)
const diagnostics = ref<Record<string, unknown> | null>(null)
const pruningSessions = ref(false)

async function loadAuditAndDiag(): Promise<void> {
  loadingAudit.value = true
  try {
    const [aRes, dRes] = await Promise.all([
      getOpsAuditLogs(auditSearch.value, '', 150),
      getOpsDiagnostics(),
    ])
    auditLogs.value = aRes.logs ?? []
    diagnostics.value = dRes
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    loadingAudit.value = false
  }
}

async function handlePruneSessions(): Promise<void> {
  pruningSessions.value = true
  try {
    const res = await postOpsPruneSessions()
    emit('notify', copy(`已清理 ${res.pruned_count} 条过期会话记录`, `Pruned ${res.pruned_count} expired sessions`))
    await loadAuditAndDiag()
  } catch (err: unknown) {
    emit('notify', err instanceof Error ? err.message : String(err), 'err')
  } finally {
    pruningSessions.value = false
  }
}

function exportAuditCsv(): void {
  const esc = (val: string) => {
    const safe = /^[=+\-@]/.test(val) ? `'${val}` : val
    return `"${safe.replace(/"/g, '""')}"`
  }
  const header = ['id', 'created_at', 'actor_handle', 'actor_ip', 'action', 'target_kind', 'target_id', 'before_json', 'after_json'].join(',')
  const rows = auditLogs.value.map((l) =>
    [l.id, String(l.created_at), l.actor_handle, l.actor_ip, l.action, l.target_kind, l.target_id, l.before_json, l.after_json]
      .map((x) => esc(x || ''))
      .join(','),
  )
  const blob = new Blob([[header, ...rows].join('\n')], { type: 'text/csv;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `denv-ops-audit-${Date.now()}.csv`
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

// ---- Helpers ----
async function copyText(text: string, label: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    emit('notify', copy(`已复制 ${label}`, `Copied ${label}`))
  } catch {
    emit('notify', copy('复制失败', 'Copy failed'), 'err')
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

function formatUptime(sec?: number): string {
  if (!sec || sec < 0) return '0s'
  const d = Math.floor(sec / 86400)
  const h = Math.floor((sec % 86400) / 3600)
  const m = Math.floor((sec % 3600) / 60)
  if (d > 0) return `${d}d ${h}h ${m}m`
  if (h > 0) return `${h}h ${m}m`
  return `${m}m ${sec % 60}s`
}

async function refreshActivePanel(): Promise<void> {
  if (!overview.value) {
    await loadOverview()
  }
  switch (props.activePanel) {
    case 'ops-overview':
      await loadOverview()
      break
    case 'ops-cloud':
    case 'ops-fleet':
      await loadChannelsAndCloudPolicy()
      break
    case 'ops-licensing':
      await loadLicensingPanel()
      break
    case 'ops-users':
      await loadUsersAndRbac()
      break
    case 'ops-auth':
      await loadAuthSettings()
      break
    case 'ops-network':
      await loadNetworkSettings()
      break
    case 'ops-storage':
      await loadStorageSettings()
      break
    case 'ops-releases':
      await loadReleasesSettings()
      break
    case 'ops-audit':
      await loadAuditAndDiag()
      break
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
    <div v-if="isReadOnlyAuditor" class="hub-card-subtle">
      <div class="hub-row">
        <Shield :size="15" aria-hidden="true" />
        <span class="hub-label">
          {{ copy('当前身份为「只读审计员」，仅可查看平台监控与审计日志，所有写操作已禁用。', 'Signed in as Read-Only Auditor. Mutating actions are disabled.') }}
        </span>
      </div>
    </div>

    <!-- =================================================================== -->
    <!-- OPS 1: Overview & Real-Time Metrics                                 -->
    <!-- =================================================================== -->
    <template v-if="activePanel === 'ops-overview'">
      <section class="hub-kpi-grid" data-testid="ops-overview-kpis">
        <div class="hub-kpi">
          <span class="hub-kpi-label">{{ copy('官方统一账号', 'Official Accounts') }}</span>
          <span class="hub-kpi-val">{{ overview?.stats.total_users ?? 0 }}</span>
          <span class="hub-kpi-meta">{{ copy(`活跃 ${overview?.stats.active_users ?? 0} / 停用 ${overview?.stats.suspended_users ?? 0}`, `Active ${overview?.stats.active_users ?? 0} / Suspended ${overview?.stats.suspended_users ?? 0}`) }}</span>
        </div>
        <div class="hub-kpi">
          <span class="hub-kpi-label">{{ copy('云托管工作区', 'Cloud Workspaces') }}</span>
          <span class="hub-kpi-val">{{ overview?.stats.cloud_channels ?? 0 }}</span>
          <span class="hub-kpi-meta">{{ copy('官方多租户云实例', 'Official multi-tenant cloud') }}</span>
        </div>
        <div class="hub-kpi">
          <span class="hub-kpi-label">{{ copy('自部署实例舰队', 'Self-Host Fleet') }}</span>
          <span class="hub-kpi-val">{{ overview?.stats.selfhost_channels ?? 0 }}</span>
          <span class="hub-kpi-meta">{{ copy(`15 分钟内在线心跳 ${overview?.stats.online_channels ?? 0}`, `Online heartbeats ${overview?.stats.online_channels ?? 0}`) }}</span>
        </div>
        <div class="hub-kpi">
          <span class="hub-kpi-label">{{ copy('付费授权实例', 'Paid Entitlements') }}</span>
          <span class="hub-kpi-val">{{ overview?.stats.paid_channels ?? 0 }}</span>
          <span class="hub-kpi-meta">{{ copy(`审计操作 ${overview?.stats.recent_audit_count ?? 0} 条`, `Audit records ${overview?.stats.recent_audit_count ?? 0}`) }}</span>
        </div>
      </section>

      <section class="hub-card" data-testid="ops-health-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Activity :size="16" aria-hidden="true" />
              <span>{{ copy('平台运行时与密钥健康状态', 'Runtime, Database & Signing Key Health') }}</span>
            </h2>
            <p class="hub-card-sub">{{ overview?.issuer_url }}</p>
          </div>
          <UiButton variant="secondary" size="sm" :disabled="loadingOverview" @click="loadOverview">
            <RefreshCw :size="13" aria-hidden="true" />
            <span>{{ copy('刷新指标', 'Refresh') }}</span>
          </UiButton>
        </div>

        <div class="hub-grid-3">
          <div class="hub-card-subtle">
            <span class="hub-kpi-label">{{ copy('服务版本与运行时长', 'Version & Uptime') }}</span>
            <div style="font-weight: 650">{{ overview?.server_version || '-' }}</div>
            <div class="hub-mono">{{ copy('已运行', 'Uptime') }} {{ formatUptime(overview?.uptime_seconds) }}</div>
          </div>
          <div class="hub-card-subtle">
            <span class="hub-kpi-label">{{ copy('数据库后端与延迟', 'Database & Latency') }}</span>
            <div class="hub-row">
              <span class="hub-pill" :class="overview?.db_healthy ? 'hub-pill--ok' : 'hub-pill--danger'">
                {{ overview?.db_backend || 'unknown' }}
              </span>
              <span class="hub-mono">{{ overview?.db_latency_ms ?? 0 }} ms</span>
            </div>
          </div>
          <div class="hub-card-subtle">
            <span class="hub-kpi-label">{{ copy('GitHub OAuth 与 Ed25519', 'OAuth & Ed25519 Key') }}</span>
            <div class="hub-row">
              <span class="hub-pill" :class="overview?.github_auth_enabled ? 'hub-pill--ok' : 'hub-pill--warn'">
                GitHub {{ overview?.github_auth_enabled ? 'OK' : 'Off' }}
              </span>
              <span class="hub-pill" :class="overview?.ed25519_key_healthy ? 'hub-pill--ok' : 'hub-pill--danger'">
                Ed25519 {{ overview?.ed25519_key_healthy ? 'OK' : 'Missing' }}
              </span>
            </div>
          </div>
        </div>

        <div class="hub-card-subtle">
          <div class="hub-row-between">
            <div>
              <div class="hub-label">{{ copy('官方 Ed25519 授权公钥（DENV_LICENSE_PUBKEY_HEX）', 'Official Ed25519 Public Key') }}</div>
              <div class="hub-mono" style="margin-top: 4px">{{ overview?.license_pubkey_hex || '-' }}</div>
            </div>
            <UiButton
              v-if="overview?.license_pubkey_hex"
              variant="secondary"
              size="sm"
              @click="copyText(overview.license_pubkey_hex, 'license_pubkey_hex')"
            >
              <Copy :size="13" aria-hidden="true" />
              <span>{{ copy('复制公钥', 'Copy Pubkey') }}</span>
            </UiButton>
          </div>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 2: Cloud Hosting & Provisioning Governance                      -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-cloud'">
      <section class="hub-card" data-testid="ops-cloud-policy-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Cloud :size="16" aria-hidden="true" />
              <span>{{ copy('官方云工作区配额与开通策略', 'Cloud Workspace Quota Policy') }}</span>
            </h2>
            <p class="hub-card-sub">
              {{ copy('控制每位普通用户可免费开通的云工作区上限、默认成员/Worker 配额与目录自上架权限。', 'Configure per-user free cloud workspace caps and defaults.') }}
            </p>
          </div>
          <UiButton variant="default" size="sm" :disabled="savingCloudPolicy || isReadOnlyAuditor" @click="saveCloudPolicy">
            <Save :size="13" aria-hidden="true" />
            <span>{{ copy('保存策略', 'Save Policy') }}</span>
          </UiButton>
        </div>

        <div class="hub-grid-3">
          <div class="hub-field">
            <label class="hub-label">{{ copy('每用户免费云工作区上限', 'Free Workspaces / User') }}</label>
            <UiInput
              :model-value="String(cloudHostingPolicy.free_cloud_workspaces_per_user)"
              @update:model-value="(v) => (cloudHostingPolicy.free_cloud_workspaces_per_user = Number(v) || 0)"
            />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('默认最大成员数', 'Default Max Members') }}</label>
            <UiInput
              :model-value="String(cloudHostingPolicy.default_max_members)"
              @update:model-value="(v) => (cloudHostingPolicy.default_max_members = Number(v) || 20)"
            />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('默认最大 Worker 数', 'Default Max Workers') }}</label>
            <UiInput
              :model-value="String(cloudHostingPolicy.default_max_workers)"
              @update:model-value="(v) => (cloudHostingPolicy.default_max_workers = Number(v) || 5)"
            />
          </div>
        </div>
        <label class="hub-row" style="cursor: pointer">
          <UiSwitch v-model="cloudHostingPolicy.allow_public_directory_self_list" />
          <span class="hub-label">{{ copy('允许云工作区创建者自助公开上架至社区目录', 'Allow owners to self-publish cloud workspaces') }}</span>
        </label>
      </section>

      <section class="hub-card">
        <div class="hub-card-header">
          <h2 class="hub-card-title">{{ copy(`全平台官方云托管工作区（${cloudChannels.length}）`, `All Cloud Workspaces (${cloudChannels.length})`) }}</h2>
          <UiButton variant="secondary" size="sm" :disabled="loadingChannels" @click="loadChannelsAndCloudPolicy">
            <RefreshCw :size="13" aria-hidden="true" />
            <span>{{ copy('刷新', 'Refresh') }}</span>
          </UiButton>
        </div>
        <div v-if="cloudChannels.length === 0" class="hub-empty">
          {{ copy('暂无官方云托管工作区。', 'No cloud workspaces provisioned yet.') }}
        </div>
        <div v-else class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('工作区', 'Workspace') }}</th>
                <th>{{ copy('归属人', 'Owner') }}</th>
                <th>{{ copy('状态 / 目录', 'Status') }}</th>
                <th>{{ copy('成员 / 套餐', 'Usage') }}</th>
                <th>{{ copy('治理操作', 'Actions') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="ch in cloudChannels" :key="ch.id">
                <td>
                  <div style="font-weight: 600">{{ ch.name }}</div>
                  <div class="hub-mono">{{ ch.id }}</div>
                </td>
                <td>
                  <div>{{ ch.owner_display_name || ch.owner_handle || ch.owner_user_id }}</div>
                  <div class="hub-mono">{{ ch.owner_email || ch.owner_handle }}</div>
                </td>
                <td>
                  <div class="hub-row">
                    <span class="hub-pill" :class="ch.status === 'active' ? 'hub-pill--ok' : ch.status === 'paused' ? 'hub-pill--warn' : 'hub-pill--danger'">
                      {{ ch.status || 'active' }}
                    </span>
                    <span class="hub-pill">{{ ch.is_public_listed ? copy('公开', 'Public') : copy('私有', 'Private') }}</span>
                  </div>
                </td>
                <td>{{ ch.reported_members }}/{{ ch.max_members }} ({{ ch.plan_tier }})</td>
                <td>
                  <div class="hub-row">
                    <UiButton variant="secondary" size="sm" :disabled="isReadOnlyAuditor" @click="opsSetChannelStatus(ch, ch.status === 'paused' ? 'active' : 'paused')">
                      {{ ch.status === 'paused' ? copy('恢复', 'Resume') : copy('暂停', 'Pause') }}
                    </UiButton>
                    <UiButton variant="ghost" size="sm" :disabled="isReadOnlyAuditor" @click="opsToggleChannelPublic(ch)">
                      {{ ch.is_public_listed ? copy('下架', 'Unlist') : copy('上架', 'List') }}
                    </UiButton>
                    <UiButton variant="ghost" size="sm" :disabled="isReadOnlyAuditor" @click="opsDeleteChannel(ch)">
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
    <!-- OPS 3: Self-Host Fleet Registry                                     -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-fleet'">
      <section v-if="rotatedSecretMsg" class="hub-card-subtle">
        <div class="hub-row-between">
          <div class="hub-mono">{{ rotatedSecretMsg }}</div>
          <UiButton variant="ghost" size="sm" @click="rotatedSecretMsg = ''">{{ copy('关闭', 'Close') }}</UiButton>
        </div>
      </section>

      <section class="hub-card" data-testid="ops-fleet-registry-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Server :size="16" aria-hidden="true" />
              <span>{{ copy('自部署实例全量治理', 'Self-Host Fleet Registry') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('按套餐、在线状态与关键词检索全部 denv-selfhost 实例，支持审核上下架、密钥重置与封禁清理。', 'Filter, inspect, moderate, and govern all registered selfhost instances.') }}</p>
          </div>
          <UiButton variant="secondary" size="sm" :disabled="loadingChannels" @click="loadChannelsAndCloudPolicy">
            <RefreshCw :size="13" aria-hidden="true" />
            <span>{{ copy('刷新', 'Refresh') }}</span>
          </UiButton>
        </div>

        <div class="hub-row">
          <div style="flex: 1; min-width: 200px">
            <UiInput v-model="fleetSearch" :placeholder="copy('搜索实例名、ID、URL、归属人…', 'Search instance, ID, URL, owner...')" />
          </div>
          <div class="hub-seg-group">
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': fleetPlanFilter === '' }" @click="fleetPlanFilter = ''">{{ copy('全部套餐', 'All Plans') }}</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': fleetPlanFilter === 'free' }" @click="fleetPlanFilter = 'free'">Free</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': fleetPlanFilter === 'pro_expanded' }" @click="fleetPlanFilter = 'pro_expanded'">Pro</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': fleetPlanFilter === 'enterprise_custom' }" @click="fleetPlanFilter = 'enterprise_custom'">Enterprise</button>
          </div>
          <div class="hub-seg-group">
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': fleetOnlineFilter === '' }" @click="fleetOnlineFilter = ''">{{ copy('全部状态', 'All') }}</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': fleetOnlineFilter === 'true' }" @click="fleetOnlineFilter = 'true'">{{ copy('在线', 'Online') }}</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': fleetOnlineFilter === 'false' }" @click="fleetOnlineFilter = 'false'">{{ copy('离线', 'Offline') }}</button>
          </div>
        </div>

        <div v-if="filteredSelfhostChannels.length === 0" class="hub-empty">
          {{ copy('暂无匹配的自部署实例。', 'No matching self-host instances.') }}
        </div>
        <div v-else class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('实例', 'Instance') }}</th>
                <th>{{ copy('归属人', 'Owner') }}</th>
                <th>{{ copy('心跳 / 状态', 'Health') }}</th>
                <th>{{ copy('成员 / Worker', 'Usage') }}</th>
                <th>{{ copy('操作', 'Actions') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="ch in filteredSelfhostChannels" :key="ch.id">
                <td>
                  <div style="font-weight: 600">{{ ch.name }}</div>
                  <div class="hub-mono">{{ ch.id }}</div>
                </td>
                <td>
                  <div>{{ ch.owner_display_name || ch.owner_handle || ch.owner_user_id }}</div>
                  <div class="hub-mono">{{ ch.owner_email }}</div>
                </td>
                <td>
                  <span class="hub-pill" :class="ch.online ? 'hub-pill--ok' : 'hub-pill--neutral'">
                    {{ ch.online ? copy('在线', 'Online') : copy('离线', 'Offline') }}
                  </span>
                  <div class="hub-mono">{{ formatTs(ch.last_heartbeat_at) }}</div>
                </td>
                <td>{{ ch.reported_members }}/{{ ch.max_members }} / W {{ ch.reported_workers }}/{{ ch.max_worker_devices }}</td>
                <td>
                  <div class="hub-row">
                    <UiButton variant="secondary" size="sm" @click="selectedFleetChannel = ch">{{ copy('详情', 'Inspect') }}</UiButton>
                    <UiButton variant="ghost" size="sm" :disabled="isReadOnlyAuditor" @click="opsToggleChannelPublic(ch)">
                      {{ ch.is_public_listed ? copy('下架', 'Unlist') : copy('上架', 'List') }}
                    </UiButton>
                    <UiButton variant="ghost" size="sm" :disabled="isReadOnlyAuditor" @click="opsRotateSecret(ch)">
                      <RotateCcw :size="12" aria-hidden="true" />
                    </UiButton>
                    <UiButton variant="ghost" size="sm" :disabled="isReadOnlyAuditor" @click="opsSetChannelStatus(ch, ch.status === 'banned' ? 'active' : 'banned')">
                      {{ ch.status === 'banned' ? copy('解封', 'Unban') : copy('封禁', 'Ban') }}
                    </UiButton>
                    <UiButton variant="ghost" size="sm" :disabled="isReadOnlyAuditor" @click="opsDeleteChannel(ch)">
                      <Trash2 :size="12" aria-hidden="true" />
                    </UiButton>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <div v-if="selectedFleetChannel" class="hub-card-subtle">
          <div class="hub-row-between">
            <div class="hub-card-title">{{ copy('实例详情检视', 'Instance Detail') }} {{ selectedFleetChannel.name }}</div>
            <UiButton variant="ghost" size="sm" @click="selectedFleetChannel = null">{{ copy('关闭', 'Close') }}</UiButton>
          </div>
          <div class="hub-grid-2">
            <div><span class="hub-label">Channel ID</span><div class="hub-mono">{{ selectedFleetChannel.id }}</div></div>
            <div><span class="hub-label">Endpoint URL</span><div class="hub-mono">{{ selectedFleetChannel.endpoint_url || '-' }}</div></div>
            <div><span class="hub-label">instance_pubkey_hex</span><div class="hub-mono">{{ selectedFleetChannel.instance_pubkey_hex || '-' }}</div></div>
            <div><span class="hub-label">{{ copy('最近心跳 / 归属人', 'Heartbeat & Owner') }}</span><div class="hub-mono">{{ formatTs(selectedFleetChannel.last_heartbeat_at) }} / {{ selectedFleetChannel.owner_handle || selectedFleetChannel.owner_user_id }}</div></div>
          </div>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 4: Plans, Entitlements, Licensing & Billing                     -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-licensing'">
      <section class="hub-card" data-testid="ops-licensing-editor-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Award :size="16" aria-hidden="true" />
              <span>{{ copy('套餐配额热调与离线 License 签发', 'Plans, Entitlements & Offline Licensing') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('选择目标实例应用 Free / Pro / Enterprise 预设，自定义到期日并签发 Ed25519 .denv-license 文件。', 'Adjust entitlements, expiry dates, and sign offline .denv-license files.') }}</p>
          </div>
          <div class="hub-seg-group">
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': entPlanTier === 'free' }" @click="applyPlanPreset('free')">Free</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': entPlanTier === 'pro_expanded' }" @click="applyPlanPreset('pro_expanded')">Pro</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': entPlanTier === 'enterprise_custom' }" @click="applyPlanPreset('enterprise_custom')">Enterprise</button>
          </div>
        </div>

        <div class="hub-field">
          <label class="hub-label">{{ copy('选择目标实例（点击卡片切换）', 'Target Instance') }}</label>
          <div class="hub-row">
            <button
              v-for="ch in channels"
              :key="ch.id"
              type="button"
              class="hub-seg-btn"
              :class="{ 'is-active': licTargetChannelId === ch.id }"
              style="border: 1px solid var(--border-muted)"
              @click="selectChannelForLicensing(ch)"
            >
              {{ ch.name }} ({{ ch.id }})
            </button>
          </div>
        </div>

        <div class="hub-grid-3">
          <div class="hub-field">
            <label class="hub-label">{{ copy('最大成员数', 'Max Members') }}</label>
            <UiInput :model-value="String(entMaxMembers)" @update:model-value="(v) => (entMaxMembers = Number(v) || 20)" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('最大 Worker 设备数', 'Max Worker Devices') }}</label>
            <UiInput :model-value="String(entMaxWorkers)" @update:model-value="(v) => (entMaxWorkers = Number(v) || 5)" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('离线宽限天数（Grace Days）', 'Grace Days') }}</label>
            <UiInput :model-value="String(entGraceDays)" @update:model-value="(v) => (entGraceDays = Number(v) || 7)" />
          </div>
        </div>

        <div class="hub-grid-2">
          <div class="hub-field">
            <label class="hub-label">{{ copy('精确到期日（license_expires_at，留空长期有效）', 'License Expiry Date (optional)') }}</label>
            <input v-model="entExpiresDate" type="date" class="hub-date-input" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('绑定实例公钥（instance_pubkey_hex）', 'Instance Pubkey Hex') }}</label>
            <UiInput v-model="entPubkeyOverride" placeholder="64-char Ed25519 hex pubkey" />
          </div>
        </div>

        <div class="hub-row-between">
          <div class="hub-row" style="gap: 18px">
            <label class="hub-row" style="cursor: pointer">
              <UiSwitch v-model="entRelayEnabled" />
              <span class="hub-label">{{ copy('启用官方中继 Relay', 'Enable Official Relay') }}</span>
            </label>
            <label class="hub-row" style="cursor: pointer">
              <UiSwitch v-model="entAllowLocalAuth" />
              <span class="hub-label">{{ copy('允许离线本地密码认证', 'Allow Offline Local Auth') }}</span>
            </label>
          </div>
          <div class="hub-row">
            <UiButton variant="default" size="sm" :disabled="savingEntitlement || isReadOnlyAuditor || !licTargetChannelId" @click="handleSaveEntitlement">
              <Save :size="13" aria-hidden="true" />
              <span>{{ copy('热更新套餐配额', 'Apply Entitlement') }}</span>
            </UiButton>
            <UiButton variant="secondary" size="sm" :disabled="issuingLicense || isReadOnlyAuditor || !licTargetChannelId" @click="handleIssueOfflineLicense">
              <Download :size="13" aria-hidden="true" />
              <span>{{ copy('签发并下载 .denv-license', 'Issue & Download License') }}</span>
            </UiButton>
          </div>
        </div>
      </section>

      <section class="hub-card">
        <h3 class="hub-card-title">{{ copy(`离线 License 签发历史（${licenseHistory.length}）`, `License Issuance History (${licenseHistory.length})`) }}</h3>
        <div v-if="licenseHistory.length === 0" class="hub-empty">{{ copy('暂无签发记录。', 'No licenses issued yet.') }}</div>
        <div v-else class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('时间', 'Issued At') }}</th>
                <th>{{ copy('目标实例', 'Channel') }}</th>
                <th>{{ copy('套餐 / 配额', 'Plan & Limits') }}</th>
                <th>{{ copy('操作人', 'Issued By') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in licenseHistory" :key="item.id">
                <td class="hub-mono">{{ formatTs(item.created_at) }}</td>
                <td>{{ item.channel_name || item.channel_id }}</td>
                <td>{{ item.plan_tier }} ({{ item.max_members }}/{{ item.max_worker_devices }})</td>
                <td class="hub-mono">@{{ item.issued_by_handle || item.issued_by_user_id }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section class="hub-card">
        <div class="hub-card-header">
          <div>
            <h3 class="hub-card-title">{{ copy('商业化兑换码与账单扩展位', 'Commercial Redemption Codes & Billing Hook') }}</h3>
            <p class="hub-card-sub">{{ copy('预留支付 Webhook 与 Pro 兑换码管理。', 'Manage payment webhook and Pro redemption codes.') }}</p>
          </div>
          <UiButton variant="default" size="sm" :disabled="savingBilling || isReadOnlyAuditor" @click="saveBillingConfig">
            <Save :size="13" aria-hidden="true" />
            <span>{{ copy('保存配置', 'Save Billing') }}</span>
          </UiButton>
        </div>
        <div class="hub-grid-2">
          <div class="hub-field">
            <label class="hub-label">{{ copy('账单回调 Webhook URL', 'Billing Webhook URL') }}</label>
            <UiInput v-model="billingConfig.webhook_url" placeholder="https://billing.example.com/webhooks/denv" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('新增 Pro 兑换码', 'Add Pro Redemption Code') }}</label>
            <div class="hub-row">
              <UiInput v-model="newCouponCode" placeholder="TINADEC-PRO-2026" />
              <UiInput :model-value="String(newCouponDays)" style="width: 90px" @update:model-value="(v) => (newCouponDays = Number(v) || 90)" />
              <UiButton variant="secondary" size="sm" :disabled="isReadOnlyAuditor" @click="addCouponDraft">
                <Plus :size="13" aria-hidden="true" />
              </UiButton>
            </div>
          </div>
        </div>
        <div v-if="billingConfig.coupons.length > 0" class="hub-row">
          <span v-for="cp in billingConfig.coupons" :key="cp.code" class="hub-pill hub-pill--info">
            {{ cp.code }} ({{ cp.duration_days }}d)
          </span>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 5: Global Users, Sessions & Ops RBAC                            -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-users'">
      <section class="hub-card" data-testid="ops-users-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Users :size="16" aria-hidden="true" />
              <span>{{ copy('全局用户与会话治理', 'Global Users & Sessions') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('检索官方账号、检查活跃会话、一键强制踢下线或停用/恢复账号。', 'Search accounts, inspect sessions, force logout, and suspend/reactivate.') }}</p>
          </div>
          <div class="hub-seg-group">
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': userStateFilter === '' }" @click="userStateFilter = ''">{{ copy('全部', 'All') }}</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': userStateFilter === 'active' }" @click="userStateFilter = 'active'">{{ copy('活跃', 'Active') }}</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': userStateFilter === 'suspended' }" @click="userStateFilter = 'suspended'">{{ copy('已停用', 'Suspended') }}</button>
          </div>
        </div>

        <div class="hub-row">
          <div style="flex: 1; min-width: 220px">
            <UiInput v-model="userSearch" :placeholder="copy('按句柄、邮箱、显示名或 usr_* 搜索…', 'Search handle, email, name, or usr_*...')" @keyup.enter="loadUsersAndRbac" />
          </div>
          <UiButton variant="default" size="sm" :disabled="loadingUsers" @click="loadUsersAndRbac">
            <Search :size="13" aria-hidden="true" />
            <span>{{ copy('搜索', 'Search') }}</span>
          </UiButton>
        </div>

        <div class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('用户', 'User') }}</th>
                <th>{{ copy('状态 / 角色', 'State & Role') }}</th>
                <th>{{ copy('活跃会话 / 实例', 'Sessions / Channels') }}</th>
                <th>{{ copy('操作', 'Actions') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="u in filteredUsers" :key="u.id">
                <td>
                  <div class="hub-row">
                    <img v-if="u.avatar_url" :src="u.avatar_url" alt="" class="hub-avatar-sm" referrerpolicy="no-referrer" />
                    <div>
                      <div style="font-weight: 600">{{ u.display_name || u.handle }} (@{{ u.handle }})</div>
                      <div class="hub-mono">{{ u.email || u.id }}</div>
                    </div>
                  </div>
                </td>
                <td>
                  <div class="hub-row">
                    <span class="hub-pill" :class="u.state === 'active' ? 'hub-pill--ok' : 'hub-pill--danger'">{{ u.state }}</span>
                    <span v-if="u.ops_role" class="hub-pill hub-pill--info">{{ u.ops_role }}</span>
                  </div>
                </td>
                <td>{{ u.active_sessions ?? 0 }} / {{ u.owned_channels }}</td>
                <td>
                  <div class="hub-row">
                    <UiButton variant="secondary" size="sm" @click="inspectUserSessions(u)">{{ copy('会话', 'Sessions') }}</UiButton>
                    <UiButton variant="secondary" size="sm" :disabled="isReadOnlyAuditor" @click="handleForceKickUser(u)">
                      <UserX :size="12" aria-hidden="true" />
                      <span>{{ copy('踢下线', 'Kick') }}</span>
                    </UiButton>
                    <UiButton variant="ghost" size="sm" :disabled="isReadOnlyAuditor" @click="handleToggleUserState(u)">
                      {{ u.state === 'suspended' ? copy('恢复', 'Activate') : copy('停用', 'Suspend') }}
                    </UiButton>
                    <UiButton v-if="!u.is_root_ops_admin && !isReadOnlyAuditor" variant="ghost" size="sm" @click="handleAssignRbac(u, 'super_admin')">+Ops</UiButton>
                    <UiButton v-if="!u.is_root_ops_admin && !isReadOnlyAuditor" variant="ghost" size="sm" @click="handleAssignRbac(u, 'readonly_auditor')">+Audit</UiButton>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <div v-if="inspectedUser" class="hub-card-subtle">
          <div class="hub-row-between">
            <div class="hub-card-title">{{ copy(`@${inspectedUser.handle} 活跃会话（${inspectedSessions.length}）`, `@${inspectedUser.handle} Active Sessions (${inspectedSessions.length})`) }}</div>
            <UiButton variant="ghost" size="sm" @click="inspectedUser = null">{{ copy('关闭', 'Close') }}</UiButton>
          </div>
          <div v-if="inspectedSessions.length === 0" class="hub-card-sub">{{ copy('当前无活跃设备会话。', 'No active sessions.') }}</div>
          <div v-for="s in inspectedSessions" :key="s.id || s.session_id" class="hub-row-between">
            <span>{{ s.device_name || s.client_kind }}</span>
            <span class="hub-mono">{{ s.ip_addr || '-' }} / {{ formatTs(s.last_seen_at || s.created_at) }}</span>
          </div>
        </div>
      </section>

      <section class="hub-card" data-testid="ops-rbac-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <ShieldAlert :size="16" aria-hidden="true" />
              <span>{{ copy('平台运维超管与审计 RBAC', 'Platform Ops RBAC') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('展示环境变量根超管（DENV_OPS_ADMIN_IDENTIFIERS）并动态管理数据库超管与只读审计员。', 'Environment root super admins and database-managed ops roles.') }}</p>
          </div>
        </div>
        <div class="hub-row">
          <span class="hub-label">{{ copy('环境变量根超管：', 'ENV Root Admins:') }}</span>
          <span v-for="id in rbacRoots" :key="id" class="hub-pill hub-pill--info">{{ id }}</span>
        </div>
        <div class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('管理员', 'Admin') }}</th>
                <th>{{ copy('角色', 'Role') }}</th>
                <th>{{ copy('来源', 'Source') }}</th>
                <th>{{ copy('操作', 'Action') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in rbacAssignments" :key="r.user_id">
                <td>{{ r.display_name || r.handle }} (@{{ r.handle }})</td>
                <td><span class="hub-pill hub-pill--info">{{ r.role }}</span></td>
                <td><span class="hub-pill">{{ r.source }}</span></td>
                <td>
                  <UiButton v-if="r.source === 'database' && !isReadOnlyAuditor" variant="ghost" size="sm" @click="handleRevokeRbac(r.user_id)">
                    {{ copy('撤销角色', 'Revoke') }}
                  </UiButton>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 6: Auth, GitHub App & SSO Federation                            -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-auth'">
      <section class="hub-card" data-testid="ops-auth-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <KeyRound :size="16" aria-hidden="true" />
              <span>{{ copy('统一认证、GitHub App 与联邦治理', 'Unified Auth, GitHub App & SSO Federation') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('检视 GitHub OAuth 脱敏配置、头像锁定策略、JWKS 公钥与允许回调域名白名单。', 'Inspect OAuth settings, avatar lock, JWKS keys, and callback whitelist.') }}</p>
          </div>
          <div class="hub-row">
            <UiButton variant="secondary" size="sm" :disabled="isReadOnlyAuditor" @click="testGitHubConn">
              <CheckCircle2 :size="13" aria-hidden="true" />
              <span>{{ copy('测试 GitHub 连通性', 'Probe GitHub API') }}</span>
            </UiButton>
            <UiButton variant="default" size="sm" :disabled="savingAuth || isReadOnlyAuditor" @click="saveAuthSettings">
              <Save :size="13" aria-hidden="true" />
              <span>{{ copy('保存白名单', 'Save Whitelist') }}</span>
            </UiButton>
          </div>
        </div>

        <div class="hub-grid-3">
          <div class="hub-card-subtle">
            <span class="hub-label">{{ copy('认证模式与头像锁', 'Auth Mode & Avatar Lock') }}</span>
            <div class="hub-row">
              <span class="hub-pill hub-pill--info">{{ String(authInfo?.official_auth_mode || '-') }}</span>
              <span class="hub-pill hub-pill--ok">{{ authInfo?.avatar_locked ? copy('头像已锁死', 'Avatar Locked') : copy('未锁定', 'Unlocked') }}</span>
            </div>
          </div>
          <div class="hub-card-subtle">
            <span class="hub-label">GitHub Client ID (Masked)</span>
            <div class="hub-mono">{{ String(authInfo?.github_client_id || '-') }}</div>
          </div>
          <div class="hub-card-subtle">
            <span class="hub-label">OAuth Callback URL</span>
            <div class="hub-mono">{{ String(authInfo?.github_callback_url || '-') }}</div>
          </div>
        </div>

        <div v-if="githubProbeResult" class="hub-card-subtle">
          <div class="hub-mono">{{ githubProbeResult }}</div>
        </div>

        <div class="hub-field">
          <label class="hub-label">{{ copy('允许联邦回调域名白名单（每行一个）', 'Allowed Callback Domains (one per line)') }}</label>
          <UiTextarea v-model="callbackDomainsText" :rows="4" />
        </div>

        <div class="hub-card-subtle">
          <div class="hub-label">{{ copy('JWKS / Ed25519 公钥状态', 'JWKS & Ed25519 Key Status') }}</div>
          <div class="hub-mono">kid: {{ String(authInfo?.license_key_id || '-') }}</div>
          <div class="hub-mono">pubkey: {{ String(authInfo?.license_pubkey_hex || '-') }}</div>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 7: Relay, TURN/SFU & Tunnel Presets                             -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-network'">
      <section class="hub-card" data-testid="ops-network-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Network :size="16" aria-hidden="true" />
              <span>{{ copy('官方中继、TURN/SFU 与打洞基础设施预设', 'Relay, TURN/SFU & Tunnel Presets') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('配置官方 Relay、音视频 TURN/SFU 与下发给自部署端的 Cloudflare Tunnel / Tailscale 官方预设。', 'Configure Relay, TURN/SFU, Cloudflare Tunnel, and Tailscale presets.') }}</p>
          </div>
          <UiButton variant="default" size="sm" :disabled="savingNet || isReadOnlyAuditor" @click="saveNetworkSettings">
            <Save :size="13" aria-hidden="true" />
            <span>{{ copy('保存网络配置', 'Save Network') }}</span>
          </UiButton>
        </div>

        <label class="hub-row" style="cursor: pointer">
          <UiSwitch v-model="netCfg.relay_enabled" />
          <span class="hub-label">{{ copy('启用官方中继服务（Relay）', 'Enable Official Relay Service') }}</span>
        </label>

        <div class="hub-grid-2">
          <div class="hub-field">
            <label class="hub-label">{{ copy('官方 Relay URL', 'Official Relay URL') }}</label>
            <UiInput v-model="netCfg.relay_url" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('SFU 引擎类型', 'SFU Provider') }}</label>
            <div class="hub-seg-group">
              <button type="button" class="hub-seg-btn" :class="{ 'is-active': netCfg.sfu_provider === 'pion_builtin' }" @click="netCfg.sfu_provider = 'pion_builtin'">Pion Built-in</button>
              <button type="button" class="hub-seg-btn" :class="{ 'is-active': netCfg.sfu_provider === 'livekit' }" @click="netCfg.sfu_provider = 'livekit'">LiveKit</button>
              <button type="button" class="hub-seg-btn" :class="{ 'is-active': netCfg.sfu_provider === 'external' }" @click="netCfg.sfu_provider = 'external'">External</button>
            </div>
          </div>
        </div>

        <div class="hub-grid-2">
          <div class="hub-field">
            <label class="hub-label">{{ copy('TURN / STUN 地址（每行一条）', 'TURN / STUN URLs') }}</label>
            <UiTextarea v-model="turnUrlsText" :rows="3" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('外部 SFU Endpoint（可选）', 'External SFU Endpoint') }}</label>
            <UiInput v-model="netCfg.sfu_url" placeholder="wss://sfu.example.com" />
          </div>
        </div>

        <div class="hub-grid-2">
          <div class="hub-field">
            <label class="hub-label">{{ copy('Cloudflare Tunnel 官方预设命令', 'Cloudflare Tunnel Preset') }}</label>
            <UiTextarea v-model="netCfg.cloudflare_tunnel_preset" :rows="2" />
          </div>
          <div class="hub-field">
            <label class="hub-label">{{ copy('Tailscale tsnet 官方预设命令', 'Tailscale Preset') }}</label>
            <UiTextarea v-model="netCfg.tailscale_preset" :rows="2" />
          </div>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 8: Object Storage, Mail & Push Gateway                          -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-storage'">
      <section class="hub-card" data-testid="ops-storage-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <HardDrive :size="16" aria-hidden="true" />
              <span>{{ copy('对象存储、邮件与通知网关', 'Object Storage, Mail & WebPush Gateway') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('统一管理官方 Blob 存储驱动（Local / S3 / R2）、SMTP 出站邮件与 WebPush 推送。', 'Configure Local/S3/R2 storage, SMTP mail, and WebPush.') }}</p>
          </div>
          <div class="hub-row">
            <UiButton variant="secondary" size="sm" :disabled="isReadOnlyAuditor" @click="testStorageMail">
              <CheckCircle2 :size="13" aria-hidden="true" />
              <span>{{ copy('连通性自检', 'Run Self-Test') }}</span>
            </UiButton>
            <UiButton variant="default" size="sm" :disabled="savingStorage || isReadOnlyAuditor" @click="saveStorageSettings">
              <Save :size="13" aria-hidden="true" />
              <span>{{ copy('保存配置', 'Save Config') }}</span>
            </UiButton>
          </div>
        </div>

        <div class="hub-field">
          <label class="hub-label">{{ copy('对象存储驱动', 'Blob Storage Driver') }}</label>
          <div class="hub-seg-group">
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': storageCfg.blob_driver === 'local' }" @click="storageCfg.blob_driver = 'local'">Local Disk</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': storageCfg.blob_driver === 's3' }" @click="storageCfg.blob_driver = 's3'">S3 Compatible</button>
            <button type="button" class="hub-seg-btn" :class="{ 'is-active': storageCfg.blob_driver === 'r2' }" @click="storageCfg.blob_driver = 'r2'">Cloudflare R2</button>
          </div>
        </div>

        <div class="hub-grid-3">
          <div class="hub-field"><label class="hub-label">S3 / R2 Endpoint</label><UiInput v-model="storageCfg.s3_endpoint" placeholder="https://<account>.r2.cloudflarestorage.com" /></div>
          <div class="hub-field"><label class="hub-label">Bucket</label><UiInput v-model="storageCfg.s3_bucket" placeholder="tinadec-denv-blobs" /></div>
          <div class="hub-field"><label class="hub-label">Region</label><UiInput v-model="storageCfg.s3_region" placeholder="auto" /></div>
        </div>

        <div class="hub-grid-3">
          <div class="hub-field"><label class="hub-label">SMTP Host</label><UiInput v-model="storageCfg.smtp_host" placeholder="smtp.resend.com" /></div>
          <div class="hub-field"><label class="hub-label">SMTP Port</label><UiInput :model-value="String(storageCfg.smtp_port)" @update:model-value="(v) => (storageCfg.smtp_port = Number(v) || 587)" /></div>
          <div class="hub-field"><label class="hub-label">SMTP From</label><UiInput v-model="storageCfg.smtp_from" placeholder="noreply@lincube.top" /></div>
        </div>

        <div class="hub-row-between">
          <label class="hub-row" style="cursor: pointer">
            <UiSwitch v-model="storageCfg.webpush_enabled" />
            <span class="hub-label">{{ copy('启用 WebPush 浏览器通知网关', 'Enable WebPush Notifications') }}</span>
          </label>
          <div style="flex: 1; max-width: 420px">
            <UiInput v-model="storageCfg.webpush_vapid_public_key" placeholder="VAPID Public Key" />
          </div>
        </div>

        <div v-if="storageChecks.length > 0" class="hub-grid-3">
          <div v-for="chk in storageChecks" :key="chk.name" class="hub-card-subtle">
            <div class="hub-row-between">
              <span class="hub-label">{{ chk.name }}</span>
              <span class="hub-pill" :class="chk.ok ? 'hub-pill--ok' : 'hub-pill--warn'">{{ chk.ok ? 'OK' : 'Check' }}</span>
            </div>
            <div class="hub-mono">{{ chk.detail }}</div>
          </div>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 9: Release Channel & Client Updates                             -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-releases'">
      <section class="hub-card" data-testid="ops-releases-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <Package :size="16" aria-hidden="true" />
              <span>{{ copy('版本发布与客户端更新分发', 'Release Channel & Client Distribution') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('维护 denv-selfhost、TinadecOffice 与 TinadecTerminal 的最新版本号、Release Notes 与下载地址。', 'Publish latest versions and download URLs for server and clients.') }}</p>
          </div>
          <UiButton variant="default" size="sm" :disabled="savingReleases || isReadOnlyAuditor" @click="saveReleasesSettings">
            <Save :size="13" aria-hidden="true" />
            <span>{{ copy('保存发布清单', 'Publish Releases') }}</span>
          </UiButton>
        </div>

        <div v-for="art in releaseCfg.artifacts" :key="art.component" class="hub-card-subtle">
          <div class="hub-grid-3">
            <div class="hub-field"><label class="hub-label">{{ copy('组件', 'Component') }}</label><UiInput :model-value="art.component" disabled /></div>
            <div class="hub-field"><label class="hub-label">{{ copy('最新版本号', 'Latest Version') }}</label><UiInput v-model="art.version" /></div>
            <div class="hub-field"><label class="hub-label">{{ copy('下载地址', 'Download URL') }}</label><UiInput v-model="art.download_url" /></div>
          </div>
          <div class="hub-field">
            <label class="hub-label">Release Notes</label>
            <UiTextarea v-model="art.release_notes" :rows="2" />
          </div>
        </div>
      </section>
    </template>

    <!-- =================================================================== -->
    <!-- OPS 10: Audit Logs, Maintenance & Diagnostics                       -->
    <!-- =================================================================== -->
    <template v-else-if="activePanel === 'ops-audit'">
      <section class="hub-card" data-testid="ops-diagnostics-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <DatabaseBackup :size="16" aria-hidden="true" />
              <span>{{ copy('系统维护与一键诊断报告', 'Maintenance & One-Click Diagnostics') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('清理过期会话表、核验运行时健康状态并导出诊断 JSON。', 'Prune expired sessions and inspect live runtime diagnostics.') }}</p>
          </div>
          <div class="hub-row">
            <UiButton variant="secondary" size="sm" :disabled="pruningSessions || isReadOnlyAuditor" @click="handlePruneSessions">
              <span>{{ pruningSessions ? copy('清理中…', 'Pruning...') : copy('清理过期会话', 'Prune Expired Sessions') }}</span>
            </UiButton>
            <UiButton variant="secondary" size="sm" @click="loadAuditAndDiag">
              <RefreshCw :size="13" aria-hidden="true" />
              <span>{{ copy('重新诊断', 'Re-run') }}</span>
            </UiButton>
            <UiButton v-if="diagnostics" variant="default" size="sm" @click="downloadJsonFile('denv-official-diagnostics.json', diagnostics)">
              <Download :size="13" aria-hidden="true" />
              <span>{{ copy('下载诊断 JSON', 'Download JSON') }}</span>
            </UiButton>
          </div>
        </div>

        <pre v-if="diagnostics" class="hub-code-block">{{ JSON.stringify(diagnostics, null, 2) }}</pre>
      </section>

      <section class="hub-card" data-testid="ops-audit-logs-card">
        <div class="hub-card-header">
          <div>
            <h2 class="hub-card-title">
              <FileSearch :size="16" aria-hidden="true" />
              <span>{{ copy('平台操作审计日志', 'Platform Audit Logs') }}</span>
            </h2>
            <p class="hub-card-sub">{{ copy('记录每一次超管操作（操作人、IP、目标与前后差异），支持搜索与公式安全 CSV 导出。', 'Immutable audit trail of all super admin operations with CSV export.') }}</p>
          </div>
          <UiButton variant="secondary" size="sm" :disabled="auditLogs.length === 0" @click="exportAuditCsv">
            <Download :size="13" aria-hidden="true" />
            <span>{{ copy('导出 CSV', 'Export CSV') }}</span>
          </UiButton>
        </div>

        <div class="hub-row">
          <div style="flex: 1; min-width: 220px">
            <UiInput v-model="auditSearch" :placeholder="copy('按操作人、Action 或目标 ID 过滤…', 'Filter by actor, action, or target...')" @keyup.enter="loadAuditAndDiag" />
          </div>
          <UiButton variant="default" size="sm" :disabled="loadingAudit" @click="loadAuditAndDiag">
            <Search :size="13" aria-hidden="true" />
            <span>{{ copy('筛选', 'Filter') }}</span>
          </UiButton>
        </div>

        <div v-if="auditLogs.length === 0" class="hub-empty">{{ copy('暂无审计日志记录。', 'No audit log entries yet.') }}</div>
        <div v-else class="hub-table-wrap">
          <table class="hub-table">
            <thead>
              <tr>
                <th>{{ copy('时间', 'Time') }}</th>
                <th>{{ copy('操作人 / IP', 'Actor & IP') }}</th>
                <th>Action</th>
                <th>{{ copy('目标', 'Target') }}</th>
                <th>{{ copy('变更详情', 'Diff') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="log in auditLogs" :key="log.id">
                <td class="hub-mono">{{ formatTs(log.created_at) }}</td>
                <td>
                  <div>@{{ log.actor_handle || log.actor_user_id }}</div>
                  <div class="hub-mono">{{ log.actor_ip || '-' }}</div>
                </td>
                <td><span class="hub-pill hub-pill--info">{{ log.action }}</span></td>
                <td class="hub-mono">{{ log.target_kind }} / {{ log.target_id }}</td>
                <td class="hub-mono">{{ log.after_json || log.before_json || '-' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </template>
  </div>
</template>
