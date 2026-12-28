import { ref } from 'vue'
import type { UserDto } from '@denv/ui-core/generated/contracts.gen'
import {
  activeChannelEntry,
  buildRegistryEntryId,
  joinedChannels,
  normalizeServerBaseUrl,
  setActiveChannelEntry,
  syncChannelCredentials,
  upsertJoinedChannel,
  type ChannelHostMode,
} from './channelRegistry'
import { isDesktopClient, officialAccount, session } from './client'
import {
  ApiRequestError,
  getAuthMe,
  getSetupStatus,
  postAuthOfficialExchange,
  postOfficialWebHandoffExchange,
  postSetupOfficialBind,
  previewInvite,
  type AuthMeResponse,
  type InvitePreviewDto,
  type RegistrationPolicy,
  type SetupStatusDto,
} from './realApi'
import { useUserProfile } from './userProfile'
import { hydratePrefsFromServer } from './prefs'
import { resolvePresetDefaultServerUrl } from './serverPresets'

export type AppGateState =
  | 'booting'
  | 'connect_server'
  | 'offline'
  | 'setup'
  | 'auth'
  | 'official_handoff'
  | 'invite_landing'
  | 'pending_approval'
  | 'ready'

export interface PendingOfficialHandoff {
  intent: 'setup_bind' | 'channel_login'
  returnTo: string
  channelId?: string
  instancePubkeyHex?: string
  inviteCode?: string
}

export interface PendingOfficialSetupDraft {
  workspaceName: string
  description: string
  registrationPolicy: RegistrationPolicy
}

const PENDING_OFFICIAL_SETUP_KEY = 'tinadec.denv.pending_official_setup'

export const appGateState = ref<AppGateState>('booting')
export const setupStatus = ref<SetupStatusDto | null>(null)
export const currentAuthUser = ref<UserDto | null>(null)
export const currentBaseRole = ref<string>('member')
export const currentRoleTagIds = ref<string[]>([])
export const currentIsOpsAdmin = ref<boolean>(false)
export const currentAvatarLocked = ref<boolean>(false)
export const bootError = ref<string | null>(null)
export const pendingConnectServerUrl = ref<string>('')
export const pendingInviteCode = ref<string | null>(null)
export const pendingInviteServerUrl = ref<string>('')
export const pendingInvitePreview = ref<InvitePreviewDto | null>(null)
export const pendingApprovalNote = ref<string | null>(null)
export const pendingOfficialHandoff = ref<PendingOfficialHandoff | null>(null)

export function savePendingOfficialSetup(draft: PendingOfficialSetupDraft): void {
  if (typeof window === 'undefined') return
  try {
    window.sessionStorage.setItem(PENDING_OFFICIAL_SETUP_KEY, JSON.stringify(draft))
  } catch {
    // Ignore storage quota errors
  }
}

export function consumePendingOfficialSetup(): PendingOfficialSetupDraft | null {
  if (typeof window === 'undefined') return null
  try {
    const raw = window.sessionStorage.getItem(PENDING_OFFICIAL_SETUP_KEY)
    window.sessionStorage.removeItem(PENDING_OFFICIAL_SETUP_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<PendingOfficialSetupDraft>
    return {
      workspaceName: parsed.workspaceName?.trim() || 'Tinadec Workspace',
      description: parsed.description?.trim() || '',
      registrationPolicy: parsed.registrationPolicy || 'open',
    }
  } catch {
    return null
  }
}

export function readOfficialHandoffFromUrl(): PendingOfficialHandoff | null {
  if (typeof window === 'undefined') return null
  const params = new URLSearchParams(window.location.search)
  if (params.get('official_handoff') !== '1') return null
  const returnTo = params.get('return_to')?.trim() || ''
  const rawIntent = params.get('intent')?.trim()
  const intent: 'setup_bind' | 'channel_login' =
    rawIntent === 'setup_bind' ? 'setup_bind' : 'channel_login'
  if (!returnTo) return null
  return {
    intent,
    returnTo,
    channelId: params.get('channel_id')?.trim() || undefined,
    instancePubkeyHex: params.get('instance_pubkey')?.trim() || undefined,
    inviteCode: params.get('invite')?.trim() || undefined,
  }
}

export function readOfficialCallbackFromUrl(): {
  code: string
  intent: 'setup_bind' | 'channel_login' | 'web_login' | 'desktop_login'
  inviteCode?: string
} | null {
  if (typeof window === 'undefined') return null
  const params = new URLSearchParams(window.location.search)
  const code = params.get('official_code')?.trim() || ''
  if (!code) return null
  const rawIntent = params.get('official_intent')?.trim()
  const intent: 'setup_bind' | 'channel_login' | 'web_login' | 'desktop_login' =
    rawIntent === 'setup_bind'
      ? 'setup_bind'
      : rawIntent === 'web_login'
        ? 'web_login'
        : rawIntent === 'desktop_login'
          ? 'desktop_login'
          : 'channel_login'
  return {
    code,
    intent,
    inviteCode: params.get('invite')?.trim() || undefined,
  }
}

export function clearOfficialQueryParams(): void {
  if (typeof window === 'undefined') return
  try {
    const url = new URL(window.location.href)
    const keys = [
      'official_code',
      'official_intent',
      'official_handoff',
      'return_to',
      'intent',
      'channel_id',
      'instance_pubkey',
    ]
    let changed = false
    for (const k of keys) {
      if (url.searchParams.has(k)) {
        url.searchParams.delete(k)
        changed = true
      }
    }
    if (changed) {
      window.history.replaceState({}, '', url.toString())
    }
  } catch {
    // Ignore history API restrictions
  }
}

export function readInviteFromUrl(): { code: string; serverUrl: string } | null {
  if (typeof window === 'undefined') return null
  const params = new URLSearchParams(window.location.search)
  const serverParam = normalizeServerBaseUrl(params.get('server'))

  // 1. Check hash route `#/invite/:code` (also supports `#/invite/:code?server=...`)
  const hash = window.location.hash || ''
  const hashMatch = /^#\/invite\/([^/?#]+)(?:\?(.*))?$/i.exec(hash)
  if (hashMatch?.[1]) {
    const hashParams = new URLSearchParams(hashMatch[2] ?? '')
    const hashServer = normalizeServerBaseUrl(hashParams.get('server')) || serverParam
    return {
      code: decodeURIComponent(hashMatch[1]).trim(),
      serverUrl: hashServer,
    }
  }

  // 2. Check query `?invite=CODE`
  const fromQuery = params.get('invite')?.trim()
  if (fromQuery) {
    return {
      code: fromQuery,
      serverUrl: serverParam,
    }
  }

  return null
}

export function readInviteCodeFromUrl(): string | null {
  return readInviteFromUrl()?.code ?? null
}

export function clearInviteQueryParam(): void {
  if (typeof window === 'undefined') return
  try {
    const url = new URL(window.location.href)
    let changed = false
    if (url.searchParams.has('invite')) {
      url.searchParams.delete('invite')
      changed = true
    }
    if (url.searchParams.has('server')) {
      url.searchParams.delete('server')
      changed = true
    }
    if (/^#\/invite\//i.test(url.hash)) {
      url.hash = ''
      changed = true
    }
    if (changed) {
      window.history.replaceState({}, '', url.toString())
    }
  } catch {
    // Ignore history API restriction.
  }
}

export function applyAuthenticatedUser(me: AuthMeResponse, baseUrl = '', hostMode: ChannelHostMode = 'selfhost'): void {
  currentAuthUser.value = me.user
  currentBaseRole.value = me.base_role || 'member'
  currentRoleTagIds.value = me.role_tag_ids ?? []
  currentIsOpsAdmin.value = Boolean(me.is_ops_admin)
  currentAvatarLocked.value = Boolean(me.avatar_locked ?? setupStatus.value?.avatar_locked)
  if (me.channel_id && session.channelId !== me.channel_id) {
    session.saveChannelTicket(me.channel_id, session.channelTicket ?? '', 0)
  }
  const { updateProfile } = useUserProfile()
  const meUser = me.user as UserDto & { status_text?: string }
  updateProfile({
    displayName: meUser.display_name || meUser.handle || 'User',
    avatar: meUser.avatar_url ?? '',
    ...(typeof meUser.status_text === 'string' ? { bio: meUser.status_text } : {}),
  })

  // Ensure this authenticated server/channel is persisted in channelRegistry.
  // On official_cloud hub logins without a bound channel_id, do NOT register a phantom channel entry!
  const token = session.accessToken ?? ''
  const refresh = session.refreshToken ?? ''
  if (token) {
    void hydratePrefsFromServer()
  }
  if (hostMode === 'official' && token) {
    session.rememberOfficial(me.user)
    syncChannelCredentials(baseUrl, me.user.id, token, refresh)
  }
  const resolvedChannelId = (me.channel_id || me.channel?.id || '').trim()
  if (token && (hostMode === 'selfhost' || resolvedChannelId !== '')) {
    const channelName =
      me.channel?.name ||
      setupStatus.value?.channel_name ||
      setupStatus.value?.workspace_name ||
      'Tinadec Channel'
    const entry = upsertJoinedChannel({
      id: buildRegistryEntryId(hostMode, baseUrl, resolvedChannelId),
      name: channelName,
      description: me.channel?.description || setupStatus.value?.description || '',
      avatarUrl: me.channel?.avatar_url || '',
      hostMode,
      baseUrl,
      channelId: resolvedChannelId,
      spaceId: setupStatus.value?.space_id || resolvedChannelId,
      accessToken: token,
      refreshToken: refresh,
      userId: me.user.id,
      handle: me.user.handle || '',
      displayName: me.user.display_name || me.user.handle || 'User',
      online: true,
      lastError: null,
      unreadCount: 0,
    })
    setActiveChannelEntry(entry.id)
  }
}

async function verifyOrRefreshSession(baseUrl = ''): Promise<AuthMeResponse | null> {
  if (!session.accessToken || session.baseUrl !== baseUrl) return null
  try {
    return await getAuthMe(session.accessToken, baseUrl)
  } catch (err: unknown) {
    if (err instanceof ApiRequestError && (err.status === 401 || err.status === 403)) {
      session.clear()
      return null
    }
    throw err
  }
}

export async function bootstrapSession(onAuthenticated?: () => Promise<void>): Promise<AppGateState> {
  appGateState.value = 'booting'
  bootError.value = null

  try {
    const inviteFromUrl = readInviteFromUrl()
    if (inviteFromUrl) {
      pendingInviteCode.value = inviteFromUrl.code
      pendingInviteServerUrl.value = inviteFromUrl.serverUrl
    }
    const officialHandoffFromUrl = readOfficialHandoffFromUrl()
    if (officialHandoffFromUrl) {
      pendingOfficialHandoff.value = officialHandoffFromUrl
    }
    const officialCallbackFromUrl = readOfficialCallbackFromUrl()

    const desktop = isDesktopClient()
    const presetTarget = desktop ? '' : resolvePresetDefaultServerUrl()
    const hub = officialAccount.value
    const hubRoute = !desktop && (officialCallbackFromUrl?.intent === 'web_login' || officialHandoffFromUrl ||
      (typeof window !== 'undefined' && /^\/(console|ops)(\/|$)/.test(window.location.pathname)))
    const configuredTarget = normalizeServerBaseUrl(inviteFromUrl ? inviteFromUrl.serverUrl
      : pendingConnectServerUrl.value || (hubRoute ? hub?.baseUrl ?? presetTarget
        : session.accessToken ? session.baseUrl : activeChannelEntry.value?.baseUrl ?? presetTarget))
    if (!desktop && configuredTarget && !pendingConnectServerUrl.value) {
      pendingConnectServerUrl.value = configuredTarget
    }

    // B1 Desktop cold-start rule: when running in standalone desktop mode with an
    // empty channelRegistry and no explicit target server, NEVER probe location.origin!
    if (desktop && !configuredTarget && joinedChannels.value.length === 0) {
      appGateState.value = 'connect_server'
      return 'connect_server'
    }

    let targetBaseUrl = configuredTarget
    let status: SetupStatusDto
    try {
      status = await getSetupStatus({ baseUrl: targetBaseUrl })
      if (!status || typeof status.initialized !== 'boolean') {
        throw new ApiRequestError(
          'Invalid setup status payload received from server.',
          200,
          'invalid_json_response',
          false,
        )
      }
      setupStatus.value = status
      currentAvatarLocked.value = Boolean(status.avatar_locked)
    } catch (err: unknown) {
      // In web-hosted mode, if a previously active external server is offline, try origin '' only as a silent fallback.
      // If origin '' also fails (e.g. static hosting on Vercel/Netlify/EdgeOne), preserve the original external error.
      if (!desktop && targetBaseUrl !== '' && !inviteFromUrl && !officialCallbackFromUrl) {
        try {
          const originStatus = await getSetupStatus({ baseUrl: '' })
          if (!originStatus || typeof originStatus.initialized !== 'boolean') {
            throw new Error('Origin is not a TinadecDenv backend')
          }
          status = originStatus
          targetBaseUrl = ''
          setupStatus.value = status
          currentAvatarLocked.value = Boolean(status.avatar_locked)
          pendingConnectServerUrl.value = ''
        } catch {
          bootError.value =
            err instanceof Error
              ? err.message
              : 'Cannot reach TinadecDenv backend server.'
          appGateState.value = 'offline'
          return 'offline'
        }
      } else {
        bootError.value =
          err instanceof Error
            ? err.message
            : 'Cannot reach TinadecDenv backend server.'
        const fallbackState: AppGateState = desktop ? 'connect_server' : 'offline'
        appGateState.value = fallbackState
        return fallbackState
      }
    }

    if (!inviteFromUrl && (!session.accessToken || session.baseUrl !== targetBaseUrl)) {
      const active = activeChannelEntry.value
      if (hub?.baseUrl === targetBaseUrl && (status.host_mode === 'official' || status.host_mode === 'official_cloud')) {
        session.saveAuth(hub.accessToken, hub.refreshToken, hub.user.id, targetBaseUrl)
      } else if (active?.baseUrl === targetBaseUrl && active.accessToken) {
        session.saveAuth(active.accessToken, active.refreshToken, active.userId, targetBaseUrl)
        session.saveChannelTicket(active.channelId, '', 0)
      }
    }

    // Handle one-time Official Hub callback (`?official_code=ohc_...`) returning to SelfHost or Official Web.
    if (officialCallbackFromUrl) {
      clearOfficialQueryParams()
      try {
        if (officialCallbackFromUrl.intent === 'web_login') {
          const webRes = await postOfficialWebHandoffExchange(
            officialCallbackFromUrl.code,
            targetBaseUrl,
          )
          if (webRes.access_token && webRes.refresh_token && webRes.user?.id) {
            session.saveAuth(webRes.access_token, webRes.refresh_token, webRes.user.id, targetBaseUrl)
          }
        } else if (officialCallbackFromUrl.intent === 'setup_bind' && !status.initialized) {
          const draft = consumePendingOfficialSetup()
          const bindRes = await postSetupOfficialBind(
            {
              code: officialCallbackFromUrl.code,
              workspace_name: draft?.workspaceName || 'Tinadec Workspace',
              description: draft?.description || undefined,
              registration_policy: draft?.registrationPolicy || 'open',
            },
            targetBaseUrl,
          )
          session.saveAuth(bindRes.access_token, bindRes.refresh_token, bindRes.user.id, targetBaseUrl)
          if (bindRes.channel?.id) {
            session.saveChannelTicket(bindRes.channel.id, '', 0)
          }
          status = await getSetupStatus({ baseUrl: targetBaseUrl })
          setupStatus.value = status
          currentAvatarLocked.value = Boolean(status.avatar_locked)
        } else if (status.initialized) {
          const exRes = await postAuthOfficialExchange(
            {
              code: officialCallbackFromUrl.code,
              invite_code: officialCallbackFromUrl.inviteCode || pendingInviteCode.value || undefined,
            },
            targetBaseUrl,
          )
          if (exRes.status === 'pending_approval') {
            pendingApprovalNote.value =
              '已使用 Tinadec 官方账号提交加入申请，请等待该工作区管理员批准后重新登录。'
            appGateState.value = 'pending_approval'
            return 'pending_approval'
          }
          if (exRes.access_token && exRes.refresh_token && exRes.user?.id) {
            session.saveAuth(exRes.access_token, exRes.refresh_token, exRes.user.id, targetBaseUrl)
            if (exRes.channel?.id) {
              session.saveChannelTicket(exRes.channel.id, '', 0)
            }
            pendingInviteCode.value = null
            pendingInvitePreview.value = null
            clearInviteQueryParam()
          }
        }
      } catch (err: unknown) {
        bootError.value =
          err instanceof Error ? err.message : 'Official account authorization exchange failed.'
      }
    }

    if (!status.initialized) {
      appGateState.value = 'setup'
      return 'setup'
    }

    // Dedicated Invite Landing Page flow when `#/invite/:code` or `?invite=` is present
    if (pendingInviteCode.value) {
      try {
        pendingInvitePreview.value = await previewInvite(
          pendingInviteCode.value,
          pendingInviteServerUrl.value || targetBaseUrl,
        )
      } catch {
        pendingInvitePreview.value = null
      }
      appGateState.value = 'invite_landing'
      return 'invite_landing'
    }

    const hostMode: ChannelHostMode =
      status.host_mode === 'official_cloud' || status.host_mode === 'official' ? 'official' : 'selfhost'

    try {
      const me = await verifyOrRefreshSession(targetBaseUrl)
      if (!me) {
        appGateState.value = 'auth'
        return 'auth'
      }
      if (hostMode === 'official' && pendingOfficialHandoff.value) {
        currentAuthUser.value = me.user
        appGateState.value = 'official_handoff'
        return 'official_handoff'
      }
      if (me.status === 'pending' || me.status === 'pending_approval') {
        currentAuthUser.value = me.user
        appGateState.value = 'pending_approval'
        return 'pending_approval'
      }
      applyAuthenticatedUser(me, targetBaseUrl, hostMode)
      pendingConnectServerUrl.value = ''
      if (onAuthenticated) {
        await onAuthenticated()
      }
      appGateState.value = 'ready'
      return 'ready'
    } catch (err: unknown) {
      // A transient server/transport failure must not discard a valid refresh credential.
      bootError.value = err instanceof Error ? err.message : String(err)
      appGateState.value = desktop ? 'connect_server' : 'offline'
      return appGateState.value
    }
  } catch (err: unknown) {
    // Unified outer exception boundary (B1): NEVER allow any TypeError or unexpected
    // failure to leave the app stuck on 'booting'!
    bootError.value =
      err instanceof Error
        ? err.message
        : 'Cannot reach TinadecDenv backend server.'
    const fallbackState: AppGateState = isDesktopClient() ? 'connect_server' : 'offline'
    appGateState.value = fallbackState
    return fallbackState
  }
}

export function enterSignedOutGate(): void {
  currentAuthUser.value = null
  currentBaseRole.value = 'member'
  currentRoleTagIds.value = []
  currentIsOpsAdmin.value = false
  currentAvatarLocked.value = false
  appGateState.value = isDesktopClient() && joinedChannels.value.length === 0 ? 'connect_server' : 'auth'
}
