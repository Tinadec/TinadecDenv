<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  AlertCircle,
  CheckCircle2,
  Clock,
  ExternalLink,
  Globe,
  KeyRound,
  Link2,
  LogIn,
  Plus,
  Search,
  Server,
  ShieldCheck,
  Ticket,
  UserPlus,
  Users,
  X,
} from '@lucide/vue'
import { UiButton, UiInput, UiSelectField } from '@denv/tinadec-ui/ui'
import {
  activeChannelEntry,
  buildRegistryEntryId,
  parseJoinInput,
  upsertJoinedChannel,
  type ChannelHostMode,
} from '../lib/channelRegistry'
import { officialAccount } from '../lib/client'
import {
  createOfficialChannel,
  getAuthMe,
  getSetupStatus,
  postAuthLogin,
  postAuthOfficialExchange,
  postAuthRegister,
  postOfficialCloudWorkspace,
  postOfficialHandoffCreate,
  previewInvite,
  redeemInvite,
  type InvitePreviewDto,
  type SetupStatusDto,
} from '../lib/realApi'
import { setupStatus } from '../lib/sessionBoot'
import { useWorkspaceStore } from '../stores/workspace'

const props = defineProps<{
  open: boolean
  initialInput?: string
}>()

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'joined', entryId: string): void
}>()

const { locale } = useI18n()
const workspace = useWorkspaceStore()
const isZh = computed(() => String(locale.value).toLowerCase().startsWith('zh'))
const copy = (zh: string, en: string) => (isZh.value ? zh : en)

type ModalTab = 'join' | 'create'
type JoinAuthMode = 'register' | 'login'

const activeTab = ref<ModalTab>('join')
const rawInput = ref('')
const joinAuthMode = ref<JoinAuthMode>('register')

const previewLoading = ref(false)
const previewError = ref('')
const invitePreview = ref<InvitePreviewDto | null>(null)
const serverPreview = ref<SetupStatusDto | null>(null)
const resolvedServerUrl = ref('')
const resolvedInviteCode = ref('')
const useLocalAccount = ref(false)
let joinRevision = 0

// Join credentials
const regDisplayName = ref('')
const regHandle = ref('')
const regEmail = ref('')
const regPassword = ref('')
const loginIdentifier = ref('')
const loginPassword = ref('')

// Create official channel form
const createName = ref('')
const createDesc = ref('')
const createStyle = ref<'bubble' | 'compact'>('compact')

const submitting = ref(false)
const submitError = ref('')
const pendingApprovalMessage = ref('')

const isOfficialHubHost = computed(
  () =>
    setupStatus.value?.host_mode === 'official_cloud' ||
    setupStatus.value?.host_mode === 'official',
)
const isOfficialActive = computed(
  () =>
    Boolean(officialAccount.value) ||
    isOfficialHubHost.value ||
    activeChannelEntry.value?.hostMode === 'official',
)
const mixedContentLanUrl = ref('')
const canUseLocalAuth = computed(() => previewHostMode.value !== 'selfhost' ||
  (!serverPreview.value?.official_auth_required && serverPreview.value?.allow_local_auth !== false))
const canUseOfficialOneClickJoin = computed(() => Boolean(
  officialAccount.value && previewHostMode.value === 'selfhost' &&
  resolvedServerUrl.value && serverPreview.value?.official_url?.trim(),
))

const styleOptions = computed(() => [
  { value: 'compact', label: copy('紧凑模式', 'Compact') },
  { value: 'bubble', label: copy('气泡模式', 'Bubble') },
])

const previewTitle = computed(() => {
  if (invitePreview.value) {
    return (
      invitePreview.value.channel_name ||
      invitePreview.value.space_name ||
      copy('协作频道', 'Channel')
    )
  }
  if (serverPreview.value) {
    return serverPreview.value.channel_name || copy('自建频道', 'Self-hosted Channel')
  }
  return ''
})

const previewDesc = computed(() => {
  return invitePreview.value?.description || serverPreview.value?.description || ''
})

const previewMemberCount = computed(() => {
  return invitePreview.value?.member_count ?? serverPreview.value?.member_count ?? null
})

const previewHostMode = computed<ChannelHostMode>(() => {
  const mode = invitePreview.value?.host_mode || serverPreview.value?.host_mode
  return mode === 'official_cloud' || mode === 'official' ? 'official' : 'selfhost'
})

const previewRequireApproval = computed(() => {
  if (invitePreview.value) return Boolean(invitePreview.value.require_approval)
  if (serverPreview.value) {
    return Boolean(
      serverPreview.value.require_approval ||
        serverPreview.value.registration_policy === 'approval_required',
    )
  }
  return false
})

const hasValidPreview = computed(() => Boolean(invitePreview.value?.valid ?? serverPreview.value?.initialized))

function clearPreview(): void {
  joinRevision++
  useLocalAccount.value = false
  mixedContentLanUrl.value = ''
  joinAuthMode.value = 'register'
  previewLoading.value = false
  previewError.value = ''
  invitePreview.value = null
  serverPreview.value = null
  resolvedServerUrl.value = ''
  resolvedInviteCode.value = ''
  submitError.value = ''
  pendingApprovalMessage.value = ''
  regDisplayName.value = ''
  regHandle.value = ''
  regEmail.value = ''
  regPassword.value = ''
  loginIdentifier.value = ''
  loginPassword.value = ''
}

watch(rawInput, clearPreview, { flush: 'sync' })

async function handlePreview(): Promise<void> {
  if (submitting.value || previewLoading.value) return
  clearPreview()
  const revision = joinRevision
  const parsed = parseJoinInput(rawInput.value)

  if (parsed.kind === 'empty') {
    previewError.value = copy(
      '请输入邀请链接、6 位邀请码或自部署服务端地址（如 https://team.example.com）',
      'Enter an invite URL, 6-digit invite code, or self-hosted server URL',
    )
    return
  }

  // Detect browser Mixed Content (HTTPS official web -> plain HTTP LAN selfhost)
  if (
    typeof window !== 'undefined' &&
    window.location.protocol === 'https:' &&
    parsed.serverUrl.toLowerCase().startsWith('http://')
  ) {
    mixedContentLanUrl.value = parsed.serverUrl
    previewError.value = copy(
      '浏览器安全策略禁止从 HTTPS 官方站直连局域网明文 HTTP 服务器。你可以直接新开标签页打开该内网地址，或为该自部署实例配置 Cloudflare Tunnel / Tailscale HTTPS 域名后即可在官网左侧栏无缝直连。',
      'Browsers block HTTPS pages from connecting directly to plain HTTP LAN servers. Open the LAN server directly, or expose it via Cloudflare Tunnel / Tailscale HTTPS to connect inline.',
    )
    return
  }

  previewLoading.value = true
  try {
    const baseUrl = parsed.serverUrl
    const invite = parsed.kind === 'server_url' ? null : await previewInvite(parsed.code, baseUrl)
    if (revision !== joinRevision) return
    if (invite && !invite.valid) {
      previewError.value = invite.reason || copy('邀请码无效、已用完或已过期', 'Invite code is invalid or expired')
      return
    }
    // The target, not the current workspace, determines which accounts can join.
    const status = !invite || invite.host_mode === 'selfhost' ? await getSetupStatus({ baseUrl }) : null
    if (revision !== joinRevision) return
    if (status && !status.initialized) {
      previewError.value = copy(
        '该服务端尚未初始化，请先访问该节点完成初始化向导。',
        'This server is not initialized yet. Open it directly to run setup.',
      )
      return
    }
    serverPreview.value = status
    invitePreview.value = invite
    resolvedServerUrl.value = baseUrl
    resolvedInviteCode.value = parsed.code
  } catch (err: unknown) {
    if (revision !== joinRevision) return
    previewError.value =
      err instanceof Error
        ? err.message
        : copy('无法连接目标服务端，请检查地址与网络。', 'Failed to reach target server.')
  } finally {
    if (revision === joinRevision) previewLoading.value = false
  }
}

async function finalizeJoinedServer(params: {
  baseUrl: string
  accessToken: string
  refreshToken: string
  userId: string
  handle: string
  displayName: string
  channelId?: string
  channelName?: string
  description?: string
  spaceId?: string
  hostMode: ChannelHostMode
}): Promise<void> {
  const revision = joinRevision
  let finalChannelId = params.channelId || ''
  let finalChannelName = params.channelName || ''
  let finalDesc = params.description || ''
  let finalHandle = params.handle
  let finalDisplayName = params.displayName

  try {
    const me = await getAuthMe(params.accessToken, params.baseUrl)
    finalChannelId = finalChannelId || me.channel_id || me.channel?.id || ''
    finalChannelName = finalChannelName || me.channel?.name || ''
    finalDesc = finalDesc || me.channel?.description || ''
    finalHandle = me.user.handle || finalHandle
    finalDisplayName = me.user.display_name || finalDisplayName
  } catch {
    // Keep values returned by auth/redeem response
  }

  if (revision !== joinRevision) return
  const entry = upsertJoinedChannel({
    id: buildRegistryEntryId(params.hostMode, params.baseUrl, finalChannelId),
    name: finalChannelName || previewTitle.value || copy('协作频道', 'Channel'),
    description: finalDesc || previewDesc.value || '',
    hostMode: params.hostMode,
    baseUrl: params.baseUrl,
    channelId: finalChannelId,
    spaceId: params.spaceId || finalChannelId,
    accessToken: params.accessToken,
    refreshToken: params.refreshToken,
    userId: params.userId,
    handle: finalHandle,
    displayName: finalDisplayName,
    online: true,
    lastError: null,
    unreadCount: 0,
  })

  await workspace.switchChannelEntry(entry.id)
  if (revision !== joinRevision) return
  emit('joined', entry.id)
  emit('close')
}

async function handleJoinSubmit(): Promise<void> {
  if (submitting.value || !hasValidPreview.value || !canUseLocalAuth.value) return
  const revision = joinRevision
  submitError.value = ''
  pendingApprovalMessage.value = ''

  const targetBaseUrl = resolvedServerUrl.value
  const hostMode = previewHostMode.value

  if (joinAuthMode.value === 'register') {
    if (!regHandle.value.trim() || !regEmail.value.trim() || !regPassword.value) {
      submitError.value = copy('请填写用户名、邮箱和密码', 'Please fill in handle, email, and password')
      return
    }
  } else {
    if (!loginIdentifier.value.trim() || !loginPassword.value) {
      submitError.value = copy('请输入已有账号/邮箱与密码', 'Enter your handle/email and password')
      return
    }
  }

  submitting.value = true
  try {
    if (invitePreview.value) {
      const code = resolvedInviteCode.value
      if (joinAuthMode.value === 'register') {
        const res = await redeemInvite(
          {
            code_or_token: code,
            handle: regHandle.value.trim(),
            email: regEmail.value.trim(),
            password: regPassword.value,
            display_name: regDisplayName.value.trim() || regHandle.value.trim(),
          },
          { baseUrl: targetBaseUrl, token: null },
        )
        if (revision !== joinRevision) return
        if (res.pending_approval || res.status === 'pending_approval') {
          pendingApprovalMessage.value = copy(
            '加入申请已提交，待该频道管理员审批通过后即可登录进入。',
            'Join request submitted. You can enter once an admin approves it.',
          )
          return
        }
        if (!res.access_token || !res.user?.id) {
          throw new Error(copy('服务端未返回登录凭证，请切换为「登录已有账号」进入。', 'No auth token returned; try signing in.'))
        }
        await finalizeJoinedServer({
          baseUrl: targetBaseUrl,
          accessToken: res.access_token,
          refreshToken: res.refresh_token ?? '',
          userId: res.user.id,
          handle: res.user.handle || regHandle.value.trim(),
          displayName: res.user.display_name || regDisplayName.value.trim() || regHandle.value.trim(),
          channelId: res.channel?.id || invitePreview.value?.channel_id,
          channelName: res.channel?.name || previewTitle.value,
          description: res.channel?.description || previewDesc.value,
          spaceId: res.space_id || invitePreview.value?.space_id,
          hostMode,
        })
        return
      }

      // Existing account login + redeem invite
      const loginRes = await postAuthLogin(loginIdentifier.value.trim(), loginPassword.value, targetBaseUrl)
      if (revision !== joinRevision) return
      const redeemRes = await redeemInvite(
        { code_or_token: code },
        { baseUrl: targetBaseUrl, token: loginRes.access_token },
      )
      if (revision !== joinRevision) return
      if (redeemRes.pending_approval || redeemRes.status === 'pending_approval') {
        pendingApprovalMessage.value = copy(
          '加入申请已提交，待管理员审批通过后即可进入。',
          'Join request submitted and pending admin approval.',
        )
        return
      }
      await finalizeJoinedServer({
        baseUrl: targetBaseUrl,
        accessToken: redeemRes.access_token || loginRes.access_token,
        refreshToken: redeemRes.refresh_token || loginRes.refresh_token,
        userId: redeemRes.user?.id || loginRes.user.id,
        handle: loginRes.user.handle || loginIdentifier.value.trim(),
        displayName: loginRes.user.display_name || loginRes.user.handle || loginIdentifier.value.trim(),
        channelId: redeemRes.channel?.id || invitePreview.value?.channel_id,
        channelName: redeemRes.channel?.name || previewTitle.value,
        description: redeemRes.channel?.description || previewDesc.value,
        spaceId: redeemRes.space_id || invitePreview.value?.space_id,
        hostMode,
      })
      return
    }

    // Direct self-hosted server join (register or login)
    if (joinAuthMode.value === 'register') {
      const regRes = await postAuthRegister(
        {
          handle: regHandle.value.trim(),
          email: regEmail.value.trim(),
          password: regPassword.value,
          display_name: regDisplayName.value.trim() || regHandle.value.trim(),
        },
        targetBaseUrl,
      )
      if (revision !== joinRevision) return
      if (regRes.pending_approval) {
        pendingApprovalMessage.value = copy(
          '注册申请已提交，待该频道管理员审批通过后即可进入。',
          'Registration submitted and waiting for admin approval.',
        )
        return
      }
      if (!regRes.access_token || !regRes.user?.id) {
        throw new Error(copy('注册成功但未自动登录，请切换到「登录已有账号」。', 'Registered; please sign in.'))
      }
      await finalizeJoinedServer({
        baseUrl: targetBaseUrl,
        accessToken: regRes.access_token,
        refreshToken: regRes.refresh_token ?? '',
        userId: regRes.user.id,
        handle: regRes.user.handle || regHandle.value.trim(),
        displayName: regRes.user.display_name || regDisplayName.value.trim() || regHandle.value.trim(),
        channelId: serverPreview.value?.channel_id,
        channelName: serverPreview.value?.channel_name || previewTitle.value,
        description: serverPreview.value?.description,
        spaceId: serverPreview.value?.space_id,
        hostMode,
      })
      return
    }

    const loginRes = await postAuthLogin(loginIdentifier.value.trim(), loginPassword.value, targetBaseUrl)
    if (revision !== joinRevision) return
    await finalizeJoinedServer({
      baseUrl: targetBaseUrl,
      accessToken: loginRes.access_token,
      refreshToken: loginRes.refresh_token,
      userId: loginRes.user.id,
      handle: loginRes.user.handle || loginIdentifier.value.trim(),
      displayName: loginRes.user.display_name || loginRes.user.handle || loginIdentifier.value.trim(),
      channelId: serverPreview.value?.channel_id,
      channelName: serverPreview.value?.channel_name || previewTitle.value,
      description: serverPreview.value?.description,
      spaceId: serverPreview.value?.space_id,
      hostMode,
    })
  } catch (err: unknown) {
    if (revision !== joinRevision) return
    submitError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (revision === joinRevision) submitting.value = false
  }
}

async function handleOfficialSsoJoin(): Promise<void> {
  if (submitting.value || !canUseOfficialOneClickJoin.value) return
  const targetBaseUrl = resolvedServerUrl.value
  const revision = joinRevision
  const hub = officialAccount.value
  if (!targetBaseUrl || !hub) return

  submitting.value = true
  submitError.value = ''
  pendingApprovalMessage.value = ''
  try {
    const handoff = await postOfficialHandoffCreate(
      {
        intent: 'channel_login',
        return_to: targetBaseUrl,
        channel_id: invitePreview.value?.channel_id || serverPreview.value?.channel_id || undefined,
        invite_code: resolvedInviteCode.value || undefined,
      },
      hub.baseUrl,
      hub.accessToken,
    )
    if (revision !== joinRevision) return
    const ex = await postAuthOfficialExchange(
      {
        code: handoff.code,
        invite_code: resolvedInviteCode.value || undefined,
      },
      targetBaseUrl,
    )
    if (revision !== joinRevision) return
    if (ex.status === 'pending_approval') {
      pendingApprovalMessage.value = copy(
        '加入申请已提交，待该自部署频道管理员审批通过后即可进入。',
        'Join request submitted. You can enter once an admin approves it.',
      )
      return
    }
    if (!ex.access_token || !ex.user?.id) {
      throw new Error(copy('目标自部署服务器未返回会话凭证', 'Target self-hosted server did not return a session token'))
    }
    await finalizeJoinedServer({
      baseUrl: targetBaseUrl,
      accessToken: ex.access_token,
      refreshToken: ex.refresh_token ?? '',
      userId: ex.user.id,
      handle: ex.user.handle || hub.user.handle || '',
      displayName: ex.user.display_name || hub.user.display_name || '',
      channelId: ex.channel?.id || invitePreview.value?.channel_id || serverPreview.value?.channel_id,
      channelName: ex.channel?.name || previewTitle.value,
      description: ex.channel?.description || previewDesc.value,
      spaceId: serverPreview.value?.space_id || invitePreview.value?.space_id,
      hostMode: 'selfhost',
    })
  } catch (err: unknown) {
    if (revision !== joinRevision) return
    submitError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (revision === joinRevision) submitting.value = false
  }
}

async function handleCreateOfficialChannel(): Promise<void> {
  if (submitting.value || !isOfficialActive.value) return
  const name = createName.value.trim()
  if (!name) {
    submitError.value = copy('请输入频道名称', 'Enter a channel name')
    return
  }

  submitting.value = true
  submitError.value = ''
  try {
    const hub = officialAccount.value
    if (hub) {
      const res = await postOfficialCloudWorkspace(
        {
          name,
          description: createDesc.value.trim() || undefined,
          default_chat_style: createStyle.value,
        },
        { baseUrl: hub.baseUrl, token: hub.accessToken },
      )
      const ch = res.channel
      const current = officialAccount.value
      if (!current || current.user.id !== hub.user.id || current.baseUrl !== hub.baseUrl) return
      const user = current.user
      const entry = upsertJoinedChannel({
        id: buildRegistryEntryId('official', current.baseUrl, ch.id),
        name: ch.name,
        description: ch.description ?? '',
        hostMode: 'official',
        baseUrl: current.baseUrl,
        channelId: ch.id,
        spaceId: ch.id,
        accessToken: current.accessToken,
        refreshToken: current.refreshToken,
        userId: user.id,
        handle: user?.handle || '',
        displayName: user?.display_name || user?.handle || '',
        online: true,
        lastError: null,
        unreadCount: 0,
      })
      await workspace.switchChannelEntry(entry.id)
      emit('joined', entry.id)
      emit('close')
      return
    }

    const active = activeChannelEntry.value
    if (!active) return
    const res = await createOfficialChannel(
      {
        name,
        description: createDesc.value.trim() || undefined,
        default_chat_style: createStyle.value,
      },
      { baseUrl: active.baseUrl, token: active.accessToken },
    )
    const entry = upsertJoinedChannel({
      id: buildRegistryEntryId('official', active.baseUrl, res.channel.id),
      name: res.channel.name,
      description: res.channel.description ?? '',
      hostMode: 'official',
      baseUrl: active.baseUrl,
      channelId: res.channel.id,
      spaceId: res.channel.id,
      accessToken: active.accessToken,
      refreshToken: active.refreshToken,
      userId: active.userId,
      handle: active.handle,
      displayName: active.displayName,
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    await workspace.switchChannelEntry(entry.id)
    emit('joined', entry.id)
    emit('close')
  } catch (err: unknown) {
    submitError.value = err instanceof Error ? err.message : String(err)
  } finally {
    submitting.value = false
  }
}

watch(() => props.open, (isOpen) => {
  clearPreview()
  submitting.value = false
  if (!isOpen) return
  activeTab.value = 'join'
  rawInput.value = props.initialInput?.trim() ?? ''
  createName.value = ''
  createDesc.value = ''
  createStyle.value = 'compact'
  if (rawInput.value) void handlePreview()
}, { immediate: true })
</script>

<template>
  <Teleport to="body">
    <Transition name="denv-modal-pop">
      <div
        v-if="open"
        class="jcm-backdrop"
        data-testid="join-channel-backdrop"
        @click.self="emit('close')"
      >
        <div
          class="jcm-card"
          role="dialog"
          aria-modal="true"
          aria-labelledby="join-channel-modal-title"
          data-testid="join-channel-modal"
        >
          <header class="jcm-head">
            <div class="jcm-head-title">
              <Server :size="16" aria-hidden="true" />
              <h2 id="join-channel-modal-title">{{ copy('加入或创建频道', 'Join or create a channel') }}</h2>
            </div>
            <button
              type="button"
              class="jcm-close-btn"
              :aria-label="copy('关闭', 'Close')"
              @click="emit('close')"
            >
              <X :size="15" aria-hidden="true" />
            </button>
          </header>

          <!-- Primary Tabs: Join Channel (default) / Create Channel -->
          <div class="jcm-tab-bar" role="tablist">
            <button
              type="button"
              role="tab"
              class="jcm-tab-btn"
              :class="{ 'is-active': activeTab === 'join' }"
              :aria-selected="activeTab === 'join'"
              data-testid="join-channel-tab-join"
              @click="activeTab = 'join'; submitError = ''"
            >
              <Link2 :size="13" aria-hidden="true" />
              <span>{{ copy('加入频道', 'Join channel') }}</span>
            </button>
            <button
              type="button"
              role="tab"
              class="jcm-tab-btn"
              :class="{ 'is-active': activeTab === 'create' }"
              :aria-selected="activeTab === 'create'"
              data-testid="join-channel-tab-create"
              @click="activeTab = 'create'; submitError = ''"
            >
              <Plus :size="13" aria-hidden="true" />
              <span>{{ copy('创建频道', 'Create channel') }}</span>
            </button>
          </div>

          <!-- TAB 1: Join Channel -->
          <div v-if="activeTab === 'join'" class="jcm-body" data-testid="join-channel-panel">
            <!-- Pending Approval result state -->
            <div
              v-if="pendingApprovalMessage"
              class="jcm-pending-box"
              data-testid="join-channel-pending-approval"
            >
              <Clock :size="20" aria-hidden="true" />
              <strong>{{ copy('申请已提交，等待管理员审批', 'Request submitted — pending approval') }}</strong>
              <p>{{ pendingApprovalMessage }}</p>
              <UiButton variant="default" size="sm" class="jcm-inline-btn" @click="emit('close')">
                <CheckCircle2 :size="13" aria-hidden="true" />
                <span>{{ copy('知道了', 'Got it') }}</span>
              </UiButton>
            </div>

            <template v-else>
              <p class="jcm-hint">
                {{
                  copy(
                    '支持粘贴邀请链接（#/invite/CODE）、6 位邀请码，或直接输入自建 denv-selfhost 地址（如 http://127.0.0.1:48900）。',
                    'Paste an invite URL (#/invite/CODE), 6-digit invite code, or direct self-hosted server URL.',
                  )
                }}
              </p>

              <div class="jcm-lookup-row">
                <UiInput
                  v-model="rawInput"
                  :disabled="submitting"
                  data-testid="join-channel-input"
                  :placeholder="copy('粘贴邀请链接 / 6 位邀请码 / 自建服务器地址…', 'Invite URL, 6-digit code, or https://host…')"
                  @keydown.enter.prevent="handlePreview"
                />
                <UiButton
                  type="button"
                  variant="outline"
                  size="sm"
                  class="jcm-inline-btn"
                  data-testid="join-channel-preview-btn"
                  :disabled="submitting || previewLoading || !rawInput.trim()"
                  @click="handlePreview"
                >
                  <Search :size="13" aria-hidden="true" />
                  <span>{{ previewLoading ? copy('解析中…', 'Checking…') : copy('解析预览', 'Preview') }}</span>
                </UiButton>
              </div>

              <div v-if="previewError" class="jcm-alert jcm-alert--error" role="alert" data-testid="join-channel-preview-error">
                <AlertCircle :size="14" aria-hidden="true" />
                <span>{{ previewError }}</span>
              </div>

              <div v-if="mixedContentLanUrl" class="jcm-footer" style="justify-content: flex-start; padding-top: 0">
                <a
                  :href="mixedContentLanUrl"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="jcm-inline-btn"
                  data-testid="join-lan-direct-open-link"
                >
                  <ExternalLink :size="13" aria-hidden="true" />
                  <span>{{ copy(`直接打开 ${mixedContentLanUrl}`, `Open ${mixedContentLanUrl}`) }}</span>
                </a>
              </div>

              <!-- Live Preview Card -->
              <section
                v-if="hasValidPreview"
                class="jcm-preview-card"
                data-testid="join-channel-preview-card"
              >
                <div class="jcm-preview-head">
                  <div class="jcm-preview-title-wrap">
                    <strong>{{ previewTitle }}</strong>
                    <span class="jcm-pill">
                      {{ previewHostMode === 'official' ? copy('官方云', 'Official') : copy('自建实例', 'Self-host') }}
                    </span>
                  </div>
                  <span v-if="previewMemberCount !== null" class="jcm-preview-members">
                    <Users :size="12" aria-hidden="true" />
                    <span>{{ copy(`${previewMemberCount} 位成员`, `${previewMemberCount} members`) }}</span>
                  </span>
                </div>
                <p v-if="previewDesc" class="jcm-preview-desc">{{ previewDesc }}</p>
                <div class="jcm-preview-meta">
                  <span v-if="invitePreview?.inviter_name || invitePreview?.inviter_handle" class="jcm-meta-chip">
                    <Ticket :size="11" aria-hidden="true" />
                    <span>
                      {{
                        copy(
                          `邀请人：${invitePreview.inviter_name || invitePreview.inviter_handle}`,
                          `Invited by ${invitePreview.inviter_name || invitePreview.inviter_handle}`,
                        )
                      }}
                    </span>
                  </span>
                  <span v-if="resolvedServerUrl" class="jcm-meta-chip">
                    <Globe :size="11" aria-hidden="true" />
                    <span>{{ resolvedServerUrl }}</span>
                  </span>
                  <span v-if="previewRequireApproval" class="jcm-meta-chip">
                    <ShieldCheck :size="11" aria-hidden="true" />
                    <span>{{ copy('加入需审批', 'Approval required') }}</span>
                  </span>
                </div>
              </section>

              <!-- 1-Click Unified Official Account SSO Join when signed into Official Hub -->
              <div
                v-if="hasValidPreview && canUseOfficialOneClickJoin && !useLocalAccount"
                class="jcm-auth-form"
                data-testid="join-channel-official-sso-panel"
              >
                <div v-if="submitError" class="jcm-alert jcm-alert--error" role="alert" data-testid="join-channel-submit-error">
                  <AlertCircle :size="14" aria-hidden="true" />
                  <span>{{ submitError }}</span>
                </div>
                <p class="jcm-lead" style="margin: 0">
                  {{
                    copy(
                      `将使用当前已登录的 Tinadec 官方账号（@${officialAccount?.user.handle || 'me'}）无缝连接该自部署服务器，数据直连该服务器，无需重新注册或输入密码。`,
                      `Connect directly to this self-hosted server using your signed-in Tinadec Official account (@${officialAccount?.user.handle || 'me'}).`,
                    )
                  }}
                </p>
                <UiButton v-if="canUseLocalAuth" type="button" variant="ghost" size="sm" :disabled="submitting"
                  @click="useLocalAccount = true; joinAuthMode = 'login'; submitError = ''">
                  {{ copy('改用此服务器的本地账号', 'Use a local account on this server') }}
                </UiButton>
                <div class="jcm-footer">
                  <UiButton type="button" variant="ghost" size="sm" @click="emit('close')">
                    {{ copy('取消', 'Cancel') }}
                  </UiButton>
                  <UiButton
                    type="button"
                    variant="default"
                    size="sm"
                    class="jcm-inline-btn"
                    data-testid="join-official-sso-btn"
                    :disabled="submitting"
                    @click="handleOfficialSsoJoin"
                  >
                    <ShieldCheck :size="13" aria-hidden="true" />
                    <span>
                      {{
                        submitting
                          ? copy('正在连接自部署服务器…', 'Connecting…')
                          : copy('使用当前官方账号一键加入', 'Join with Tinadec Account')
                      }}
                    </span>
                  </UiButton>
                </div>
              </div>

              <!-- 1-Step Register or Login inside the Modal (selfhost local-auth fallback) -->
              <form
                v-else-if="hasValidPreview && canUseLocalAuth"
                class="jcm-auth-form"
                data-testid="join-channel-auth-form"
                @submit.prevent="handleJoinSubmit"
              >
                <UiButton v-if="canUseOfficialOneClickJoin" type="button" variant="ghost" size="sm" :disabled="submitting"
                  @click="useLocalAccount = false; submitError = ''">
                  {{ copy('改用官方账号', 'Use Tinadec account') }}
                </UiButton>
                <div class="jcm-subtabs" role="tablist">
                  <button
                    type="button"
                    role="tab"
                    class="jcm-subtab"
                    :class="{ 'is-active': joinAuthMode === 'register' }"
                    data-testid="join-mode-register"
                    @click="joinAuthMode = 'register'; submitError = ''"
                  >
                    <UserPlus :size="12" aria-hidden="true" />
                    <span>{{ copy('注册新账号并加入', 'Register & join') }}</span>
                  </button>
                  <button
                    type="button"
                    role="tab"
                    class="jcm-subtab"
                    :class="{ 'is-active': joinAuthMode === 'login' }"
                    data-testid="join-mode-login"
                    @click="joinAuthMode = 'login'; submitError = ''"
                  >
                    <LogIn :size="12" aria-hidden="true" />
                    <span>{{ copy('登录已有账号并加入', 'Sign in & join') }}</span>
                  </button>
                </div>

                <div v-if="submitError" class="jcm-alert jcm-alert--error" role="alert" data-testid="join-channel-submit-error">
                  <AlertCircle :size="14" aria-hidden="true" />
                  <span>{{ submitError }}</span>
                </div>

                <template v-if="joinAuthMode === 'register'">
                  <div class="jcm-grid">
                    <div class="jcm-field">
                      <label class="jcm-label">{{ copy('昵称', 'Display name') }}</label>
                      <UiInput
                        v-model="regDisplayName"
                        data-testid="join-reg-display-name"
                        :placeholder="copy('你的名字', 'Your name')"
                      />
                    </div>
                    <div class="jcm-field">
                      <label class="jcm-label">{{ copy('用户名', 'Handle') }}</label>
                      <UiInput
                        v-model="regHandle"
                        data-testid="join-reg-handle"
                        placeholder="alice"
                      />
                    </div>
                  </div>
                  <div class="jcm-grid">
                    <div class="jcm-field">
                      <label class="jcm-label">{{ copy('邮箱', 'Email') }}</label>
                      <UiInput
                        v-model="regEmail"
                        type="email"
                        data-testid="join-reg-email"
                        placeholder="alice@example.com"
                      />
                    </div>
                    <div class="jcm-field">
                      <label class="jcm-label">{{ copy('密码', 'Password') }}</label>
                      <UiInput
                        v-model="regPassword"
                        type="password"
                        data-testid="join-reg-password"
                        :placeholder="copy('至少 8 位密码', 'Password')"
                      />
                    </div>
                  </div>
                </template>

                <template v-else>
                  <div class="jcm-grid">
                    <div class="jcm-field">
                      <label class="jcm-label">{{ copy('用户名或邮箱', 'Handle or email') }}</label>
                      <UiInput
                        v-model="loginIdentifier"
                        data-testid="join-login-identifier"
                        placeholder="admin@example.com"
                      />
                    </div>
                    <div class="jcm-field">
                      <label class="jcm-label">{{ copy('密码', 'Password') }}</label>
                      <UiInput
                        v-model="loginPassword"
                        type="password"
                        data-testid="join-login-password"
                        :placeholder="copy('输入密码', 'Password')"
                      />
                    </div>
                  </div>
                </template>

                <div class="jcm-footer">
                  <UiButton type="button" variant="ghost" size="sm" @click="emit('close')">
                    {{ copy('取消', 'Cancel') }}
                  </UiButton>
                  <UiButton
                    type="submit"
                    variant="default"
                    size="sm"
                    class="jcm-inline-btn"
                    data-testid="join-channel-submit-btn"
                    :disabled="submitting"
                  >
                    <KeyRound :size="13" aria-hidden="true" />
                    <span>
                      {{
                        submitting
                          ? copy('正在加入…', 'Joining…')
                          : copy('立即加入并进入频道', 'Join & open channel')
                      }}
                    </span>
                  </UiButton>
                </div>
              </form>
              <p v-else-if="hasValidPreview" class="jcm-hint" role="status">
                {{ copy('此服务器不支持本地登录，请先登录官方账号或联系服务器管理员。', 'Local sign-in is disabled. Sign in to Tinadec Official or contact the server administrator.') }}
              </p>
            </template>
          </div>

          <!-- TAB 2: Create Channel -->
          <div v-else class="jcm-body" data-testid="create-channel-panel">
            <!-- Official Cloud Mode: real channel creation -->
            <form
              v-if="isOfficialActive"
              class="jcm-auth-form"
              data-testid="official-create-channel-form"
              @submit.prevent="handleCreateOfficialChannel"
            >
              <div v-if="submitError" class="jcm-alert jcm-alert--error" role="alert">
                <AlertCircle :size="14" aria-hidden="true" />
                <span>{{ submitError }}</span>
              </div>

              <div class="jcm-field">
                <label class="jcm-label">{{ copy('频道名称', 'Channel name') }}</label>
                <UiInput
                  v-model="createName"
                  data-testid="create-channel-name-input"
                  :placeholder="copy('例如：产品研发中心', 'e.g. Product Engineering')"
                />
              </div>

              <div class="jcm-field">
                <label class="jcm-label">{{ copy('频道简介（可选）', 'Description (optional)') }}</label>
                <UiInput
                  v-model="createDesc"
                  data-testid="create-channel-desc-input"
                  :placeholder="copy('介绍这个频道的协作目标', 'What is this channel about?')"
                />
              </div>

              <div class="jcm-field">
                <label class="jcm-label">{{ copy('默认消息风格', 'Default message style') }}</label>
                <UiSelectField v-model="createStyle" :options="styleOptions" />
              </div>

              <div class="jcm-footer">
                <a
                  v-if="isOfficialHubHost"
                  href="/console/"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="jcm-inline-btn"
                  style="margin-right: auto; font-size: 12px; color: var(--text-secondary)"
                  data-testid="create-modal-open-console-link"
                >
                  <ExternalLink :size="12" aria-hidden="true" />
                  <span>{{ copy('前往开发者与部署控制台', 'Open Developer Console') }}</span>
                </a>
                <UiButton type="button" variant="ghost" size="sm" @click="emit('close')">
                  {{ copy('取消', 'Cancel') }}
                </UiButton>
                <UiButton
                  type="submit"
                  variant="default"
                  size="sm"
                  class="jcm-inline-btn"
                  data-testid="create-channel-submit-btn"
                  :disabled="submitting || !createName.trim()"
                >
                  <Plus :size="13" aria-hidden="true" />
                  <span>{{ submitting ? copy('创建中…', 'Creating…') : copy('创建官方云频道', 'Create cloud channel') }}</span>
                </UiButton>
              </div>
            </form>

            <!-- Self-host Mode: honest 1 selfhost = 1 channel architecture notice -->
            <div v-else class="jcm-selfhost-notice" data-testid="selfhost-create-channel-notice">
              <div class="jcm-notice-icon">
                <Server :size="20" aria-hidden="true" />
              </div>
              <h3>{{ copy('当前自部署服务端为单频道实例', 'Self-hosted servers are single-channel instances') }}</h3>
              <p>
                {{
                  copy(
                    '每个自部署节点对应一个独立频道。如需新增频道，可登录官方云账号创建，或通过「加入频道」接入其他自部署节点。',
                    'Each self-hosted server maps to one channel. Sign in to an official cloud server to create more, or connect another node via Join Channel.',
                  )
                }}
              </p>
              <div class="jcm-notice-actions">
                <UiButton
                  type="button"
                  variant="default"
                  size="sm"
                  class="jcm-inline-btn"
                  data-testid="selfhost-switch-to-join-btn"
                  @click="activeTab = 'join'"
                >
                  <Link2 :size="13" aria-hidden="true" />
                  <span>{{ copy('前往「加入频道」', 'Go to Join Channel') }}</span>
                </UiButton>
              </div>
            </div>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.jcm-backdrop {
  position: fixed;
  inset: 0;
  z-index: 95;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: color-mix(in srgb, #000000 36%, transparent);
  backdrop-filter: blur(4px);
}

.jcm-card {
  width: min(540px, 100%);
  max-height: 88vh;
  overflow-y: auto;
  padding: 18px 20px;
  border-radius: 14px;
  border: 1px solid var(--material-floating-border, var(--border-default));
  background: color-mix(in srgb, var(--bg-overlay, #ffffff) 96%, transparent);
  color: var(--text-primary);
  box-shadow: var(--shadow-elevated, var(--shadow-panel));
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.jcm-head {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.jcm-head-title {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
}

.jcm-head-title svg {
  flex-shrink: 0;
}

.jcm-head-title h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}

.jcm-close-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
}

.jcm-close-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.jcm-tab-bar {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 4px;
  padding: 3px;
  border-radius: 10px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
}

.jcm-tab-btn,
.jcm-subtab {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 30px;
  padding: 0 10px;
  border: 0;
  border-radius: 7px;
  background: transparent;
  color: var(--text-secondary);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
}

.jcm-tab-btn svg,
.jcm-subtab svg {
  flex-shrink: 0;
}

.jcm-tab-btn.is-active,
.jcm-subtab.is-active {
  background: var(--surface-raised);
  color: var(--text-primary);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.06);
}

.jcm-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.jcm-hint {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.jcm-lookup-row {
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
}

.jcm-lookup-row > :first-child {
  flex: 1 1 auto;
  min-width: 0;
}

.jcm-alert {
  display: flex;
  flex-direction: row;
  align-items: flex-start;
  gap: 7px;
  padding: 8px 10px;
  border-radius: 8px;
  font-size: 12px;
  line-height: 1.45;
}

.jcm-alert svg {
  flex-shrink: 0;
  margin-top: 2px;
}

.jcm-alert--error {
  background: color-mix(in srgb, var(--accent-danger) 12%, transparent);
  color: var(--text-error);
}

.jcm-preview-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.jcm-preview-head {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.jcm-preview-title-wrap {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 8px;
  font-size: 14px;
}

.jcm-pill {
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

.jcm-preview-members {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
}

.jcm-preview-members svg {
  flex-shrink: 0;
}

.jcm-preview-desc {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
  line-height: 1.45;
}

.jcm-preview-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.jcm-meta-chip {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 4px;
  max-width: 100%;
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--border-card);
  background: var(--surface-raised);
  font-size: 11px;
  color: var(--text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.jcm-meta-chip svg {
  flex-shrink: 0;
}

.jcm-auth-form {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.jcm-subtabs {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 4px;
  padding: 3px;
  border-radius: 9px;
  background: var(--surface-section);
  border: 1px solid var(--border-card);
}

.jcm-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.jcm-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.jcm-label {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-secondary);
}

.jcm-footer {
  display: flex;
  flex-direction: row;
  justify-content: flex-end;
  gap: 8px;
  padding-top: 4px;
}

.jcm-inline-btn {
  display: inline-flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.jcm-inline-btn :deep(svg) {
  flex-shrink: 0;
}

.jcm-pending-box,
.jcm-selfhost-notice {
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  gap: 10px;
  padding: 18px 14px;
  border-radius: 12px;
  border: 1px solid var(--border-card);
  background: var(--surface-section);
}

.jcm-notice-icon {
  width: 40px;
  height: 40px;
  border-radius: 10px;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--surface-raised);
  border: 1px solid var(--border-card);
  color: var(--text-primary);
}

.jcm-selfhost-notice h3 {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}

.jcm-selfhost-notice p,
.jcm-pending-box p {
  margin: 0;
  font-size: 12px;
  line-height: 1.55;
  color: var(--text-secondary);
}

.jcm-notice-actions {
  margin-top: 4px;
}

@media (max-width: 520px) {
  .jcm-grid {
    grid-template-columns: 1fr;
  }
  .jcm-subtabs {
    grid-template-columns: 1fr;
  }
  .jcm-subtab {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
  }
}
</style>
