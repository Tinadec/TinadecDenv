import { computed, ref } from 'vue'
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
import { adapter, channelBearer } from './client'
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
export const readonly = computed(() => policy.value?.state === 'readonly_expired')
export const inGrace = computed(() => policy.value?.state === 'grace')

function describe(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export async function loadPolicy(): Promise<void> {
  // Channel policy is channel-scope: signed out there is nothing to read, and the
  // call would only come back 401/409.
  if (!channelBearer.value) {
    policy.value = null
    return
  }
  try {
    const data = await adapter.rest.call<ChannelGetResponse>('ChannelGet')
    policy.value = data.policy
  } catch (err: unknown) {
    policy.value = null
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
  if (!channelBearer.value) {
    roles.value = []
    return
  }
  try {
    const data = await adapter.rest.call<RoleListResponse>('RolesList')
    roles.value = data.items ?? []
  } catch (err: unknown) {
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
