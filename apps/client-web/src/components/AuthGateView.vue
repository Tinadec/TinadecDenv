<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Clock,
  Cloud,
  Copy,
  Globe,
  KeyRound,
  LogIn,
  RefreshCw,
  Rocket,
  Server,
  ShieldCheck,
  Terminal,
  Ticket,
  UserPlus,
  Users,
  Wifi,
  WifiOff,
} from '@lucide/vue'
import { BrandLogo, TinadecCalligraphy } from '@denv/tinadec-ui'
import { UiButton, UiInput } from '@denv/tinadec-ui/ui'
import OfficialLandingPage from './OfficialLandingPage.vue'
import {
  buildRegistryEntryId,
  normalizeServerBaseUrl,
  parseJoinInput,
  setActiveChannelEntry,
  upsertJoinedChannel,
  type ChannelHostMode,
} from '../lib/channelRegistry'
import { isDesktopClient, session } from '../lib/client'
import { formatRoleLabel } from '../lib/labels'
import {
  postAuthLogin,
  postAuthRegister,
  postOfficialHandoffCreate,
  postSetupInit,
  previewInvite,
  redeemInvite,
  type InvitePreviewDto,
  type RegistrationPolicy,
} from '../lib/realApi'
import {
  appGateState,
  bootError,
  clearInviteQueryParam,
  clearOfficialQueryParams,
  currentAuthUser,
  pendingApprovalNote,
  pendingConnectServerUrl,
  pendingInviteCode,
  pendingInvitePreview,
  pendingInviteServerUrl,
  pendingOfficialHandoff,
  savePendingOfficialSetup,
  setupStatus,
} from '../lib/sessionBoot'
import {
  DEFAULT_LOCAL_DEBUG_URL,
  buildCorsFixCommand,
  buildServerPresetEntries,
  clearSavedPresetServerUrl,
  detectHostingPlatform,
  getOfficialHubPresetUrl,
  hostingPlatformLabel,
  probeServerEndpoint,
  readSavedPresetServerUrl,
  savePresetServerUrl,
  type ServerProbeResult,
} from '../lib/serverPresets'

const emit = defineEmits<{
  (event: 'authenticated'): void
  (event: 'retry'): void
}>()

const { locale } = useI18n()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

type AuthTab = 'login' | 'register' | 'invite'
const authTab = ref<AuthTab>(pendingInviteCode.value ? 'invite' : 'login')
const busy = ref(false)
const formError = ref('')
const formSuccess = ref('')
const inDesktop = computed(() => isDesktopClient())
const activeServerBaseUrl = computed(() =>
  normalizeServerBaseUrl(pendingConnectServerUrl.value || pendingInviteServerUrl.value || ''),
)
const isOfficialHub = computed(
  () => setupStatus.value?.host_mode === 'official_cloud' || setupStatus.value?.host_mode === 'official',
)
const githubAuthEnabled = computed(
  () => isOfficialHub.value && Boolean(setupStatus.value?.github_auth_enabled),
)
const isOfficialGitHubOnly = computed(
  () => githubAuthEnabled.value && setupStatus.value?.official_auth_mode === 'github_only',
)
const officialAuthRequired = computed(
  () => Boolean(setupStatus.value?.official_auth_required) && !setupStatus.value?.allow_local_auth,
)
const officialHubUrl = computed(() =>
  (setupStatus.value?.official_url || 'https://denv.lincube.top').replace(/\/+$/, ''),
)
const officialInviteCode = ref(pendingInviteCode.value ?? '')

function redirectToOfficialGitHubLogin(): void {
  formError.value = ''
  const base = (activeServerBaseUrl.value || (typeof window !== 'undefined' ? window.location.origin : '')).replace(/\/+$/, '')
  const handoff = pendingOfficialHandoff.value
  const params = new URLSearchParams()
  if (handoff) {
    params.set('intent', handoff.intent)
    params.set('return_to', handoff.returnTo)
    if (handoff.channelId) params.set('channel_id', handoff.channelId)
    if (handoff.instancePubkeyHex) params.set('instance_pubkey', handoff.instancePubkeyHex)
    if (handoff.inviteCode) params.set('invite', handoff.inviteCode)
  } else {
    params.set('intent', 'web_login')
    const returnTarget =
      typeof window !== 'undefined'
        ? window.location.pathname.startsWith('/ops')
          ? `${window.location.origin}/ops/`
          : window.location.pathname.startsWith('/console')
            ? `${window.location.origin}/console/`
            : window.location.origin
        : base
    params.set('return_to', returnTarget)
  }
  window.location.assign(`${base}/api/v1/auth/github/start?${params.toString()}`)
}

function currentSelfhostReturnUrl(): string {
  if (activeServerBaseUrl.value) return activeServerBaseUrl.value
  if (typeof window !== 'undefined') return window.location.origin
  return setupStatus.value?.server_url || ''
}

function redirectToOfficialSetupBind(): void {
  if (!workspaceName.value.trim()) {
    formError.value = copy('请填写工作区名称', 'Please enter a workspace name')
    return
  }
  formError.value = ''
  savePendingOfficialSetup({
    workspaceName: workspaceName.value.trim(),
    description: workspaceDesc.value.trim(),
    registrationPolicy: setupRegPolicy.value,
  })
  const params = new URLSearchParams({
    official_handoff: '1',
    intent: 'setup_bind',
    return_to: currentSelfhostReturnUrl(),
  })
  if (setupStatus.value?.instance_pubkey_hex) {
    params.set('instance_pubkey', setupStatus.value.instance_pubkey_hex)
  }
  window.location.assign(`${officialHubUrl.value}/?${params.toString()}`)
}

function redirectToOfficialChannelLogin(explicitInvite?: string): void {
  formError.value = ''
  const invite = (explicitInvite ?? officialInviteCode.value ?? pendingInviteCode.value ?? '').trim()
  const params = new URLSearchParams({
    official_handoff: '1',
    intent: 'channel_login',
    return_to: currentSelfhostReturnUrl(),
  })
  if (setupStatus.value?.channel_id) {
    params.set('channel_id', setupStatus.value.channel_id)
  }
  if (invite) {
    params.set('invite', invite)
  }
  window.location.assign(`${officialHubUrl.value}/?${params.toString()}`)
}

async function approveOfficialHandoff(): Promise<void> {
  const handoff = pendingOfficialHandoff.value
  if (!handoff || busy.value) return
  busy.value = true
  formError.value = ''
  try {
    const res = await postOfficialHandoffCreate(
      {
        intent: handoff.intent,
        return_to: handoff.returnTo,
        channel_id: handoff.channelId,
        instance_pubkey_hex: handoff.instancePubkeyHex,
        invite_code: handoff.inviteCode,
      },
      activeServerBaseUrl.value,
    )
    pendingOfficialHandoff.value = null
    clearOfficialQueryParams()
    window.location.assign(res.return_url)
  } catch (err: unknown) {
    formError.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

function switchOfficialAccountForHandoff(): void {
  session.clear()
  currentAuthUser.value = null
  formError.value = ''
  authTab.value = 'login'
  appGateState.value = 'auth'
}

// ---- Connect Server & Guided Static-Web Onboarding ----
const connectServerInput = ref(pendingConnectServerUrl.value || readSavedPresetServerUrl() || '')
const connectError = ref('')
const LOCAL_DEBUG_SERVER_URL = DEFAULT_LOCAL_DEBUG_URL
const officialPresetUrl = computed(() => getOfficialHubPresetUrl())
const hostingPlatform = computed(() => detectHostingPlatform())
const hostingPlatformName = computed(() => hostingPlatformLabel(hostingPlatform.value))
const presetEntries = computed(() => buildServerPresetEntries())
const savedPresetUrl = ref(readSavedPresetServerUrl())
const probingServer = ref(false)
const probeResult = ref<ServerProbeResult | null>(null)
const showDeployHints = ref(false)
const copiedSnippetKey = ref<'cors' | 'vite' | ''>('')

const corsEnvSnippet = computed(() => buildCorsFixCommand())
const viteDefaultServerSnippet = computed(() => {
  const candidate = normalizeServerBaseUrl(connectServerInput.value) || 'https://your-denv-server.example.com'
  return `VITE_DEFAULT_SERVER_URL=${candidate}`
})

async function copyConfigSnippet(kind: 'cors' | 'vite', text: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    copiedSnippetKey.value = kind
    setTimeout(() => {
      if (copiedSnippetKey.value === kind) copiedSnippetKey.value = ''
    }, 1800)
  } catch {
    copiedSnippetKey.value = ''
  }
}

async function runServerProbe(overrideUrl?: string): Promise<void> {
  const target = (overrideUrl ?? connectServerInput.value).trim()
  connectError.value = ''
  if (!target) {
    probeResult.value = null
    return
  }
  const parsed = parseJoinInput(target)
  const probeUrl =
    parsed.kind === 'invite_url'
      ? parsed.serverUrl
      : parsed.kind === 'server_url'
        ? parsed.serverUrl
        : target
  probingServer.value = true
  try {
    const res = await probeServerEndpoint(probeUrl)
    probeResult.value = res
    if (!res.ok && res.errorKind === 'cors_or_network') {
      showDeployHints.value = true
    }
  } finally {
    probingServer.value = false
  }
}

function selectPresetServer(url: string, autoProbe = true): void {
  connectServerInput.value = url
  connectError.value = ''
  probeResult.value = null
  if (autoProbe) {
    void runServerProbe(url)
  }
}

function fillLocalDebugServerUrl(): void {
  connectServerInput.value = LOCAL_DEBUG_SERVER_URL
  connectError.value = ''
  probeResult.value = null
}

function fillOfficialHubServerUrl(): void {
  connectServerInput.value = officialPresetUrl.value
  connectError.value = ''
  probeResult.value = null
}

function clearSavedServerAndRetryOrigin(): void {
  clearSavedPresetServerUrl()
  savedPresetUrl.value = ''
  pendingConnectServerUrl.value = ''
  connectServerInput.value = ''
  probeResult.value = null
  connectError.value = ''
  emit('retry')
}

function backToConnectServer(): void {
  formError.value = ''
  connectError.value = ''
  probeResult.value = null
  bootError.value = null
  connectServerInput.value = activeServerBaseUrl.value || readSavedPresetServerUrl() || connectServerInput.value
  appGateState.value = 'connect_server'
}

function submitConnectServer(): void {
  connectError.value = ''
  const raw = connectServerInput.value.trim()
  if (!raw) {
    connectError.value = copy(
      '请输入自托管服务端地址（如 http://127.0.0.1:8090）或完整的成员邀请链接',
      'Enter a self-hosted server URL (e.g. http://127.0.0.1:8090) or full member invite link',
    )
    return
  }

  // Explicitly guard against Office node pairing codes (`TND-...`) pasted here by mistake
  if (/^TND-[A-Z0-9-]{8,}$/i.test(raw)) {
    connectError.value = copy(
      '检测到这是 TinadecOffice 节点配对码（TND-…），用于在 TinadecOffice 中绑定算力节点；此处请填写自建服务器地址或成员邀请链接。',
      'This looks like a TinadecOffice node pairing code (TND-…). Use it inside TinadecOffice; enter a server URL or member invite link here.',
    )
    return
  }

  const parsed = parseJoinInput(raw)
  if (parsed.kind === 'invite_url') {
    if (!inDesktop.value) {
      savedPresetUrl.value = savePresetServerUrl(parsed.serverUrl)
    }
    pendingInviteCode.value = parsed.code
    pendingInviteServerUrl.value = parsed.serverUrl
    pendingConnectServerUrl.value = parsed.serverUrl
    emit('retry')
    return
  }
  if (parsed.kind === 'server_url') {
    if (!inDesktop.value) {
      savedPresetUrl.value = savePresetServerUrl(parsed.serverUrl)
    }
    pendingInviteCode.value = null
    pendingInvitePreview.value = null
    pendingInviteServerUrl.value = ''
    pendingConnectServerUrl.value = parsed.serverUrl
    emit('retry')
    return
  }
  if (parsed.kind === 'invite_code') {
    connectError.value = copy(
      '当前未绑定默认服务器，请粘贴包含服务器地址的完整成员邀请链接（如 https://your-host/#/invite/482910），或先输入服务器地址连接后再输入成员邀请码。',
      'No default server is bound yet. Paste the full member invite URL including the server address (e.g. https://your-host/#/invite/482910), or connect to a server URL first.',
    )
    return
  }
  connectError.value = copy(
    '地址格式无效，请输入 http:// 或 https:// 开头的服务器地址或邀请链接。',
    'Invalid URL. Enter an http:// or https:// server URL or invite link.',
  )
}

// ---- Setup Onboarding form ----
const workspaceName = ref('Tinadec Workspace')
const workspaceDesc = ref('')
const adminDisplayName = ref('')
const adminHandle = ref('admin')
const adminEmail = ref('')
const adminPassword = ref('')
const setupRegPolicy = ref<RegistrationPolicy>('open')

// ---- Login form ----
const loginIdentifier = ref('')
const loginPassword = ref('')

// ---- Register form ----
const regDisplayName = ref('')
const regHandle = ref('')
const regEmail = ref('')
const regPassword = ref('')

// ---- Invite Join form ----
const inviteCodeInput = ref(pendingInviteCode.value ?? '')
const invitePreview = ref<InvitePreviewDto | null>(pendingInvitePreview.value)
const invitePreviewLoading = ref(false)
const invitePreviewError = ref('')
const inviteAuthMode = ref<'register' | 'login'>('register')
const inviteDisplayName = ref('')
const inviteHandle = ref('')
const inviteEmail = ref('')
const invitePassword = ref('')
const inviteLoginIdentifier = ref('')
const inviteLoginPassword = ref('')
const inviteNote = ref('')

watch(pendingInviteCode, (next) => {
  if (next) {
    inviteCodeInput.value = next
    authTab.value = 'invite'
  }
})

watch(pendingInvitePreview, (next) => {
  if (next) invitePreview.value = next
})

const registrationPolicyLabel = computed(() => {
  const pol = setupStatus.value?.registration_policy ?? 'open'
  if (pol === 'invite_only') return copy('仅限邀请加入', 'Invite only')
  if (pol === 'approval_required') return copy('注册需管理员审批', 'Approval required')
  return copy('开放注册', 'Open registration')
})

async function lookupInvitePreview(): Promise<void> {
  const code = inviteCodeInput.value.trim()
  if (!code) {
    invitePreview.value = null
    invitePreviewError.value = ''
    return
  }
  invitePreviewLoading.value = true
  invitePreviewError.value = ''
  try {
    const data = await previewInvite(code, pendingInviteServerUrl.value)
    invitePreview.value = data
    if (!data.valid) {
      invitePreviewError.value = data.reason || copy('邀请码无效或已过期', 'Invite code is invalid or expired')
    }
  } catch (err: unknown) {
    invitePreview.value = null
    invitePreviewError.value = err instanceof Error ? err.message : copy('无法查询该邀请码', 'Failed to look up invite')
  } finally {
    invitePreviewLoading.value = false
  }
}

function exitInviteLandingToAuth(): void {
  pendingInviteCode.value = null
  pendingInvitePreview.value = null
  pendingInviteServerUrl.value = ''
  clearInviteQueryParam()
  formError.value = ''
  appGateState.value = 'auth'
}

async function submitSetup(): Promise<void> {
  if (busy.value) return
  if (!workspaceName.value.trim() || !adminHandle.value.trim() || !adminEmail.value.trim() || !adminPassword.value) {
    formError.value = copy('请填写工作区名称、管理员账号、邮箱和密码', 'Please fill in workspace name, handle, email, and password')
    return
  }
  busy.value = true
  formError.value = ''
  try {
    const res = await postSetupInit(
      {
        workspace_name: workspaceName.value.trim(),
        description: workspaceDesc.value.trim() || undefined,
        admin_handle: adminHandle.value.trim(),
        admin_email: adminEmail.value.trim(),
        admin_password: adminPassword.value,
        admin_display_name: adminDisplayName.value.trim() || adminHandle.value.trim(),
        registration_policy: setupRegPolicy.value,
      },
      activeServerBaseUrl.value,
    )
    session.saveAuth(res.access_token, res.refresh_token, res.user.id, activeServerBaseUrl.value)
    if (res.channel?.id) {
      session.saveChannelTicket(res.channel.id, '', 0)
    }
    emit('authenticated')
  } catch (err: unknown) {
    formError.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function submitLogin(): Promise<void> {
  if (busy.value) return
  if (!loginIdentifier.value.trim() || !loginPassword.value) {
    formError.value = copy('请输入账号/邮箱和密码', 'Enter your identifier and password')
    return
  }
  busy.value = true
  formError.value = ''
  try {
    const res = await postAuthLogin(
      loginIdentifier.value.trim(),
      loginPassword.value,
      activeServerBaseUrl.value,
    )
    session.saveAuth(res.access_token, res.refresh_token, res.user.id, activeServerBaseUrl.value)
    if (isOfficialHub.value && pendingOfficialHandoff.value) {
      busy.value = false
      await approveOfficialHandoff()
      return
    }
    emit('authenticated')
  } catch (err: unknown) {
    formError.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function submitRegister(): Promise<void> {
  if (busy.value) return
  if (!regHandle.value.trim() || !regEmail.value.trim() || !regPassword.value) {
    formError.value = copy('请填写用户名、邮箱和密码', 'Please enter handle, email, and password')
    return
  }
  busy.value = true
  formError.value = ''
  try {
    const res = await postAuthRegister(
      {
        handle: regHandle.value.trim(),
        email: regEmail.value.trim(),
        password: regPassword.value,
        display_name: regDisplayName.value.trim() || regHandle.value.trim(),
      },
      activeServerBaseUrl.value,
    )
    if (res.pending_approval) {
      pendingApprovalNote.value = copy(
        '注册申请已提交，请等待工作区管理员审核通过后登录。',
        'Your registration request has been submitted and is waiting for admin approval.',
      )
      appGateState.value = 'pending_approval'
      return
    }
    if (res.access_token && res.refresh_token && res.user?.id) {
      session.saveAuth(res.access_token, res.refresh_token, res.user.id, activeServerBaseUrl.value)
      if (isOfficialHub.value && pendingOfficialHandoff.value) {
        busy.value = false
        await approveOfficialHandoff()
        return
      }
      emit('authenticated')
    } else {
      formSuccess.value = copy('注册成功，请登录', 'Account created. Please sign in.')
      authTab.value = 'login'
      loginIdentifier.value = regHandle.value.trim()
    }
  } catch (err: unknown) {
    formError.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function submitInviteRedeem(): Promise<void> {
  if (busy.value) return
  const code = (inviteCodeInput.value || pendingInviteCode.value || '').trim()
  const targetBaseUrl = pendingInviteServerUrl.value || activeServerBaseUrl.value || ''
  if (!code) {
    formError.value = copy('请输入 6 位邀请码或邀请令牌', 'Enter a 6-digit invite code or token')
    return
  }
  if (inviteAuthMode.value === 'register') {
    if (!inviteHandle.value.trim() || !inviteEmail.value.trim() || !invitePassword.value) {
      formError.value = copy('请填写新账号的用户名、邮箱与密码', 'Please fill in handle, email, and password to join')
      return
    }
  } else {
    if (!inviteLoginIdentifier.value.trim() || !inviteLoginPassword.value) {
      formError.value = copy('请填写已有账号/邮箱与密码', 'Please enter your handle/email and password')
      return
    }
  }
  busy.value = true
  formError.value = ''
  try {
    let accessToken = ''
    let refreshToken = ''
    let userId = ''
    let userHandle = inviteHandle.value.trim()
    let userDisplayName = inviteDisplayName.value.trim() || inviteHandle.value.trim()
    let channelId = invitePreview.value?.channel_id || ''
    let channelName =
      invitePreview.value?.channel_name ||
      invitePreview.value?.space_name ||
      setupStatus.value?.channel_name ||
      setupStatus.value?.workspace_name ||
      'Tinadec Channel'
    let channelDesc = invitePreview.value?.description || ''
    let spaceId = invitePreview.value?.space_id || ''
    const hostMode: ChannelHostMode =
      invitePreview.value?.host_mode === 'official_cloud' ||
      invitePreview.value?.host_mode === 'official' ||
      setupStatus.value?.host_mode === 'official_cloud' ||
      setupStatus.value?.host_mode === 'official'
        ? 'official'
        : 'selfhost'

    if (inviteAuthMode.value === 'register') {
      const res = await redeemInvite(
        {
          code_or_token: code,
          handle: inviteHandle.value.trim(),
          email: inviteEmail.value.trim(),
          password: invitePassword.value,
          display_name: inviteDisplayName.value.trim() || inviteHandle.value.trim(),
          note: inviteNote.value.trim() || undefined,
        },
        { baseUrl: targetBaseUrl, token: null },
      )
      pendingInviteCode.value = null
      clearInviteQueryParam()
      if (res.pending_approval || res.status === 'pending_approval') {
        pendingApprovalNote.value = copy(
          '邀请已提交审核，待管理员批准后即可进入频道。',
          'Your invite request is pending administrator approval.',
        )
        appGateState.value = 'pending_approval'
        return
      }
      if (res.access_token && res.user?.id) {
        accessToken = res.access_token
        refreshToken = res.refresh_token ?? ''
        userId = res.user.id
        userHandle = res.user.handle || userHandle
        userDisplayName = res.user.display_name || userDisplayName
        channelId = res.channel?.id || channelId
        channelName = res.channel?.name || channelName
        channelDesc = res.channel?.description || channelDesc
        spaceId = res.space_id || spaceId
      } else {
        formSuccess.value = copy('已加入频道，请登录', 'Joined successfully. Please sign in.')
        appGateState.value = 'auth'
        authTab.value = 'login'
        loginIdentifier.value = inviteHandle.value.trim()
        return
      }
    } else {
      const loginRes = await postAuthLogin(
        inviteLoginIdentifier.value.trim(),
        inviteLoginPassword.value,
        targetBaseUrl,
      )
      const redeemRes = await redeemInvite(
        { code_or_token: code, note: inviteNote.value.trim() || undefined },
        { baseUrl: targetBaseUrl, token: loginRes.access_token },
      )
      pendingInviteCode.value = null
      clearInviteQueryParam()
      if (redeemRes.pending_approval || redeemRes.status === 'pending_approval') {
        pendingApprovalNote.value = copy(
          '邀请已提交审核，待管理员批准后即可进入频道。',
          'Your invite request is pending administrator approval.',
        )
        appGateState.value = 'pending_approval'
        return
      }
      accessToken = redeemRes.access_token || loginRes.access_token
      refreshToken = redeemRes.refresh_token || loginRes.refresh_token
      userId = redeemRes.user?.id || loginRes.user.id
      userHandle = loginRes.user.handle || inviteLoginIdentifier.value.trim()
      userDisplayName = loginRes.user.display_name || userHandle
      channelId = redeemRes.channel?.id || channelId
      channelName = redeemRes.channel?.name || channelName
      channelDesc = redeemRes.channel?.description || channelDesc
      spaceId = redeemRes.space_id || spaceId
    }

    session.saveAuth(accessToken, refreshToken, userId, targetBaseUrl)
    if (channelId) {
      session.saveChannelTicket(channelId, '', 0)
    }
    const entry = upsertJoinedChannel({
      id: buildRegistryEntryId(hostMode, targetBaseUrl, channelId),
      name: channelName,
      description: channelDesc,
      hostMode,
      baseUrl: targetBaseUrl,
      channelId,
      spaceId: spaceId || channelId,
      accessToken,
      refreshToken,
      userId,
      handle: userHandle,
      displayName: userDisplayName,
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    setActiveChannelEntry(entry.id)
    pendingInviteServerUrl.value = ''
    emit('authenticated')
  } catch (err: unknown) {
    formError.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

onMounted(() => {
  if (inviteCodeInput.value && !invitePreview.value) {
    void lookupInvitePreview()
  }
})
</script>

<template>
  <OfficialLandingPage
    v-if="appGateState === 'auth' && isOfficialGitHubOnly && !pendingOfficialHandoff && !inDesktop"
    :busy="busy"
    :error="formError || bootError"
    :server-url="officialHubUrl"
    @login-github="redirectToOfficialGitHubLogin"
  />
  <div
    v-else
    class="auth-gate-shell"
    :class="{ 'is-desktop-shell': inDesktop }"
    data-testid="auth-gate-shell"
    :data-gate-state="appGateState"
  >
    <div v-if="inDesktop" class="auth-desktop-drag-bar" aria-hidden="true" />
    <div class="auth-gate-card">
      <header class="auth-gate-brand">
        <div class="auth-brand-mark">
          <BrandLogo :size="24" />
          <TinadecCalligraphy :size="18" />
        </div>
        <span class="auth-brand-sub">
          {{ setupStatus?.workspace_name || copy('TinadecDenv 实时人机协作空间', 'TinadecDenv Collaborative Workspace') }}
        </span>
        <div
          v-if="activeServerBaseUrl && appGateState !== 'connect_server' && appGateState !== 'offline'"
          class="auth-server-banner"
        >
          <Server :size="12" aria-hidden="true" />
          <span class="auth-server-url">{{ activeServerBaseUrl }}</span>
          <button
            type="button"
            class="auth-server-switch"
            data-testid="gate-switch-server-btn"
            @click="backToConnectServer"
          >
            {{ copy('切换', 'Switch') }}
          </button>
        </div>
      </header>

      <!-- Booting state -->
      <div v-if="appGateState === 'booting'" class="auth-state-block" data-testid="gate-booting">
        <RefreshCw :size="20" class="auth-spin" aria-hidden="true" />
        <p class="auth-state-title">{{ copy('正在连接后端服务…', 'Connecting to TinadecDenv server…') }}</p>
      </div>

      <!-- Desktop Connect Server Welcome Screen (B1: zero location.origin probe on empty registry) -->
      <form
        v-else-if="appGateState === 'connect_server'"
        class="auth-form"
        data-testid="gate-connect-server"
        @submit.prevent="submitConnectServer"
      >
        <div class="auth-head-block">
          <h1 class="auth-title">{{ copy('连接到 TinadecDenv 服务端', 'Connect to a TinadecDenv server') }}</h1>
          <p class="auth-subtitle">
            {{
              copy(
                '输入自托管 denv-selfhost 地址或完整的成员邀请链接即可加入频道。客户端不会自动扫描本机端口。',
                'Enter your self-hosted denv-selfhost URL or a full member invite link to connect. No local port scanning is performed.',
              )
            }}
          </p>
        </div>

        <div v-if="connectError || bootError" class="auth-alert auth-alert--error" role="alert" data-testid="connect-server-error">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ connectError || bootError }}</span>
        </div>

        <div class="auth-field">
          <label class="auth-label" for="connect-server-url">
            {{ copy('服务器地址或成员邀请链接', 'Server URL or member invite link') }}
          </label>
          <UiInput
            id="connect-server-url"
            v-model="connectServerInput"
            data-testid="connect-server-input"
            :placeholder="copy('https://denv.example.com 或 http://127.0.0.1:8090', 'https://denv.example.com or http://127.0.0.1:8090')"
          />
          <p class="auth-connect-note" data-testid="connect-code-distinction-note">
            {{
              copy(
                '提示：成员邀请码（如 6 位码 / #/invite/…）用于加入频道；TND-… 节点配对码请在 TinadecOffice 的「Denv 协作中枢」中使用。',
                'Note: Member invite links/codes join a channel; TND-… pairing codes are for binding TinadecOffice nodes inside TinadecOffice.',
              )
            }}
          </p>
        </div>

        <div class="auth-connect-quick-row">
          <UiButton
            type="button"
            variant="outline"
            size="xs"
            class="auth-inline-btn"
            data-testid="connect-official-preset-btn"
            @click="fillOfficialHubServerUrl"
          >
            <Cloud :size="12" aria-hidden="true" />
            <span>{{ copy('Tinadec 官方云中心', 'Tinadec Official Cloud') }}</span>
          </UiButton>
          <UiButton
            type="button"
            variant="outline"
            size="xs"
            class="auth-inline-btn"
            data-testid="connect-local-debug-btn"
            @click="fillLocalDebugServerUrl"
          >
            <Terminal :size="12" aria-hidden="true" />
            <span>{{ copy('填入本地调试地址 http://127.0.0.1:8090', 'Fill local debug http://127.0.0.1:8090') }}</span>
          </UiButton>
          <UiButton
            type="button"
            variant="ghost"
            size="xs"
            class="auth-inline-btn"
            data-testid="connect-probe-btn"
            :disabled="!connectServerInput.trim() || probingServer"
            @click="runServerProbe()"
          >
            <Wifi :size="12" aria-hidden="true" />
            <span>{{ probingServer ? copy('检测中…', 'Testing…') : copy('检测连通性', 'Test connection') }}</span>
          </UiButton>
        </div>

        <div
          v-if="probeResult"
          class="auth-probe-box"
          :class="probeResult.ok ? 'auth-probe-box--ok' : 'auth-probe-box--warn'"
          data-testid="connect-probe-result"
        >
          <div class="auth-probe-head">
            <CheckCircle2 v-if="probeResult.ok" :size="14" aria-hidden="true" />
            <AlertCircle v-else :size="14" aria-hidden="true" />
            <span class="auth-probe-title">
              {{
                probeResult.ok
                  ? copy(`服务已连通 (${probeResult.latencyMs}ms)`, `Connected (${probeResult.latencyMs}ms)`)
                  : copy('未能连通目标后端', 'Could not reach target backend')
              }}
            </span>
          </div>
          <p class="auth-probe-desc">{{ probeResult.message }}</p>
        </div>

        <UiButton
          type="submit"
          variant="default"
          size="sm"
          class="auth-submit-btn auth-inline-btn"
          data-testid="connect-server-submit-btn"
          :disabled="!connectServerInput.trim()"
        >
          <Server :size="14" aria-hidden="true" />
          <span>{{ copy('连接服务器', 'Connect to server') }}</span>
        </UiButton>

        <button
          v-if="!inDesktop && savedPresetUrl"
          type="button"
          class="auth-link-back"
          data-testid="connect-clear-saved-btn"
          @click="clearSavedServerAndRetryOrigin"
        >
          {{ copy('清除浏览器已保存的默认地址并尝试同源连接', 'Clear saved browser server and try same-origin') }}
        </button>
      </form>

      <!-- Offline / Guided First-Run Onboarding Wizard (Zero-Config Static Web Deployment) -->
      <form
        v-else-if="appGateState === 'offline'"
        class="auth-form auth-onboarding-wizard"
        data-testid="gate-offline"
        @submit.prevent="submitConnectServer"
      >
        <div class="auth-onboarding-head">
          <div class="auth-onboarding-badges">
            <span class="auth-platform-pill" data-testid="offline-platform-badge">
              <Globe :size="12" aria-hidden="true" />
              <span>{{ hostingPlatformName }}</span>
            </span>
            <span class="auth-step-pill">
              <WifiOff :size="11" aria-hidden="true" />
              <span>{{ copy('首次连接配置引导', 'First-Run Setup Guide') }}</span>
            </span>
          </div>
          <h1 class="auth-title">{{ copy('连接你的 TinadecDenv 后端', 'Connect your TinadecDenv backend') }}</h1>
          <p class="auth-subtitle">
            {{
              copy(
                '当前静态前端尚未绑定默认后端（无需提前填写密钥）。选择下方预设入口，或填入你的 denv-selfhost 地址即可立即开始使用。',
                'This static frontend is not bound to a backend yet (no upfront secrets required). Pick a preset below or enter your denv-selfhost URL to get started immediately.',
              )
            }}
          </p>
        </div>

        <div v-if="connectError || bootError" class="auth-alert auth-alert--error" role="alert" data-testid="offline-boot-error">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ connectError || bootError }}</span>
        </div>

        <div class="auth-preset-section">
          <div class="auth-section-caption">
            <span>{{ copy('1. 选择预设入口', '1. Pick a preset entry') }}</span>
          </div>
          <div class="auth-preset-grid" data-testid="offline-preset-list">
            <button
              v-for="preset in presetEntries"
              :key="preset.id"
              type="button"
              class="auth-preset-card"
              :class="{ 'is-selected': normalizeServerBaseUrl(connectServerInput) === preset.url }"
              :data-testid="`offline-preset-${preset.id}-btn`"
              @click="selectPresetServer(preset.url, true)"
            >
              <div class="auth-preset-card-top">
                <span class="auth-preset-card-title">
                  <Cloud v-if="preset.id === 'official'" :size="13" aria-hidden="true" />
                  <Terminal v-else-if="preset.id === 'local'" :size="13" aria-hidden="true" />
                  <Server v-else :size="13" aria-hidden="true" />
                  <span>{{ isZh ? preset.labelZh : preset.labelEn }}</span>
                </span>
                <span class="auth-preset-card-url">{{ preset.url }}</span>
              </div>
              <span class="auth-preset-card-desc">{{ isZh ? preset.descZh : preset.descEn }}</span>
            </button>
          </div>
        </div>

        <div class="auth-field">
          <label class="auth-label" for="offline-server-url">
            {{ copy('2. 或输入自定义后端地址 / 成员邀请链接', '2. Or enter custom server URL or invite link') }}
          </label>
          <UiInput
            id="offline-server-url"
            v-model="connectServerInput"
            data-testid="offline-server-input"
            :placeholder="copy('https://denv.example.com 或 http://127.0.0.1:8090', 'https://denv.example.com or http://127.0.0.1:8090')"
          />
        </div>

        <div
          v-if="probeResult"
          class="auth-probe-box"
          :class="probeResult.ok ? 'auth-probe-box--ok' : 'auth-probe-box--warn'"
          data-testid="offline-probe-result"
        >
          <div class="auth-probe-head">
            <CheckCircle2 v-if="probeResult.ok" :size="14" aria-hidden="true" />
            <AlertCircle v-else :size="14" aria-hidden="true" />
            <span class="auth-probe-title">
              {{
                probeResult.ok
                  ? copy(`连通检测通过 (${probeResult.latencyMs}ms)`, `Reachable (${probeResult.latencyMs}ms)`)
                  : probeResult.errorKind === 'cors_or_network'
                    ? copy('网络不可达或后端未放行当前域名 CORS', 'Unreachable or CORS blocked for this origin')
                    : copy('目标地址不是有效的 TinadecDenv 后端', 'Target is not a valid TinadecDenv backend')
              }}
            </span>
          </div>
          <p class="auth-probe-desc">
            {{
              probeResult.ok
                ? probeResult.status?.initialized
                  ? copy(
                      `已识别实例「${probeResult.status.channel_name || probeResult.status.workspace_name || 'TinadecDenv'}」，点击下方「保存并连接」立即进入。`,
                      `Detected "${probeResult.status.channel_name || probeResult.status.workspace_name || 'TinadecDenv'}". Click Save & Connect below to continue.`,
                    )
                  : copy(
                      '已连通未初始化的 denv-selfhost 实例，点击「保存并连接」即可进入首次初始化向导。',
                      'Connected to a fresh denv-selfhost instance. Click Save & Connect to run the setup wizard.',
                    )
                : probeResult.message
            }}
          </p>
        </div>

        <div class="auth-onboarding-actions">
          <UiButton
            type="button"
            variant="outline"
            size="sm"
            class="auth-inline-btn"
            data-testid="offline-probe-btn"
            :disabled="!connectServerInput.trim() || probingServer"
            @click="runServerProbe()"
          >
            <Wifi :size="14" aria-hidden="true" />
            <span>{{ probingServer ? copy('检测中…', 'Testing…') : copy('检测连通性', 'Test connection') }}</span>
          </UiButton>
          <UiButton
            type="submit"
            variant="default"
            size="sm"
            class="auth-inline-btn auth-onboarding-connect-btn"
            data-testid="offline-connect-btn"
            :disabled="!connectServerInput.trim()"
          >
            <Server :size="14" aria-hidden="true" />
            <span>{{ copy('保存并连接', 'Save & Connect') }}</span>
          </UiButton>
        </div>

        <div class="auth-deploy-hints">
          <button
            type="button"
            class="auth-hints-toggle"
            data-testid="offline-deploy-hints-toggle"
            @click="showDeployHints = !showDeployHints"
          >
            <span>{{ copy('开发者配置速查：后端 CORS 与平台环境变量', 'Developer quick config: backend CORS and platform env') }}</span>
            <ChevronUp v-if="showDeployHints" :size="14" aria-hidden="true" />
            <ChevronDown v-else :size="14" aria-hidden="true" />
          </button>

          <div v-if="showDeployHints" class="auth-hints-body" data-testid="offline-deploy-hints-body">
            <div class="auth-hint-item">
              <span class="auth-hint-label">
                {{
                  copy(
                    '若连接自建 denv-selfhost，请在后端环境变量中放行当前前端域名：',
                    'When connecting to self-hosted denv-selfhost, allow this frontend origin in backend env:',
                  )
                }}
              </span>
              <div class="auth-code-row">
                <code class="auth-code-line">{{ corsEnvSnippet }}</code>
                <button
                  type="button"
                  class="auth-copy-btn"
                  data-testid="copy-cors-env-btn"
                  @click="copyConfigSnippet('cors', corsEnvSnippet)"
                >
                  <Check v-if="copiedSnippetKey === 'cors'" :size="12" aria-hidden="true" />
                  <Copy v-else :size="12" aria-hidden="true" />
                  <span>{{ copiedSnippetKey === 'cors' ? copy('已复制', 'Copied') : copy('复制', 'Copy') }}</span>
                </button>
              </div>
            </div>

            <div class="auth-hint-item">
              <span class="auth-hint-label">
                {{
                  copy(
                    '可选：在 Vercel / Netlify / EdgeOne 环境变量中固定默认后端（新访客免引导）：',
                    'Optional: set default backend in Vercel / Netlify / EdgeOne env vars for all visitors:',
                  )
                }}
              </span>
              <div class="auth-code-row">
                <code class="auth-code-line">{{ viteDefaultServerSnippet }}</code>
                <button
                  type="button"
                  class="auth-copy-btn"
                  data-testid="copy-vite-env-btn"
                  @click="copyConfigSnippet('vite', viteDefaultServerSnippet)"
                >
                  <Check v-if="copiedSnippetKey === 'vite'" :size="12" aria-hidden="true" />
                  <Copy v-else :size="12" aria-hidden="true" />
                  <span>{{ copiedSnippetKey === 'vite' ? copy('已复制', 'Copied') : copy('复制', 'Copy') }}</span>
                </button>
              </div>
            </div>
          </div>
        </div>

        <div class="auth-offline-footer">
          <UiButton
            type="button"
            variant="ghost"
            size="xs"
            class="auth-inline-btn"
            data-testid="gate-retry-btn"
            @click="emit('retry')"
          >
            <RefreshCw :size="12" aria-hidden="true" />
            <span>{{ copy('重试当前连接', 'Retry connection') }}</span>
          </UiButton>
          <button
            v-if="savedPresetUrl"
            type="button"
            class="auth-link-back"
            data-testid="offline-clear-saved-btn"
            @click="clearSavedServerAndRetryOrigin"
          >
            {{ copy('清除已保存地址', 'Reset saved URL') }}
          </button>
        </div>
      </form>

      <!-- Pending Approval state -->
      <div v-else-if="appGateState === 'pending_approval'" class="auth-state-block" data-testid="gate-pending-approval">
        <div class="auth-offline-icon">
          <Clock :size="22" aria-hidden="true" />
        </div>
        <h1 class="auth-title">{{ copy('等待管理员审核', 'Pending admin approval') }}</h1>
        <p class="auth-subtitle">
          {{
            pendingApprovalNote ||
            copy(
              '你的入群/注册申请已提交，待管理员在后台批准后即可登录使用。',
              'Your join request has been submitted. You can sign in once an administrator approves it.',
            )
          }}
        </p>
        <div class="auth-row-actions">
          <UiButton variant="outline" size="sm" class="auth-inline-btn" @click="appGateState = 'auth'">
            <LogIn :size="14" aria-hidden="true" />
            <span>{{ copy('返回登录', 'Back to sign in') }}</span>
          </UiButton>
          <UiButton variant="default" size="sm" class="auth-inline-btn" @click="emit('retry')">
            <RefreshCw :size="14" aria-hidden="true" />
            <span>{{ copy('刷新状态', 'Check status') }}</span>
          </UiButton>
        </div>
      </div>

      <!-- Official Hub Handoff Consent (already signed into Tinadec Official Account) -->
      <div
        v-else-if="appGateState === 'official_handoff' && pendingOfficialHandoff"
        class="auth-form"
        data-testid="gate-official-handoff"
      >
        <div class="auth-head-block">
          <span class="auth-invite-badge">
            <ShieldCheck :size="12" aria-hidden="true" />
            <span>{{ copy('Tinadec 官方统一身份授权', 'Tinadec Official Unified Identity') }}</span>
          </span>
          <h1 class="auth-title">
            {{
              pendingOfficialHandoff.intent === 'setup_bind'
                ? copy('授权绑定自部署工作区', 'Authorize Self-Hosted Instance Binding')
                : copy('授权登录自部署工作区', 'Sign in to Self-Hosted Workspace')
            }}
          </h1>
          <p class="auth-subtitle">
            {{
              copy(
                `当前官方账号：@${currentAuthUser?.handle || currentAuthUser?.display_name || 'user'}。确认后将向以下自部署实例签发一次性官方凭证，密码不会离开官方中心。`,
                `Signed in as @${currentAuthUser?.handle || currentAuthUser?.display_name || 'user'}. Confirm to issue a one-time official credential to the self-hosted server below.`,
              )
            }}
          </p>
        </div>

        <div class="auth-server-banner">
          <Server :size="12" aria-hidden="true" />
          <span class="auth-server-url">{{ pendingOfficialHandoff.returnTo }}</span>
        </div>

        <div v-if="formError" class="auth-alert auth-alert--error" role="alert">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ formError }}</span>
        </div>

        <UiButton
          type="button"
          variant="default"
          size="sm"
          class="auth-submit-btn auth-inline-btn"
          data-testid="official-handoff-approve-btn"
          :disabled="busy"
          @click="approveOfficialHandoff"
        >
          <ShieldCheck :size="14" aria-hidden="true" />
          <span>
            {{
              busy
                ? copy('正在签发官方凭证…', 'Issuing official credential…')
                : copy(`以 @${currentAuthUser?.handle || '官方账号'} 确认并继续`, `Continue as @${currentAuthUser?.handle || 'account'}`)
            }}
          </span>
        </UiButton>

        <button
          type="button"
          class="auth-link-back"
          data-testid="official-handoff-switch-btn"
          @click="switchOfficialAccountForHandoff"
        >
          {{ copy('切换其他 Tinadec 官方账号', 'Switch Tinadec Official account') }}
        </button>
      </div>

      <!-- Dedicated Invite Landing Page (#/invite/:code or ?invite=) -->
      <div
        v-else-if="appGateState === 'invite_landing'"
        class="auth-invite-landing"
        data-testid="invite-landing-page"
      >
        <section class="auth-invite-hero" data-testid="invite-landing-hero">
          <div class="auth-invite-hero-top">
            <span class="auth-invite-badge">
              <Ticket :size="12" aria-hidden="true" />
              <span>{{ copy('受邀加入频道', 'Channel Invitation') }}</span>
            </span>
            <span v-if="invitePreview?.member_count != null" class="auth-invite-members">
              <Users :size="12" aria-hidden="true" />
              <span>{{ copy(`${invitePreview.member_count} 位成员`, `${invitePreview.member_count} members`) }}</span>
            </span>
          </div>
          <h1 class="auth-title" data-testid="invite-landing-channel-name">
            {{
              invitePreview?.channel_name ||
              invitePreview?.space_name ||
              setupStatus?.channel_name ||
              setupStatus?.workspace_name ||
              copy('Tinadec 协作频道', 'Tinadec Channel')
            }}
          </h1>
          <p v-if="invitePreview?.description" class="auth-subtitle">
            {{ invitePreview.description }}
          </p>
          <div class="auth-invite-meta-row">
            <span v-if="invitePreview?.inviter_name || invitePreview?.inviter_handle" class="auth-invite-role-pill">
              {{
                copy(
                  `邀请人：${invitePreview.inviter_name || invitePreview.inviter_handle}`,
                  `Invited by ${invitePreview.inviter_name || invitePreview.inviter_handle}`,
                )
              }}
            </span>
            <span v-if="invitePreview?.default_role" class="auth-invite-role-pill">
              {{ formatRoleLabel(invitePreview.default_role, isZh) }}
            </span>
            <span v-if="invitePreview?.require_approval" class="auth-invite-role-pill">
              <ShieldCheck :size="11" aria-hidden="true" />
              <span>{{ copy('加入需管理员审批', 'Admin approval required') }}</span>
            </span>
          </div>
        </section>

        <div
          v-if="invitePreview && !invitePreview.valid"
          class="auth-alert auth-alert--error"
          role="alert"
          data-testid="invite-landing-invalid"
        >
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ invitePreview.reason || copy('该邀请链接无效、已过期或已达上限。', 'This invite link is invalid or expired.') }}</span>
        </div>

        <div v-else-if="officialAuthRequired" class="auth-form" data-testid="invite-landing-official-form">
          <div v-if="formError || bootError" class="auth-alert auth-alert--error" role="alert">
            <AlertCircle :size="14" aria-hidden="true" />
            <span>{{ formError || bootError }}</span>
          </div>
          <p class="auth-subtitle">
            {{
              copy(
                '该自部署工作区已启用 Tinadec 官方统一账号体系。请使用你的 Tinadec 官方账号（或当场注册官方账号）接受邀请并加入。',
                'This self-hosted workspace uses Tinadec Official unified identity. Sign in or register a Tinadec Official account to accept this invitation.',
              )
            }}
          </p>
          <UiButton
            type="button"
            variant="default"
            size="sm"
            class="auth-submit-btn auth-inline-btn"
            data-testid="invite-landing-official-submit"
            :disabled="busy"
            @click="redirectToOfficialChannelLogin(inviteCodeInput || pendingInviteCode || '')"
          >
            <ShieldCheck :size="14" aria-hidden="true" />
            <span>{{ copy('使用 Tinadec 官方账号接受邀请', 'Accept invite with Tinadec Official account') }}</span>
          </UiButton>
        </div>

        <form v-else class="auth-form" data-testid="invite-landing-form" @submit.prevent="submitInviteRedeem">
          <div class="auth-landing-mode-bar" role="tablist">
            <button
              type="button"
              role="tab"
              class="auth-tab-btn"
              :class="{ 'is-active': inviteAuthMode === 'register' }"
              data-testid="invite-landing-mode-register"
              @click="inviteAuthMode = 'register'; formError = ''"
            >
              <UserPlus :size="13" aria-hidden="true" />
              <span>{{ copy('注册新账号并加入', 'Register & join') }}</span>
            </button>
            <button
              type="button"
              role="tab"
              class="auth-tab-btn"
              :class="{ 'is-active': inviteAuthMode === 'login' }"
              data-testid="invite-landing-mode-login"
              @click="inviteAuthMode = 'login'; formError = ''"
            >
              <LogIn :size="13" aria-hidden="true" />
              <span>{{ copy('登录已有账号并加入', 'Sign in & join') }}</span>
            </button>
          </div>

          <div v-if="formError" class="auth-alert auth-alert--error" role="alert" data-testid="invite-landing-error">
            <AlertCircle :size="14" aria-hidden="true" />
            <span>{{ formError }}</span>
          </div>

          <template v-if="inviteAuthMode === 'register'">
            <div class="auth-field-grid">
              <div class="auth-field">
                <label class="auth-label" for="landing-inv-name">{{ copy('昵称', 'Display name') }}</label>
                <UiInput
                  id="landing-inv-name"
                  v-model="inviteDisplayName"
                  data-testid="invite-landing-display-name"
                  :placeholder="copy('你的名字', 'Your name')"
                />
              </div>
              <div class="auth-field">
                <label class="auth-label" for="landing-inv-handle">{{ copy('用户名', 'Handle') }}</label>
                <UiInput
                  id="landing-inv-handle"
                  v-model="inviteHandle"
                  data-testid="invite-landing-handle"
                  placeholder="bob"
                />
              </div>
            </div>
            <div class="auth-field-grid">
              <div class="auth-field">
                <label class="auth-label" for="landing-inv-email">{{ copy('邮箱', 'Email') }}</label>
                <UiInput
                  id="landing-inv-email"
                  v-model="inviteEmail"
                  type="email"
                  data-testid="invite-landing-email"
                  placeholder="bob@example.com"
                />
              </div>
              <div class="auth-field">
                <label class="auth-label" for="landing-inv-pw">{{ copy('密码', 'Password') }}</label>
                <UiInput
                  id="landing-inv-pw"
                  v-model="invitePassword"
                  type="password"
                  data-testid="invite-landing-password"
                  :placeholder="copy('设置密码', 'Password')"
                />
              </div>
            </div>
          </template>

          <template v-else>
            <div class="auth-field">
              <label class="auth-label" for="landing-login-id">{{ copy('用户名或邮箱', 'Handle or email') }}</label>
              <UiInput
                id="landing-login-id"
                v-model="inviteLoginIdentifier"
                data-testid="invite-landing-login-id"
                :placeholder="copy('输入已有用户名或邮箱', 'Handle or email')"
              />
            </div>
            <div class="auth-field">
              <label class="auth-label" for="landing-login-pw">{{ copy('密码', 'Password') }}</label>
              <UiInput
                id="landing-login-pw"
                v-model="inviteLoginPassword"
                type="password"
                data-testid="invite-landing-login-pw"
                :placeholder="copy('输入密码', 'Password')"
              />
            </div>
          </template>

          <UiButton
            type="submit"
            variant="default"
            size="sm"
            class="auth-submit-btn auth-inline-btn"
            data-testid="invite-landing-submit"
            :disabled="busy"
          >
            <Ticket :size="14" aria-hidden="true" />
            <span>
              {{
                busy
                  ? copy('正在加入频道…', 'Joining channel…')
                  : inviteAuthMode === 'register'
                    ? copy('注册并立即进入频道', 'Register & enter channel')
                    : copy('登录并加入频道', 'Sign in & join channel')
              }}
            </span>
          </UiButton>
        </form>

        <button
          type="button"
          class="auth-link-back"
          data-testid="invite-landing-back-auth"
          @click="exitInviteLandingToAuth"
        >
          {{ copy('返回常规登录 / 注册', 'Back to standard sign in') }}
        </button>
      </div>

      <!-- Initial Setup Onboarding (Mandatory Official Account Binding) -->
      <form
        v-else-if="appGateState === 'setup' && officialAuthRequired"
        class="auth-form"
        data-testid="setup-official-bind-form"
        @submit.prevent="redirectToOfficialSetupBind"
      >
        <div class="auth-head-block">
          <span class="auth-invite-badge">
            <ShieldCheck :size="12" aria-hidden="true" />
            <span>{{ copy('官方统一身份 / 自部署激活', 'Unified Official Identity / Self-Host Activation') }}</span>
          </span>
          <h1 class="auth-title">{{ copy('绑定 Tinadec 官方账号并初始化工作区', 'Bind Tinadec Official Account') }}</h1>
          <p class="auth-subtitle">
            {{
              copy(
                '数据与消息 100% 留存在你的自部署服务器，身份认证与实例注册统一由 Tinadec 官方中心签发。',
                'Your workspace data stays 100% on your self-hosted server; identity and instance registration are verified by Tinadec Official Hub.',
              )
            }}
          </p>
        </div>

        <div class="auth-server-banner">
          <Server :size="12" aria-hidden="true" />
          <span class="auth-server-url">{{ copy('官方中心：', 'Official Hub: ') }}{{ officialHubUrl }}</span>
        </div>

        <div v-if="formError || bootError" class="auth-alert auth-alert--error" role="alert" data-testid="setup-official-error">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ formError || bootError }}</span>
        </div>

        <div class="auth-field">
          <label class="auth-label" for="setup-official-ws-name">{{ copy('工作区名称', 'Workspace name') }}</label>
          <UiInput
            id="setup-official-ws-name"
            v-model="workspaceName"
            data-testid="setup-official-workspace-name"
            :placeholder="copy('例如：产品研发团队', 'e.g. Acme Engineering')"
          />
        </div>

        <div class="auth-field">
          <label class="auth-label" for="setup-official-ws-desc">{{ copy('工作区简介（可选）', 'Description (optional)') }}</label>
          <UiInput
            id="setup-official-ws-desc"
            v-model="workspaceDesc"
            data-testid="setup-official-workspace-desc"
            :placeholder="copy('团队协作与智能体交付空间', 'Team collaboration & agent workspace')"
          />
        </div>

        <div class="auth-field">
          <span class="auth-label">{{ copy('新成员加入策略（成员均需拥有 Tinadec 官方账号）', 'Member join policy (Official account required)') }}</span>
          <div class="auth-policy-pills" role="radiogroup">
            <button
              v-for="pol in (['open', 'invite_only', 'approval_required'] as const)"
              :key="pol"
              type="button"
              class="auth-policy-pill"
              :class="{ 'is-active': setupRegPolicy === pol }"
              :data-testid="`setup-official-policy-${pol}`"
              @click="setupRegPolicy = pol"
            >
              {{
                pol === 'open'
                  ? copy('开放加入', 'Open')
                  : pol === 'invite_only'
                    ? copy('仅限邀请', 'Invite only')
                    : copy('需审批', 'Approval')
              }}
            </button>
          </div>
        </div>

        <UiButton
          type="submit"
          variant="default"
          size="sm"
          class="auth-submit-btn auth-inline-btn"
          data-testid="setup-official-bind-btn"
          :disabled="busy"
        >
          <ShieldCheck :size="14" aria-hidden="true" />
          <span>{{ copy('登录 / 注册 Tinadec 官方账号并激活工作区', 'Sign in with Tinadec Official Account & Activate') }}</span>
        </UiButton>
      </form>

      <!-- Initial Setup Onboarding (Enterprise / Dev Local Auth) -->
      <form
        v-else-if="appGateState === 'setup'"
        class="auth-form"
        data-testid="setup-onboarding-form"
        @submit.prevent="submitSetup"
      >
        <div class="auth-head-block">
          <h1 class="auth-title">{{ copy('初始化自建工作区', 'Initialize your workspace') }}</h1>
          <p class="auth-subtitle">
            {{
              copy(
                '创建首位管理员账号和默认协作空间，所有数据将真实持久化到本地数据库。',
                'Create the owner account and initial space. All data persists directly in SQLite.',
              )
            }}
          </p>
        </div>

        <div v-if="formError" class="auth-alert auth-alert--error" role="alert" data-testid="setup-error">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ formError }}</span>
        </div>

        <div class="auth-field">
          <label class="auth-label" for="setup-ws-name">{{ copy('工作区名称', 'Workspace name') }}</label>
          <UiInput
            id="setup-ws-name"
            v-model="workspaceName"
            data-testid="setup-workspace-name"
            :placeholder="copy('例如：产品研发团队', 'e.g. Acme Engineering')"
          />
        </div>

        <div class="auth-field-grid">
          <div class="auth-field">
            <label class="auth-label" for="setup-admin-name">{{ copy('管理员昵称', 'Display name') }}</label>
            <UiInput
              id="setup-admin-name"
              v-model="adminDisplayName"
              data-testid="setup-admin-display-name"
              :placeholder="copy('例如：林晓', 'e.g. Alex Chen')"
            />
          </div>
          <div class="auth-field">
            <label class="auth-label" for="setup-admin-handle">{{ copy('管理员用户名', 'Handle') }}</label>
            <UiInput
              id="setup-admin-handle"
              v-model="adminHandle"
              data-testid="setup-admin-handle"
              placeholder="admin"
            />
          </div>
        </div>

        <div class="auth-field">
          <label class="auth-label" for="setup-admin-email">{{ copy('管理员邮箱', 'Admin email') }}</label>
          <UiInput
            id="setup-admin-email"
            v-model="adminEmail"
            type="email"
            data-testid="setup-admin-email"
            placeholder="admin@example.com"
          />
        </div>

        <div class="auth-field">
          <label class="auth-label" for="setup-admin-pw">{{ copy('管理员密码', 'Password') }}</label>
          <UiInput
            id="setup-admin-pw"
            v-model="adminPassword"
            type="password"
            data-testid="setup-admin-password"
            :placeholder="copy('至少 8 位密码', 'At least 8 characters')"
          />
        </div>

        <div class="auth-field">
          <span class="auth-label">{{ copy('新成员加入策略', 'Join policy') }}</span>
          <div class="auth-policy-pills" role="radiogroup">
            <button
              v-for="pol in (['open', 'invite_only', 'approval_required'] as const)"
              :key="pol"
              type="button"
              class="auth-policy-pill"
              :class="{ 'is-active': setupRegPolicy === pol }"
              :data-testid="`setup-policy-${pol}`"
              @click="setupRegPolicy = pol"
            >
              {{
                pol === 'open'
                  ? copy('开放注册', 'Open')
                  : pol === 'invite_only'
                    ? copy('仅限邀请', 'Invite only')
                    : copy('需审批', 'Approval')
              }}
            </button>
          </div>
        </div>

        <UiButton
          type="submit"
          variant="default"
          size="sm"
          class="auth-submit-btn auth-inline-btn"
          data-testid="setup-submit-btn"
          :disabled="busy"
        >
          <Rocket :size="14" aria-hidden="true" />
          <span>{{ busy ? copy('正在初始化…', 'Initializing…') : copy('创建工作区并进入', 'Create workspace') }}</span>
        </UiButton>
      </form>

      <!-- SelfHost Mandatory Official Account Login Gate -->
      <div
        v-else-if="officialAuthRequired"
        class="auth-form"
        data-testid="auth-official-only-panel"
      >
        <div class="auth-head-block">
          <span class="auth-invite-badge">
            <ShieldCheck :size="12" aria-hidden="true" />
            <span>{{ copy('一人一号 / Tinadec 官方统一身份', 'One Account / Tinadec Official Identity') }}</span>
          </span>
          <h1 class="auth-title">
            {{ copy(`登录到 ${setupStatus?.workspace_name || '工作区'}`, `Sign in to ${setupStatus?.workspace_name || 'Workspace'}`) }}
          </h1>
          <p class="auth-subtitle">
            {{
              copy(
                '加入或访问任何自部署工作区均需使用 Tinadec 官方账号。还没有账号？点击下方按钮可直接前往官方中心注册并自动返回。',
                'A Tinadec Official account is required to join or sign in to this self-hosted workspace. You can register on the official hub and return automatically.',
              )
            }}
          </p>
        </div>

        <div class="auth-server-banner">
          <Server :size="12" aria-hidden="true" />
          <span class="auth-server-url">{{ copy('官方中心：', 'Official Hub: ') }}{{ officialHubUrl }}</span>
        </div>

        <div v-if="formError || bootError" class="auth-alert auth-alert--error" role="alert" data-testid="auth-official-error">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ formError || bootError }}</span>
        </div>

        <div class="auth-field">
          <label class="auth-label" for="auth-official-invite">
            {{
              setupStatus?.registration_policy === 'invite_only'
                ? copy('成员邀请码（当前工作区仅限邀请加入）', 'Invite code (required for new members)')
                : copy('成员邀请码（如受邀加入可填写，老成员留空）', 'Invite code (optional for existing members)')
            }}
          </label>
          <UiInput
            id="auth-official-invite"
            v-model="officialInviteCode"
            data-testid="auth-official-invite-input"
            :placeholder="copy('例如：482910（已有成员可直接留空登录）', 'e.g. 482910 (leave empty if already a member)')"
          />
        </div>

        <UiButton
          type="button"
          variant="default"
          size="sm"
          class="auth-submit-btn auth-inline-btn"
          data-testid="auth-official-login-btn"
          :disabled="busy"
          @click="redirectToOfficialChannelLogin()"
        >
          <ShieldCheck :size="14" aria-hidden="true" />
          <span>{{ copy('使用 Tinadec 官方账号登录 / 注册', 'Continue with Tinadec Official Account') }}</span>
        </UiButton>
      </div>

      <!-- Official Hub GitHub-Only Unified Tinadec Account Gate -->
      <div
        v-else-if="isOfficialGitHubOnly"
        class="auth-form"
        data-testid="auth-github-only-panel"
      >
        <div class="auth-head-block">
          <span class="auth-invite-badge">
            <ShieldCheck :size="12" aria-hidden="true" />
            <span>{{ copy('Tinadec 官方人工智能账号', 'Tinadec Official AI Account') }}</span>
          </span>
          <h1 class="auth-title">
            {{
              pendingOfficialHandoff
                ? copy('使用 GitHub 登录并授权访问', 'Sign in with GitHub to Authorize')
                : copy('登录或注册 Tinadec 官方账号', 'Sign in or Register with GitHub')
            }}
          </h1>
          <p class="auth-subtitle">
            {{
              pendingOfficialHandoff
                ? copy(
                    `授权完成后将自动返回 ${pendingOfficialHandoff.returnTo}，密码与 GitHub 密钥不会离开官方中心。`,
                    `You will return automatically to ${pendingOfficialHandoff.returnTo} once authorized.`,
                  )
                : copy(
                    '一个 Tinadec 官方账号通行 TinadecOffice 桌面端、官方云与所有自部署工作区。首次授权将自动创建账号并同步你的 GitHub 头像。',
                    'One Tinadec Official account works across TinadecOffice, Official Cloud, and all self-hosted workspaces. First sign-in automatically creates your account and syncs your GitHub avatar.',
                  )
            }}
          </p>
        </div>

        <div v-if="pendingOfficialHandoff" class="auth-server-banner">
          <Server :size="12" aria-hidden="true" />
          <span class="auth-server-url">{{ pendingOfficialHandoff.returnTo }}</span>
        </div>

        <div v-if="formError || bootError" class="auth-alert auth-alert--error" role="alert" data-testid="auth-github-error">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ formError || bootError }}</span>
        </div>

        <UiButton
          type="button"
          variant="default"
          size="sm"
          class="auth-submit-btn auth-inline-btn"
          data-testid="auth-github-login-btn"
          :disabled="busy"
          @click="redirectToOfficialGitHubLogin"
        >
          <ShieldCheck :size="14" aria-hidden="true" />
          <span>{{ copy('使用 GitHub 登录 / 注册 Tinadec 账号', 'Continue with GitHub') }}</span>
        </UiButton>
      </div>

      <!-- Authenticated Gate: Sign In / Register / Invite Join (Official Hub or Enterprise Local Auth) -->
      <div v-else class="auth-tabs-container" data-testid="auth-panel">
        <div
          v-if="githubAuthEnabled && !isOfficialGitHubOnly"
          class="auth-form"
          data-testid="auth-github-hybrid-bar"
        >
          <UiButton
            type="button"
            variant="default"
            size="sm"
            class="auth-submit-btn auth-inline-btn"
            data-testid="auth-github-hybrid-btn"
            :disabled="busy"
            @click="redirectToOfficialGitHubLogin"
          >
            <ShieldCheck :size="14" aria-hidden="true" />
            <span>{{ copy('使用 GitHub 登录 / 注册 Tinadec 账号', 'Continue with GitHub') }}</span>
          </UiButton>
        </div>
        <div
          v-if="isOfficialHub && pendingOfficialHandoff"
          class="auth-alert auth-alert--ok"
          role="status"
          data-testid="official-handoff-auth-banner"
        >
          <ShieldCheck :size="14" aria-hidden="true" />
          <span>
            {{
              pendingOfficialHandoff.intent === 'setup_bind'
                ? copy(`请登录或注册 Tinadec 官方账号，以激活自部署实例 ${pendingOfficialHandoff.returnTo}`, `Sign in or register your Tinadec Official account to activate ${pendingOfficialHandoff.returnTo}`)
                : copy(`请登录或注册 Tinadec 官方账号，以继续访问 ${pendingOfficialHandoff.returnTo}`, `Sign in or register your Tinadec Official account to continue to ${pendingOfficialHandoff.returnTo}`)
            }}
          </span>
        </div>
        <div class="auth-tab-bar" role="tablist">
          <button
            type="button"
            role="tab"
            class="auth-tab-btn"
            :class="{ 'is-active': authTab === 'login' }"
            :aria-selected="authTab === 'login'"
            data-testid="auth-tab-login"
            @click="authTab = 'login'; formError = ''"
          >
            <LogIn :size="13" aria-hidden="true" />
            <span>{{ copy('登录', 'Sign in') }}</span>
          </button>
          <button
            type="button"
            role="tab"
            class="auth-tab-btn"
            :class="{ 'is-active': authTab === 'register' }"
            :aria-selected="authTab === 'register'"
            data-testid="auth-tab-register"
            @click="authTab = 'register'; formError = ''"
          >
            <UserPlus :size="13" aria-hidden="true" />
            <span>{{ copy('注册', 'Register') }}</span>
          </button>
          <button
            type="button"
            role="tab"
            class="auth-tab-btn"
            :class="{ 'is-active': authTab === 'invite' }"
            :aria-selected="authTab === 'invite'"
            data-testid="auth-tab-invite"
            @click="authTab = 'invite'; formError = ''"
          >
            <Ticket :size="13" aria-hidden="true" />
            <span>{{ copy('邀请码加入', 'Invite code') }}</span>
          </button>
        </div>

        <div v-if="formError" class="auth-alert auth-alert--error" role="alert" data-testid="auth-error">
          <AlertCircle :size="14" aria-hidden="true" />
          <span>{{ formError }}</span>
        </div>
        <div v-if="formSuccess" class="auth-alert auth-alert--ok" role="status">
          <CheckCircle2 :size="14" aria-hidden="true" />
          <span>{{ formSuccess }}</span>
        </div>

        <!-- Tab 1: Sign In -->
        <form v-if="authTab === 'login'" class="auth-form" data-testid="auth-login-form" @submit.prevent="submitLogin">
          <div class="auth-field">
            <label class="auth-label" for="auth-login-id">{{ copy('用户名或邮箱', 'Handle or email') }}</label>
            <UiInput
              id="auth-login-id"
              v-model="loginIdentifier"
              data-testid="auth-login-identifier"
              :placeholder="copy('输入用户名或邮箱', 'Enter handle or email')"
            />
          </div>
          <div class="auth-field">
            <label class="auth-label" for="auth-login-pw">{{ copy('密码', 'Password') }}</label>
            <UiInput
              id="auth-login-pw"
              v-model="loginPassword"
              type="password"
              data-testid="auth-login-password"
              :placeholder="copy('输入密码', 'Enter password')"
            />
          </div>
          <UiButton
            type="submit"
            variant="default"
            size="sm"
            class="auth-submit-btn auth-inline-btn"
            data-testid="auth-login-submit"
            :disabled="busy"
          >
            <KeyRound :size="14" aria-hidden="true" />
            <span>{{ busy ? copy('正在登录…', 'Signing in…') : copy('登录进入工作区', 'Sign in') }}</span>
          </UiButton>
        </form>

        <!-- Tab 2: Register -->
        <form
          v-else-if="authTab === 'register'"
          class="auth-form"
          data-testid="auth-register-form"
          @submit.prevent="submitRegister"
        >
          <p class="auth-policy-hint">
            {{ copy('当前策略：', 'Policy: ') }}<strong>{{ registrationPolicyLabel }}</strong>
          </p>
          <div class="auth-field-grid">
            <div class="auth-field">
              <label class="auth-label" for="auth-reg-name">{{ copy('昵称', 'Display name') }}</label>
              <UiInput
                id="auth-reg-name"
                v-model="regDisplayName"
                data-testid="auth-reg-display-name"
                :placeholder="copy('你的名字', 'Your name')"
              />
            </div>
            <div class="auth-field">
              <label class="auth-label" for="auth-reg-handle">{{ copy('用户名', 'Handle') }}</label>
              <UiInput
                id="auth-reg-handle"
                v-model="regHandle"
                data-testid="auth-reg-handle"
                placeholder="alice"
              />
            </div>
          </div>
          <div class="auth-field">
            <label class="auth-label" for="auth-reg-email">{{ copy('邮箱', 'Email') }}</label>
            <UiInput
              id="auth-reg-email"
              v-model="regEmail"
              type="email"
              data-testid="auth-reg-email"
              placeholder="alice@example.com"
            />
          </div>
          <div class="auth-field">
            <label class="auth-label" for="auth-reg-pw">{{ copy('密码', 'Password') }}</label>
            <UiInput
              id="auth-reg-pw"
              v-model="regPassword"
              type="password"
              data-testid="auth-reg-password"
              :placeholder="copy('设置密码', 'Create a password')"
            />
          </div>
          <UiButton
            type="submit"
            variant="default"
            size="sm"
            class="auth-submit-btn auth-inline-btn"
            data-testid="auth-reg-submit"
            :disabled="busy"
          >
            <UserPlus :size="14" aria-hidden="true" />
            <span>{{ busy ? copy('正在注册…', 'Creating account…') : copy('注册并进入', 'Create account') }}</span>
          </UiButton>
        </form>

        <!-- Tab 3: Invite-Code Join -->
        <form
          v-else
          class="auth-form"
          data-testid="auth-invite-form"
          @submit.prevent="submitInviteRedeem"
        >
          <div class="auth-field">
            <label class="auth-label" for="auth-invite-code">{{ copy('6 位邀请码或令牌', '6-digit invite code or token') }}</label>
            <div class="auth-invite-lookup-row">
              <UiInput
                id="auth-invite-code"
                v-model="inviteCodeInput"
                data-testid="auth-invite-code-input"
                :placeholder="copy('例如：482910', 'e.g. 482910')"
                @blur="lookupInvitePreview"
              />
              <UiButton
                type="button"
                variant="outline"
                size="sm"
                class="auth-inline-btn"
                data-testid="auth-invite-preview-btn"
                :disabled="invitePreviewLoading || !inviteCodeInput.trim()"
                @click="lookupInvitePreview"
              >
                <span>{{ invitePreviewLoading ? '…' : copy('验证', 'Verify') }}</span>
              </UiButton>
            </div>
          </div>

          <div
            v-if="invitePreview && invitePreview.valid"
            class="auth-invite-preview-card"
            data-testid="auth-invite-preview-card"
          >
            <div class="auth-invite-preview-head">
              <strong>{{ invitePreview.space_name || invitePreview.channel_name || copy('协作空间', 'Workspace') }}</strong>
              <span class="auth-invite-role-pill">{{ formatRoleLabel(invitePreview.default_role || 'member', isZh) }}</span>
            </div>
            <p class="auth-invite-preview-meta">
              {{
                copy(
                  `由 ${invitePreview.inviter_name || invitePreview.inviter_handle || '管理员'} 邀请加入`,
                  `Invited by ${invitePreview.inviter_name || invitePreview.inviter_handle || 'Admin'}`,
                )
              }}
              <template v-if="invitePreview.require_approval">
                {{ copy('，需管理员审核', ', approval required') }}
              </template>
            </p>
          </div>
          <p v-else-if="invitePreviewError" class="auth-invite-error" data-testid="auth-invite-preview-error">
            {{ invitePreviewError }}
          </p>

          <div class="auth-field-grid">
            <div class="auth-field">
              <label class="auth-label" for="auth-inv-name">{{ copy('昵称', 'Display name') }}</label>
              <UiInput
                id="auth-inv-name"
                v-model="inviteDisplayName"
                data-testid="auth-invite-display-name"
                :placeholder="copy('你的名字', 'Your name')"
              />
            </div>
            <div class="auth-field">
              <label class="auth-label" for="auth-inv-handle">{{ copy('用户名', 'Handle') }}</label>
              <UiInput
                id="auth-inv-handle"
                v-model="inviteHandle"
                data-testid="auth-invite-handle"
                placeholder="bob"
              />
            </div>
          </div>
          <div class="auth-field-grid">
            <div class="auth-field">
              <label class="auth-label" for="auth-inv-email">{{ copy('邮箱', 'Email') }}</label>
              <UiInput
                id="auth-inv-email"
                v-model="inviteEmail"
                type="email"
                data-testid="auth-invite-email"
                placeholder="bob@example.com"
              />
            </div>
            <div class="auth-field">
              <label class="auth-label" for="auth-inv-pw">{{ copy('密码', 'Password') }}</label>
              <UiInput
                id="auth-inv-pw"
                v-model="invitePassword"
                type="password"
                data-testid="auth-invite-password"
                :placeholder="copy('设置密码', 'Password')"
              />
            </div>
          </div>

          <UiButton
            type="submit"
            variant="default"
            size="sm"
            class="auth-submit-btn auth-inline-btn"
            data-testid="auth-invite-submit"
            :disabled="busy"
          >
            <Ticket :size="14" aria-hidden="true" />
            <span>{{ busy ? copy('正在加入…', 'Joining…') : copy('接受邀请并加入', 'Accept invite & join') }}</span>
          </UiButton>
        </form>
      </div>
    </div>
  </div>
</template>

<style scoped>
.auth-gate-shell {
  height: 100vh;
  height: 100dvh;
  width: 100%;
  overflow-y: auto;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px 16px;
  background: var(--bg-primary);
  color: var(--text-primary);
}

.auth-gate-card {
  width: min(440px, 100%);
  margin: auto 0;
  padding: 24px;
  border-radius: 16px;
  border: 1px solid var(--border-card);
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.auth-gate-brand {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  text-align: center;
}

.auth-brand-mark {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 9px;
  color: var(--text-primary);
  white-space: nowrap;
}

.auth-brand-mark :deep(svg) {
  flex-shrink: 0;
}

.auth-brand-sub {
  font-size: 12px;
  color: var(--text-muted);
}

.auth-state-block {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
  text-align: center;
  padding: 12px 4px;
}

.auth-offline-icon {
  width: 44px;
  height: 44px;
  border-radius: 12px;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--surface-hover);
  color: var(--text-primary);
  border: 1px solid var(--border-card);
}

.auth-spin {
  animation: authSpin 1s linear infinite;
  color: var(--text-muted);
}

@keyframes authSpin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

.auth-state-title,
.auth-title {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
  color: var(--text-primary);
}

.auth-subtitle {
  margin: 0;
  font-size: 12.5px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.auth-head-block {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.auth-tabs-container {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.auth-tab-bar {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 4px;
  padding: 4px;
  border-radius: 10px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
}

.auth-tab-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 30px;
  padding: 0 8px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color 120ms ease, color 120ms ease;
}

.auth-tab-btn svg {
  flex-shrink: 0;
}

.auth-tab-btn.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  box-shadow: var(--shadow-card-subtle);
}

.auth-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.auth-field-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.auth-field {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.auth-label {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
}

.auth-policy-pills {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 6px;
}

.auth-policy-pill {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  height: 30px;
  padding: 0 8px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
}

.auth-policy-pill.is-active {
  border-color: var(--accent-primary);
  background: var(--surface-selected);
  color: var(--text-primary);
  font-weight: 600;
}

.auth-policy-hint {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}

.auth-invite-lookup-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  gap: 8px;
}

.auth-invite-preview-card {
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.auth-invite-preview-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 13px;
}

.auth-invite-role-pill {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  padding: 2px 7px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 10.5px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.auth-invite-preview-meta {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}

.auth-invite-error {
  margin: 0;
  font-size: 12px;
  color: var(--text-error);
}

.auth-alert {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 7px;
  padding: 8px 10px;
  border-radius: 8px;
  font-size: 12px;
}

.auth-alert svg {
  flex-shrink: 0;
}

.auth-alert--error {
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
}

.auth-alert--ok {
  background: color-mix(in srgb, var(--accent-success) 12%, transparent);
  color: var(--text-primary);
}

.auth-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 6px;
  white-space: nowrap;
}

.auth-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.auth-submit-btn {
  width: 100%;
  margin-top: 2px;
}

.auth-row-actions {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  gap: 8px;
}

.auth-invite-landing {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.auth-invite-hero {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 14px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.auth-invite-hero-top {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.auth-invite-badge,
.auth-invite-members {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.auth-invite-badge svg,
.auth-invite-members svg {
  flex-shrink: 0;
}

.auth-invite-meta-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.auth-landing-mode-bar {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 4px;
  padding: 4px;
  border-radius: 10px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
}

.auth-link-back {
  align-self: center;
  border: 0;
  background: transparent;
  color: var(--text-muted);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
  padding: 4px 8px;
  border-radius: 6px;
}

.auth-link-back:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}

.auth-gate-shell.is-desktop-shell {
  padding-top: 48px;
}

.auth-desktop-drag-bar {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  height: 36px;
  -webkit-app-region: drag;
  z-index: 5;
}

.auth-gate-card {
  -webkit-app-region: no-drag;
}

.auth-server-banner {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 6px;
  margin-top: 4px;
  padding: 3px 9px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  font-size: 11px;
  color: var(--text-secondary);
  max-width: 100%;
}

.auth-server-banner svg {
  flex-shrink: 0;
}

.auth-server-url {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: var(--font-mono, ui-monospace, monospace);
}

.auth-server-switch {
  flex: none;
  border: 0;
  background: transparent;
  color: var(--text-primary);
  font: inherit;
  font-weight: 600;
  cursor: pointer;
  padding: 0 2px;
}

.auth-connect-note {
  margin: 2px 0 0;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text-muted);
}

.auth-connect-quick-row {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  gap: 6px;
}

.auth-onboarding-wizard {
  gap: 12px;
}

.auth-onboarding-head {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.auth-onboarding-badges {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.auth-platform-pill,
.auth-step-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 500;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
}

.auth-step-pill {
  color: var(--text-muted);
}

.auth-preset-section {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.auth-section-caption {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
}

.auth-preset-grid {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.auth-preset-card {
  display: flex;
  flex-direction: column;
  gap: 3px;
  width: 100%;
  text-align: left;
  padding: 9px 11px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-primary);
  cursor: pointer;
  transition: border-color 140ms ease, background 140ms ease;
}

.auth-preset-card:hover {
  background: var(--surface-hover);
  border-color: var(--text-muted);
}

.auth-preset-card.is-selected {
  border-color: var(--accent-primary);
  background: color-mix(in srgb, var(--accent-primary) 9%, var(--surface-section));
}

.auth-preset-card-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.auth-preset-card-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.auth-preset-card-url {
  font-size: 11px;
  font-family: var(--font-mono, ui-monospace, monospace);
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 55%;
}

.auth-preset-card-desc {
  font-size: 11.5px;
  color: var(--text-secondary);
  line-height: 1.4;
}

.auth-probe-box {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 9px 11px;
  border-radius: 10px;
  border: 1px solid var(--border-card);
  font-size: 12px;
}

.auth-probe-box--ok {
  background: color-mix(in srgb, var(--accent-success) 11%, transparent);
  border-color: color-mix(in srgb, var(--accent-success) 35%, var(--border-card));
  color: var(--text-primary);
}

.auth-probe-box--warn {
  background: color-mix(in srgb, var(--accent-warning) 12%, transparent);
  border-color: color-mix(in srgb, var(--accent-warning) 35%, var(--border-card));
  color: var(--text-primary);
}

.auth-probe-head {
  display: flex;
  align-items: center;
  gap: 6px;
  font-weight: 600;
}

.auth-probe-title {
  font-size: 12px;
}

.auth-probe-desc {
  margin: 0;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text-secondary);
  word-break: break-word;
}

.auth-onboarding-actions {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr);
  gap: 8px;
}

.auth-onboarding-connect-btn {
  width: 100%;
}

.auth-deploy-hints {
  border: 1px solid var(--border-card);
  border-radius: 10px;
  background: var(--surface-section);
  overflow: hidden;
}

.auth-hints-toggle {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 11px;
  border: 0;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 11.5px;
  font-weight: 500;
  cursor: pointer;
}

.auth-hints-toggle:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}

.auth-hints-body {
  display: flex;
  flex-direction: column;
  gap: 9px;
  padding: 0 11px 10px;
}

.auth-hint-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.auth-hint-label {
  font-size: 11px;
  line-height: 1.4;
  color: var(--text-muted);
}

.auth-code-row {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 5px 7px;
  border-radius: 7px;
  border: 1px solid var(--border-card);
  background: var(--bg-primary);
}

.auth-code-line {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: var(--font-mono, ui-monospace, monospace);
  font-size: 11px;
  color: var(--text-primary);
}

.auth-copy-btn {
  flex: none;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 7px;
  border-radius: 6px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
  color: var(--text-secondary);
  font: inherit;
  font-size: 11px;
  cursor: pointer;
}

.auth-copy-btn:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}

.auth-offline-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

@media (max-width: 520px) {
  .auth-field-grid,
  .auth-policy-pills,
  .auth-onboarding-actions {
    grid-template-columns: 1fr;
  }
}
</style>
