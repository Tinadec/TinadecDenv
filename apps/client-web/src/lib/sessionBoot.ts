import { ref } from 'vue'
import type { UserDto } from '@denv/ui-core/generated/contracts.gen'
import {
  activeChannelEntry,
  buildRegistryEntryId,
  joinedChannels,
  normalizeServerBaseUrl,
  setActiveChannelEntry,
  upsertJoinedChannel,
  type ChannelHostMode,
} from './channelRegistry'
import { isDesktopClient, session } from './client'
import {
  ApiRequestError,
  getAuthMe,
  getSetupStatus,
  postAuthRefresh,
  previewInvite,
  type AuthMeResponse,
  type InvitePreviewDto,
  type SetupStatusDto,
} from './realApi'
import { useUserProfile } from './userProfile'

export type AppGateState =
  | 'booting'
  | 'connect_server'
  | 'offline'
  | 'setup'
  | 'auth'
  | 'invite_landing'
  | 'pending_approval'
  | 'ready'

export const appGateState = ref<AppGateState>('booting')
export const setupStatus = ref<SetupStatusDto | null>(null)
export const currentAuthUser = ref<UserDto | null>(null)
export const currentBaseRole = ref<string>('member')
export const currentRoleTagIds = ref<string[]>([])
export const bootError = ref<string | null>(null)
export const pendingConnectServerUrl = ref<string>('')
export const pendingInviteCode = ref<string | null>(null)
export const pendingInviteServerUrl = ref<string>('')
export const pendingInvitePreview = ref<InvitePreviewDto | null>(null)
export const pendingApprovalNote = ref<string | null>(null)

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

  // Ensure this authenticated server/channel is persisted in channelRegistry
  const token = session.accessToken ?? ''
  const refresh = session.refreshToken ?? ''
  if (token) {
    const channelName =
      me.channel?.name ||
      setupStatus.value?.channel_name ||
      setupStatus.value?.workspace_name ||
      'Tinadec Channel'
    const entry = upsertJoinedChannel({
      id: buildRegistryEntryId(hostMode, baseUrl, me.channel_id || ''),
      name: channelName,
      description: me.channel?.description || setupStatus.value?.description || '',
      hostMode,
      baseUrl,
      channelId: me.channel_id || me.channel?.id || '',
      spaceId: setupStatus.value?.space_id || me.channel_id || '',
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
  if (!session.accessToken) return null
  try {
    return await getAuthMe(session.accessToken, baseUrl)
  } catch (err: unknown) {
    if (err instanceof ApiRequestError && err.status === 401 && session.refreshToken) {
      try {
        const refreshed = await postAuthRefresh(session.refreshToken, baseUrl)
        session.saveAuth(refreshed.access_token, refreshed.refresh_token, refreshed.user.id)
        return await getAuthMe(refreshed.access_token, baseUrl)
      } catch {
        session.clear()
        return null
      }
    }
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

    const desktop = isDesktopClient()
    const configuredTarget = normalizeServerBaseUrl(
      inviteFromUrl
        ? inviteFromUrl.serverUrl
        : pendingConnectServerUrl.value || activeChannelEntry.value?.baseUrl || '',
    )

    // B1 Desktop cold-start rule: when running in standalone desktop mode with an
    // empty channelRegistry and no explicit target server, NEVER probe location.origin!
    if (desktop && !configuredTarget && joinedChannels.value.length === 0) {
      appGateState.value = 'connect_server'
      return 'connect_server'
    }

    const targetBaseUrl = configuredTarget

    // If restoring a persisted external active channel with saved token, load its token into session first
    if (!inviteFromUrl && activeChannelEntry.value?.accessToken && !session.accessToken) {
      const active = activeChannelEntry.value
      session.saveAuth(active.accessToken, active.refreshToken, active.userId)
      if (active.channelId) {
        session.saveChannelTicket(active.channelId, '', 0)
      }
    }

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
    } catch (err: unknown) {
      // In web-hosted mode, if a previously active external server is offline, fall back to probing origin ''
      if (!desktop && targetBaseUrl !== '') {
        const originStatus = await getSetupStatus({ baseUrl: '' })
        if (!originStatus || typeof originStatus.initialized !== 'boolean') {
          throw new ApiRequestError(
            'Invalid setup status payload received from origin.',
            200,
            'invalid_json_response',
            false,
          )
        }
        status = originStatus
        setupStatus.value = status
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
      if (err instanceof ApiRequestError && err.isNetworkError) {
        bootError.value = err.message
        appGateState.value = desktop ? 'connect_server' : 'offline'
        return appGateState.value
      }
      session.clear()
      appGateState.value = 'auth'
      return 'auth'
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
  appGateState.value = isDesktopClient() && joinedChannels.value.length === 0 ? 'connect_server' : 'auth'
}
