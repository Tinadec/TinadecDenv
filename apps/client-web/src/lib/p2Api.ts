import { requestJson } from './realApi'
import { session } from './client'

export type HistoryVisibility = 'all' | 'recent_100' | 'since_join'

export interface ConversationP2PolicyDto {
  channel_id: string
  conversation_id: string
  history_visibility: HistoryVisibility
  message_ttl_seconds: number
  updated_at: number
}

export function getConversationP2Policy(convId: string) {
  return requestJson<ConversationP2PolicyDto>(`/api/v1/conversations/${encodeURIComponent(convId)}/p2-policy`)
}

export function putConversationP2Policy(
  convId: string,
  body: { history_visibility: HistoryVisibility; message_ttl_seconds: number },
) {
  return requestJson<ConversationP2PolicyDto>(`/api/v1/conversations/${encodeURIComponent(convId)}/p2-policy`, {
    method: 'PUT',
    body,
  })
}

export function purgeConversationTTL(convId: string) {
  return requestJson<{ purged: number; message_ttl_seconds: number }>(
    `/api/v1/conversations/${encodeURIComponent(convId)}/ttl/purge`,
    { method: 'POST' },
  )
}

export interface ChannelWelcomeConfigDto {
  channel_id: string
  welcome_message: string
  default_conversation_ids: string[]
  updated_at: number
}

export function getChannelWelcomeConfig() {
  return requestJson<ChannelWelcomeConfigDto>('/api/v1/admin/welcome-config')
}

export function putChannelWelcomeConfig(body: { welcome_message: string; default_conversation_ids: string[] }) {
  return requestJson<ChannelWelcomeConfigDto>('/api/v1/admin/welcome-config', { method: 'PUT', body })
}

import type { PolicyDecision } from './policy'

export type { PolicyDecision }

export function explainChannelPermissions(params: {
  resource_kind?: string
  resource_id?: string
  action?: string
  actor_user_id?: string
} = {}) {
  return requestJson<PolicyDecision>('/api/v1/permissions/explain', {
    method: 'POST',
    body: {
      resource_kind: params.resource_kind || 'space',
      resource_id: params.resource_id || '',
      action: params.action || 'im.send_message',
      ...(params.actor_user_id ? { actor_user_id: params.actor_user_id } : {}),
    },
  })
}

export interface TwoFAStatusDto {
  enabled: boolean
  recovery_codes_remaining: number
}

export function getTwoFAStatus() {
  return requestJson<TwoFAStatusDto>('/api/v1/auth/me/2fa/status')
}

export function setupTwoFA() {
  return requestJson<{ secret: string; otpauth_uri: string; recovery_codes: string[] }>(
    '/api/v1/auth/me/2fa/setup',
    { method: 'POST' },
  )
}

export function verifyTwoFA(code: string) {
  return requestJson<{ enabled: boolean }>('/api/v1/auth/me/2fa/verify', {
    method: 'POST',
    body: { code },
  })
}

export function disableTwoFA(code: string) {
  return requestJson<{ enabled: boolean }>('/api/v1/auth/me/2fa/disable', {
    method: 'POST',
    body: { code },
  })
}

export async function downloadPersonalDataExport(): Promise<void> {
  const base = (session.baseUrl || '').replace(/\/+$/, '')
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (session.accessToken) headers.Authorization = `Bearer ${session.accessToken}`
  const res = await fetch(`${base}/api/v1/auth/me/export`, { headers })
  if (!res.ok) throw new Error(`Export failed (HTTP ${res.status})`)
  const blob = await res.blob()
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = 'tinadec-account-export.json'
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
