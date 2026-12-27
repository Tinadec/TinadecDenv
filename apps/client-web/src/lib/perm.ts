import { computed, ref, watch } from 'vue'
import type {
  AgentProfileDto,
  AgentProfilesListResponse,
  ChannelGetResponse,
  CompileNlPermissionsRequest,
  CompileNlPermissionsResponse,
  EffectivePolicy,
  PermissionDiffEntry,
  PermissionGrantDto,
  PermissionGrantsResponse,
  PutPermissionGrantsRequest,
  RoleListResponse,
  RoleTagDto,
} from '@denv/ui-core/generated/contracts.gen'
import { activeChannelEntry, bindChannelWrites, channelScope, channelWriteScope, setChannelExpired } from './channelRegistry'
import { adapter, channelBearer, session } from './client'
import { recordError } from './probe'

export const policy = ref<EffectivePolicy | null>(null)
export const agents = ref<AgentProfileDto[]>([])
export const roles = ref<RoleTagDto[]>([])
export const diffEntries = ref<PermissionDiffEntry[]>([])
export const diffWarnings = ref<string[]>([])
export const proposedGrants = ref<PermissionGrantDto[]>([])
export const appliedGrants = ref<PermissionGrantDto[]>([])
export const permError = ref<string | null>(null)

const sourcePrompt = ref('')

/** A readonly channel blocks writes, so the composer has to stop offering them. */
export const readonly = computed(() => channelWriteScope.value.expired || policy.value?.state === 'readonly_expired')
export const inGrace = computed(() => !readonly.value && policy.value?.state === 'grace')

function describe(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

let policyRequest = 0
let roleRequest = 0
watch([() => channelScope(activeChannelEntry.value), () => session.userId, () => session.baseUrl,
  () => activeChannelEntry.value?.channelId || session.channelId], () => {
  policyRequest++
  roleRequest++
  policy.value = null
  roles.value = []
  const entry = activeChannelEntry.value
  bindChannelWrites(entry?.baseUrl ?? session.baseUrl ?? '', entry?.channelId || session.channelId || '', session.userId ?? '')
}, { flush: 'sync', immediate: true })

// The gateway can fall back to an active policy. Only a fresh channel read may unlock.
export function noteExpiredHello(channelId: string): void {
  const scope = channelWriteScope.value
  if (channelId && scope.channelId === channelId) setChannelExpired(scope, true)
}

// Hydration and reconnect can request the same channel in either order.
export function beginPolicyLoad() {
  const request = ++policyRequest
  const scope = channelWriteScope.value
  return (data: { channel: { id: string }; policy?: EffectivePolicy }) => {
    const id = data.channel?.id
    const next = data.policy
    if (request !== policyRequest || scope !== channelWriteScope.value || !id ||
        (scope.channelId && scope.channelId !== id) || next?.channel_id !== id) return
    if (next.state !== 'active' && next.state !== 'grace' && next.state !== 'readonly_expired') return
    policy.value = next
    setChannelExpired(scope, next.state === 'readonly_expired')
  }
}

export async function loadPolicy(): Promise<void> {
  if (!channelBearer.value) return
  const apply = beginPolicyLoad()
  try {
    apply(await adapter.rest.call<ChannelGetResponse>('ChannelGet'))
  } catch (err: unknown) {
    // A failed refresh must not re-enable writes on a known read-only channel.
    recordError('channel_get_failed', describe(err))
  }
}

export async function loadAgents(): Promise<void> {
  if (!channelBearer.value) {
    agents.value = []
    return
  }
  try {
    const data = await adapter.rest.call<AgentProfilesListResponse>('AgentsList')
    agents.value = data.items ?? []
    permError.value = null
  } catch (err: unknown) {
    agents.value = []
    permError.value = describe(err)
    recordError('agents_list_failed', permError.value)
  }
}


export async function loadRoles(): Promise<void> {
  const request = ++roleRequest
  if (!channelBearer.value) {
    roles.value = []
    return
  }
  try {
    const data = await adapter.rest.call<RoleListResponse>('RolesList')
    if (request === roleRequest) roles.value = data.items ?? []
  } catch (err: unknown) {
    if (request !== roleRequest) return
    roles.value = []
    recordError('roles_list_failed', describe(err))
  }
}

export async function compileNl(agentId: string, instruction: string): Promise<void> {
  const text = instruction.trim()
  if (text === '') return
  try {
    const data = await adapter.rest.call<CompileNlPermissionsResponse, CompileNlPermissionsRequest>(
      'PermissionsCompileNl',
      { body: { target_type: 'agent', target_id: agentId, instruction: text } },
    )
    diffEntries.value = data.diff_summary ?? []
    diffWarnings.value = data.warnings ?? []
    proposedGrants.value = data.proposed_grants ?? []
    sourcePrompt.value = data.source_prompt ?? text
    permError.value = null
  } catch (err: unknown) {
    diffEntries.value = []
    proposedGrants.value = []
    permError.value = describe(err)
    recordError('perm_compile_failed', permError.value)
  }
}

export async function confirmGrants(agentId: string): Promise<void> {
  if (proposedGrants.value.length === 0) return
  try {
    const data = await adapter.rest.call<PermissionGrantsResponse, PutPermissionGrantsRequest>(
      'PermissionsGrantsPut',
      {
        body: {
          target_type: 'agent',
          target_id: agentId,
          source_prompt: sourcePrompt.value,
          grants: proposedGrants.value,
        },
      },
    )
    appliedGrants.value = data.items ?? []
    diffEntries.value = []
    diffWarnings.value = []
    proposedGrants.value = []
    permError.value = null
  } catch (err: unknown) {
    permError.value = describe(err)
    recordError('perm_grants_put_failed', permError.value)
  }
}

export function discardDiff(): void {
  diffEntries.value = []
  diffWarnings.value = []
  proposedGrants.value = []
}
