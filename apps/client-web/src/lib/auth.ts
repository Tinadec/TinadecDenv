import type {
  AuthResponse,
  ChannelTicketRequest,
  ChannelTicketResponse,
  SetupActivateRequest,
  SetupActivateResponse,
} from '@denv/ui-core/generated/contracts.gen'
import { adapter, session, startAdapter } from './client'
import { getActiveCacheScope } from './localCacheDb'
import { stopOfficeBridgeEvents } from './officeBridge'
import { stopOutboxAndPurgeScope } from './outbox'
import {
  getSetupStatus,
  postAuthLogin,
  postAuthLogout,
  postAuthRefresh,
  type SetupStatusDto,
} from './realApi'
import { enterSignedOutGate } from './sessionBoot'

export function fetchSetupStatus(): Promise<SetupStatusDto> {
  return getSetupStatus()
}

export function activate(request: SetupActivateRequest): Promise<SetupActivateResponse> {
  return adapter.rest.call<SetupActivateResponse, SetupActivateRequest>('SetupActivate', {
    body: request,
  })
}

export async function login(identifier: string, password: string): Promise<AuthResponse> {
  const response = await postAuthLogin(identifier, password)
  session.saveAuth(response.access_token, response.refresh_token, response.user.id)
  return response
}

export async function refresh(): Promise<AuthResponse> {
  const refreshToken = session.refreshToken
  if (refreshToken === null) throw new Error('No refresh token stored')
  const response = await postAuthRefresh(refreshToken)
  session.saveAuth(response.access_token, response.refresh_token, response.user.id)
  return response
}

export async function issueChannelTicket(channelId: string): Promise<ChannelTicketResponse> {
  const response = await adapter.rest.call<ChannelTicketResponse, ChannelTicketRequest>(
    'AuthChannelTicket',
    { body: { channel_id: channelId } },
  )
  session.saveChannelTicket(channelId, response.ticket_jwt, response.expires_at)
  return response
}

export async function reconnect(): Promise<void> {
  await adapter.stop()
  await startAdapter()
}

export async function logout(): Promise<void> {
  const refreshToken = session.refreshToken
  const activeScope = getActiveCacheScope()
  try {
    await postAuthLogout(refreshToken)
  } catch {
    // Ignore logout network error; always clear local session.
  } finally {
    // Codex P0 #1: stop Outbox replay & atomically clear scoped IDB cache BEFORE wiping auth credentials.
    stopOfficeBridgeEvents()
    await stopOutboxAndPurgeScope(activeScope).catch(() => {})
    session.clear()
    await adapter.stop().catch(() => {})
    enterSignedOutGate()
  }
}
