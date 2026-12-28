<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  GitBranch,
  KeyRound,
  MessageSquare,
  Pencil,
  Plus,
  RefreshCw,
  Save,
  Trash2,
  X,
} from '@lucide/vue'
import {
  UiAlert,
  UiBadge,
  UiButton,
  UiInput,
  UiSelectField,
  UiSwitch,
  UiTabs,
} from '@denv/tinadec-ui/ui'
import {
  formatApiError,
  type AdminConnectorBindingItem,
  type AdminConnectorGroupItem,
  type AdminConversationItem,
  type AdminIntegrationsSummary,
  type AdminOidcProviderItem,
  type AdminScmConnectionItem,
} from '@/lib/api'
import {
  adminSessionScopeKey,
  buildConnectorDisablePayload,
  initialConnectorConversationId,
  isActiveGrantTarget,
  isInvalidConnectorTarget,
} from '@/lib/adminConversationScope'
import { buildOidcProviderSavePayload } from '@/lib/integrationsHelpers'
import { createKeyedRequestGate, createLatestRequestGate, createPanelDataGate, settlePanelLoads } from '@/lib/panelLoad'
import { useAdminSessionStore } from '@/stores/adminSession'

const store = useAdminSessionStore()

const activeTab = ref<'oidc' | 'connectors' | 'scm'>('oidc')
const loading = ref(false)
const savingOidc = ref(false)
const savingConnector = ref(false)
const savingScm = ref(false)

const feedbackError = ref<string | null>(null)
const feedbackOk = ref<string | null>(null)

const summary = ref<AdminIntegrationsSummary>({
  oidc: { enabled: false, providers: [] },
  connectors: [],
  scm: { enabled: false, connections: [] },
})
const conversations = ref<AdminConversationItem[]>([])
const dataGate = createPanelDataGate()
const connectorWriteGate = createKeyedRequestGate()
const oidcWriteGate = createLatestRequestGate()
const scmWriteGate = createLatestRequestGate()

// OIDC provider modal state
const oidcModalOpen = ref(false)
const editingOidcIndex = ref<number | null>(null)
const oidcName = ref('')
const oidcDisplayName = ref('')
const oidcIssuer = ref('')
const oidcClientId = ref('')
const oidcClientSecret = ref('')
const oidcHasSecret = ref(false)
const oidcSecretMasked = ref('')
const oidcDiscoveryUrl = ref('')
const oidcAuthorizeUrl = ref('')
const oidcTokenUrl = ref('')
const oidcJwksUrl = ref('')
const oidcRedirectUri = ref('')
const oidcScopes = ref('openid, profile, email')
const oidcTokenFormat = ref('jwt')
const oidcProviderEnabled = ref(true)

// Connector binding modal state
const connectorModalKind = ref<string | null>(null)
const connectorModalLabel = ref('')
const connectorModalSession = ref(0)
const editingBindingId = ref<string | null>(null)
const connConversationId = ref('')
const connExternalChannelId = ref('')
const connSyncMode = ref('bidirectional')
const connEnabled = ref(true)
const connHasCredentials = ref(false)
const connCredAppId = ref('')
const connCredAppSecret = ref('')
const connCredBotToken = ref('')
const connCredWebhookUrl = ref('')
const connCredSigningSecret = ref('')

// SCM modal state
const scmModalOpen = ref(false)
const editingScmId = ref<string | null>(null)
const scmProvider = ref('github')
const scmBaseUrl = ref('')
const scmRepoFullName = ref('')
const scmAccessToken = ref('')
const scmHasAccessToken = ref(false)
const scmAccessTokenMasked = ref('')
const scmWebhookSecret = ref('')
const scmHasWebhookSecret = ref(false)
const scmWebhookSecretMasked = ref('')
const scmSyncIssues = ref(true)
const scmSyncPrs = ref(true)

const syncModeOptions = [
  { value: 'bidirectional', label: '双向同步 (bidirectional)' },
  { value: 'inbound_only', label: '仅入站同步 (inbound_only)' },
  { value: 'outbound_only', label: '仅出站通知 (outbound_only)' },
] as const

const scmProviderOptions = [
  { value: 'github', label: 'GitHub' },
  { value: 'gitlab', label: 'GitLab (含自托管)' },
  { value: 'gitee', label: 'Gitee' },
] as const

const oidcTokenFormatOptions = [
  { value: 'jwt', label: 'JWT (默认)' },
  { value: 'opaque', label: 'Opaque Token' },
] as const

const conversationOptions = computed(() => [
  { value: '', label: '请选择要桥接的群聊或公告' },
  ...conversations.value.filter((item) => isActiveGrantTarget(item)).map((c) => ({
    value: c.id,
    label: `${c.title} (${c.kind})`,
  })),
])

const totalConnectorBindings = computed(() =>
  summary.value.connectors.reduce((acc, g) => acc + (g.bindings_count ?? g.bindings?.length ?? 0), 0),
)

const configuredConnectorCount = computed(
  () => summary.value.connectors.filter((g) => g.configured || g.bindings_count > 0).length,
)

function currentScope(): string {
  return adminSessionScopeKey(store.session)
}

function setStatus(ok: string | null, err: string | null): void {
  feedbackOk.value = ok
  feedbackError.value = err
}

function stillCurrent(scopeAtStart: string, latest: boolean): boolean {
  return latest && currentScope() === scopeAtStart
}

function conversationTitleOf(convId: string): string {
  return conversations.value.find((c) => c.id === convId)?.title ?? convId
}

function connectorPlatformHint(kind: string): string {
  switch (kind) {
    case 'lark':
    case 'feishu':
      return '飞书 / Lark 开放平台应用，支持 App ID / App Secret 与事件回调双向同步。'
    case 'wecom':
      return '企业微信自建应用或群机器人 Webhook 桥接。'
    case 'slack':
      return 'Slack App Bot Token 与 Signing Secret 双向频道同步。'
    case 'telegram':
      return 'Telegram Bot Token 与群组 Chat ID 桥接。'
    case 'qq':
      return 'QQ 官方机器人 App ID / Secret 桥接。'
    case 'wechat':
      return '微信 / 公众号 / 客服通道回调桥接。'
    default:
      return '外部 IM 渠道消息桥接。'
  }
}

function fullWebhookUrl(path?: string): string {
  if (!path) return ''
  if (/^https?:\/\//i.test(path)) return path
  const base = typeof window !== 'undefined' ? window.location.origin : ''
  return `${base}${path.startsWith('/') ? '' : '/'}${path}`
}

async function copyWebhookUrl(path?: string): Promise<void> {
  const full = fullWebhookUrl(path)
  if (!full) return
  try {
    await navigator.clipboard.writeText(full)
    setStatus('回调 Webhook URL 已复制', null)
  } catch {
    setStatus(null, '复制失败，请手动复制回调 URL')
  }
}

async function loadAll(): Promise<void> {
  if (loading.value || savingConnector.value || savingScm.value || savingOidc.value) return
  const snapshot = dataGate.beginLoad()
  const scope = currentScope()
  loading.value = true
  feedbackError.value = null
  try {
    const outcome = await settlePanelLoads([
      {
        label: '企业集成总览',
        run: () => store.api.getIntegrationsSummary(),
        onSuccess: (res) => {
          if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
          summary.value = {
            oidc: res.oidc ?? { enabled: false, providers: [] },
            connectors: res.connectors ?? [],
            scm: res.scm ?? { enabled: false, connections: [] },
          }
        },
      },
      {
        label: '会话列表',
        run: () => store.api.listAdminConversations(),
        onSuccess: (res) => {
          if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
          conversations.value = res.items ?? []
        },
      },
    ])
    if (!dataGate.canApplyLoad(snapshot) || currentScope() !== scope) return
    if (!outcome.allSucceeded) {
      feedbackError.value = outcome.errorMessage
    }
  } finally {
    if (dataGate.isCurrentLoad(snapshot) && currentScope() === scope) {
      loading.value = false
    }
  }
}

// --- OIDC Actions ---
function openCreateOidcModal(): void {
  editingOidcIndex.value = null
  oidcName.value = ''
  oidcDisplayName.value = ''
  oidcIssuer.value = ''
  oidcClientId.value = ''
  oidcClientSecret.value = ''
  oidcHasSecret.value = false
  oidcSecretMasked.value = ''
  oidcDiscoveryUrl.value = ''
  oidcAuthorizeUrl.value = ''
  oidcTokenUrl.value = ''
  oidcJwksUrl.value = ''
  oidcRedirectUri.value = ''
  oidcScopes.value = 'openid, profile, email'
  oidcTokenFormat.value = 'jwt'
  oidcProviderEnabled.value = true
  oidcModalOpen.value = true
}

function openEditOidcModal(idx: number, provider: AdminOidcProviderItem): void {
  editingOidcIndex.value = idx
  oidcName.value = provider.name
  oidcDisplayName.value = provider.display_name || provider.name
  oidcIssuer.value = provider.issuer
  oidcClientId.value = provider.client_id
  oidcClientSecret.value = ''
  oidcHasSecret.value = Boolean(provider.has_client_secret)
  oidcSecretMasked.value = provider.client_secret_masked ?? ''
  oidcDiscoveryUrl.value = provider.discovery_url ?? ''
  oidcAuthorizeUrl.value = provider.authorize_url ?? ''
  oidcTokenUrl.value = provider.token_url ?? ''
  oidcJwksUrl.value = provider.jwks_url ?? ''
  oidcRedirectUri.value = provider.redirect_uri ?? ''
  oidcScopes.value = (provider.scopes ?? ['openid', 'profile', 'email']).join(', ')
  oidcTokenFormat.value = provider.token_format || 'jwt'
  oidcProviderEnabled.value = provider.enabled
  oidcModalOpen.value = true
}

async function saveOidcState(nextEnabled: boolean, nextProviders: AdminOidcProviderItem[]): Promise<boolean> {
  if (savingOidc.value) return false
  const token = oidcWriteGate.begin()
  const scope = currentScope()
  dataGate.invalidate()
  savingOidc.value = true
  setStatus(null, null)
  try {
    const saved = await store.api.putIntegrationsOidc({
      enabled: nextEnabled,
      providers: nextProviders,
    })
    if (!stillCurrent(scope, oidcWriteGate.isLatest(token))) return false
    summary.value = {
      ...summary.value,
      oidc: saved,
    }
    setStatus('OIDC / SSO 单点登录配置已保存并热加载生效。', null)
    return true
  } catch (err) {
    if (!stillCurrent(scope, oidcWriteGate.isLatest(token))) return false
    setStatus(null, formatApiError(err))
    return false
  } finally {
    if (stillCurrent(scope, oidcWriteGate.isLatest(token))) {
      savingOidc.value = false
    }
  }
}

async function handleToggleOidcMaster(nextVal: boolean): Promise<void> {
  if (savingOidc.value) return
  await saveOidcState(nextVal, summary.value.oidc.providers)
}

async function handleSubmitOidcModal(): Promise<void> {
  if (savingOidc.value) return
  if (!oidcName.value.trim() || !oidcIssuer.value.trim() || !oidcClientId.value.trim()) {
    setStatus(null, '请填写提供方标识 (name)、Issuer URL 与 Client ID。')
    return
  }
  const scopes = oidcScopes.value
    .split(/[,\s]+/)
    .map((s) => s.trim())
    .filter(Boolean)

  const entry: AdminOidcProviderItem = {
    name: oidcName.value.trim(),
    display_name: oidcDisplayName.value.trim() || oidcName.value.trim(),
    issuer: oidcIssuer.value.trim(),
    client_id: oidcClientId.value.trim(),
    client_secret: oidcClientSecret.value.trim() || undefined,
    discovery_url: oidcDiscoveryUrl.value.trim() || undefined,
    authorize_url: oidcAuthorizeUrl.value.trim() || undefined,
    token_url: oidcTokenUrl.value.trim() || undefined,
    jwks_url: oidcJwksUrl.value.trim() || undefined,
    redirect_uri: oidcRedirectUri.value.trim() || undefined,
    scopes: scopes.length > 0 ? scopes : ['openid', 'profile', 'email'],
    token_format: oidcTokenFormat.value,
    enabled: oidcProviderEnabled.value,
  }

  const payload = buildOidcProviderSavePayload(
    summary.value.oidc,
    entry,
    editingOidcIndex.value,
  )

  const saved = await saveOidcState(payload.enabled, payload.providers)
  if (saved) {
    oidcClientSecret.value = ''
    oidcModalOpen.value = false
  }
}

async function handleDeleteOidcProvider(idx: number): Promise<void> {
  const nextList = summary.value.oidc.providers.filter((_, i) => i !== idx)
  await saveOidcState(summary.value.oidc.enabled, nextList)
}

function applyConnectorGroup(group: AdminConnectorGroupItem): void {
  const index = summary.value.connectors.findIndex((item) => item.kind === group.kind)
  if (index === -1) summary.value.connectors.push(group)
  else summary.value.connectors[index] = group
}

// --- Connector Actions ---
function openConnectorModal(group: AdminConnectorGroupItem, binding?: AdminConnectorBindingItem): void {
  if (savingConnector.value) return
  setStatus(null, null)
  connectorModalSession.value += 1
  connectorModalKind.value = group.kind
  connectorModalLabel.value = group.label || group.kind
  editingBindingId.value = binding?.id ?? null
  connConversationId.value = initialConnectorConversationId(binding)
  connExternalChannelId.value = binding?.external_channel_id ?? ''
  connSyncMode.value = binding?.sync_mode || 'bidirectional'
  connEnabled.value = binding ? binding.enabled : true
  connHasCredentials.value = Boolean(binding?.has_credentials)
  connCredAppId.value = ''
  connCredAppSecret.value = ''
  connCredBotToken.value = ''
  connCredWebhookUrl.value = ''
  connCredSigningSecret.value = ''
}

async function handleSubmitConnectorModal(): Promise<void> {
  if (savingConnector.value || !connectorModalKind.value) return
  const selected = conversations.value.find((item) => item.id === connConversationId.value.trim())
  if (!connExternalChannelId.value.trim() || !isActiveGrantTarget(selected)) {
    setStatus(null, '请明确选择一个未归档的群聊或公告，并填写外部渠道/群 ID。不能默认第一项，也不能绑定私聊或已归档会话。')
    return
  }

  const credentials: Record<string, string> = {}
  if (connCredAppId.value.trim()) credentials.app_id = connCredAppId.value.trim()
  if (connCredAppSecret.value.trim()) credentials.app_secret = connCredAppSecret.value.trim()
  if (connCredBotToken.value.trim()) credentials.bot_token = connCredBotToken.value.trim()
  if (connCredWebhookUrl.value.trim()) credentials.webhook_url = connCredWebhookUrl.value.trim()
  if (connCredSigningSecret.value.trim()) credentials.signing_secret = connCredSigningSecret.value.trim()

  const kind = connectorModalKind.value
  const submittedBindingId = editingBindingId.value
  const modalSession = connectorModalSession.value
  const bindingKey = submittedBindingId ?? `create:${kind}`
  const token = connectorWriteGate.begin(bindingKey)
  const scope = currentScope()
  dataGate.invalidate()
  savingConnector.value = true
  setStatus(null, null)
  try {
    const response = await store.api.putIntegrationsConnector(kind, {
      id: submittedBindingId ?? undefined,
      conversation_id: connConversationId.value.trim(),
      external_channel_id: connExternalChannelId.value.trim(),
      sync_mode: connSyncMode.value,
      enabled: connEnabled.value,
      credentials: Object.keys(credentials).length > 0 ? credentials : undefined,
    })
    if (!stillCurrent(scope, connectorWriteGate.isLatest(bindingKey, token))) return
    applyConnectorGroup(response)
    if (connectorModalSession.value === modalSession) {
      connCredAppId.value = ''
      connCredAppSecret.value = ''
      connCredBotToken.value = ''
      connCredWebhookUrl.value = ''
      connCredSigningSecret.value = ''
      connectorModalKind.value = null
    }
    setStatus(`已保存 ${response.label || kind} 渠道绑定配置。`, null)
  } catch (err) {
    if (!stillCurrent(scope, connectorWriteGate.isLatest(bindingKey, token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, connectorWriteGate.isLatest(bindingKey, token))) {
      savingConnector.value = false
    }
  }
}

async function handleDeleteConnectorBinding(
  group: AdminConnectorGroupItem,
  binding: AdminConnectorBindingItem,
): Promise<void> {
  if (savingConnector.value) return
  const token = connectorWriteGate.begin(binding.id)
  const scope = currentScope()
  dataGate.invalidate()
  savingConnector.value = true
  setStatus(null, null)
  try {
    const response = await store.api.putIntegrationsConnector(group.kind, {
      id: binding.id,
      conversation_id: binding.conversation_id,
      external_channel_id: binding.external_channel_id,
      sync_mode: binding.sync_mode,
      enabled: false,
      delete: true,
    })
    if (!stillCurrent(scope, connectorWriteGate.isLatest(binding.id, token))) return
    applyConnectorGroup(response)
    setStatus(`已移除 ${group.label || group.kind} 绑定记录。`, null)
  } catch (err) {
    if (!stillCurrent(scope, connectorWriteGate.isLatest(binding.id, token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, connectorWriteGate.isLatest(binding.id, token))) {
      savingConnector.value = false
    }
  }
}

async function handleDisableConnectorBinding(
  group: AdminConnectorGroupItem,
  binding: AdminConnectorBindingItem,
): Promise<void> {
  if (savingConnector.value || !binding.enabled) return
  const token = connectorWriteGate.begin(binding.id)
  const scope = currentScope()
  dataGate.invalidate()
  savingConnector.value = true
  setStatus(null, null)
  try {
    const response = await store.api.putIntegrationsConnector(
      group.kind,
      buildConnectorDisablePayload(binding),
    )
    if (!stillCurrent(scope, connectorWriteGate.isLatest(binding.id, token))) return
    applyConnectorGroup(response)
    setStatus(`已按原绑定停用 ${group.label || group.kind}，未改动其他字段。`, null)
  } catch (err) {
    if (!stillCurrent(scope, connectorWriteGate.isLatest(binding.id, token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, connectorWriteGate.isLatest(binding.id, token))) {
      savingConnector.value = false
    }
  }
}

// --- SCM Actions ---
function openCreateScmModal(): void {
  if (savingScm.value) return
  editingScmId.value = null
  scmProvider.value = 'github'
  scmBaseUrl.value = ''
  scmRepoFullName.value = ''
  scmAccessToken.value = ''
  scmHasAccessToken.value = false
  scmAccessTokenMasked.value = ''
  scmWebhookSecret.value = ''
  scmHasWebhookSecret.value = false
  scmWebhookSecretMasked.value = ''
  scmSyncIssues.value = true
  scmSyncPrs.value = true
  scmModalOpen.value = true
}

function openEditScmModal(conn: AdminScmConnectionItem): void {
  if (savingScm.value) return
  editingScmId.value = conn.id
  scmProvider.value = conn.provider || 'github'
  scmBaseUrl.value = conn.base_url ?? ''
  scmRepoFullName.value = conn.repo_full_name
  scmAccessToken.value = ''
  scmHasAccessToken.value = Boolean(conn.has_access_token)
  scmAccessTokenMasked.value = conn.access_token_masked ?? ''
  scmWebhookSecret.value = ''
  scmHasWebhookSecret.value = Boolean(conn.has_webhook_secret)
  scmWebhookSecretMasked.value = conn.webhook_secret_masked ?? ''
  scmSyncIssues.value = conn.sync_issues
  scmSyncPrs.value = conn.sync_prs
  scmModalOpen.value = true
}

async function handleSubmitScmModal(): Promise<void> {
  if (savingScm.value) return
  if (!scmRepoFullName.value.trim()) {
    setStatus(null, '请填写代码仓库全名（例如 org/repo）。')
    return
  }
  const token = scmWriteGate.begin()
  const scope = currentScope()
  const repoName = scmRepoFullName.value.trim()
  dataGate.invalidate()
  savingScm.value = true
  setStatus(null, null)
  try {
    const updatedScm = await store.api.putIntegrationsScm({
      id: editingScmId.value ?? undefined,
      provider: scmProvider.value,
      base_url: scmBaseUrl.value.trim() || undefined,
      repo_full_name: repoName,
      access_token: scmAccessToken.value.trim() || undefined,
      webhook_secret: scmWebhookSecret.value.trim() || undefined,
      sync_issues: scmSyncIssues.value,
      sync_prs: scmSyncPrs.value,
    })
    if (!stillCurrent(scope, scmWriteGate.isLatest(token))) return
    summary.value = {
      ...summary.value,
      scm: updatedScm,
    }
    scmAccessToken.value = ''
    scmWebhookSecret.value = ''
    scmModalOpen.value = false
    setStatus(`已保存代码仓集成「${repoName}」。`, null)
  } catch (err) {
    if (!stillCurrent(scope, scmWriteGate.isLatest(token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, scmWriteGate.isLatest(token))) {
      savingScm.value = false
    }
  }
}

async function handleDeleteScm(conn: AdminScmConnectionItem): Promise<void> {
  if (savingScm.value) return
  const token = scmWriteGate.begin()
  const scope = currentScope()
  dataGate.invalidate()
  savingScm.value = true
  setStatus(null, null)
  try {
    const updatedScm = await store.api.putIntegrationsScm({
      id: conn.id,
      provider: conn.provider,
      repo_full_name: conn.repo_full_name,
      sync_issues: conn.sync_issues,
      sync_prs: conn.sync_prs,
      delete: true,
    })
    if (!stillCurrent(scope, scmWriteGate.isLatest(token))) return
    summary.value = {
      ...summary.value,
      scm: updatedScm,
    }
    setStatus(`已删除代码仓连接「${conn.repo_full_name}」。`, null)
  } catch (err) {
    if (!stillCurrent(scope, scmWriteGate.isLatest(token))) return
    setStatus(null, formatApiError(err))
  } finally {
    if (stillCurrent(scope, scmWriteGate.isLatest(token))) {
      savingScm.value = false
    }
  }
}

function resetPanelData(): void {
  dataGate.invalidate()
  connectorWriteGate.invalidateAll()
  oidcWriteGate.begin()
  scmWriteGate.begin()
  loading.value = false
  savingOidc.value = false
  savingConnector.value = false
  savingScm.value = false
  feedbackError.value = null
  feedbackOk.value = null
  summary.value = {
    oidc: { enabled: false, providers: [] },
    connectors: [],
    scm: { enabled: false, connections: [] },
  }
  conversations.value = []
  oidcModalOpen.value = false
  editingOidcIndex.value = null
  oidcName.value = ''
  oidcDisplayName.value = ''
  oidcIssuer.value = ''
  oidcClientId.value = ''
  oidcClientSecret.value = ''
  oidcHasSecret.value = false
  oidcSecretMasked.value = ''
  oidcDiscoveryUrl.value = ''
  oidcAuthorizeUrl.value = ''
  oidcTokenUrl.value = ''
  oidcJwksUrl.value = ''
  oidcRedirectUri.value = ''
  oidcScopes.value = 'openid, profile, email'
  oidcTokenFormat.value = 'jwt'
  oidcProviderEnabled.value = true
  connectorModalSession.value += 1
  connectorModalKind.value = null
  connectorModalLabel.value = ''
  editingBindingId.value = null
  connConversationId.value = ''
  connExternalChannelId.value = ''
  connSyncMode.value = 'bidirectional'
  connEnabled.value = true
  connHasCredentials.value = false
  connCredAppId.value = ''
  connCredAppSecret.value = ''
  connCredBotToken.value = ''
  connCredWebhookUrl.value = ''
  connCredSigningSecret.value = ''
  scmModalOpen.value = false
  editingScmId.value = null
  scmProvider.value = 'github'
  scmBaseUrl.value = ''
  scmRepoFullName.value = ''
  scmAccessToken.value = ''
  scmHasAccessToken.value = false
  scmAccessTokenMasked.value = ''
  scmWebhookSecret.value = ''
  scmHasWebhookSecret.value = false
  scmWebhookSecretMasked.value = ''
  scmSyncIssues.value = true
  scmSyncPrs.value = true
}

watch(
  () => adminSessionScopeKey(store.session),
  (next, prev) => {
    if (next === prev) return
    resetPanelData()
    if (next) void loadAll()
  },
  { flush: 'sync' },
)

function handleKeydown(e: KeyboardEvent): void {
  if (e.key !== 'Escape') return
  if (oidcModalOpen.value && !savingOidc.value) oidcModalOpen.value = false
  if (connectorModalKind.value && !savingConnector.value) connectorModalKind.value = null
  if (scmModalOpen.value && !savingScm.value) scmModalOpen.value = false
}

onMounted(() => {
  void loadAll()
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <div class="console-container console-container--wide" data-testid="module-integrations">
    <Transition name="console-banner">
      <div v-if="feedbackError">
        <UiAlert variant="destructive" data-testid="integrations-error-banner">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <AlertTriangle :size="15" class="shrink-0" />
              <span>{{ feedbackError }}</span>
            </div>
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
        <UiAlert data-testid="integrations-ok-banner">
          <div class="flex items-center gap-2">
            <CheckCircle2 :size="15" class="shrink-0" />
            <span>{{ feedbackOk }}</span>
          </div>
        </UiAlert>
      </div>
    </Transition>

    <!-- Summary KPI Tiles -->
    <div class="field-grid-3">
      <div class="metric-tile">
        <span class="metric-label">OIDC / SSO 提供方</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value">{{ summary.oidc.providers.length }}</span>
          <span
            class="status-pill"
            :class="summary.oidc.enabled ? 'status-pill--ok' : 'status-pill--neutral'"
          >
            <span>{{ summary.oidc.enabled ? '已启用' : '未启用' }}</span>
          </span>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">外部 IM 连接器绑定</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value">{{ totalConnectorBindings }}</span>
          <UiBadge variant="secondary">{{ configuredConnectorCount }} 个平台已配</UiBadge>
        </div>
      </div>

      <div class="metric-tile">
        <span class="metric-label">代码仓 SCM 连接</span>
        <div class="flex items-center justify-between mt-1">
          <span class="metric-value">{{ summary.scm.connections.length }}</span>
          <UiBadge variant="outline">GitHub / GitLab / Gitee</UiBadge>
        </div>
      </div>
    </div>

    <!-- Section Tabs -->
    <div class="flex flex-wrap items-center justify-between gap-3">
      <UiTabs v-model="activeTab">
        <template #default="{ activeTab: cur, setTab }">
          <button
            type="button"
            role="tab"
            class="console-tab-btn"
            :aria-selected="cur === 'oidc'"
            :data-state="cur === 'oidc' ? 'active' : 'inactive'"
            data-testid="integrations-tab-oidc"
            @click="setTab('oidc')"
          >
            <KeyRound :size="13" />
            <span>OIDC / SSO ({{ summary.oidc.providers.length }})</span>
          </button>
          <button
            type="button"
            role="tab"
            class="console-tab-btn"
            :aria-selected="cur === 'connectors'"
            :data-state="cur === 'connectors' ? 'active' : 'inactive'"
            data-testid="integrations-tab-connectors"
            @click="setTab('connectors')"
          >
            <MessageSquare :size="13" />
            <span>外部 IM 连接器 ({{ totalConnectorBindings }})</span>
          </button>
          <button
            type="button"
            role="tab"
            class="console-tab-btn"
            :aria-selected="cur === 'scm'"
            :data-state="cur === 'scm' ? 'active' : 'inactive'"
            data-testid="integrations-tab-scm"
            @click="setTab('scm')"
          >
            <GitBranch :size="13" />
            <span>代码仓 SCM ({{ summary.scm.connections.length }})</span>
          </button>
        </template>
      </UiTabs>

      <UiButton variant="outline" size="sm" :disabled="loading" @click="loadAll">
        <RefreshCw :size="13" />
        <span>刷新总览</span>
      </UiButton>
    </div>

    <Transition name="console-panel" mode="out-in">
      <!-- TAB 1: OIDC / SSO -->
      <section
        v-if="activeTab === 'oidc'"
        key="oidc"
        class="settings-group-card"
        data-testid="integrations-oidc-card"
      >
        <div class="settings-group-header">
          <div>
            <h2 class="settings-group-title">
              <KeyRound :size="15" />
              <span>企业单点登录 (OIDC / OAuth2 SSO)</span>
            </h2>
            <p class="settings-group-desc">
              接入 Okta、Keycloak、Authing、Entra ID 或自建 OIDC 身份提供方，保存后即时热加载，所有密钥严格脱敏。
            </p>
          </div>
          <div class="flex items-center gap-3 shrink-0">
            <div class="flex items-center gap-2">
              <span class="text-xs text-[var(--text-secondary)] whitespace-nowrap">启用 OIDC</span>
              <UiSwitch
                :model-value="summary.oidc.enabled"
                :disabled="savingOidc"
                aria-label="启用 OIDC 单点登录"
                data-testid="oidc-master-switch"
                @update:model-value="handleToggleOidcMaster"
              />
            </div>
            <UiButton size="sm" data-testid="oidc-add-btn" @click="openCreateOidcModal">
              <Plus :size="13" />
              <span>添加提供方</span>
            </UiButton>
          </div>
        </div>

        <div class="settings-group-body">
          <div
            v-if="summary.oidc.providers.length === 0"
            class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
            data-testid="oidc-empty"
          >
            <KeyRound :size="20" class="text-[var(--text-muted)]" />
            <div class="text-[13px] font-semibold text-[var(--text-primary)]">
              尚未配置 OIDC 身份提供方
            </div>
            <p class="text-xs text-[var(--text-secondary)]">
              点击上方「添加提供方」配置企业 IdP，登录页将自动展示对应 SSO 按钮。
            </p>
          </div>

          <div v-else class="console-table-wrap">
            <table class="console-table" data-testid="oidc-providers-table">
              <thead>
                <tr>
                  <th>提供方</th>
                  <th>Issuer / Client ID</th>
                  <th>凭据状态</th>
                  <th>状态</th>
                  <th class="text-right">操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(p, idx) in summary.oidc.providers" :key="p.name">
                  <td>
                    <div class="font-semibold text-[var(--text-primary)]">
                      {{ p.display_name || p.name }}
                    </div>
                    <div class="text-[11px] text-[var(--text-muted)] mono-code">{{ p.name }}</div>
                  </td>
                  <td>
                    <div class="text-xs text-[var(--text-secondary)] truncate max-w-xs">
                      {{ p.issuer }}
                    </div>
                    <div class="text-[11px] text-[var(--text-muted)] mono-code">
                      Client: {{ p.client_id }}
                    </div>
                  </td>
                  <td>
                    <UiBadge :variant="p.has_client_secret ? 'secondary' : 'outline'">
                      {{
                        p.has_client_secret
                          ? `密钥已加密${p.client_secret_masked ? ` (${p.client_secret_masked})` : ''}`
                          : '公开客户端 / PKCE'
                      }}
                    </UiBadge>
                  </td>
                  <td>
                    <span
                      class="status-pill"
                      :class="p.enabled ? 'status-pill--ok' : 'status-pill--neutral'"
                    >
                      <span>{{ p.enabled ? '启用' : '停用' }}</span>
                    </span>
                  </td>
                  <td>
                    <div class="flex items-center justify-end gap-1.5">
                      <UiButton
                        variant="outline"
                        size="xs"
                        @click="openEditOidcModal(idx, p)"
                      >
                        <Pencil :size="12" />
                        <span>编辑</span>
                      </UiButton>
                      <UiButton
                        variant="destructive"
                        size="xs"
                        :disabled="savingOidc"
                        @click="handleDeleteOidcProvider(idx)"
                      >
                        <Trash2 :size="12" />
                        <span>删除</span>
                      </UiButton>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>

      <!-- TAB 2: External IM Connectors -->
      <section
        v-else-if="activeTab === 'connectors'"
        key="connectors"
        class="settings-group-card"
        data-testid="integrations-connectors-card"
      >
        <div class="settings-group-header">
          <div>
            <h2 class="settings-group-title">
              <MessageSquare :size="15" />
              <span>外部 IM 连接器 (飞书 / 企微 / Slack / Telegram / QQ)</span>
            </h2>
            <p class="settings-group-desc">
              将外部 IM 群组与当前 Denv 频道建立双向消息桥接，内置防回环保护与凭据脱敏存储。
            </p>
          </div>
          <UiBadge variant="secondary">{{ summary.connectors.length }} 个连接器驱动</UiBadge>
        </div>

        <div class="settings-group-body">
          <div v-if="summary.connectors.length === 0" class="text-xs text-[var(--text-muted)] py-6 text-center">
            暂无可用连接器驱动记录。
          </div>

          <div v-else class="flex flex-col gap-3">
            <div
              v-for="group in summary.connectors"
              :key="group.kind"
              class="rounded-[var(--radius-card,10px)] border border-[var(--border-card)] bg-[var(--bg-primary)] overflow-hidden"
              :data-testid="`connector-group-${group.kind}`"
            >
              <div class="p-4 flex flex-wrap items-center justify-between gap-3">
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="text-[14px] font-semibold text-[var(--text-primary)]">
                      {{ group.label || group.kind }}
                    </span>
                    <UiBadge variant="outline">{{ group.kind }}</UiBadge>
                    <span
                      class="status-pill"
                      :class="group.configured ? 'status-pill--ok' : 'status-pill--neutral'"
                    >
                      <span>{{ group.configured ? `已配置 (${group.bindings_count})` : '未配置' }}</span>
                    </span>
                  </div>
                  <p class="text-xs text-[var(--text-secondary)] mt-1 m-0">
                    {{ connectorPlatformHint(group.kind) }}
                  </p>
                </div>

                <UiButton
                  variant="outline"
                  size="sm"
                  :disabled="savingConnector"
                  :data-testid="`connector-add-${group.kind}`"
                  @click="openConnectorModal(group)"
                >
                  <Plus :size="13" />
                  <span>添加频道绑定</span>
                </UiButton>
              </div>

              <div v-if="group.bindings && group.bindings.length > 0" class="console-expand-panel">
                <div class="console-table-wrap">
                  <table class="console-table">
                    <thead>
                      <tr>
                        <th>Denv 频道</th>
                        <th>外部渠道 ID</th>
                        <th>同步模式</th>
                        <th>凭据</th>
                        <th>状态</th>
                        <th class="text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      <tr v-for="b in group.bindings" :key="b.id">
                        <td class="font-medium text-[var(--text-primary)]">
                          <div>{{ conversationTitleOf(b.conversation_id) }}</div>
                          <div
                            v-if="isInvalidConnectorTarget(conversations, b.conversation_id)"
                            class="text-[11px] text-[var(--text-secondary)]"
                          >
                            目标已失效。可按原绑定停用或删除，不会改其他字段。
                          </div>
                        </td>
                        <td class="mono-code text-xs text-[var(--text-secondary)]">
                          <div>{{ b.external_channel_id }}</div>
                          <div v-if="b.webhook_url" class="flex items-center gap-1 mt-1 text-[11px]">
                            <code class="truncate max-w-[200px]" :title="fullWebhookUrl(b.webhook_url)">{{ b.webhook_url }}</code>
                            <button
                              type="button"
                              class="underline hover:text-[var(--text-primary)]"
                              @click="copyWebhookUrl(b.webhook_url)"
                            >复制回调</button>
                          </div>
                        </td>
                        <td>
                          <UiBadge variant="secondary">{{ b.sync_mode || 'bidirectional' }}</UiBadge>
                        </td>
                        <td>
                          <UiBadge :variant="b.has_credentials ? 'outline' : 'secondary'">
                            {{ b.has_credentials ? '密钥已加密保存' : '未填密钥' }}
                          </UiBadge>
                        </td>
                        <td>
                          <span
                            class="status-pill"
                            :class="b.enabled ? 'status-pill--ok' : 'status-pill--neutral'"
                          >
                            <span>{{ b.enabled ? '运行中' : '已暂停' }}</span>
                          </span>
                        </td>
                        <td>
                          <div class="flex items-center justify-end gap-1.5">
                            <UiButton
                              v-if="isInvalidConnectorTarget(conversations, b.conversation_id) && b.enabled"
                              variant="outline"
                              size="xs"
                              :disabled="savingConnector"
                              :data-testid="`connector-disable-${b.id}`"
                              @click="handleDisableConnectorBinding(group, b)"
                            >
                              <span>停用</span>
                            </UiButton>
                            <UiButton
                              v-if="!isInvalidConnectorTarget(conversations, b.conversation_id)"
                              variant="outline"
                              size="xs"
                              :disabled="savingConnector"
                              @click="openConnectorModal(group, b)"
                            >
                              <Pencil :size="12" />
                              <span>编辑</span>
                            </UiButton>
                            <UiButton
                              variant="destructive"
                              size="xs"
                              :disabled="savingConnector"
                              @click="handleDeleteConnectorBinding(group, b)"
                            >
                              <Trash2 :size="12" />
                              <span>移除</span>
                            </UiButton>
                          </div>
                        </td>
                      </tr>
                    </tbody>
                  </table>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- TAB 3: SCM Integrations -->
      <section
        v-else
        key="scm"
        class="settings-group-card"
        data-testid="integrations-scm-card"
      >
        <div class="settings-group-header">
          <div>
            <h2 class="settings-group-title">
              <GitBranch :size="15" />
              <span>代码仓集成 (GitHub / GitLab / Gitee SCM)</span>
            </h2>
            <p class="settings-group-desc">
              绑定企业代码仓以同步 Issue、Pull Request 与 Webhook 动态至 Denv 工作项中心。
            </p>
          </div>
          <UiButton size="sm" data-testid="scm-add-btn" :disabled="savingScm" @click="openCreateScmModal">
            <Plus :size="13" />
            <span>添加代码仓</span>
          </UiButton>
        </div>

        <div class="settings-group-body">
          <div
            v-if="summary.scm.connections.length === 0"
            class="rounded-[var(--radius-control-md)] border border-dashed border-[var(--border-dashed)] p-8 text-center flex flex-col items-center gap-2"
            data-testid="scm-empty"
          >
            <GitBranch :size="20" class="text-[var(--text-muted)]" />
            <div class="text-[13px] font-semibold text-[var(--text-primary)]">
              尚未绑定任何代码仓
            </div>
            <p class="text-xs text-[var(--text-secondary)]">
              点击上方「添加代码仓」接入 GitHub、自托管 GitLab 或 Gitee。
            </p>
          </div>

          <div v-else class="console-table-wrap">
            <table class="console-table" data-testid="scm-connections-table">
              <thead>
                <tr>
                  <th>平台 / 仓库</th>
                  <th>同步范围</th>
                  <th>凭据脱敏状态</th>
                  <th class="text-right">操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="conn in summary.scm.connections" :key="conn.id">
                  <td>
                    <div class="flex items-center gap-2">
                      <UiBadge variant="secondary">{{ conn.provider }}</UiBadge>
                      <span class="font-semibold text-[var(--text-primary)]">
                        {{ conn.repo_full_name }}
                      </span>
                    </div>
                    <div v-if="conn.base_url" class="text-[11px] text-[var(--text-muted)] mono-code mt-0.5">
                      {{ conn.base_url }}
                    </div>
                  </td>
                  <td>
                    <div class="flex items-center gap-1.5">
                      <UiBadge :variant="conn.sync_issues ? 'default' : 'outline'">
                        Issues: {{ conn.sync_issues ? '开' : '关' }}
                      </UiBadge>
                      <UiBadge :variant="conn.sync_prs ? 'default' : 'outline'">
                        PRs: {{ conn.sync_prs ? '开' : '关' }}
                      </UiBadge>
                    </div>
                  </td>
                  <td>
                    <div class="flex flex-wrap items-center gap-1.5">
                      <UiBadge variant="outline">
                        Token: {{ conn.has_access_token ? (conn.access_token_masked || '已加密') : '未配置' }}
                      </UiBadge>
                      <UiBadge variant="outline">
                        Webhook: {{ conn.has_webhook_secret ? (conn.webhook_secret_masked || '已加密') : '未配置' }}
                      </UiBadge>
                    </div>
                    <div v-if="conn.webhook_url" class="flex items-center gap-1 mt-1 text-[11px] mono-code text-[var(--text-secondary)]">
                      <code class="truncate max-w-[240px]" :title="fullWebhookUrl(conn.webhook_url)">{{ conn.webhook_url }}</code>
                      <button
                        type="button"
                        class="underline hover:text-[var(--text-primary)]"
                        @click="copyWebhookUrl(conn.webhook_url)"
                      >复制回调</button>
                    </div>
                  </td>
                  <td>
                    <div class="flex items-center justify-end gap-1.5">
                      <UiButton variant="outline" size="xs" :disabled="savingScm" @click="openEditScmModal(conn)">
                        <Pencil :size="12" />
                        <span>编辑</span>
                      </UiButton>
                      <UiButton
                        variant="destructive"
                        size="xs"
                        :disabled="savingScm"
                        @click="handleDeleteScm(conn)"
                      >
                        <Trash2 :size="12" />
                        <span>删除</span>
                      </UiButton>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>
    </Transition>

    <!-- Modal 1: Add/Edit OIDC Provider -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="oidcModalOpen"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="配置 OIDC 提供方"
          data-testid="oidc-modal"
          @click.self="!savingOidc && (oidcModalOpen = false)"
        >
          <div class="console-modal-surface console-modal-surface--wide">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <KeyRound :size="15" />
                  <span>{{ editingOidcIndex !== null ? '编辑 OIDC 提供方' : '添加 OIDC 提供方' }}</span>
                </h3>
                <p class="settings-group-desc">留空 Client Secret 将保留服务端已加密存储的密钥。</p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="savingOidc"
                @click="oidcModalOpen = false"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <form @submit.prevent="handleSubmitOidcModal">
              <UiAlert v-if="feedbackError" variant="destructive" role="alert">{{ feedbackError }}</UiAlert>
              <div class="settings-group-body">
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">提供方标识 (name) *</span>
                    <UiInput v-model="oidcName" placeholder="okta / keycloak / corporate" :disabled="savingOidc" />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">按钮展示名称</span>
                    <UiInput v-model="oidcDisplayName" placeholder="企业 SSO 登录" :disabled="savingOidc" />
                  </div>
                </div>
                <div class="field-stack">
                  <span class="field-label">Issuer URL *</span>
                  <UiInput v-model="oidcIssuer" placeholder="https://idp.company.com/realms/main" :disabled="savingOidc" />
                </div>
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">Client ID *</span>
                    <UiInput v-model="oidcClientId" placeholder="denv-selfhost" :disabled="savingOidc" />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">
                      <span>Client Secret</span>
                      <UiBadge v-if="oidcHasSecret" variant="outline">
                        {{ oidcSecretMasked || '已保存' }}
                      </UiBadge>
                    </span>
                    <UiInput
                      v-model="oidcClientSecret"
                      type="password"
                      :placeholder="oidcHasSecret ? '留空沿用已保存密钥' : '可选（PKCE 可留空）'"
                      :disabled="savingOidc"
                    />
                  </div>
                </div>
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">Scopes（逗号分隔）</span>
                    <UiInput v-model="oidcScopes" placeholder="openid, profile, email" :disabled="savingOidc" />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">Token 格式</span>
                    <UiSelectField
                      v-model="oidcTokenFormat"
                      :options="oidcTokenFormatOptions"
                      aria-label="OIDC Token 格式"
                      :disabled="savingOidc"
                    />
                  </div>
                </div>
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">Discovery URL（可选）</span>
                    <UiInput v-model="oidcDiscoveryUrl" placeholder="自动推导 /.well-known/openid-configuration" :disabled="savingOidc" />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">Redirect URI（可选）</span>
                    <UiInput v-model="oidcRedirectUri" placeholder="https://denv.company.com/auth/oidc/callback" :disabled="savingOidc" />
                  </div>
                </div>
                <div class="settings-row">
                  <div>
                    <div class="field-label">启用此提供方</div>
                    <div class="field-hint">关闭后将在登录页隐藏该 SSO 入口</div>
                  </div>
                  <UiSwitch v-model="oidcProviderEnabled" :disabled="savingOidc" aria-label="启用该 OIDC 提供方" />
                </div>
              </div>
              <div class="settings-group-footer">
                <UiButton variant="outline" size="sm" :disabled="savingOidc" @click="oidcModalOpen = false">
                  <span>取消</span>
                </UiButton>
                <UiButton type="submit" size="sm" :disabled="savingOidc" data-testid="oidc-modal-save-btn">
                  <Save :size="13" />
                  <span>{{ savingOidc ? '保存中...' : '保存提供方' }}</span>
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Modal 2: Add/Edit External IM Connector Binding -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="connectorModalKind"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="配置外部 IM 连接器"
          data-testid="connector-modal"
          @click.self="!savingConnector && (connectorModalKind = null)"
        >
          <div class="console-modal-surface console-modal-surface--wide">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <MessageSquare :size="15" />
                  <span>配置 {{ connectorModalLabel }} 频道绑定</span>
                </h3>
                <p class="settings-group-desc">凭据字段留空将自动保留服务端已保存密文。新建绑定必须明确选择未归档的群聊或公告。</p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="savingConnector"
                @click="connectorModalKind = null"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <form @submit.prevent="handleSubmitConnectorModal">
              <UiAlert v-if="feedbackError" variant="destructive" role="alert">{{ feedbackError }}</UiAlert>
              <div class="settings-group-body">
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">目标 Denv 会话 *</span>
                    <UiSelectField
                      v-model="connConversationId"
                      :options="conversationOptions"
                      aria-label="目标 Denv 会话"
                      :disabled="savingConnector"
                    />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">外部群 / 频道 ID *</span>
                    <UiInput
                      v-model="connExternalChannelId"
                      placeholder="例如：oc_xxx / C012345 / -100123456"
                      :disabled="savingConnector"
                    />
                  </div>
                </div>

                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">同步方向</span>
                    <UiSelectField
                      v-model="connSyncMode"
                      :options="syncModeOptions"
                      aria-label="同步方向"
                      :disabled="savingConnector"
                    />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">
                      <span>App ID / Bot ID</span>
                      <UiBadge v-if="connHasCredentials" variant="outline">已保存凭据</UiBadge>
                    </span>
                    <UiInput v-model="connCredAppId" placeholder="可选：cli_xxx / AppID" :disabled="savingConnector" />
                  </div>
                </div>

                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">App Secret / Client Secret</span>
                    <UiInput
                      v-model="connCredAppSecret"
                      type="password"
                      :placeholder="connHasCredentials ? '留空沿用已保存密钥' : '可选'"
                      :disabled="savingConnector"
                    />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">Bot Token</span>
                    <UiInput
                      v-model="connCredBotToken"
                      type="password"
                      :placeholder="connHasCredentials ? '留空沿用已保存 Token' : '可选：xoxb-... / 123:ABC'"
                      :disabled="savingConnector"
                    />
                  </div>
                </div>

                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">Webhook URL</span>
                    <UiInput v-model="connCredWebhookUrl" placeholder="可选：机器人 Webhook 地址" :disabled="savingConnector" />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">Signing Secret / Encrypt Key</span>
                    <UiInput
                      v-model="connCredSigningSecret"
                      type="password"
                      :placeholder="connHasCredentials ? '留空沿用已保存签名密钥' : '可选'"
                      :disabled="savingConnector"
                    />
                  </div>
                </div>

                <div class="settings-row">
                  <div>
                    <div class="field-label">启用此桥接绑定</div>
                    <div class="field-hint">暂停后停止转发新消息，保留历史绑定配置</div>
                  </div>
                  <UiSwitch v-model="connEnabled" :disabled="savingConnector" aria-label="启用连接器绑定" />
                </div>
              </div>
              <div class="settings-group-footer">
                <UiButton
                  variant="outline"
                  size="sm"
                  :disabled="savingConnector"
                  @click="connectorModalKind = null"
                >
                  <span>取消</span>
                </UiButton>
                <UiButton type="submit" size="sm" :disabled="savingConnector">
                  <Check :size="13" />
                  <span>{{ savingConnector ? '保存中...' : '保存绑定' }}</span>
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>

    <!-- Modal 3: Add/Edit SCM Connection -->
    <Teleport to="body">
      <Transition name="console-modal">
        <div
          v-if="scmModalOpen"
          class="console-modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="配置代码仓 SCM 连接"
          data-testid="scm-modal"
          @click.self="!savingScm && (scmModalOpen = false)"
        >
          <div class="console-modal-surface console-modal-surface--wide">
            <div class="settings-group-header">
              <div>
                <h3 class="settings-group-title">
                  <GitBranch :size="15" />
                  <span>{{ editingScmId ? '编辑代码仓连接' : '添加代码仓连接' }}</span>
                </h3>
                <p class="settings-group-desc">Token 与 Webhook Secret 留空将沿用服务端已加密密文。</p>
              </div>
              <UiButton
                variant="ghost"
                size="icon"
                aria-label="关闭"
                :disabled="savingScm"
                @click="scmModalOpen = false"
              >
                <X :size="15" />
              </UiButton>
            </div>
            <form @submit.prevent="handleSubmitScmModal">
              <UiAlert v-if="feedbackError" variant="destructive" role="alert">{{ feedbackError }}</UiAlert>
              <div class="settings-group-body">
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">代码托管平台 *</span>
                    <UiSelectField
                      v-model="scmProvider"
                      :options="scmProviderOptions"
                      aria-label="代码托管平台"
                      :disabled="savingScm"
                    />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">仓库全名 (owner/repo) *</span>
                    <UiInput
                      v-model="scmRepoFullName"
                      placeholder="tinadec/denv-core"
                      :disabled="savingScm"
                      data-testid="scm-repo-input"
                    />
                  </div>
                </div>
                <div class="field-stack">
                  <span class="field-label">自托管 Base URL（可选，GitHub 留空）</span>
                  <UiInput v-model="scmBaseUrl" placeholder="https://gitlab.company.com" :disabled="savingScm" />
                </div>
                <div class="field-grid-2">
                  <div class="field-stack">
                    <span class="field-label">
                      <span>Access Token</span>
                      <UiBadge v-if="scmHasAccessToken" variant="outline">
                        {{ scmAccessTokenMasked || '已保存' }}
                      </UiBadge>
                    </span>
                    <UiInput
                      v-model="scmAccessToken"
                      type="password"
                      :placeholder="scmHasAccessToken ? '留空沿用已保存 Token' : 'ghp_... / glpat-...'"
                      :disabled="savingScm"
                    />
                  </div>
                  <div class="field-stack">
                    <span class="field-label">
                      <span>Webhook Secret</span>
                      <UiBadge v-if="scmHasWebhookSecret" variant="outline">
                        {{ scmWebhookSecretMasked || '已保存' }}
                      </UiBadge>
                    </span>
                    <UiInput
                      v-model="scmWebhookSecret"
                      type="password"
                      :placeholder="scmHasWebhookSecret ? '留空沿用已保存 Secret' : 'HMAC 验签密钥'"
                      :disabled="savingScm"
                    />
                  </div>
                </div>
                <div class="settings-row">
                  <div>
                    <div class="field-label">同步 Issues 到工作项</div>
                    <div class="field-hint">自动创建与更新关联工作项状态</div>
                  </div>
                  <UiSwitch v-model="scmSyncIssues" :disabled="savingScm" aria-label="同步 Issues" />
                </div>
                <div class="settings-row">
                  <div>
                    <div class="field-label">同步 Pull Requests / Merge Requests</div>
                    <div class="field-hint">在关联会话与工作项中推送 PR 状态变更</div>
                  </div>
                  <UiSwitch v-model="scmSyncPrs" :disabled="savingScm" aria-label="同步 Pull Requests" />
                </div>
              </div>
              <div class="settings-group-footer">
                <UiButton variant="outline" size="sm" :disabled="savingScm" @click="scmModalOpen = false">
                  <span>取消</span>
                </UiButton>
                <UiButton type="submit" size="sm" :disabled="savingScm" data-testid="scm-modal-save-btn">
                  <Save :size="13" />
                  <span>{{ savingScm ? '保存中...' : '保存代码仓' }}</span>
                </UiButton>
              </div>
            </form>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
