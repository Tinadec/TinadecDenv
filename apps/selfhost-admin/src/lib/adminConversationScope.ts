import type { PatchConversationRequest } from '@denv/ui-core/socialAdminClient'
import type { PutAdminConnectorRequest } from '@/lib/api'

export interface ConversationScopeItem {
  id: string
  kind: string
  archived?: boolean
  title?: string
}

export interface AdminSessionScope {
  authenticated?: boolean
  user_id?: string | null
  channel_id?: string | null
}

export interface PrivateGrantNotice {
  id: string
  title: string
  kind: string
}

export interface GuestConversationGrantPlan {
  grantableActive: ConversationScopeItem[]
  retainedArchived: ConversationScopeItem[]
  privateGrants: PrivateGrantNotice[]
}



export function isManageableConversationKind(kind: string | null | undefined): boolean {
  const value = (kind ?? '').trim().toLowerCase()
  return value === 'group' || value === 'announcement'
}

export function isActiveGrantTarget(item: { kind: string; archived?: boolean } | null | undefined): boolean {
  return !!item && isManageableConversationKind(item.kind) && item.archived !== true
}

type GroupFields = Pick<PatchConversationRequest, 'title' | 'topic' | 'description' | 'companion_policy' | 'allowed_companion_ids'>

export function changedGroupFields(original: GroupFields, edit: Required<GroupFields>): GroupFields {
  const patch: GroupFields = {}
  for (const key of ['title', 'topic', 'description'] as const) {
    const value = edit[key].trim()
    if (value !== (original[key] ?? '')) patch[key] = value
  }
  const policy = edit.companion_policy
  if (policy !== (original.companion_policy ?? 'all')) patch.companion_policy = policy
  if (policy === 'allowlist') {
    const old = original.allowed_companion_ids ?? []
    const ids = edit.allowed_companion_ids
    if (patch.companion_policy || old.length !== ids.length || old.some((id) => !ids.includes(id))) {
      patch.allowed_companion_ids = ids
    }
  } else if (patch.companion_policy) {
    patch.allowed_companion_ids = []
  }
  return patch
}

export function filterAdminManagedConversations<T extends { kind: string }>(items: readonly T[]): T[] {
  return items.filter((item) => isManageableConversationKind(item.kind))
}

/**
 * Account or workspace identity. Token refresh of the same account does not
 * change the key; switching away and back does, so callers must clear state.
 */
export function adminSessionScopeKey(session: AdminSessionScope | null | undefined): string {
  if (!session?.authenticated) return ''
  const userId = session.user_id?.trim() ?? ''
  const channelId = session.channel_id?.trim() ?? ''
  if (!userId || !channelId) return ''
  return `${userId}:${channelId}`
}

export function planGuestConversationGrants(
  catalog: readonly ConversationScopeItem[],
  grantedIds: readonly string[],
): GuestConversationGrantPlan {
  const byId = new Map(catalog.map((item) => [item.id, item]))
  const granted = [...new Set(grantedIds.map((id) => id.trim()).filter(Boolean))]
  const grantableActive = catalog.filter((item) => isActiveGrantTarget(item))
  const retainedArchived = granted
    .map((id) => byId.get(id))
    .filter(
      (item): item is ConversationScopeItem =>
        !!item && isManageableConversationKind(item.kind) && item.archived === true,
    )
  const privateGrants: PrivateGrantNotice[] = []
  for (const id of granted) {
    const item = byId.get(id)
    if (!item || !isManageableConversationKind(item.kind)) {
      privateGrants.push({
        id,
        title: item?.title?.trim() || id,
        kind: item?.kind || 'unknown',
      })
    }
  }
  return { grantableActive, retainedArchived, privateGrants }
}

export function selectableGuestConversationIds(
  catalog: readonly ConversationScopeItem[],
  grantedIds: readonly string[],
): string[] {
  const plan = planGuestConversationGrants(catalog, grantedIds)
  const allowed = new Set([
    ...plan.grantableActive.map((item) => item.id),
    ...plan.retainedArchived.map((item) => item.id),
  ])
  return grantedIds.filter((id) => allowed.has(id))
}

export function guestConversationIdsForSave(input: {
  selectedIds: readonly string[]
  catalog: readonly ConversationScopeItem[]
  grantedIds: readonly string[]
  revokedPrivateIds: readonly string[]
}): { conversationIds: string[]; blockedPrivate: PrivateGrantNotice[] } {
  const plan = planGuestConversationGrants(input.catalog, input.grantedIds)
  const revoked = new Set(input.revokedPrivateIds)
  const blockedPrivate = plan.privateGrants.filter((grant) => !revoked.has(grant.id))
  if (blockedPrivate.length > 0) {
    return { conversationIds: [], blockedPrivate }
  }
  const activeIds = new Set(plan.grantableActive.map((item) => item.id))
  const archivedIds = new Set(plan.retainedArchived.map((item) => item.id))
  const conversationIds = [...new Set(input.selectedIds.map((id) => id.trim()).filter(Boolean))].filter(
    (id) => activeIds.has(id) || archivedIds.has(id),
  )
  return { conversationIds, blockedPrivate: [] }
}

export function privateGrantBlockMessage(grants: readonly PrivateGrantNotice[]): string {
  const names = grants.map((grant) => grant.title || grant.id).join('、')
  return `旧私聊授权不能提交，请先撤除后再保存：${names}。工作项和里程碑会保留。`
}

export function isInvalidConnectorTarget(
  catalog: readonly ConversationScopeItem[],
  conversationId: string,
): boolean {
  const item = catalog.find((entry) => entry.id === conversationId)
  return !isActiveGrantTarget(item)
}

/** New bindings start unselected. Editing keeps the original id and never jumps to the first row. */
export function initialConnectorConversationId(binding?: { conversation_id?: string | null } | null): string {
  return binding?.conversation_id?.trim() ?? ''
}

/**
 * Disable an existing binding without retargeting it or touching credentials.
 * Callers must not add delete/credentials/other fields.
 */
export function buildConnectorDisablePayload(binding: {
  id: string
  conversation_id: string
  external_channel_id: string
  sync_mode?: string | null
}): PutAdminConnectorRequest {
  return {
    id: binding.id,
    conversation_id: binding.conversation_id,
    external_channel_id: binding.external_channel_id,
    sync_mode: binding.sync_mode || undefined,
    enabled: false,
  }
}
