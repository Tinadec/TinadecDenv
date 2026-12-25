import { computed, ref } from 'vue'
import { activeChannelEntry, channelScope, getActiveBaseUrl, normalizeServerBaseUrl, resolveShareOrigin } from './channelRegistry'
import { fetchWithSession, session } from './client'
import { handleNodeBusRealtimeEvent } from './workThreads'

/**
 * Client for TinadecOffice <-> TinadecDenv Office Node Bridge (Protocol v1).
 *
 * Iron rule: TinadecDenv provides ZERO cloud LLM service. All AI execution,
 * thinking, tool calls, work sessions, and recruitment happen on bound
 * TinadecOffice nodes.
 */

export type RecruitmentMode = 'auto_notify' | 'require_approval' | 'disabled'

export interface SyncedCompanionDto {
  companion_id: string
  node_id: string
  node_name: string
  host_label?: string
  space_id: string
  name: string
  avatar: string
  role_summary: string
  capabilities: string[]
  online: boolean
  paused: boolean
  recruitment_mode: RecruitmentMode
  sync_enabled: boolean
  updated_at: number
}

export interface OfficeNodeDto {
  node_id: string
  node_name: string
  host_label?: string
  gateway_url?: string
  space_id: string
  online: boolean
  paused: boolean
  version?: string
  last_seen_at?: number
  created_at?: number
  synced_companion_count: number
  companions?: SyncedCompanionDto[]
}

export interface PairingCodeDto {
  code: string
  space_id: string
  server_url: string
  ws_url: string
  expires_at: number
  created_at: number
}

export interface LocalOfficeDiscoverDto {
  service: string
  version?: string
  host_label?: string
  gateway_url: string
  companion_count?: number
  bindings_count?: number
  bridge_ready: boolean
}

export interface CompanionCreateRequest {
  name: string
  role_summary?: string
  persona?: string
  avatar?: string
  model?: string
  recruitment_mode?: RecruitmentMode
}

export interface RecruitmentCardDto {
  event_id: string
  kind: 'pull' | 'recruit'
  status: 'applied' | 'pending_approval' | 'approved' | 'rejected' | 'undone'
  node_id: string
  actor_companion_id?: string
  actor_name?: string
  target_companion_id?: string
  target_name: string
  target_avatar?: string
  role_summary?: string
  conversation_id: string
  topic_id?: string
  can_undo?: boolean
  created_at: number
}

export interface CompanionToolTraceStepDto {
  id: string
  toolName: string
  status: 'running' | 'completed' | 'failed' | 'cancelled'
  argsPreview?: string | null
  outputPreview?: string | null
  startedAt?: number | null
  endedAt?: number | null
  durationMs?: number | null
}

export interface OfficeDiffApprovalDto {
  approvalId: string
  spaceId: string
  conversationId: string
  dispatchId?: string
  filePath: string
  unifiedDiff: string
  riskLevel?: 'low' | 'medium' | 'high' | 'critical'
  summary?: string | null
  baseSha256?: string | null
  diffSha256?: string | null
  nonce?: string | null
  expiresAt?: number | null
  decision: 'pending' | 'approved' | 'rejected' | 'expired'
  decidedBy?: string | null
  decidedByName?: string | null
  decidedAt?: number | null
}

export interface CompanionStreamState {
  dispatchId: string
  spaceId?: string
  conversationId: string
  topicId?: string
  companionId: string
  companionName: string
  companionAvatar?: string
  nodeId: string
  thinkingText: string
  deltaText: string
  toolSteps?: CompanionToolTraceStepDto[]
  status: 'thinking' | 'streaming' | 'cancelled' | 'error'
  errorText?: string
  updatedAt: number
}

export interface WorkSessionBackflowItem {
  id: string
  conversationId: string
  companionId: string
  companionName: string
  title: string
  summary: string
  status: string
  sessionUrl?: string
  createdAt: number
}

export interface TinadecOfficeHostPairingRequest {
  serverUrl?: string
  server_url?: string
  code?: string
  spaceId?: string
  space_id?: string
  nodeName?: string
  node_name?: string
  hostLabel?: string
  host_label?: string
}

export interface TinadecOfficeHostPairingResult {
  ok: boolean
  accepted: boolean
  requestId?: string
  gatewayUrl: string
  officeVersion: string
  reason?: string
  message?: string
}

/**
 * Frozen host bridge exposed by TinadecOffice onto `window.__TINADEC_OFFICE_HOST__`
 * when Denv runs embedded inside TinadecOffice.
 */
export interface TinadecOfficeHostBridge {
  readonly isOfficeHost: true
  readonly gatewayUrl: string
  readonly officeVersion: string
  readonly requestPairingAuth: (
    payload?: TinadecOfficeHostPairingRequest,
  ) => Promise<TinadecOfficeHostPairingResult>
}

export const LOCAL_OFFICE_GATEWAY_URL = 'http://127.0.0.1:48730'

export function getOfficeHostBridge(): TinadecOfficeHostBridge | null {
  if (typeof window === 'undefined') return null
  const host = (window as unknown as { __TINADEC_OFFICE_HOST__?: TinadecOfficeHostBridge })
    .__TINADEC_OFFICE_HOST__
  if (!host || host.isOfficeHost !== true || typeof host.gatewayUrl !== 'string') {
    return null
  }
  return host
}

export function isRunningInOfficeHost(): boolean {
  return getOfficeHostBridge() !== null
}

export function resolveLocalOfficeGatewayUrl(explicitUrl?: string): string {
  if (explicitUrl && explicitUrl.trim()) return explicitUrl.trim().replace(/\/$/, '')
  const host = getOfficeHostBridge()
  if (host?.gatewayUrl) return host.gatewayUrl.trim().replace(/\/$/, '')
  return LOCAL_OFFICE_GATEWAY_URL
}

export const officeNodes = ref<OfficeNodeDto[]>([])
export const syncedCompanions = ref<SyncedCompanionDto[]>([])
export const officeBridgeLoading = ref(false)
export const officeBridgeLoaded = ref(false)
export const officeBridgeError = ref<string | null>(null)
export const activeCompanionStreams = ref<Record<string, CompanionStreamState>>({})
export const workSessionBackflows = ref<WorkSessionBackflowItem[]>([])
export const recruitmentCards = ref<RecruitmentCardDto[]>([])
export const diffApprovalCards = ref<OfficeDiffApprovalDto[]>([])
// A persisted message can outlive the live card that originally carried its diff.
export const expiredDiffApprovalIds = ref(new Set<string>())

export const onlineOfficeNodes = computed(() =>
  officeNodes.value.filter((n) => n.online && !n.paused),
)

export const hasBoundOfficeNode = computed(() => officeNodes.value.length > 0)
export const hasOnlineOfficeNode = computed(() => onlineOfficeNodes.value.length > 0)

function resolveBridgeUrl(path: string, baseUrl?: string): string {
  const base = baseUrl !== undefined ? normalizeServerBaseUrl(baseUrl) : getActiveBaseUrl()
  if (!base) return path
  return `${base.replace(/\/+$/, '')}${path}`
}

function authHeaders(
  extra: Record<string, string> = {},
  explicitToken?: string | null,
  explicitChannelId?: string,
): Record<string, string> {
  const headers: Record<string, string> = { Accept: 'application/json', ...extra }
  const token = explicitToken !== undefined ? explicitToken : session.accessToken
  if (token) {
    headers.Authorization = `Bearer ${token}`
  }
  const cid =
    explicitChannelId ||
    (activeChannelEntry.value?.hostMode === 'official' ? activeChannelEntry.value.channelId : '')
  if (cid && !headers['X-Channel-Id']) {
    headers['X-Channel-Id'] = cid
  }
  return headers
}

async function apiJson<T>(
  path: string,
  init: RequestInit = {},
  target: { baseUrl?: string; token?: string | null; channelId?: string } = {},
): Promise<T> {
  const baseUrl = target.baseUrl === undefined ? getActiveBaseUrl() : normalizeServerBaseUrl(target.baseUrl)
  const url = resolveBridgeUrl(path, baseUrl)
  const token = target.token !== undefined ? target.token : baseUrl === session.baseUrl ? session.accessToken : null
  const res = await fetchWithSession(url, {
    ...init,
    headers: authHeaders(
      {
        ...(init.body !== undefined ? { 'Content-Type': 'application/json' } : {}),
        ...(init.headers as Record<string, string> | undefined),
      },
      token,
      target.channelId,
    ),
  }, baseUrl, token)
  const text = await res.text()
  let parsed: unknown = null
  try {
    parsed = text ? JSON.parse(text) : null
  } catch {
    parsed = null
  }
  if (!res.ok) {
    const errObj = parsed as { message?: string; detail?: string; error?: string; code?: string } | null
    const msg =
      errObj?.message || errObj?.detail || errObj?.error || `${init.method ?? 'GET'} ${url} failed (${res.status})`
    const err = new Error(msg) as Error & { status?: number; code?: string }
    err.status = res.status
    err.code = errObj?.code
    throw err
  }
  return parsed as T
}

function sanitizeBackendSpaceId(spaceId?: string): string | undefined {
  if (!spaceId || spaceId === 'home' || spaceId.includes('::')) return undefined
  return spaceId
}

export function fetchOfficeCompanionsForServer(
  baseUrl: string,
  token: string,
  spaceId?: string,
  channelId?: string,
): Promise<{ items?: SyncedCompanionDto[] }> {
  const safeSpaceId = sanitizeBackendSpaceId(spaceId)
  const q = safeSpaceId ? `?space_id=${encodeURIComponent(safeSpaceId)}&include_offline=true` : '?include_offline=true'
  return apiJson<{ items?: SyncedCompanionDto[] }>(`/api/v1/office-bridge/companions${q}`, {}, { baseUrl, token, channelId })
}

let rosterGeneration = 0
let bridgeGeneration = 0

export function clearOfficeBridgeState(): void {
  bridgeGeneration++
  rosterGeneration++
  officeNodes.value = []
  syncedCompanions.value = []
  officeBridgeLoaded.value = false
  officeBridgeLoading.value = false
  officeBridgeError.value = null
  activeCompanionStreams.value = {}
  workSessionBackflows.value = []
  recruitmentCards.value = []
  diffApprovalCards.value = []
  expiredDiffApprovalIds.value.clear()
}

/**
 * Loads bound Office nodes and synced companions.
 * NEVER swallows 401/403/500/network errors into empty arrays: on error,
 * preserves previously loaded data and surfaces `officeBridgeError` cleanly.
 */
export async function loadOfficeBridgeState(spaceId?: string): Promise<void> {
  if (!session.accessToken) {
    clearOfficeBridgeState()
    return
  }
  const generation = ++rosterGeneration
  officeBridgeLoading.value = true
  try {
    const safeSpaceId = sanitizeBackendSpaceId(spaceId)
    const q = safeSpaceId ? `?space_id=${encodeURIComponent(safeSpaceId)}` : ''
    const [nodesRes, compsRes] = await Promise.all([
      apiJson<{ items?: OfficeNodeDto[] }>(`/api/v1/office-bridge/nodes${q}`),
      apiJson<{ items?: SyncedCompanionDto[] }>(
        `/api/v1/office-bridge/companions${q ? `${q}&include_offline=true` : '?include_offline=true'}`,
      ),
    ])
    if (generation !== rosterGeneration) return
    officeNodes.value = nodesRes.items ?? []
    syncedCompanions.value = compsRes.items ?? []
    officeBridgeLoaded.value = true
    officeBridgeError.value = null
  } catch (err: unknown) {
    if (generation !== rosterGeneration) return
    // Preserve last valid officeNodes / syncedCompanions on error!
    officeBridgeError.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (generation === rosterGeneration) officeBridgeLoading.value = false
  }
}

export async function generateOfficePairingCode(
  spaceId?: string,
  label?: string,
): Promise<PairingCodeDto> {
  const safeSpaceId = sanitizeBackendSpaceId(spaceId)
  return apiJson<PairingCodeDto>('/api/v1/office-bridge/pairing-codes', {
    method: 'POST',
    body: JSON.stringify({
      ...(safeSpaceId ? { space_id: safeSpaceId } : {}),
      ...(label ? { label } : {}),
    }),
  })
}

export async function createRemoteOfficeCompanion(
  nodeId: string,
  payload: CompanionCreateRequest,
): Promise<SyncedCompanionDto> {
  const owner = activeChannelEntry.value?.id
  const res = await apiJson<{ companion?: SyncedCompanionDto } & Partial<SyncedCompanionDto>>(
    `/api/v1/office-bridge/nodes/${encodeURIComponent(nodeId)}/companions`,
    {
      method: 'POST',
      body: JSON.stringify(payload),
    },
  )
  if (owner !== activeChannelEntry.value?.id) throw new DOMException('Workspace changed', 'AbortError')
  const created = res.companion ?? (res as SyncedCompanionDto)
  if (!created?.companion_id) throw new Error('Office returned an invalid companion')
  const idx = syncedCompanions.value.findIndex((c) => c.companion_id === created.companion_id && c.node_id === created.node_id)
  if (idx >= 0) syncedCompanions.value[idx] = created
  else syncedCompanions.value.unshift(created)
  return created
}

export async function dispatchCompanionChat(payload: {
  conversation_id: string
  companion_id: string
  message_id?: string
  topic_id?: string
  text: string
  conversation_kind?: string
}): Promise<{ dispatch_id: string; node_id: string; companion_id: string; status: string }> {
  return apiJson('/api/v1/office-bridge/dispatch', {
    method: 'POST',
    body: JSON.stringify(payload),
  })
}

export async function decideRecruitmentEvent(
  eventId: string,
  payload: {
    node_id: string
    companion_id?: string
    conversation_id?: string
    action: 'approve' | 'reject' | 'undo'
  },
): Promise<{ ok: boolean; event?: RecruitmentCardDto }> {
  const res = await apiJson<{ ok: boolean; event?: RecruitmentCardDto }>(
    `/api/v1/office-bridge/recruitment-events/${encodeURIComponent(eventId)}/decision`,
    {
      method: 'POST',
      body: JSON.stringify(payload),
    },
  )
  if (res.event) {
    upsertRecruitmentCard(res.event)
  } else {
    const idx = recruitmentCards.value.findIndex((c) => c.event_id === eventId)
    if (idx >= 0) {
      const nextStatus =
        payload.action === 'approve'
          ? 'approved'
          : payload.action === 'reject'
            ? 'rejected'
            : 'undone'
      recruitmentCards.value[idx] = {
        ...recruitmentCards.value[idx]!,
        status: nextStatus,
        can_undo: nextStatus === 'approved',
      }
    }
  }
  return res
}

/**
 * Probes the local TinadecOffice Gateway (`http://127.0.0.1:48730/api/companions/denv-bridge/discover`)
 * with a short timeout for effortless 1-click local Office binding.
 */
export async function discoverLocalOfficeGateway(
  baseUrl?: string,
  timeoutMs = 2400,
): Promise<LocalOfficeDiscoverDto | null> {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), timeoutMs)
  try {
    const cleanBase = resolveLocalOfficeGatewayUrl(baseUrl)
    const res = await fetch(`${cleanBase}/api/companions/denv-bridge/discover`, {
      method: 'GET',
      mode: 'cors',
      headers: { Accept: 'application/json' },
      signal: controller.signal,
    })
    if (!res.ok) return null
    const data = await res.json() as LocalOfficeDiscoverDto & {
      bridgeReady?: boolean; companionCount?: number; hostLabel?: string; bindingsCount?: number
    }
    if (data?.service !== 'tinadec-office') return null
    return {
      ...data,
      gateway_url: cleanBase,
      host_label: data.host_label ?? data.hostLabel,
      companion_count: data.companion_count ?? data.companionCount,
      bindings_count: data.bindings_count ?? data.bindingsCount,
      bridge_ready: data.bridge_ready ?? data.bridgeReady ?? false,
    }
  } catch {
    return null
  } finally {
    clearTimeout(timer)
  }
}

/**
 * 1-click bind: generates a pairing code on Denv, then immediately submits it to
 * the discovered local TinadecOffice Gateway (`POST /api/companions/denv-bridge/pair`).
 */
export async function oneClickBindLocalOffice(
  spaceId?: string,
  gatewayUrl?: string,
  nodeName?: string,
): Promise<{ pairing: PairingCodeDto; binding: unknown }> {
  const owner = activeChannelEntry.value?.id
  const baseUrl = getActiveBaseUrl()
  const pairing = await generateOfficePairingCode(spaceId, nodeName)
  if (owner !== activeChannelEntry.value?.id) throw new DOMException('Workspace changed', 'AbortError')
  const serverUrl = pairing.server_url || resolveShareOrigin(baseUrl)
  let cleanGateway = resolveLocalOfficeGatewayUrl(gatewayUrl)
  const host = getOfficeHostBridge()
  if (host && typeof host.requestPairingAuth === 'function') {
    const handshake = await host.requestPairingAuth({
      serverUrl,
      server_url: serverUrl,
      code: pairing.code,
      spaceId,
      space_id: spaceId,
      nodeName: nodeName || 'Local TinadecOffice',
      node_name: nodeName || 'Local TinadecOffice',
    })
    if (!handshake.ok || !handshake.accepted) {
      throw new Error(handshake.message || handshake.reason || 'Office host pairing handshake rejected')
    }
    if (handshake.gatewayUrl) {
      cleanGateway = handshake.gatewayUrl.trim().replace(/\/$/, '')
    }
  }
  if (owner !== activeChannelEntry.value?.id) throw new DOMException('Workspace changed', 'AbortError')
  const res = await fetch(`${cleanGateway}/api/companions/denv-bridge/pair`, {
    method: 'POST',
    mode: 'cors',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify({
      server_url: serverUrl,
      code: pairing.code,
      node_name: nodeName || 'Local TinadecOffice',
      gateway_url: cleanGateway,
    }),
  })
  const text = await res.text()
  let parsed: unknown = null
  try {
    parsed = text ? JSON.parse(text) : null
  } catch {
    parsed = null
  }
  if (!res.ok) {
    const errObj = parsed as { message?: string; error?: string } | null
    throw new Error(errObj?.message || errObj?.error || `Office pair failed (${res.status})`)
  }
  if (owner !== activeChannelEntry.value?.id) throw new DOMException('Workspace changed', 'AbortError')
  const result = parsed as { binding?: unknown; node_id?: string; nodeId?: string; message?: string } | null
  const binding = (result?.binding ?? result) as { node_id?: string; nodeId?: string } | null
  if (!binding?.node_id && !binding?.nodeId) throw new Error(result?.message || 'Office returned an invalid binding')
  await loadOfficeBridgeState(spaceId)
  return { pairing, binding }
}

export function upsertRecruitmentCard(card: RecruitmentCardDto): void {
  const idx = recruitmentCards.value.findIndex((c) => c.event_id === card.event_id)
  if (idx >= 0) {
    recruitmentCards.value[idx] = card
  } else {
    recruitmentCards.value = [...recruitmentCards.value, card]
  }
}

// ---- Live fetch()-based SSE subscription to `/api/v1/office-bridge/events` ----
// Uses `Authorization: Bearer <jwt>` header (NEVER leaks long-lived JWT in URL query params!).
let sseAbortController: AbortController | null = null
let sseReconnectTimer: ReturnType<typeof setTimeout> | null = null
let sseActive = false

export interface BridgeEventCallbacks {
  onMessageSyncNeeded?: (conversationId: string) => void
  onCompanionAddedToGroup?: (conversationId: string, companionId: string) => void
  onRosterUpdated?: (companions: SyncedCompanionDto[]) => void
}

let bridgeCallbacks: BridgeEventCallbacks = {}

export function setOfficeBridgeCallbacks(callbacks: BridgeEventCallbacks): void {
  bridgeCallbacks = callbacks
}

function streamKey(conversationId: string, companionId: string): string {
  return `${conversationId}:${companionId}`
}

function resolveCompanionMeta(companionId: string): { name: string; avatar?: string; nodeId: string } {
  const found = syncedCompanions.value.find((c) => c.companion_id === companionId)
  return {
    name: found?.name || companionId,
    avatar: found?.avatar || undefined,
    nodeId: found?.node_id || '',
  }
}

export function handleBridgeSseEvent(eventName: string, rawData: unknown): void {
  if (!rawData || typeof rawData !== 'object') return
  const data = rawData as Record<string, unknown>

  if (eventName === 'office.node_status') {
    const node = (data.node ?? data) as OfficeNodeDto
    if (node.node_id) {
      const idx = officeNodes.value.findIndex((n) => n.node_id === node.node_id)
      if (idx >= 0) officeNodes.value[idx] = { ...officeNodes.value[idx]!, ...node }
      else officeNodes.value = [...officeNodes.value, node]
      if (!node.online || node.paused) {
        syncedCompanions.value = syncedCompanions.value.map((c) =>
          c.node_id === node.node_id
            ? { ...c, online: Boolean(node.online) && !node.paused && c.sync_enabled }
            : c,
        )
      }
    }
    return
  }

  if (eventName === 'office.roster_sync') {
    const nodeId = String(data.node_id ?? '')
    const items = Array.isArray(data.companions)
      ? (data.companions as SyncedCompanionDto[])
      : Array.isArray(data.items)
        ? (data.items as SyncedCompanionDto[])
        : null
    if (items) {
      const others = nodeId
        ? syncedCompanions.value.filter((c) => c.node_id !== nodeId)
        : []
      const visible = items.filter((c) => c.sync_enabled !== false)
      syncedCompanions.value = [...others, ...visible]
      bridgeCallbacks.onRosterUpdated?.(syncedCompanions.value)
    } else {
      void loadOfficeBridgeState()
    }
    return
  }

  if (eventName === 'office.chat_thinking') {
    const convId = String(data.conversation_id ?? '')
    const compId = String(data.companion_id ?? '')
    if (!convId || !compId) return
    const key = streamKey(convId, compId)
    const meta = resolveCompanionMeta(compId)
    const prev = activeCompanionStreams.value[key]
    const chunk = String(data.text ?? data.thinking ?? data.delta ?? '')
    activeCompanionStreams.value = {
      ...activeCompanionStreams.value,
      [key]: {
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        conversationId: convId,
        topicId: data.topic_id ? String(data.topic_id) : prev?.topicId,
        companionId: compId,
        companionName: String(data.companion_name ?? meta.name),
        companionAvatar: String(data.companion_avatar ?? meta.avatar ?? ''),
        nodeId: String(data.node_id ?? meta.nodeId),
        thinkingText: data.replace ? chunk : `${prev?.thinkingText ?? ''}${chunk}`,
        deltaText: prev?.deltaText ?? '',
        status: 'thinking',
        updatedAt: Date.now(),
      },
    }
    return
  }

  if (eventName === 'office.chat_delta') {
    const convId = String(data.conversation_id ?? '')
    const compId = String(data.companion_id ?? '')
    if (!convId || !compId) return
    const key = streamKey(convId, compId)
    const meta = resolveCompanionMeta(compId)
    const prev = activeCompanionStreams.value[key]
    const delta = String(data.delta ?? data.text ?? '')
    activeCompanionStreams.value = {
      ...activeCompanionStreams.value,
      [key]: {
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        conversationId: convId,
        topicId: data.topic_id ? String(data.topic_id) : prev?.topicId,
        companionId: compId,
        companionName: String(data.companion_name ?? meta.name),
        companionAvatar: String(data.companion_avatar ?? meta.avatar ?? ''),
        nodeId: String(data.node_id ?? meta.nodeId),
        thinkingText: prev?.thinkingText ?? '',
        deltaText: `${prev?.deltaText ?? ''}${delta}`,
        status: 'streaming',
        updatedAt: Date.now(),
      },
    }
    return
  }

  if (eventName === 'office.chat_work_session') {
    const convId = String(data.conversation_id ?? '')
    const compId = String(data.companion_id ?? '')
    const meta = resolveCompanionMeta(compId)
    const id = String(data.session_id ?? data.id ?? `ws_${Date.now()}`)
    const item: WorkSessionBackflowItem = {
      id,
      conversationId: convId,
      companionId: compId,
      companionName: String(data.companion_name ?? meta.name),
      title: String(data.title ?? 'Office Work Session'),
      summary: String(data.summary ?? data.body ?? ''),
      status: String(data.status ?? 'running'),
      sessionUrl: data.session_url ? String(data.session_url) : undefined,
      createdAt: Number(data.created_at ?? Date.now()),
    }
    const idx = workSessionBackflows.value.findIndex((w) => w.id === id)
    if (idx >= 0) workSessionBackflows.value[idx] = item
    else workSessionBackflows.value = [...workSessionBackflows.value, item]
    return
  }

  if (eventName === 'office.chat_recruitment') {
    const raw = (data.event ?? data) as Record<string, unknown>
    const card: RecruitmentCardDto = {
      event_id: String(raw.event_id ?? raw.id ?? `rec_${Date.now()}`),
      kind: raw.kind === 'recruit' ? 'recruit' : 'pull',
      status: (raw.status as RecruitmentCardDto['status']) ?? 'applied',
      node_id: String(raw.node_id ?? data.node_id ?? ''),
      actor_companion_id: raw.actor_companion_id ? String(raw.actor_companion_id) : undefined,
      actor_name: raw.actor_name ? String(raw.actor_name) : undefined,
      target_companion_id: raw.target_companion_id ? String(raw.target_companion_id) : undefined,
      target_name: String(raw.target_name ?? 'AI Companion'),
      target_avatar: raw.target_avatar ? String(raw.target_avatar) : undefined,
      role_summary: raw.role_summary ? String(raw.role_summary) : undefined,
      conversation_id: String(raw.conversation_id ?? data.conversation_id ?? ''),
      topic_id: raw.topic_id ? String(raw.topic_id) : undefined,
      can_undo: raw.can_undo !== undefined ? Boolean(raw.can_undo) : raw.status === 'applied',
      created_at: Number(raw.created_at ?? Date.now()),
    }
    upsertRecruitmentCard(card)
    return
  }

  if (eventName === 'office.chat_complete') {
    const convId = String(data.conversation_id ?? '')
    const compId = String(data.companion_id ?? '')
    const key = streamKey(convId, compId)
    if (key in activeCompanionStreams.value) {
      const next = { ...activeCompanionStreams.value }
      delete next[key]
      activeCompanionStreams.value = next
    }
    if (convId) bridgeCallbacks.onMessageSyncNeeded?.(convId)
    return
  }

  if (eventName === 'office.chat_error') {
    const convId = String(data.conversation_id ?? '')
    const compId = String(data.companion_id ?? '')
    if (!convId || !compId) return
    const key = streamKey(convId, compId)
    const meta = resolveCompanionMeta(compId)
    const prev = activeCompanionStreams.value[key]
    activeCompanionStreams.value = {
      ...activeCompanionStreams.value,
      [key]: {
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        conversationId: convId,
        topicId: data.topic_id ? String(data.topic_id) : prev?.topicId,
        companionId: compId,
        companionName: String(data.companion_name ?? meta.name),
        companionAvatar: String(data.companion_avatar ?? meta.avatar ?? ''),
        nodeId: String(data.node_id ?? meta.nodeId),
        thinkingText: prev?.thinkingText ?? '',
        deltaText: prev?.deltaText ?? '',
        status: 'error',
        errorText: String(data.message ?? data.error ?? 'Office node error'),
        updatedAt: Date.now(),
      },
    }
    return
  }

  if (eventName === 'office.chat_tool_event') {
    const convId = String(data.conversation_id ?? '')
    const compId = String(data.companion_id ?? '')
    if (!convId || !compId) return
    const key = streamKey(convId, compId)
    const meta = resolveCompanionMeta(compId)
    const prev = activeCompanionStreams.value[key]
    if (prev?.status === 'cancelled' && prev.dispatchId && String(data.dispatch_id ?? '') === prev.dispatchId) {
      return
    }
    const stepId = String(data.tool_call_id ?? data.id ?? `tool_${Date.now()}`)
    const rawStatus = String(data.status ?? data.phase ?? 'running').toLowerCase()
    const status: CompanionToolTraceStepDto['status'] =
      rawStatus === 'ok' || rawStatus === 'completed'
        ? 'completed'
        : rawStatus === 'error' || rawStatus === 'failed'
          ? 'failed'
          : rawStatus === 'cancelled'
            ? 'cancelled'
            : 'running'
    const step: CompanionToolTraceStepDto = {
      id: stepId,
      toolName: String(data.tool_name ?? 'tool'),
      status,
      argsPreview: typeof data.args_preview === 'string' ? data.args_preview : null,
      outputPreview:
        typeof data.output_preview === 'string'
          ? data.output_preview
          : typeof data.error_message === 'string'
            ? data.error_message
            : null,
      durationMs: typeof data.duration_ms === 'number' ? data.duration_ms : null,
    }
    const prevSteps = prev?.toolSteps ?? []
    const sIdx = prevSteps.findIndex((s) => s.id === stepId)
    const nextSteps = sIdx >= 0 ? prevSteps.map((s, i) => (i === sIdx ? { ...s, ...step } : s)) : [...prevSteps, step]
    activeCompanionStreams.value = {
      ...activeCompanionStreams.value,
      [key]: {
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        spaceId: data.space_id ? String(data.space_id) : prev?.spaceId,
        conversationId: convId,
        topicId: data.topic_id ? String(data.topic_id) : prev?.topicId,
        companionId: compId,
        companionName: String(data.companion_name ?? meta.name),
        companionAvatar: String(data.companion_avatar ?? meta.avatar ?? ''),
        nodeId: String(data.node_id ?? meta.nodeId),
        thinkingText: prev?.thinkingText ?? '',
        deltaText: prev?.deltaText ?? '',
        toolSteps: nextSteps,
        status: prev?.status ?? 'streaming',
        updatedAt: Date.now(),
      },
    }
    return
  }

  if (eventName === 'office.chat_cancelled') {
    const dispatchId = String(data.dispatch_id ?? '')
    const next: Record<string, CompanionStreamState> = {}
    for (const [k, st] of Object.entries(activeCompanionStreams.value)) {
      if (dispatchId && st.dispatchId === dispatchId) {
        next[k] = {
          ...st,
          status: 'cancelled',
          toolSteps: (st.toolSteps ?? []).map((s) => (s.status === 'running' ? { ...s, status: 'cancelled' } : s)),
          updatedAt: Date.now(),
        }
      } else {
        next[k] = st
      }
    }
    activeCompanionStreams.value = next
    return
  }

  if (
    eventName === 'office.chat_diff_approval' ||
    eventName === 'office.diff_decision' ||
    eventName === 'office.diff_decision_result'
  ) {
    const raw = (data.approval ?? data) as Record<string, unknown>
    const approvalId = String(raw.approval_id ?? raw.id ?? '')
    if (!approvalId) return
    const existingIdx = diffApprovalCards.value.findIndex((c) => c.approvalId === approvalId)
    const rawDec = expiredDiffApprovalIds.value.has(approvalId) ? 'expired' : String(raw.decision ?? 'pending').toLowerCase()
    // A delivery result can follow the recorded decision without a decision field.
    if (existingIdx >= 0 && rawDec === 'pending' && diffApprovalCards.value[existingIdx]!.decision !== 'pending') return
    const decision: OfficeDiffApprovalDto['decision'] =
      rawDec === 'approved' || rawDec === 'rejected' || rawDec === 'expired' ? rawDec : 'pending'
    const card: OfficeDiffApprovalDto = {
      approvalId,
      spaceId: String(raw.space_id ?? data.space_id ?? ''),
      conversationId: String(raw.conversation_id ?? data.conversation_id ?? ''),
      dispatchId: raw.dispatch_id ? String(raw.dispatch_id) : undefined,
      filePath: String(raw.file_path ?? ''),
      unifiedDiff: String(raw.unified_diff ?? ''),
      riskLevel: (raw.risk_level as OfficeDiffApprovalDto['riskLevel']) ?? 'medium',
      summary: typeof raw.summary === 'string' ? raw.summary : null,
      baseSha256: typeof raw.base_sha256 === 'string' ? raw.base_sha256 : null,
      diffSha256: typeof raw.diff_sha256 === 'string' ? raw.diff_sha256 : null,
      nonce: typeof raw.nonce === 'string' ? raw.nonce : null,
      expiresAt: typeof raw.expires_at === 'number' ? raw.expires_at : null,
      decision,
      decidedBy: typeof raw.decided_by === 'string' ? raw.decided_by : null,
      decidedAt: typeof raw.decided_at === 'number' ? raw.decided_at : null,
    }
    if (existingIdx >= 0) {
      const merged = { ...diffApprovalCards.value[existingIdx]!, ...card }
      diffApprovalCards.value = diffApprovalCards.value.map((c, i) => (i === existingIdx ? merged : c))
    } else if (card.filePath) {
      diffApprovalCards.value = [card, ...diffApprovalCards.value]
    }
    return
  }

  if (eventName === 'office.group_add_companion') {
    const convId = String(data.conversation_id ?? '')
    const compId = String(data.companion_id ?? '')
    if (convId && compId) {
      bridgeCallbacks.onCompanionAddedToGroup?.(convId, compId)
    }
    return
  }

  handleNodeBusRealtimeEvent(eventName, data)
}

export async function cancelCompanionDispatch(
  spaceId: string,
  dispatchId: string,
  reason = 'user_cancelled',
): Promise<{ cancelled?: boolean; ok?: boolean }> {
  const safeSpace = sanitizeBackendSpaceId(spaceId) || spaceId
  const res = await apiJson<{ cancelled?: boolean; ok?: boolean }>(
    `/api/v1/spaces/${encodeURIComponent(safeSpace)}/companions/dispatches/${encodeURIComponent(dispatchId)}/cancel`,
    {
      method: 'POST',
      body: JSON.stringify({ reason }),
    },
  )
  // Optimistically mark matching active stream cancelled so stale deltas are ignored
  const next: Record<string, CompanionStreamState> = {}
  for (const [k, st] of Object.entries(activeCompanionStreams.value)) {
    if (st.dispatchId === dispatchId) {
      next[k] = {
        ...st,
        status: 'cancelled',
        toolSteps: (st.toolSteps ?? []).map((step) =>
          step.status === 'running' ? { ...step, status: 'cancelled' } : step,
        ),
        updatedAt: Date.now(),
      }
    } else {
      next[k] = st
    }
  }
  activeCompanionStreams.value = next
  return res
}

export async function decideDiffApproval(
  spaceId: string,
  approvalId: string,
  payload: {
    action: 'approve' | 'reject'
    reason?: string
    expected_base_sha256?: string | null
    expected_diff_sha256?: string | null
    nonce?: string | null
    idempotency_key?: string
  },
): Promise<{ ok: boolean; applied?: boolean; already_decided?: boolean; approval?: Record<string, unknown> }> {
  const safeSpace = sanitizeBackendSpaceId(spaceId) || spaceId
  const generation = bridgeGeneration
  const owner = channelScope(activeChannelEntry.value)
  function assertCurrent() {
    if (generation !== bridgeGeneration || owner !== channelScope(activeChannelEntry.value)) {
      throw new DOMException('Workspace changed', 'AbortError')
    }
  }
  const res = await apiJson<{
    ok: boolean
    applied?: boolean
    already_decided?: boolean
    approval?: Record<string, unknown>
  }>(
    `/api/v1/spaces/${encodeURIComponent(safeSpace)}/diff-approvals/${encodeURIComponent(approvalId)}/decision`,
    {
      method: 'POST',
      signal: AbortSignal.timeout(12_000),
      body: JSON.stringify({
        action: payload.action,
        ...(payload.reason ? { reason: payload.reason } : {}),
        ...(payload.expected_base_sha256 ? { expected_base_sha256: payload.expected_base_sha256 } : {}),
        ...(payload.expected_diff_sha256 ? { expected_diff_sha256: payload.expected_diff_sha256 } : {}),
        ...(payload.nonce ? { nonce: payload.nonce } : {}),
        idempotency_key: payload.idempotency_key || `diff_${approvalId}_${Date.now()}`,
      }),
    },
  ).catch((err: unknown) => {
    assertCurrent()
    if (err instanceof Error && 'code' in err && err.code === 'diff_approval_expired') {
      expiredDiffApprovalIds.value.add(approvalId)
      diffApprovalCards.value = diffApprovalCards.value.map((card) =>
        card.approvalId === approvalId && card.spaceId === safeSpace ? { ...card, decision: 'expired' } : card,
      )
    }
    throw err
  })
  assertCurrent()
  const decision = res?.approval?.decision
  if (!res?.ok || res.approval?.approval_id !== approvalId || res.approval.space_id !== safeSpace ||
      (decision !== 'approved' && decision !== 'rejected' && decision !== 'expired')) {
    throw new Error('Invalid diff approval decision response')
  }
  if (!diffApprovalCards.value.some((card) => card.approvalId === approvalId)) {
    handleBridgeSseEvent('office.diff_decision', res.approval)
  }
  diffApprovalCards.value = diffApprovalCards.value.map((card) =>
    card.approvalId === approvalId && card.spaceId === safeSpace
      ? {
          ...card,
          decision,
          decidedBy: (res.approval?.decided_by as string | undefined) ?? card.decidedBy,
          decidedAt: Number(res.approval?.decided_at ?? Date.now()),
        }
      : card,
  )
  return res
}

export function dismissCompanionStream(conversationId: string, companionId: string): void {
  const key = streamKey(conversationId, companionId)
  if (!(key in activeCompanionStreams.value)) return
  const next = { ...activeCompanionStreams.value }
  delete next[key]
  activeCompanionStreams.value = next
}

export function dispatchParsedSseBlock(block: string): void {
  const lines = block.split(/\r?\n/)
  let eventName = 'message'
  const dataLines: string[] = []
  for (const rawLine of lines) {
    if (!rawLine || rawLine.startsWith(':')) continue
    if (rawLine.startsWith('event:')) {
      eventName = rawLine.slice(6).trim()
    } else if (rawLine.startsWith('data:')) {
      dataLines.push(rawLine.slice(5).trimStart())
    }
  }
  if (dataLines.length === 0) return
  const rawPayload = dataLines.join('\n')
  try {
    const parsed = JSON.parse(rawPayload) as Record<string, unknown>
    if (eventName === 'message' && typeof parsed?.type === 'string') {
      handleBridgeSseEvent(parsed.type, parsed.payload ?? parsed)
    } else {
      handleBridgeSseEvent(eventName, parsed)
    }
  } catch {
    // Ignore non-JSON heartbeat frames.
  }
}

async function runAuthenticatedSseLoop(
  token: string,
  baseUrl: string,
  signal: AbortSignal,
  generation: number,
): Promise<void> {
  if (generation !== sseGeneration || signal.aborted) return
  const sseUrl = resolveBridgeUrl('/api/v1/office-bridge/events', baseUrl)
  const sseHeaders: Record<string, string> = {
    Accept: 'text/event-stream',
    Authorization: `Bearer ${token}`,
  }
  if (activeChannelEntry.value?.hostMode === 'official' && activeChannelEntry.value.channelId) {
    sseHeaders['X-Channel-Id'] = activeChannelEntry.value.channelId
  }
  const response = await fetchWithSession(sseUrl, {
    method: 'GET',
    headers: sseHeaders,
    signal,
  }, baseUrl, token)

  if (generation !== sseGeneration || signal.aborted) return

  if (response.status === 401 || response.status === 403) {
    sseActive = false
    return
  }
  if (!response.ok || !response.body) {
    throw new Error(`SSE stream failed (${response.status})`)
  }

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''

  try {
    while (!signal.aborted && generation === sseGeneration) {
      const { value, done } = await reader.read()
      if (done || generation !== sseGeneration) break
      buffer += decoder.decode(value, { stream: true })
      const blocks = buffer.split(/\r?\n\r?\n/)
      buffer = blocks.pop() ?? ''
      for (const block of blocks) {
        if (generation !== sseGeneration) break
        dispatchParsedSseBlock(block)
      }
    }
    if (buffer.trim() && !signal.aborted && generation === sseGeneration) {
      dispatchParsedSseBlock(buffer)
    }
  } finally {
    reader.releaseLock()
  }
}

let sseGeneration = 0

export function startOfficeBridgeEvents(explicitBaseUrl?: string, explicitToken?: string): void {
  if (typeof fetch === 'undefined') return
  const targetToken = explicitToken ?? session.accessToken
  if (!targetToken) return
  const targetBaseUrl =
    explicitBaseUrl !== undefined ? normalizeServerBaseUrl(explicitBaseUrl) : getActiveBaseUrl()
  stopOfficeBridgeEvents()
  const generation = ++sseGeneration
  sseActive = true

  const controller = new AbortController()
  sseAbortController = controller

  void runAuthenticatedSseLoop(targetToken, targetBaseUrl, controller.signal, generation)
    .catch(() => {
      // Transient stream failure; reconnect below only if this generation is still active.
    })
    .finally(() => {
      if (sseAbortController === controller) {
        sseAbortController = null
      }
      if (generation !== sseGeneration || !sseActive || controller.signal.aborted) {
        return
      }
      sseReconnectTimer = setTimeout(() => {
        if (generation !== sseGeneration || !sseActive) return
        if (targetBaseUrl === session.baseUrl && session.accessToken) {
          startOfficeBridgeEvents(targetBaseUrl, session.accessToken)
        }
      }, 4000)
    })
}

export function stopOfficeBridgeEvents(): void {
  sseGeneration += 1
  sseActive = false
  if (sseReconnectTimer) {
    clearTimeout(sseReconnectTimer)
    sseReconnectTimer = null
  }
  if (sseAbortController) {
    sseAbortController.abort()
    sseAbortController = null
  }
}

// ── Bidirectional Partner Group <-> Denv Channel Bridges & Opt-in Live2D Bundles ──

export interface OfficeChannelBridgeDto {
  bridge_id: string
  space_id: string
  node_id: string
  local_conversation_id: string
  denv_channel_id: string
  denv_channel_name: string
  history_mode: 'from_now' | 'recent_summary'
  status: 'live' | 'closed' | string
  created_at: number
  updated_at: number
}

export interface OfficeChannelBridgeMessageDto {
  id: string
  bridge_id: string
  space_id: string
  denv_channel_id: string
  topic_id?: string
  source: 'office' | 'office_summary' | 'denv' | string
  author_name: string
  body: string
  client_message_id?: string
  created_at: number
}

export interface OfficeCompanionLive2dBundleDto {
  space_id: string
  node_id: string
  companion_id: string
  model_id: string
  sync_model_bundle: boolean
  gateway_asset_base?: string
  thumbnail_data_url?: string
  updated_at: number
}

export async function listOfficeChannelBridges(spaceId?: string): Promise<OfficeChannelBridgeDto[]> {
  const safeSpaceId = sanitizeBackendSpaceId(spaceId)
  const q = safeSpaceId ? `?space_id=${encodeURIComponent(safeSpaceId)}` : ''
  const res = await apiJson<{ items?: OfficeChannelBridgeDto[] }>(`/api/v1/office-bridge/channel-bridges${q}`)
  return res.items ?? []
}

export async function listOfficeChannelBridgeMessages(
  bridgeId: string,
  spaceId?: string,
): Promise<OfficeChannelBridgeMessageDto[]> {
  const safeSpaceId = sanitizeBackendSpaceId(spaceId)
  const q = safeSpaceId ? `?space_id=${encodeURIComponent(safeSpaceId)}` : ''
  const res = await apiJson<{ items?: OfficeChannelBridgeMessageDto[] }>(
    `/api/v1/office-bridge/channel-bridges/${encodeURIComponent(bridgeId)}/messages${q}`,
  )
  return res.items ?? []
}

export async function postOfficeChannelBridgeMessage(
  bridgeId: string,
  input: { spaceId?: string; topicId?: string; body: string },
): Promise<OfficeChannelBridgeMessageDto> {
  const res = await apiJson<{ message: OfficeChannelBridgeMessageDto }>(
    `/api/v1/office-bridge/channel-bridges/${encodeURIComponent(bridgeId)}/messages`,
    {
      method: 'POST',
      body: JSON.stringify({
        space_id: sanitizeBackendSpaceId(input.spaceId) ?? '',
        topic_id: input.topicId ?? '',
        body: input.body,
      }),
    },
  )
  return res.message
}

export async function getOfficeCompanionLive2dBundle(
  companionId: string,
  spaceId?: string,
): Promise<{ synced: boolean; bundle: OfficeCompanionLive2dBundleDto | null }> {
  const safeSpaceId = sanitizeBackendSpaceId(spaceId)
  const q = safeSpaceId ? `?space_id=${encodeURIComponent(safeSpaceId)}` : ''
  return apiJson<{ synced: boolean; bundle: OfficeCompanionLive2dBundleDto | null }>(
    `/api/v1/office-bridge/companions/${encodeURIComponent(companionId)}/live2d${q}`,
  )
}
