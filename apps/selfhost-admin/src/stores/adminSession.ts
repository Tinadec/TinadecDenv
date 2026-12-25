import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import type { AuthResponse } from '@denv/ui-core/generated/contracts.gen'
import {
  createSelfhostAdminApi,
  DenvApiError,
  formatApiError,
  type AdminSessionInfo,
  type AuthMeResponse,
  type ExtendedSetupStatusResponse,
  type HealthResponse,
  type SelfhostAdminApi,
} from '@/lib/api'
import {
  clearSharedWorkspaceTokens,
  readSameOriginWorkspaceTokens,
  writeRefreshedWorkspaceTokens,
  type WorkspaceSsoTokens,
} from '@/lib/workspaceSso'

export type AdminModuleKey =
  | 'members'
  | 'invites'
  | 'spaces'
  | 'rbac'
  | 'office'
  | 'guests'
  | 'audit-logs'
  | 'storage'
  | 'rtc'
  | 'integrations'
  | 'backups'
  | 'channel'
  | 'mail'
  | 'diagnostics'
  | 'setup'

export type AdminSessionSource = 'shared_workspace' | 'standalone'

export interface NonAdminWorkspaceUser {
  handle: string
  displayName: string
  baseRole: string
}

export const ADMIN_MODULE_KEYS: readonly AdminModuleKey[] = [
  'members',
  'invites',
  'spaces',
  'rbac',
  'office',
  'guests',
  'audit-logs',
  'storage',
  'rtc',
  'integrations',
  'backups',
  'channel',
  'mail',
  'diagnostics',
  'setup',
]

const TOKEN_STORAGE_KEY = 'denv.admin.access_token'

export function parseAdminPath(pathname: string): AdminModuleKey | null {
  const clean = pathname.replace(/^\/admin\/?/, '').replace(/\/+$/, '').toLowerCase()
  if (clean === '') return null
  if (ADMIN_MODULE_KEYS.includes(clean as AdminModuleKey)) {
    return clean as AdminModuleKey
  }
  return null
}

function readStoredToken(): string | null {
  if (typeof window === 'undefined') return null
  try {
    return window.sessionStorage?.getItem(TOKEN_STORAGE_KEY) ?? null
  } catch {
    return null
  }
}

function writeStoredToken(token: string | null): void {
  if (typeof window === 'undefined') return
  try {
    if (!window.sessionStorage) return
    if (token) {
      window.sessionStorage.setItem(TOKEN_STORAGE_KEY, token)
    } else {
      window.sessionStorage.removeItem(TOKEN_STORAGE_KEY)
    }
  } catch {
    // ignore private-mode errors
  }
}

function isAdminRole(role?: string): boolean {
  return role === 'owner' || role === 'admin'
}

class NonAdminAccessError extends DenvApiError {
  readonly workspaceUser: NonAdminWorkspaceUser

  constructor(user: NonAdminWorkspaceUser) {
    super(
      `当前登录账号 (@${user.handle}) 不是 Owner/Admin，无权访问管理后台`,
      403,
      null,
    )
    this.workspaceUser = user
  }
}

class StaleSessionOperationError extends Error {}

export const useAdminSessionStore = defineStore('adminSession', () => {
  const token = ref<string | null>(readStoredToken())
  const sessionSource = ref<AdminSessionSource | null>(token.value ? 'standalone' : null)
  const booting = ref(true)
  const offlineError = ref<string | null>(null)
  const authError = ref<string | null>(null)
  const nonAdminWorkspaceUser = ref<NonAdminWorkspaceUser | null>(null)
  const health = ref<HealthResponse | null>(null)
  const setupStatus = ref<ExtendedSetupStatusResponse | null>(null)
  const authMe = ref<AuthMeResponse | null>(null)
  const session = ref<AdminSessionInfo | null>(null)
  const pendingAdmissionsCount = ref(0)
  const activeModule = ref<AdminModuleKey>(
    typeof window !== 'undefined' ? (parseAdminPath(window.location.pathname) ?? 'members') : 'members',
  )

  let sessionGeneration = 0
  const refreshInFlight = new Map<string, Promise<AuthResponse>>()

  const isCurrentOperation = (generation: number): boolean => generation === sessionGeneration

  const sameWorkspaceSnapshot = (left: WorkspaceSsoTokens, right: WorkspaceSsoTokens): boolean =>
    left.accessToken === right.accessToken &&
    left.refreshToken === right.refreshToken &&
    left.registryEntryId === right.registryEntryId

  const api: SelfhostAdminApi = createSelfhostAdminApi({
    getAccessToken: () => token.value,
    onUnauthorized: () => {
      session.value = null
      authMe.value = null
      token.value = null
      if (sessionSource.value === 'standalone') {
        writeStoredToken(null)
      }
      sessionSource.value = null
    },
  })

  const isInitialized = computed(() => setupStatus.value?.initialized === true)
  const isAuthenticated = computed(
    () =>
      session.value?.authenticated === true &&
      isAdminRole(session.value.base_role),
  )
  const allowLocalAuth = computed(() => setupStatus.value?.policy?.allow_local_auth ?? true)

  function setModule(next: AdminModuleKey): void {
    activeModule.value = next
    if (typeof window !== 'undefined' && window.location.pathname.startsWith('/admin')) {
      const target = `/admin/${next}`
      if (window.location.pathname !== target) {
        window.history.replaceState(null, '', target)
      }
    }
  }

  async function refreshPendingCount(): Promise<void> {
    const generation = sessionGeneration
    const expectedToken = token.value
    if (!expectedToken || !isAuthenticated.value) {
      pendingAdmissionsCount.value = 0
      return
    }
    try {
      const res = await api.listAdmissions('pending')
      if (!isCurrentOperation(generation) || token.value !== expectedToken) return
      pendingAdmissionsCount.value = (res.items ?? []).filter((a) => a.status === 'pending').length
    } catch {
      // non-fatal badge count refresh
    }
  }

  async function refreshWorkspaceTokenSingleFlight(refreshToken: string): Promise<AuthResponse> {
    const existing = refreshInFlight.get(refreshToken)
    if (existing) return existing

    const request = api.refreshAuthToken(refreshToken).finally(() => {
      if (refreshInFlight.get(refreshToken) === request) {
        refreshInFlight.delete(refreshToken)
      }
    })
    refreshInFlight.set(refreshToken, request)
    return request
  }

  async function verifyAdminAccess(
    rawToken: string,
    generation = sessionGeneration,
  ): Promise<AdminSessionInfo> {
    const assertCurrent = (): void => {
      if (!isCurrentOperation(generation)) throw new StaleSessionOperationError()
    }
    // Verify identity via /api/v1/auth/me (admin guard) AND /api/v1/admin/session
    try {
      const me = await api.getAuthMe(rawToken)
      assertCurrent()
      authMe.value = me
      if (me.status === 'suspended') {
        throw new DenvApiError('当前账号已被停用，无法进入管理控制台。', 403, null)
      }
      if (!isAdminRole(me.base_role)) {
        const handle = me.user?.handle?.trim() || 'unknown'
        const displayName = me.user?.display_name?.trim() || handle
        throw new NonAdminAccessError({
          handle,
          displayName,
          baseRole: me.base_role,
        })
      }
    } catch (err) {
      // If /api/v1/auth/me is 404 on older backend, fall through to /api/v1/admin/session;
      // otherwise rethrow 401/403/network errors immediately.
      if (!(err instanceof DenvApiError && err.status === 404)) {
        throw err
      }
    }

    const verified = await api.getAdminSession(rawToken)
    assertCurrent()
    if (!isAdminRole(verified.base_role)) {
      const handle = verified.handle?.trim() || 'unknown'
      const displayName = verified.display_name?.trim() || handle
      throw new NonAdminAccessError({
        handle,
        displayName,
        baseRole: verified.base_role,
      })
    }
    return verified
  }

  async function trySameOriginWorkspaceSso(generation: number): Promise<boolean> {
    const shared = readSameOriginWorkspaceTokens()
    if (!shared.accessToken && !shared.refreshToken) {
      return false
    }

    let expectedWorkspace = shared
    const isCurrentWorkspaceOperation = (): boolean =>
      isCurrentOperation(generation) && sameWorkspaceSnapshot(expectedWorkspace, readSameOriginWorkspaceTokens())

    const applyWorkspaceAdmin = (activeToken: string, verified: AdminSessionInfo): boolean => {
      if (!isCurrentWorkspaceOperation()) return false
      token.value = activeToken
      session.value = verified
      sessionSource.value = 'shared_workspace'
      nonAdminWorkspaceUser.value = null
      authError.value = null
      void refreshPendingCount()
      return true
    }

    const handleForbidden = (err: unknown): boolean => {
      if (!isCurrentWorkspaceOperation()) return false
      session.value = null
      authMe.value = null
      token.value = null
      sessionSource.value = null
      if (err instanceof NonAdminAccessError) {
        nonAdminWorkspaceUser.value = err.workspaceUser
        authError.value = err.message
        return true
      }
      if (err instanceof DenvApiError && err.status === 403) {
        if (shared.handle) {
          nonAdminWorkspaceUser.value = {
            handle: shared.handle,
            displayName: shared.displayName || shared.handle,
            baseRole: 'member',
          }
          authError.value = `当前登录账号 (@${shared.handle}) 不是 Owner/Admin，无权访问管理后台`
        } else {
          authError.value = err.message || '当前登录账号不是 Owner/Admin，无权访问管理后台'
        }
        return true
      }
      return false
    }

    // 1. Try existing same-origin workspace access token first
    if (shared.accessToken) {
      try {
        const verified = await verifyAdminAccess(shared.accessToken, generation)
        return applyWorkspaceAdmin(shared.accessToken, verified)
      } catch (err) {
        if (handleForbidden(err)) return false
        if (!(err instanceof DenvApiError && err.status === 401)) {
          return false
        }
      }
    }

    // 2. Access token missing or 401 -> single-flight refresh via shared refresh token
    if (shared.refreshToken) {
      try {
        const refreshed = await refreshWorkspaceTokenSingleFlight(shared.refreshToken)
        if (!isCurrentWorkspaceOperation()) return false
        writeRefreshedWorkspaceTokens(refreshed.access_token, refreshed.refresh_token)
        expectedWorkspace = readSameOriginWorkspaceTokens()
        const verified = await verifyAdminAccess(refreshed.access_token, generation)
        return applyWorkspaceAdmin(refreshed.access_token, verified)
      } catch (err) {
        if (handleForbidden(err)) return false
      }
    }

    return false
  }

  async function bootstrap(): Promise<void> {
    const generation = ++sessionGeneration
    booting.value = true
    offlineError.value = null
    authError.value = null
    nonAdminWorkspaceUser.value = null
    try {
      const [h, st] = await Promise.all([api.getHealth(), api.getSetupStatus()])
      if (!isCurrentOperation(generation)) return
      health.value = h
      setupStatus.value = st

      if (!st.initialized) {
        activeModule.value = 'setup'
        session.value = null
        authMe.value = null
        sessionSource.value = null
        pendingAdmissionsCount.value = 0
        return
      }

      // 1. Prefer existing standalone admin sessionStorage token if present
      const standaloneToken = readStoredToken()
      if (standaloneToken) {
        try {
          const verified = await verifyAdminAccess(standaloneToken, generation)
          if (!isCurrentOperation(generation)) return
          token.value = standaloneToken
          session.value = verified
          sessionSource.value = 'standalone'
          void refreshPendingCount()
          return
        } catch (err) {
          if (!isCurrentOperation(generation)) return
          session.value = null
          authMe.value = null
          token.value = null
          sessionSource.value = null
          writeStoredToken(null)
          if (err instanceof NonAdminAccessError) {
            nonAdminWorkspaceUser.value = err.workspaceUser
            authError.value = err.message
            return
          }
          if (err instanceof DenvApiError && err.status === 403) {
            authError.value = err.message || '当前账号不是频道 Owner 或 Admin，无法进入企业管理控制台。'
            return
          }
          // On 401 expired standalone token, fall through to same-origin workspace SSO
        }
      }

      // 2. Seamless same-origin workspace SSO (reuse logged-in workspace Owner/Admin session)
      await trySameOriginWorkspaceSso(generation)
    } catch (err) {
      if (!isCurrentOperation(generation)) return
      offlineError.value = formatApiError(err)
    } finally {
      if (isCurrentOperation(generation)) booting.value = false
    }
  }

  async function signInWithPassword(identifier: string, password: string): Promise<void> {
    const generation = ++sessionGeneration
    authError.value = null
    const authResp = await api.login({
      identifier: identifier.trim(),
      password,
      device_id: `dev_admin_web_${Date.now().toString(36)}`,
      device_name: 'Self-Host Admin Console',
      client_kind: 'pwa_wasm',
    })
    if (!isCurrentOperation(generation)) return
    await signInWithToken(authResp.access_token, generation)
  }

  async function signInWithToken(
    rawToken: string,
    generation = ++sessionGeneration,
  ): Promise<void> {
    authError.value = null
    const trimmed = rawToken.trim().replace(/^Bearer\s+/i, '')
    if (!trimmed) {
      authError.value = '请输入有效的管理员访问令牌或 ChannelTicket。'
      return
    }
    try {
      const verified = await verifyAdminAccess(trimmed, generation)
      if (!isCurrentOperation(generation)) return
      token.value = trimmed
      writeStoredToken(trimmed)
      session.value = verified
      sessionSource.value = 'standalone'
      nonAdminWorkspaceUser.value = null
      if (!isInitialized.value) {
        await bootstrap()
      } else if (activeModule.value === 'setup') {
        setModule('members')
      }
      void refreshPendingCount()
    } catch (err) {
      if (!isCurrentOperation(generation)) return
      session.value = null
      authMe.value = null
      if (err instanceof NonAdminAccessError) {
        nonAdminWorkspaceUser.value = err.workspaceUser
        authError.value = err.message
      } else if (err instanceof DenvApiError && err.status === 403) {
        authError.value = '权限不足：仅频道 Owner 或 Admin 角色可访问企业管理控制台 (HTTP 403)。'
      } else if (err instanceof DenvApiError && err.status === 401) {
        authError.value = '凭证无效或已过期，请检查令牌后重试 (HTTP 401)。'
      } else {
        authError.value = formatApiError(err)
      }
      throw err
    }
  }

  async function signOut(): Promise<void> {
    const generation = ++sessionGeneration
    const activeToken = token.value
    const source = sessionSource.value
    const shared = source === 'shared_workspace' ? readSameOriginWorkspaceTokens() : null

    if (activeToken || shared?.refreshToken) {
      try {
        await api.logout({
          refreshToken: shared?.refreshToken ?? undefined,
          tokenOverride: activeToken ?? undefined,
        })
      } catch {
        // Always clear local session even if server logout fails/token already expired
      }
    }

    if (!isCurrentOperation(generation)) return
    booting.value = false
    token.value = null
    session.value = null
    authMe.value = null
    authError.value = null
    nonAdminWorkspaceUser.value = null
    sessionSource.value = null
    pendingAdmissionsCount.value = 0
    writeStoredToken(null)
    if (source === 'shared_workspace') {
      clearSharedWorkspaceTokens(shared ?? undefined)
    }
  }

  return {
    api,
    token,
    sessionSource,
    booting,
    offlineError,
    authError,
    nonAdminWorkspaceUser,
    health,
    setupStatus,
    authMe,
    session,
    pendingAdmissionsCount,
    activeModule,
    isInitialized,
    isAuthenticated,
    allowLocalAuth,
    setModule,
    bootstrap,
    refreshPendingCount,
    signInWithPassword,
    signInWithToken,
    signOut,
  }
})
