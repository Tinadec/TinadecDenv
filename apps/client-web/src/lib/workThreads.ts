import { computed, ref, watch } from 'vue'
import {
  NodeBusFrame,
  type ArchiveWorkThreadResponse,
  type CreateWorkThreadRequest,
  type CreateWorkThreadResponse,
  type DecideInteractionGateRequest,
  type DecideInteractionGateResponse,
  type InteractionGateDecision,
  type InteractionGateDto,
  type InteractionGateKind,
  type NodeCatalogNodeDto,
  type NodeCompanionSummaryDto,
  type NodeExternalAgentDto,
  type NodeModeDto,
  type NodeWorkspaceDto,
  type SessionArtifactPayload,
  type SessionExecutorKind,
  type SessionProgressKind,
  type SpaceCatalogResponse,
  type WorkThreadDto,
  type WorkThreadsListResponse,
} from '@denv/ui-core/generated/contracts.gen'
import { activeChannelEntry, channelScope, getActiveBaseUrl, normalizeServerBaseUrl } from './channelRegistry'
import { fetchWithSession, session } from './client'
import type { CompanionToolTraceStepDto } from './officeBridge'

export interface WorkThreadSubTaskNode {
  id: string
  title: string
  status: 'pending' | 'running' | 'completed' | 'failed'
  workerName?: string
  children?: WorkThreadSubTaskNode[]
}

export interface WorkThreadRuntimeState {
  threadId: string
  dispatchId: string
  streamText: string
  progressKind?: SessionProgressKind
  subTasks: WorkThreadSubTaskNode[]
  toolSteps: CompanionToolTraceStepDto[]
  artifacts: SessionArtifactPayload[]
  lastError?: string | null
  cancelled?: boolean
  updatedAt: number
}

export const spaceCatalog = ref<SpaceCatalogResponse>({
  space_id: '',
  nodes: [],
  companions: [],
  workspaces: [],
  modes: [],
  external_agents: [],
})

export const workThreadsByConvId = ref<Record<string, WorkThreadDto[]>>({})
export const activeWorkThreadId = ref<string | null>(null)
export const interactionGates = ref<InteractionGateDto[]>([])
export const threadRuntimeById = ref<Record<string, WorkThreadRuntimeState>>({})
export const workThreadsLoading = ref(false)
export const workThreadsError = ref<string | null>(null)

let workspaceGeneration = 0
// A conflict tells us the gate is closed, but not what the winning decision was.
const conflictedGateIds = new Set<string>()
let catalogLoadGeneration = 0
let catalogRequestedSpaceId = ''
let nextThreadLoadId = 0
const threadLoadGenerationByConvId = new Map<string, number>()
const pendingThreadLoads = new Set<number>()

function resetWorkspaceThreadState(): void {
  workspaceGeneration++
  conflictedGateIds.clear()
  catalogLoadGeneration += 1
  catalogRequestedSpaceId = ''
  threadLoadGenerationByConvId.clear()
  pendingThreadLoads.clear()
  spaceCatalog.value = {
    space_id: '',
    nodes: [],
    companions: [],
    workspaces: [],
    modes: [],
    external_agents: [],
  }
  workThreadsByConvId.value = {}
  activeWorkThreadId.value = null
  interactionGates.value = []
  threadRuntimeById.value = {}
  workThreadsLoading.value = false
  workThreadsError.value = null
}

watch([() => channelScope(activeChannelEntry.value), () => session.userId], resetWorkspaceThreadState, { flush: 'sync' })

export const catalogNodes = computed<NodeCatalogNodeDto[]>(() => spaceCatalog.value.nodes)
export const catalogWorkspaces = computed<NodeWorkspaceDto[]>(() => spaceCatalog.value.workspaces)
export const catalogModes = computed<NodeModeDto[]>(() => spaceCatalog.value.modes)
export const catalogExternalAgents = computed<NodeExternalAgentDto[]>(
  () => spaceCatalog.value.external_agents,
)
export const catalogCompanions = computed<NodeCompanionSummaryDto[]>(
  () => spaceCatalog.value.companions,
)

export const allWorkThreads = computed<WorkThreadDto[]>(() =>
  Object.values(workThreadsByConvId.value).flat(),
)

export const activeWorkThread = computed<WorkThreadDto | null>(() => {
  const id = activeWorkThreadId.value
  if (!id) return null
  return allWorkThreads.value.find((t) => t.thread_id === id) ?? null
})

export const pendingInteractionGates = computed<InteractionGateDto[]>(() =>
  interactionGates.value.filter((g) => g.decision === 'pending'),
)

export function activeThreadsForConversation(convId: string): WorkThreadDto[] {
  return (workThreadsByConvId.value[convId] ?? [])
    .filter((t) => !t.archived)
    .slice()
    .sort((a, b) => b.updated_at - a.updated_at)
}

export function archivedThreadsForConversation(convId: string): WorkThreadDto[] {
  return (workThreadsByConvId.value[convId] ?? [])
    .filter((t) => t.archived)
    .slice()
    .sort((a, b) => b.archived_at - a.archived_at || b.updated_at - a.updated_at)
}

export function gatesForConversation(convId: string, threadId?: string | null): InteractionGateDto[] {
  return interactionGates.value.filter((g) => {
    if (threadId) return g.thread_id === threadId
    return g.conversation_id === convId
  })
}

function resolveApiUrl(path: string, baseUrl?: string): string {
  const base = baseUrl !== undefined ? normalizeServerBaseUrl(baseUrl) : getActiveBaseUrl()
  if (!base) return path
  return `${base.replace(/\/+$/, '')}${path}`
}

async function requestJson<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...(init.body !== undefined ? { 'Content-Type': 'application/json' } : {}),
    ...(init.headers as Record<string, string> | undefined),
  }
  const baseUrl = getActiveBaseUrl()
  const token = session.baseUrl === baseUrl ? session.accessToken : null
  if (token) headers.Authorization = `Bearer ${token}`
  const officialChannelId =
    activeChannelEntry.value?.hostMode === 'official' ? activeChannelEntry.value.channelId : ''
  if (officialChannelId && !headers['X-Channel-Id']) {
    headers['X-Channel-Id'] = officialChannelId
  }
  const generation = workspaceGeneration
  const resp = await fetchWithSession(resolveApiUrl(path, baseUrl), { ...init, headers }, baseUrl, token)
  const text = await resp.text()
  let parsed: unknown = null
  try {
    parsed = text ? JSON.parse(text) : null
  } catch {
    parsed = null
  }
  if (generation !== workspaceGeneration) throw new DOMException('Workspace changed', 'AbortError')
  if (!resp.ok) {
    const errObj = parsed as { message?: string; error?: string; detail?: string; code?: string } | null
    const message = errObj?.message || errObj?.detail || errObj?.error || `HTTP ${resp.status}`
    throw Object.assign(new Error(message), { code: errObj?.code })
  }
  return parsed as T
}

export function upsertWorkThread(thread: WorkThreadDto): void {
  const convId = thread.parent_conversation_id
  const list = workThreadsByConvId.value[convId] ?? []
  const idx = list.findIndex((t) => t.thread_id === thread.thread_id)
  const next = idx >= 0 ? list.map((t, i) => (i === idx ? { ...t, ...thread } : t)) : [thread, ...list]
  workThreadsByConvId.value = {
    ...workThreadsByConvId.value,
    [convId]: next,
  }
}

export function upsertInteractionGate(gate: InteractionGateDto): void {
  const idx = interactionGates.value.findIndex((g) => g.gate_id === gate.gate_id)
  if (gate.decision === 'pending') {
    if (conflictedGateIds.has(gate.gate_id) || (idx >= 0 && interactionGates.value[idx]!.decision !== 'pending')) return
  } else {
    conflictedGateIds.delete(gate.gate_id)
  }
  if (idx >= 0) {
    interactionGates.value = interactionGates.value.map((g, i) =>
      i === idx ? { ...g, ...gate } : g,
    )
  } else {
    interactionGates.value = [gate, ...interactionGates.value]
  }
}

export async function loadSpaceCatalog(spaceId: string): Promise<SpaceCatalogResponse> {
  if (!spaceId || spaceId === 'home' || spaceId.includes('::') || !session.accessToken) {
    return spaceCatalog.value
  }
  const generation = ++catalogLoadGeneration
  if (catalogRequestedSpaceId && catalogRequestedSpaceId !== spaceId) {
    spaceCatalog.value = {
      space_id: '',
      nodes: [],
      companions: [],
      workspaces: [],
      modes: [],
      external_agents: [],
    }
  }
  catalogRequestedSpaceId = spaceId
  try {
    const res = await requestJson<SpaceCatalogResponse>(
      `/api/v1/office-bridge/spaces/${encodeURIComponent(spaceId)}/catalog`,
    )
    if (generation !== catalogLoadGeneration) return spaceCatalog.value
    spaceCatalog.value = {
      space_id: res.space_id || spaceId,
      nodes: res.nodes ?? [],
      companions: res.companions ?? [],
      workspaces: res.workspaces ?? [],
      modes: res.modes ?? [],
      external_agents: res.external_agents ?? [],
    }
    workThreadsError.value = null
    return spaceCatalog.value
  } catch (err: unknown) {
    if (generation !== catalogLoadGeneration) return spaceCatalog.value
    workThreadsError.value = err instanceof Error ? err.message : String(err)
    return spaceCatalog.value
  }
}

export async function loadConversationWorkThreads(convId: string): Promise<WorkThreadDto[]> {
  if (!convId || convId.startsWith('dmc_') || !session.accessToken) {
    return workThreadsByConvId.value[convId] ?? []
  }
  const generation = (threadLoadGenerationByConvId.get(convId) ?? 0) + 1
  threadLoadGenerationByConvId.set(convId, generation)
  const requestId = ++nextThreadLoadId
  pendingThreadLoads.add(requestId)
  workThreadsLoading.value = true
  try {
    const [activeRes, archivedRes] = await Promise.all([
      requestJson<WorkThreadsListResponse>(
        `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads?archived=false`,
      ),
      requestJson<WorkThreadsListResponse>(
        `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads?archived=true`,
      ),
    ])
    if (threadLoadGenerationByConvId.get(convId) !== generation) {
      return workThreadsByConvId.value[convId] ?? []
    }
    const mergedMap = new Map<string, WorkThreadDto>()
    for (const item of [...(activeRes.items ?? []), ...(archivedRes.items ?? [])]) {
      mergedMap.set(item.thread_id, item)
    }
    const merged = Array.from(mergedMap.values()).sort((a, b) => b.updated_at - a.updated_at)
    workThreadsByConvId.value = {
      ...workThreadsByConvId.value,
      [convId]: merged,
    }
    workThreadsError.value = null
    return merged
  } catch (err: unknown) {
    if (threadLoadGenerationByConvId.get(convId) !== generation) {
      return workThreadsByConvId.value[convId] ?? []
    }
    workThreadsError.value = err instanceof Error ? err.message : String(err)
    return workThreadsByConvId.value[convId] ?? []
  } finally {
    pendingThreadLoads.delete(requestId)
    workThreadsLoading.value = pendingThreadLoads.size > 0
  }
}

export async function createConversationWorkThread(
  convId: string,
  input: CreateWorkThreadRequest,
): Promise<CreateWorkThreadResponse> {
  if (!session.accessToken) {
    const now = Date.now()
    const threadId = `wth_${now.toString(36)}_${Math.random().toString(36).slice(2, 7)}`
    const dispatchId = `dsp_${now.toString(36)}`
    const localThread: WorkThreadDto = {
      thread_id: threadId,
      space_id: spaceCatalog.value.space_id || 'spc_local',
      parent_conversation_id: convId,
      root_message_id: input.root_message_id,
      title: input.title?.trim() || input.text.trim().slice(0, 48) || 'Work Thread',
      node_id: input.node_id,
      project_id: input.project_id,
      executor_kind: input.executor_kind ?? 'tinadec_mode',
      mode_version_id: input.mode_version_id,
      mode_slug: input.mode_slug,
      external_agent_id: input.external_agent_id,
      actor_companion_id: input.actor_companion_id,
      status: 'running',
      archived: false,
      archived_at: 0,
      created_by_user_id: session.userId || 'usr_self',
      created_at: now,
      updated_at: now,
    }
    upsertWorkThread(localThread)
    threadRuntimeById.value = {
      ...threadRuntimeById.value,
      [threadId]: {
        threadId,
        dispatchId,
        streamText: '',
        subTasks: [
          {
            id: `sub_${now}`,
            title: input.text.trim().slice(0, 64) || 'Queued dispatch',
            status: 'running',
            workerName: input.external_agent_id || input.mode_slug || 'DmaEA',
          },
        ],
        toolSteps: [],
        artifacts: [],
        updatedAt: now,
      },
    }
    activeWorkThreadId.value = threadId
    return { thread: localThread, dispatch_id: dispatchId }
  }

  const res = await requestJson<CreateWorkThreadResponse>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads`,
    {
      method: 'POST',
      body: JSON.stringify(input),
    },
  )
  upsertWorkThread(res.thread)
  activeWorkThreadId.value = res.thread.thread_id
  return res
}

export async function archiveConversationWorkThread(
  convId: string,
  threadId: string,
): Promise<WorkThreadDto | null> {
  const now = Date.now()
  const current = (workThreadsByConvId.value[convId] ?? []).find((t) => t.thread_id === threadId)
  if (!session.accessToken) {
    if (!current) return null
    const updated: WorkThreadDto = {
      ...current,
      archived: true,
      archived_at: now,
      updated_at: now,
    }
    upsertWorkThread(updated)
    if (activeWorkThreadId.value === threadId) activeWorkThreadId.value = null
    return updated
  }
  const res = await requestJson<ArchiveWorkThreadResponse>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads/${encodeURIComponent(threadId)}/archive`,
    { method: 'POST' },
  )
  upsertWorkThread(res.thread)
  if (activeWorkThreadId.value === threadId) activeWorkThreadId.value = null
  return res.thread
}

export async function unarchiveConversationWorkThread(
  convId: string,
  threadId: string,
): Promise<WorkThreadDto | null> {
  const now = Date.now()
  const current = (workThreadsByConvId.value[convId] ?? []).find((t) => t.thread_id === threadId)
  if (!session.accessToken) {
    if (!current) return null
    const updated: WorkThreadDto = {
      ...current,
      archived: false,
      archived_at: 0,
      updated_at: now,
    }
    upsertWorkThread(updated)
    return updated
  }
  const res = await requestJson<ArchiveWorkThreadResponse>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/work-threads/${encodeURIComponent(threadId)}/unarchive`,
    { method: 'POST' },
  )
  upsertWorkThread(res.thread)
  return res.thread
}

export async function decideInteractionGate(
  gateId: string,
  input: {
    decision: Exclude<InteractionGateDecision, 'pending' | 'expired'>
    nonce: string
    decisionPayload?: Record<string, unknown>
    idempotencyKey?: string
  },
): Promise<DecideInteractionGateResponse> {
  const idempotency_key =
    input.idempotencyKey ?? `gate_${gateId}_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`
  const body: DecideInteractionGateRequest = {
    decision: input.decision,
    nonce: input.nonce,
    idempotency_key,
    decision_payload: input.decisionPayload,
  }

  if (!session.accessToken) {
    const existing = interactionGates.value.find((g) => g.gate_id === gateId)
    const now = Date.now()
    const updated: InteractionGateDto = existing
      ? {
          ...existing,
          decision: input.decision,
          decision_payload_json: input.decisionPayload,
          decision_idempotency_key: idempotency_key,
          decided_by_user_id: session.userId || 'usr_self',
          decided_at: now,
        }
      : {
          gate_id: gateId,
          space_id: spaceCatalog.value.space_id || 'spc_local',
          conversation_id: '',
          dispatch_id: '',
          node_id: '',
          gate_kind: 'tool_approval',
          title: gateId,
          payload_json: {},
          nonce: input.nonce,
          expires_at: now + 60_000,
          decision: input.decision,
          decision_payload_json: input.decisionPayload,
          decision_idempotency_key: idempotency_key,
          decided_by_user_id: session.userId || 'usr_self',
          created_at: now,
          decided_at: now,
        }
    upsertInteractionGate(updated)
    return { ok: true, already_decided: false, notified_node: true, gate: updated }
  }

  const res = await requestJson<DecideInteractionGateResponse>(
    `/api/v1/office-bridge/gates/${encodeURIComponent(gateId)}/decide`,
    {
      method: 'POST',
      signal: AbortSignal.timeout(12_000),
      body: JSON.stringify(body),
    },
  ).catch((err: unknown) => {
    if (err instanceof Error && 'code' in err) {
      const gate = interactionGates.value.find((g) => g.gate_id === gateId)
      if (err.code === 'interaction_gate_expired' && gate?.decision === 'pending') {
        upsertInteractionGate({ ...gate, decision: 'expired' })
      } else if (err.code === 'interaction_gate_already_decided' && (!gate || gate.decision === 'pending')) {
        conflictedGateIds.add(gateId)
        if (gate) interactionGates.value = interactionGates.value.filter((g) => g.gate_id !== gateId)
      }
    }
    throw err
  })
  if (!res?.ok || res.gate?.gate_id !== gateId || res.gate.decision !== input.decision) {
    throw new Error('Invalid gate decision response')
  }
  upsertInteractionGate(res.gate)
  return res
}

export function handleNodeBusRealtimeEvent(eventName: string, raw: unknown): void {
  if (!raw || typeof raw !== 'object') return
  const data = raw as Record<string, unknown>

  if (eventName === 'office.manifest_sync') {
    // SSE carries counts, not the manifest arrays sent over the node socket.
    const spaceId = String(data.space_id ?? '')
    if (spaceId && spaceId === catalogRequestedSpaceId) void loadSpaceCatalog(spaceId)
    return
  }
  if (eventName === 'office.work_thread_created' || eventName === 'office.work_thread_started' || eventName === 'office.work_thread_archived') {
    const thread = data.thread as WorkThreadDto | undefined
    if (!thread?.thread_id || !thread.parent_conversation_id) return
    const runtime = threadRuntimeById.value[thread.thread_id]
    if (eventName === 'office.work_thread_started' && runtime && runtime.dispatchId !== data.dispatch_id) {
      delete threadRuntimeById.value[thread.thread_id]
    }
    upsertWorkThread(thread)
    return
  }
  if (eventName === NodeBusFrame.NodeManifestSync || eventName === 'office.node_manifest_sync') {
    const nodeId = String(data.node_id ?? '')
    if (!nodeId) return
    const nextWorkspaces = Array.isArray(data.workspaces)
      ? (data.workspaces as NodeWorkspaceDto[])
      : null
    const nextModes = Array.isArray(data.modes) ? (data.modes as NodeModeDto[]) : null
    const nextExternal = Array.isArray(data.external_agents)
      ? (data.external_agents as NodeExternalAgentDto[])
      : null
    spaceCatalog.value = {
      ...spaceCatalog.value,
      workspaces: nextWorkspaces
        ? [
            ...spaceCatalog.value.workspaces.filter((w) => w.node_id !== nodeId),
            ...nextWorkspaces,
          ]
        : spaceCatalog.value.workspaces,
      modes: nextModes
        ? [...spaceCatalog.value.modes.filter((m) => m.node_id !== nodeId), ...nextModes]
        : spaceCatalog.value.modes,
      external_agents: nextExternal
        ? [
            ...spaceCatalog.value.external_agents.filter((a) => a.node_id !== nodeId),
            ...nextExternal,
          ]
        : spaceCatalog.value.external_agents,
    }
    return
  }

  if (eventName === NodeBusFrame.SessionDelta || eventName === 'office.session_delta') {
    const threadId = String(data.thread_id ?? '')
    if (!threadId) return
    const prev = threadRuntimeById.value[threadId]
    const delta = String(data.delta ?? '')
    threadRuntimeById.value = {
      ...threadRuntimeById.value,
      [threadId]: {
        threadId,
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        streamText: `${prev?.streamText ?? ''}${delta}`,
        progressKind: prev?.progressKind,
        subTasks: prev?.subTasks ?? [],
        toolSteps: prev?.toolSteps ?? [],
        artifacts: prev?.artifacts ?? [],
        lastError: null,
        updatedAt: Date.now(),
      },
    }
    return
  }

  if (eventName === NodeBusFrame.SessionProgress || eventName === 'office.session_progress') {
    const threadId = String(data.thread_id ?? '')
    if (!threadId) return
    const prev = threadRuntimeById.value[threadId]
    const payload = (data.payload ?? {}) as Record<string, unknown>
    const rawTasks = Array.isArray(payload.tasks)
      ? (payload.tasks as WorkThreadSubTaskNode[])
      : Array.isArray(payload.steps)
        ? (payload.steps as WorkThreadSubTaskNode[])
        : null
    const nextSubTasks: WorkThreadSubTaskNode[] = rawTasks
      ? rawTasks
      : payload.title
        ? [
            ...(prev?.subTasks ?? []),
            {
              id: String(payload.id ?? `sub_${Date.now()}`),
              title: String(payload.title),
              status: (payload.status as WorkThreadSubTaskNode['status']) ?? 'running',
              workerName: payload.worker_name ? String(payload.worker_name) : undefined,
            },
          ]
        : prev?.subTasks ?? []
    threadRuntimeById.value = {
      ...threadRuntimeById.value,
      [threadId]: {
        threadId,
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        streamText: prev?.streamText ?? '',
        progressKind: (data.kind as SessionProgressKind) ?? prev?.progressKind,
        subTasks: nextSubTasks,
        toolSteps: prev?.toolSteps ?? [],
        artifacts: prev?.artifacts ?? [],
        lastError: prev?.lastError ?? null,
        updatedAt: Date.now(),
      },
    }
    return
  }

  if (eventName === NodeBusFrame.SessionArtifact || eventName === 'office.session_artifact') {
    const threadId = String(data.thread_id ?? '')
    if (!threadId) return
    const prev = threadRuntimeById.value[threadId]
    const artifact = data as unknown as SessionArtifactPayload
    const existing = prev?.artifacts ?? []
    const nextArtifacts = existing.some((a) => a.artifact_id === artifact.artifact_id)
      ? existing.map((a) => (a.artifact_id === artifact.artifact_id ? artifact : a))
      : [...existing, artifact]
    threadRuntimeById.value = {
      ...threadRuntimeById.value,
      [threadId]: {
        threadId,
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        streamText: prev?.streamText ?? '',
        progressKind: prev?.progressKind,
        subTasks: prev?.subTasks ?? [],
        toolSteps: prev?.toolSteps ?? [],
        artifacts: nextArtifacts,
        lastError: prev?.lastError ?? null,
        updatedAt: Date.now(),
      },
    }
    return
  }

  if (eventName === NodeBusFrame.SessionComplete || eventName === 'office.session_complete' || eventName === 'office.session_cancelled') {
    const threadId = String(data.thread_id ?? '')
    if (!threadId) return
    const prev = threadRuntimeById.value[threadId]
    const cancelled = eventName === 'office.session_cancelled'
    const summary = typeof data.summary === 'string' ? data.summary.trim() : ''
    threadRuntimeById.value[threadId] = {
      threadId, dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''), cancelled,
      streamText: summary || prev?.streamText || '',
      subTasks: prev?.subTasks ?? [], toolSteps: prev?.toolSteps ?? [],
      artifacts: Array.isArray(data.artifacts) && data.artifacts.length ? data.artifacts : prev?.artifacts ?? [],
      updatedAt: Date.now(),
    }
    for (const [convId, list] of Object.entries(workThreadsByConvId.value)) {
      if (list.some((t) => t.thread_id === threadId)) {
        workThreadsByConvId.value = {
          ...workThreadsByConvId.value,
          [convId]: list.map((t) =>
            t.thread_id === threadId ? { ...t, status: 'completed', updated_at: Date.now() } : t,
          ),
        }
      }
    }
    return
  }

  if (eventName === NodeBusFrame.SessionError || eventName === 'office.session_error') {
    const threadId = String(data.thread_id ?? '')
    if (!threadId) return
    const prev = threadRuntimeById.value[threadId]
    threadRuntimeById.value = {
      ...threadRuntimeById.value,
      [threadId]: {
        threadId,
        dispatchId: String(data.dispatch_id ?? prev?.dispatchId ?? ''),
        streamText: prev?.streamText ?? '',
        progressKind: prev?.progressKind,
        subTasks: prev?.subTasks ?? [],
        toolSteps: prev?.toolSteps ?? [],
        artifacts: prev?.artifacts ?? [],
        lastError: String(data.message ?? 'Execution error'),
        updatedAt: Date.now(),
      },
    }
    for (const [convId, list] of Object.entries(workThreadsByConvId.value)) {
      if (list.some((t) => t.thread_id === threadId)) {
        workThreadsByConvId.value = {
          ...workThreadsByConvId.value,
          [convId]: list.map((t) =>
            t.thread_id === threadId ? { ...t, status: 'failed', updated_at: Date.now() } : t,
          ),
        }
      }
    }
    return
  }

  if (eventName === NodeBusFrame.SessionArchive || eventName === 'office.session_archive') {
    const threadId = String(data.thread_id ?? '')
    const archived = Boolean(data.archived)
    if (!threadId) return
    for (const [convId, list] of Object.entries(workThreadsByConvId.value)) {
      if (list.some((t) => t.thread_id === threadId)) {
        workThreadsByConvId.value = {
          ...workThreadsByConvId.value,
          [convId]: list.map((t) =>
            t.thread_id === threadId
              ? { ...t, archived, archived_at: archived ? Date.now() : 0, updated_at: Date.now() }
              : t,
          ),
        }
      }
    }
    return
  }

  if (
    eventName === NodeBusFrame.InteractionGateRequested ||
    eventName === NodeBusFrame.InteractionGateDecided ||
    eventName === 'office.interaction_gate_requested' ||
    eventName === 'office.interaction_gate_decided'
  ) {
    const rawGate = (data.gate ?? data) as Record<string, unknown>
    const gateId = String(rawGate.gate_id ?? '')
    if (!gateId) return
    const existing = interactionGates.value.find((g) => g.gate_id === gateId)
    const gate: InteractionGateDto = {
      gate_id: gateId,
      space_id: String(rawGate.space_id ?? existing?.space_id ?? ''),
      conversation_id: String(rawGate.conversation_id ?? existing?.conversation_id ?? ''),
      thread_id: rawGate.thread_id ? String(rawGate.thread_id) : existing?.thread_id,
      dispatch_id: String(rawGate.dispatch_id ?? existing?.dispatch_id ?? ''),
      node_id: String(rawGate.node_id ?? existing?.node_id ?? ''),
      office_session_id: rawGate.office_session_id
        ? String(rawGate.office_session_id)
        : existing?.office_session_id,
      gate_kind: (rawGate.gate_kind as InteractionGateKind) ?? existing?.gate_kind ?? 'tool_approval',
      title: String(rawGate.title ?? existing?.title ?? 'Confirmation Required'),
      summary: rawGate.summary !== undefined ? String(rawGate.summary) : existing?.summary,
      payload_json:
        (rawGate.payload_json as Record<string, unknown>) ??
        (rawGate.payload as Record<string, unknown>) ??
        existing?.payload_json ??
        {},
      nonce: String(rawGate.nonce ?? existing?.nonce ?? ''),
      expires_at: Number(rawGate.expires_at ?? existing?.expires_at ?? Date.now() + 300_000),
      decision: (rawGate.decision as InteractionGateDecision) ?? existing?.decision ?? 'pending',
      decision_payload_json:
        (rawGate.decision_payload_json as Record<string, unknown>) ??
        (rawGate.decision_payload as Record<string, unknown>) ??
        existing?.decision_payload_json,
      decided_by_user_id: rawGate.decided_by_user_id
        ? String(rawGate.decided_by_user_id)
        : existing?.decided_by_user_id,
      decision_idempotency_key: rawGate.decision_idempotency_key
        ? String(rawGate.decision_idempotency_key)
        : existing?.decision_idempotency_key,
      created_at: Number(rawGate.created_at ?? existing?.created_at ?? Date.now()),
      decided_at: Number(rawGate.decided_at ?? existing?.decided_at ?? 0),
    }
    upsertInteractionGate(gate)
  }
}

export function formatExecutorBadge(thread: Pick<WorkThreadDto, 'executor_kind' | 'mode_slug' | 'external_agent_id'>): string {
  const kind: SessionExecutorKind =
    thread.executor_kind ?? (thread.external_agent_id ? 'external_cli' : 'tinadec_mode')
  if (kind === 'external_cli' && thread.external_agent_id) {
    return thread.external_agent_id.replace(/_/g, ' ')
  }
  const slug = thread.mode_slug || 'team'
  return slug.charAt(0).toUpperCase() + slug.slice(1)
}

export function resetWorkThreadsStateForTest(): void {
  resetWorkspaceThreadState()
}
