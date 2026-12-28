import { requestJson } from './realApi'

// ---- Group Management P1 ----
export function patchGroupMemberRole(convId: string, memberId: string, role: 'admin' | 'member') {
  return requestJson<{ conversation_id: string; member_id: string; role: string }>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/members/${encodeURIComponent(memberId)}`,
    { method: 'PATCH', body: { role } },
  )
}

export function transferGroupOwnership(convId: string, newOwnerUserId: string) {
  return requestJson<{ transferred: boolean; conversation_id: string; new_owner_user_id: string }>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/transfer-ownership`,
    { method: 'POST', body: { new_owner_user_id: newOwnerUserId } },
  )
}

export interface PinnedMessageItem {
  id: string
  conversation_id: string
  sender_id: string
  sender_name?: string
  body_text: string
  seq: number
  created_at: number
}

export function listPinnedMessages(convId: string) {
  return requestJson<{ items: PinnedMessageItem[] }>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/pinned`,
  )
}

export function listArchivedConversations() {
  return requestJson<{
    items: Array<{ id: string; title: string; kind: string; topic?: string; archived: boolean; updated_at: number }>
  }>('/api/v1/conversations/archived')
}

export function hideConversation(convId: string) {
  return requestJson<{ hidden: boolean; conversation_id: string }>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/hide`,
    { method: 'POST' },
  )
}

export function createGroupInviteLink(
  convId: string,
  body: { expires_in_hours?: number; max_uses?: number; require_approval?: boolean; label?: string },
) {
  return requestJson<{
    invite: { id: string; code: string; token: string; invite_url?: string; expires_at?: number | null }
    conversation_id: string
  }>(`/api/v1/conversations/${encodeURIComponent(convId)}/invites`, { method: 'POST', body })
}

export interface GroupJoinRequestItem {
  id: string
  user_id: string
  display_name: string
  invite_id: string
  note: string
  status: string
  created_at: number
}

export function listGroupJoinRequests(convId: string) {
  return requestJson<{ items: GroupJoinRequestItem[] }>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/join-requests`,
  )
}

export function decideGroupJoinRequest(convId: string, reqId: string, approve: boolean, reason = '') {
  return requestJson<{ id: string; status: string }>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/join-requests/${encodeURIComponent(reqId)}/${approve ? 'approve' : 'reject'}`,
    { method: 'POST', body: { reason } },
  )
}

export interface GroupAiPolicyDto {
  conversation_id: string
  companion_policy: 'all' | 'allowlist' | 'none'
  allowed_companion_ids: string[]
  autonomous_agent_ids: string[]
}

export function getGroupAiPolicy(convId: string) {
  return requestJson<GroupAiPolicyDto>(`/api/v1/conversations/${encodeURIComponent(convId)}/ai-policy`)
}

export function putGroupAiPolicy(
  convId: string,
  body: {
    companion_policy?: 'all' | 'allowlist' | 'none'
    allowed_companion_ids?: string[]
    autonomous_agent_ids?: string[]
  },
) {
  return requestJson<{ updated: boolean }>(`/api/v1/conversations/${encodeURIComponent(convId)}/ai-policy`, {
    method: 'PUT',
    body,
  })
}

// ---- Channel Management P1 ----
export function leaveActiveChannel() {
  return requestJson<{ left: boolean; channel_id: string }>('/api/v1/channel/leave', { method: 'POST' })
}

export function deleteActiveChannel(confirmName: string) {
  return requestJson<{ deleted: boolean; channel_id: string }>('/api/v1/channel', {
    method: 'DELETE',
    body: { confirm_name: confirmName },
  })
}

export function kickChannelMember(userId: string) {
  return requestJson<{ removed: boolean; user_id: string }>(
    `/api/v1/admin/members/${encodeURIComponent(userId)}`,
    { method: 'DELETE' },
  )
}

export interface ChannelBanItem {
  id: string
  user_id: string
  reason: string
  expires_at: number
  created_by: string
  created_at: number
}

export function listChannelBans() {
  return requestJson<{ items: ChannelBanItem[] }>('/api/v1/admin/bans')
}

export function banChannelMember(userId: string, reason: string, kick = true, expiresAt = 0) {
  return requestJson<ChannelBanItem>('/api/v1/admin/bans', {
    method: 'POST',
    body: { user_id: userId, reason, kick, expires_at: expiresAt },
  })
}

export function unbanChannelMember(userId: string) {
  return requestJson<{ unbanned: boolean }>(`/api/v1/admin/bans/${encodeURIComponent(userId)}`, {
    method: 'DELETE',
  })
}

export function getMyChannelNickname() {
  return requestJson<{ nickname: string }>('/api/v1/channel/me/profile')
}

export function setMyChannelNickname(nickname: string) {
  return requestJson<{ nickname: string }>('/api/v1/channel/me/profile', {
    method: 'PATCH',
    body: { nickname },
  })
}

export function listChannelAuditLogs(limit = 30) {
  return requestJson<{
    items: Array<{
      id: string
      action: string
      actor_handle: string
      resource_type: string
      resource_id: string
      status: string
      created_at: number
    }>
  }>(`/api/v1/admin/audit-logs?limit=${limit}`)
}

// ---- Personal Settings P1 ----
export function getMePreferences() {
  return requestJson<{ preferences: Record<string, unknown>; updated_at: number }>('/api/v1/auth/me/preferences')
}

export function patchMePreferences(patch: Record<string, unknown>) {
  return requestJson<{ preferences: Record<string, unknown>; updated_at: number }>('/api/v1/auth/me/preferences', {
    method: 'PATCH',
    body: patch,
  })
}

export function changeMyPassword(currentPassword: string, newPassword: string, revokeOtherDevices: boolean) {
  return requestJson<{ changed: boolean; revoked_other_sessions: number }>('/api/v1/auth/me/password', {
    method: 'POST',
    body: { current_password: currentPassword, new_password: newPassword, revoke_other_devices: revokeOtherDevices },
  })
}

export function renameMySession(sessionId: string, deviceName: string) {
  return requestJson<{ id: string; device_name: string }>(
    `/api/v1/auth/me/sessions/${encodeURIComponent(sessionId)}`,
    { method: 'PATCH', body: { device_name: deviceName } },
  )
}

export interface LinkedIdentityItem {
  provider: string
  issuer: string
  subject: string
  email: string
  display_name: string
  created_at: number
}

export function listMyIdentities() {
  return requestJson<{ items: LinkedIdentityItem[] }>('/api/v1/auth/me/identities')
}

export function unlinkMyIdentity(provider: string) {
  return requestJson<{ unlinked: boolean }>(`/api/v1/auth/me/identities/${encodeURIComponent(provider)}`, {
    method: 'DELETE',
  })
}

export interface BlockedUserItem {
  blocked_user_id: string
  reason: string
  created_at: number
}

export function listMyBlocks() {
  return requestJson<{ items: BlockedUserItem[] }>('/api/v1/auth/me/blocks')
}

export function blockUser(blockedUserId: string, reason = '') {
  return requestJson<{ blocked: boolean }>('/api/v1/auth/me/blocks', {
    method: 'POST',
    body: { blocked_user_id: blockedUserId, reason },
  })
}

export function unblockUser(userId: string) {
  return requestJson<{ unblocked: boolean }>(`/api/v1/auth/me/blocks/${encodeURIComponent(userId)}`, {
    method: 'DELETE',
  })
}

export function getMyPresence() {
  return requestJson<{ status: 'online' | 'busy' | 'away' | 'invisible'; status_text: string }>(
    '/api/v1/auth/me/presence',
  )
}

export function putMyPresence(status: 'online' | 'busy' | 'away' | 'invisible', statusText = '') {
  return requestJson<{ status: string; status_text: string }>('/api/v1/auth/me/presence', {
    method: 'PUT',
    body: { status, status_text: statusText },
  })
}

// Existing backend Personal Access Tokens (PAT) & WebPush
export interface PersonalApiTokenItem {
  id: string
  name: string
  token_prefix: string
  scopes: string[]
  created_at: number
  last_used_at: number
  revoked_at: number
}

export function listPersonalApiTokens() {
  return requestJson<{ items: PersonalApiTokenItem[] }>('/api/v1/permissions/api-tokens')
}

export function createPersonalApiToken(name: string, scopes: string[]) {
  return requestJson<{ token: PersonalApiTokenItem; plaintext_token: string }>('/api/v1/permissions/api-tokens', {
    method: 'POST',
    body: { name, scopes },
  })
}

export function revokePersonalApiToken(id: string) {
  return requestJson<{ deleted?: boolean }>(`/api/v1/permissions/api-tokens/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  })
}

export function getWebPushPublicKey() {
  return requestJson<{ public_key?: string; vapid_public_key?: string; enabled?: boolean }>(
    '/api/v1/notify/webpush/public-key',
  )
}

export function subscribeWebPush(subscription: PushSubscriptionJSON) {
  return requestJson<{ ok?: boolean; id?: string }>('/api/v1/notify/webpush/subscribe', {
    method: 'POST',
    body: subscription,
  })
}
