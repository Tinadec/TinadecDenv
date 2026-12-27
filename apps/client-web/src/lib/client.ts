import { computed, ref, watch } from 'vue'
import {
  createDesktopDaemonAdapter,
  createPwaWasmWorkerAdapter,
  createRestClient,
  type AdapterStartConfig,
  type AdapterStatus,
  type ApiRouteName,
  type IDenvClientAdapter,
  type RestCallOptions,
  type RestClient,
} from '@denv/ui-core/adapter'
import type { AuthResponse, ImEventPayload, MessageDto, UserDto } from '@denv/ui-core/generated/contracts.gen'
import { recordError } from './probe'
import { ApiRequestError, postAuthRefresh } from './realApi'
import { activeChannelEntry, getActiveBaseUrl, joinedChannels, normalizeServerBaseUrl, syncChannelCredentials } from './channelRegistry'

const ACCESS_TOKEN_KEY = 'denv_access_token'
const SESSION_BASE_KEY = 'denv_session_base'
const OFFICIAL_ACCOUNT_KEY = 'denv_official_account'
const REFRESH_TOKEN_KEY = 'denv_refresh_token'
const USER_ID_KEY = 'denv_user_id'
const DEVICE_ID_KEY = 'denv_device_id'
const CHANNEL_ID_KEY = 'denv_channel_id'
const TICKET_KEY = 'denv_channel_ticket'
const TICKET_EXPIRES_KEY = 'denv_channel_ticket_expires_at'

/** WasmWorkerEngine.InitAsync skips the endpoint entirely for a blank channel. */
const DEFAULT_CHANNEL_ID = 'chn_default'

/**
 * The channel the worker actually registered a session for. Callers that reach
 * the worker must use this rather than a DTO's channel_id, or
 * channel.send_wire_frame fails with channel_not_found.
 */
export function activeChannelId(): string {
  return session.channelId ?? DEFAULT_CHANNEL_ID
}

export interface StoredSession {
  accessToken: string | null
  refreshToken: string | null
  userId: string | null
  deviceId: string
  channelId: string | null
  channelTicket: string | null
}

function read(key: string): string | null {
  return typeof window !== 'undefined' && window.localStorage ? window.localStorage.getItem(key) : null
}

function write(key: string, value: string | null): void {
  if (typeof window === 'undefined' || !window.localStorage) return
  if (value === null) window.localStorage.removeItem(key)
  else window.localStorage.setItem(key, value)
}

export function deviceId(): string {
  const existing = read(DEVICE_ID_KEY)
  if (existing) return existing
  const created = `dev_${crypto.randomUUID().replace(/-/g, '')}`
  write(DEVICE_ID_KEY, created)
  return created
}

/**
 * Reactive mirror of the stored bearer: `signedIn` and the gated loaders have to
 * re-evaluate when a login lands, which a localStorage read alone never triggers.
 */
const accessTokenRef = ref<string | null>(read(ACCESS_TOKEN_KEY))
const userIdRef = ref<string | null>(read(USER_ID_KEY))
const channelIdRef = ref(read(CHANNEL_ID_KEY) || null)
const refreshTokenRef = ref(read(REFRESH_TOKEN_KEY))
const sessionBase = ref(read(SESSION_BASE_KEY) ?? getActiveBaseUrl())

interface OfficialAccount {
  baseUrl: string
  accessToken: string
  refreshToken: string
  user: UserDto
}

function readOfficialAccount(): OfficialAccount | null {
  try {
    const saved = JSON.parse(read(OFFICIAL_ACCOUNT_KEY) ?? 'null') as OfficialAccount | null
    return saved?.user?.id && saved.accessToken && typeof saved.baseUrl === 'string' ? saved : null
  } catch {
    return null
  }
}

// Hub identity survives entering a self-hosted server, including accounts with no cloud workspace.
export const officialAccount = ref<OfficialAccount | null>(readOfficialAccount())

function saveOfficialAccount(account: OfficialAccount | null): void {
  officialAccount.value = account
  write(OFFICIAL_ACCOUNT_KEY, account ? JSON.stringify(account) : null)
}

export const session = {
  get accessToken(): string | null {
    return accessTokenRef.value
  },
  get refreshToken(): string | null {
    return refreshTokenRef.value
  },
  get baseUrl(): string {
    return sessionBase.value
  },
  rememberOfficial(user: UserDto): void {
    if (!this.accessToken) return
    saveOfficialAccount({ user, baseUrl: this.baseUrl, accessToken: this.accessToken, refreshToken: this.refreshToken ?? '' })
  },
  get userId(): string | null {
    return userIdRef.value ?? read(USER_ID_KEY)
  },
  get channelId(): string | null {
    return channelIdRef.value
  },
  get channelTicket(): string | null {
    const ticket = read(TICKET_KEY)
    if (!ticket) return null
    const expiresAt = Number(read(TICKET_EXPIRES_KEY) ?? '0')
    if (expiresAt > 0 && expiresAt <= Date.now()) return null
    return ticket
  },

  saveAuth(accessToken: string, refreshToken: string, userId: string, baseUrl = getActiveBaseUrl()): void {
    const base = normalizeServerBaseUrl(baseUrl)
    if (this.userId !== userId || this.baseUrl !== base) this.saveChannelTicket('', '', 0)
    write(SESSION_BASE_KEY, base)
    write(ACCESS_TOKEN_KEY, accessToken)
    write(REFRESH_TOKEN_KEY, refreshToken)
    write(USER_ID_KEY, userId)
    sessionBase.value = base
    refreshTokenRef.value = refreshToken
    userIdRef.value = userId
    accessTokenRef.value = accessToken
  },

  saveChannelTicket(channelId: string, ticket: string, expiresAt: number): void {
    write(CHANNEL_ID_KEY, channelId)
    channelIdRef.value = channelId || null
    write(TICKET_KEY, ticket)
    write(TICKET_EXPIRES_KEY, String(expiresAt))
  },

  clear(): void {
    for (const key of [
      SESSION_BASE_KEY,
      ACCESS_TOKEN_KEY,
      REFRESH_TOKEN_KEY,
      USER_ID_KEY,
      CHANNEL_ID_KEY,
      TICKET_KEY,
      TICKET_EXPIRES_KEY,
    ]) {
      write(key, null)
    }
    accessTokenRef.value = null
    refreshTokenRef.value = null
    userIdRef.value = null
    channelIdRef.value = null
    sessionBase.value = ''
    saveOfficialAccount(null)
  },
}

interface Credential {
  baseUrl: string
  userId: string
  accessToken: string
  refreshToken: string
}

function credentialFor(baseUrl: string, token: string): Credential | undefined {
  if (session.baseUrl === baseUrl && session.accessToken === token && session.userId && session.refreshToken) {
    return { baseUrl, userId: session.userId, accessToken: token, refreshToken: session.refreshToken }
  }
  const hub = officialAccount.value
  if (hub?.baseUrl === baseUrl && hub.accessToken === token && hub.refreshToken) {
    return { baseUrl, userId: hub.user.id, accessToken: token, refreshToken: hub.refreshToken }
  }
  return joinedChannels.value.find((c) => c.baseUrl === baseUrl && c.accessToken === token && c.refreshToken)
}

// Refresh tokens rotate on first use; REST, WebSocket, SSE and background directories must share one exchange.
const refreshing = new Map<string, Promise<AuthResponse>>()

export function renewSession(credential: Credential): Promise<AuthResponse> {
  const { baseUrl, userId, refreshToken } = credential
  const key = `${baseUrl}\n${refreshToken}`
  const pending = refreshing.get(key)
  if (pending) return pending
  const exchange = async () => {
    const result = await postAuthRefresh(refreshToken, baseUrl)
    if (result.user?.id !== userId || !result.access_token || !result.refresh_token) {
      throw new ApiRequestError('Invalid session response', 401, 'invalid_session')
    }
    if (session.baseUrl === baseUrl && session.userId === userId && session.refreshToken === refreshToken) {
      session.saveAuth(result.access_token, result.refresh_token, userId, baseUrl)
    }
    const hub = officialAccount.value
    if (hub?.baseUrl === baseUrl && hub.user.id === userId && hub.refreshToken === refreshToken) {
      saveOfficialAccount({ baseUrl, user: result.user, accessToken: result.access_token, refreshToken: result.refresh_token })
    }
    syncChannelCredentials(baseUrl, userId, result.access_token, result.refresh_token, refreshToken)
    return result
  }
  const promise = exchange().finally(() => refreshing.delete(key))
  refreshing.set(key, promise)
  return promise
}

/** Replay once, only for a known credential of the original server and account. */
export async function fetchWithSession(
  input: RequestInfo | URL, init: RequestInit, baseUrl: string, token?: string | null,
): Promise<Response> {
  const owner = token ? credentialFor(baseUrl, token) : undefined
  const response = await fetch(input, init)
  if (response.status !== 401 || !owner || init.signal?.aborted) return response
  const { userId, accessToken } = owner
  const currentToken = () => {
    if (session.baseUrl === baseUrl && session.userId === userId) return session.accessToken
    const hub = officialAccount.value
    if (hub?.baseUrl === baseUrl && hub.user.id === userId) return hub.accessToken
    return joinedChannels.value.find((c) => c.baseUrl === baseUrl && c.userId === userId)?.accessToken
  }
  // A slow 401 can arrive after another request has already rotated this session.
  if (currentToken() === accessToken) await renewSession(owner)
  const next = currentToken()
  if (!next || next === accessToken || init.signal?.aborted) return response
  const headers = new Headers(init.headers)
  headers.set('Authorization', `Bearer ${next}`)
  return fetch(input, { ...init, headers })
}

function wsUrlForBase(explicitBase?: string): string {
  const activeBase = explicitBase !== undefined ? explicitBase : getActiveBaseUrl()
  if (activeBase) {
    try {
      const parsed = new URL(activeBase)
      const scheme = parsed.protocol === 'https:' ? 'wss' : 'ws'
      return `${scheme}://${parsed.host}/ws/v1`
    } catch {
      // Fall through to current host.
    }
  }
  const configured = import.meta.env.VITE_DENV_WS_URL
  if (typeof configured === 'string' && configured !== '') return configured
  if (typeof window === 'undefined' || !window.location?.host) return ''
  const scheme = window.location.protocol === 'https:' ? 'wss' : 'ws'
  return `${scheme}://${window.location.host}/ws/v1`
}

export type DenvRuntimeMode = 'web_hosted' | 'desktop_wasm' | 'desktop_daemon'

export interface DesktopDeepLinkPayload {
  ok: boolean
  action: 'open' | 'channel' | 'invite'
  serverUrl: string
  spaceId: string
  channelId: string
  inviteCode: string
}

export interface DesktopUpdaterStatusPayload {
  state: 'idle' | 'checking' | 'available' | 'downloading' | 'ready_to_install' | 'error'
  currentVersion?: string
  availableVersion?: string
  progressPct?: number
  transferredBytes?: number
  totalBytes?: number
  releaseNotesUrl?: string
  error?: string
  skippedReason?: string
}

export interface DesktopNavigateTargetPayload {
  conversationId: string
  messageId?: string
}

/** Optional native host bridge; absent in a plain browser. */
export interface DesktopBridge {
  isDesktopClient?: boolean
  daemonAvailable?: boolean
  daemonUrl?: string
  officialUrl?: string
  localToken?: string
  platform?: string
  appVersion?: string
  windowControls?: {
    minimize: () => Promise<boolean>
    toggleMaximize: () => Promise<boolean>
    close: () => Promise<boolean>
    isMaximized: () => Promise<boolean>
    setTheme: (theme: 'light' | 'dark') => Promise<boolean>
  }
  tray?: {
    setCloseToTray: (enabled: boolean) => Promise<boolean>
    getState: () => Promise<{ closeToTray: boolean; notificationsMuted: boolean; trayActive: boolean } | null>
  }
  badge?: {
    setUnread: (count: number, hasMention?: boolean, flashFrame?: boolean) => Promise<boolean>
  }
  notifications?: {
    show: (payload: {
      title: string
      body: string
      conversationId?: string
      messageId?: string
      silent?: boolean
    }) => Promise<boolean>
    setMuted: (muted: boolean) => Promise<boolean>
  }
  shortcuts?: {
    setGlobalToggle: (accelerator: string) => Promise<{ ok: boolean; reason?: string; accelerator: string }>
    getGlobalToggle: () => Promise<string>
  }
  updater?: {
    getState: () => Promise<DesktopUpdaterStatusPayload | null>
    checkForUpdates: () => Promise<DesktopUpdaterStatusPayload | null>
    downloadUpdate: () => Promise<DesktopUpdaterStatusPayload | null>
    cancelDownload: () => Promise<DesktopUpdaterStatusPayload | null>
    installAndRestart: () => Promise<boolean>
    onStatus: (callback: (payload: DesktopUpdaterStatusPayload) => void) => () => void
  }
  consumePendingDeepLink?: () => Promise<DesktopDeepLinkPayload | null>
  onDeepLink?: (callback: (payload: DesktopDeepLinkPayload) => void) => () => void
  onNavigateTarget?: (callback: (payload: DesktopNavigateTargetPayload) => void) => () => void
}

function desktopBridge(): DesktopBridge | null {
  if (typeof window === 'undefined') return null
  const b = (window as unknown as { denvDesktop?: DesktopBridge }).denvDesktop
  return b ?? null
}

/**
 * Explicit 3-state runtime classification (B1):
 * - `'desktop_daemon'`: running inside a native desktop host AND `denv-clientd` passed health probe (`daemonAvailable === true`).
 * - `'desktop_wasm'`: running inside a native desktop host with NO healthy local daemon -> explicitly uses PWA/WASM adapter.
 * - `'web_hosted'`: plain browser served from a `denv-selfhost` / `denv-official` web host.
 */
export function resolveRuntimeMode(b: DesktopBridge | null = desktopBridge()): DenvRuntimeMode {
  if (!b) return 'web_hosted'
  if (b.daemonAvailable === true && Boolean(b.daemonUrl)) {
    return 'desktop_daemon'
  }
  if (b.isDesktopClient === true || b.platform !== undefined || b.daemonUrl !== undefined) {
    return 'desktop_wasm'
  }
  return 'web_hosted'
}

export function getDesktopBridge(): DesktopBridge | null {
  return desktopBridge()
}

export function isDesktopClient(): boolean {
  return resolveRuntimeMode() !== 'web_hosted'
}

export function desktopPlatform(): string {
  return desktopBridge()?.platform ?? ''
}

const bridge = desktopBridge()
export const runtimeMode: DenvRuntimeMode = resolveRuntimeMode(bridge)
const useDesktopDaemon = runtimeMode === 'desktop_daemon'

/**
 * Channel-scope REST routes (channel policy, agents, roles, work views, threads)
 * all need a bearer: without one the call can only come back 401/409, so callers
 * skip it and degrade instead of filling the console. In `desktop_daemon` mode
 * only the daemon's local token can authenticate these proxy requests.
 */
export const channelBearer = computed(() => {
  const token = useDesktopDaemon ? bridge?.localToken : accessTokenRef.value
  return typeof token === 'string' && token !== ''
})

/**
 * Official serves friends, DMs, the public directory and channel tickets; the
 * channel-scope routes on selfhost do not. Empty means a selfhost-only
 * deployment, where those routes must degrade rather than 404.
 */
export function officialBaseUrl(): string {
  const configured = import.meta.env.VITE_DENV_OFFICIAL_URL
  if (typeof configured === 'string' && configured !== '') return configured.replace(/\/$/, '')
  const fromBridge = bridge?.officialUrl
  return typeof fromBridge === 'string' && fromBridge !== '' ? fromBridge.replace(/\/$/, '') : ''
}

/**
 * Dynamic RestClient delegate (IA-3): routes every `adapter.rest.call(...)`
 * against the currently active channel server's `getActiveBaseUrl()` so
 * switching between self-hosted instances NEVER sends Server B's Bearer JWT
 * to Server A's origin.
 */
function createDynamicBaseRestClient(getToken: () => string | null): RestClient {
  const clientsByBaseUrl = new Map<string, RestClient>()
  return {
    call<TResponse, TBody = never>(
      name: ApiRouteName,
      options?: RestCallOptions<TBody>,
    ): Promise<TResponse> {
      const baseUrl = getActiveBaseUrl()
      let client = clientsByBaseUrl.get(baseUrl)
      if (!client) {
        client = createRestClient({
          baseUrl,
          getAccessToken: getToken,
          fetchImpl: (input, init) => {
            const cid =
              activeChannelEntry.value?.hostMode === 'official' ? activeChannelEntry.value.channelId : ''
            const headers = new Headers(init?.headers)
            if (cid && !headers.has('X-Channel-Id')) headers.set('X-Channel-Id', cid)
            const token = headers.get('Authorization')?.replace(/^Bearer /, '')
            return fetchWithSession(input, { ...init, headers }, baseUrl, token)
          },
        })
        clientsByBaseUrl.set(baseUrl, client)
      }
      return client.call<TResponse, TBody>(name, options)
    },
  }
}

export function createAdapterForRuntime(b: DesktopBridge | null = desktopBridge()): IDenvClientAdapter {
  const mode = resolveRuntimeMode(b)
  if (mode === 'desktop_daemon' && b?.daemonUrl) {
    return createDesktopDaemonAdapter({
      daemonUrl: b.daemonUrl,
      officialUrl: b.officialUrl ?? (typeof window !== 'undefined' ? window.location.origin : ''),
      channelId: activeChannelId(),
      getAccessToken: () => session.accessToken,
      getLocalToken: () => b.localToken ?? null,
    })
  }
  const raw = createPwaWasmWorkerAdapter({ getAccessToken: () => session.accessToken })
  const dynamicRest = createDynamicBaseRestClient(() => session.baseUrl === getActiveBaseUrl() ? session.accessToken : null)
  return {
    get kind() {
      return raw.kind
    },
    get status() {
      return raw.status
    },
    get errors() {
      return raw.errors
    },
    rest: dynamicRest,
    start: (config) => raw.start(config),
    stop: () => raw.stop(),
    onEvent: (handler) => raw.onEvent(handler),
    onStatus: (handler) => raw.onStatus(handler),
    sendIm: (req) => raw.sendIm(req),
    command: (cmd) => raw.command(cmd),
  }
}

export const adapter: IDenvClientAdapter = createAdapterForRuntime(bridge)

// An official DM can stay open while the workspace adapter belongs to a different server.
// Keep those events out of the workspace event bus and stop the extra worker with the view.
export function watchOfficialMessages(
  enabled: () => boolean,
  onMessage: (message: MessageDto) => void,
  onConnected: () => void,
) {
  let lastRefresh = 0
  const sameAccount = computed(() => {
    const hub = officialAccount.value
    return !!hub && session.userId === hub.user.id && session.baseUrl === hub.baseUrl
  })
  return watch([enabled, officialAccount, sameAccount],
    ([active, hub, shared], _, onCleanup) => {
      if (!active || !hub) return
      const source = shared ? adapter : createPwaWasmWorkerAdapter()
      const offEvent = source.onEvent((event) => {
        if (event.type !== 'channel.wire_event') return
        const channel = event.channel_id ?? event.channelId
        if (channel !== 'official_home' && (!shared || channel !== activeChannelId())) return
        const envelope = event.payload as { op?: string; data?: ImEventPayload } | undefined
        const msg = envelope?.data?.message
        if (envelope?.op === 'im.event' && msg?.id && msg.channel_id === '' &&
            msg.conversation_id === envelope.data?.conversation_id) onMessage(msg)
      })
      const offStatus = source.onStatus((status) => {
        if (status === 'ws_connected') onConnected()
        if (status === 'auth_error' && !shared && hub.refreshToken && Date.now() - lastRefresh > 10_000) {
          lastRefresh = Date.now()
          void renewSession({ baseUrl: hub.baseUrl, userId: hub.user.id, accessToken: hub.accessToken, refreshToken: hub.refreshToken }).catch(() => {
            if (officialAccount.value === hub) recordError('dm_refresh_failed', 'Official account refresh failed')
          })
        }
      })
      onCleanup(() => {
        offEvent()
        offStatus()
        if (!shared) void source.stop()
      })
      if (!shared) {
        void source.start({ baseUrl: hub.baseUrl, wsUrl: wsUrlForBase(hub.baseUrl),
          channelId: 'official_home', userId: hub.user.id, deviceId: deviceId(), token: hub.accessToken })
      }
    }, { immediate: true, flush: 'sync' })
}

/** Reactive mirror of adapter.status; the adapter exposes a plain getter. */
export const adapterStatus = ref<AdapterStatus>(adapter.status)
adapter.onStatus((next) => {
  adapterStatus.value = next
})

/**
 * A deep link can carry the channel ticket (`?token=…`). It is used for this
 * boot only and never written to storage, so a token that leaked into a shared
 * URL does not outlive the tab.
 */
function ticketFromQuery(): string | null {
  const raw = new URLSearchParams(window.location.search).get('token')
  return raw === null || raw === '' ? null : raw
}

let lastStartedAdapterKey: string | null = null
let adapterStartGeneration = 0
let pendingAdapterStart: Promise<void> | null = null

export async function stopAdapter(): Promise<void> {
  adapterStartGeneration += 1
  lastStartedAdapterKey = null
  pendingAdapterStart = null
  await adapter.stop()
}

export async function startAdapter(opts?: {
  baseUrl?: string
  channelId?: string
  token?: string | null
  forceRestart?: boolean
}): Promise<void> {
  const targetBaseUrl = opts?.baseUrl !== undefined ? opts.baseUrl : getActiveBaseUrl()
  const targetChannelId = opts?.channelId ?? activeChannelId()
  // A channel ticket or session JWT cannot authenticate the loopback daemon.
  const token = useDesktopDaemon
    ? (bridge?.localToken ?? '')
    : opts?.token !== undefined
      ? (opts.token ?? '')
      : (ticketFromQuery() ?? session.channelTicket ?? session.accessToken ?? '')
  const wsUrl = useDesktopDaemon
    ? `${bridge?.daemonUrl ?? window.location.origin}/local/ws`
    : token === '' ? '' : wsUrlForBase(targetBaseUrl)
  const config: AdapterStartConfig = {
    userId: session.userId ?? '',
    deviceId: deviceId(),
    channelId: targetChannelId,
    baseUrl: targetBaseUrl,
    wsUrl,
    token,
  }
  const nextKey = JSON.stringify([
    adapter.kind, config.userId, config.deviceId, targetBaseUrl, wsUrl, targetChannelId, token,
  ])
  if (!opts?.forceRestart && lastStartedAdapterKey === nextKey && pendingAdapterStart !== null) {
    return pendingAdapterStart
  }
  const restart = opts?.forceRestart || (lastStartedAdapterKey !== null && lastStartedAdapterKey !== nextKey)
  const generation = ++adapterStartGeneration
  lastStartedAdapterKey = nextKey
  const starting = (async () => {
    if (restart) await adapter.stop()
    if (generation !== adapterStartGeneration) return
    await adapter.start(config)
  })()
  pendingAdapterStart = starting
  try {
    await starting
  } catch (error) {
    if (generation === adapterStartGeneration) lastStartedAdapterKey = null
    throw error
  } finally {
    if (pendingAdapterStart === starting) pendingAdapterStart = null
  }
}
