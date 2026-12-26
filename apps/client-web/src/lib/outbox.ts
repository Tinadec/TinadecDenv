import { computed, ref } from 'vue'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import {
  buildConvScopePrefix,
  buildScopePrefix,
  clearScopeData,
  deleteScopedOutboxRecord,
  getActiveCacheScope,
  isMessageAck,
  isValidScope,
  listScopedOutboxRecords,
  putScopedOutboxRecord,
  type CacheScope,
  type OutboxDeliveryStatus,
  type ScopedOutboxRecord,
} from './localCacheDb'
import { recordError } from './probe'
import { isGlobalDmConversationId } from './realApi'

/**
 * Strictly Multi-Scope Isolated Outbox State Machine (`apps/client-web` Pillar 1.2).
 *
 * Replaces legacy unscoped global listing with composite scope
 * `(serverOrigin, userId, channelId, conversationId)` enforcement:
 * - State machine: `pending -> sending -> acked / retry_wait / permanent_failed`
 * - Exponential backoff (`1s, 2s, 4s, 8s, 16s`, max 5 attempts); HTTP 4xx -> immediate `permanent_failed`.
 * - Atomic `stopOutboxAndPurgeScope(scope)` halts all in-flight/scheduled replays and wipes the
 *   current scope's IndexedDB cache + outbox before logout. Workspace changes only pause replay.
 */

export const OUTBOX_MAX_ATTEMPTS = 5
export const OUTBOX_BASE_BACKOFF_MS = 1000
export const OUTBOX_MAX_BACKOFF_MS = 30_000
export const CATCHUP_GAP_THRESHOLD = 200

export interface OutboxEntry {
  key: string
  queue_id?: string
  local_id: string
  server_origin: string
  user_id: string
  channel_id: string
  conversation_id: string
  client_msg_id: string
  status: OutboxDeliveryStatus
  attempts: number
  max_attempts: number
  next_retry_at: number
  last_error?: string
  body: string
  preview_text: string
  payload_json: Record<string, unknown>
  thread_root_id?: string
  reply_to_id?: string
  topic_title?: string
  created_at: number
  updated_at: number
}

export type OutboxSendExecutor = (
  record: ScopedOutboxRecord,
) => Promise<{ ok: true; message: MessageDto } | { ok: false; status?: number; message: string; permanent?: boolean }>

export type JumpMessageState =
  | 'loaded'
  | 'out_of_window_loaded'
  | 'recalled_or_deleted'
  | 'server_gap'

export interface JumpMessageResult {
  state: JumpMessageState
  messageId: string
  seq?: number
  duplicateSeqCount?: number
}

export const outboxPending = ref<OutboxEntry[]>([])
export const outboxGapReloadNotice = ref<string | null>(null)

export const activeScopeOutboxCount = computed(() =>
  outboxPending.value.filter((e) => e.status !== 'acked').length,
)

let activeExecutor: OutboxSendExecutor | null = null
let canReplay: ((record: ScopedOutboxRecord) => boolean) | undefined
let activeScopeKey = ''
let replayGeneration = 0
let latestRefresh = 0
let replayTimer: ReturnType<typeof setTimeout> | null = null
let replayInFlight = false
let onAckedCallback: ((record: ScopedOutboxRecord, persisted: MessageDto) => void) | null = null
let onFailedCallback: ((record: ScopedOutboxRecord, error: string, permanent: boolean) => void) | null = null

function recordToEntry(r: ScopedOutboxRecord): OutboxEntry {
  return {
    key: r.key,
    queue_id: r.queueId,
    local_id: r.localMessageId,
    server_origin: r.serverOrigin,
    user_id: r.userId,
    channel_id: r.channelId,
    conversation_id: r.conversationId,
    client_msg_id: r.clientMsgId,
    status: r.status,
    attempts: r.attempts,
    max_attempts: r.maxAttempts,
    next_retry_at: r.nextRetryAt,
    last_error: r.lastError,
    body: r.body,
    preview_text: r.previewText,
    payload_json: r.payloadJson,
    thread_root_id: r.threadRootId,
    reply_to_id: r.replyToId,
    topic_title: r.topicTitle,
    created_at: r.createdAt,
    updated_at: r.updatedAt,
  }
}

export function isPermanentFailureStatus(status?: number): boolean {
  if (typeof status !== 'number' || status === 0) return false
  // 408 Request Timeout & 429 Too Many Requests are retryable; other 4xx are permanent rejections
  if (status === 408 || status === 429) return false
  return status >= 400 && status < 500
}

export function computeOutboxBackoffMs(attempt: number): number {
  const safeAttempt = Math.max(1, attempt)
  return Math.min(OUTBOX_MAX_BACKOFF_MS, OUTBOX_BASE_BACKOFF_MS * 2 ** (safeAttempt - 1))
}

export function configureOutboxCallbacks(opts: {
  executor?: OutboxSendExecutor
  canReplay?: (record: ScopedOutboxRecord) => boolean
  onAcked?: (record: ScopedOutboxRecord, persisted: MessageDto) => void
  onFailed?: (record: ScopedOutboxRecord, error: string, permanent: boolean) => void
}): void {
  activeExecutor = opts.executor ?? null
  canReplay = opts.canReplay
  onAckedCallback = opts.onAcked ?? null
  onFailedCallback = opts.onFailed ?? null
}

function clearReplayTimer(): void {
  if (replayTimer) {
    clearTimeout(replayTimer)
    replayTimer = null
  }
}

export function stopOutboxReplay(): void {
  replayGeneration += 1
  clearReplayTimer()
  replayInFlight = false
  activeScopeKey = ''
  outboxPending.value = []
  outboxGapReloadNotice.value = null
}

function ownsView(generation: number, prefix: string): boolean {
  return generation === replayGeneration && (!activeScopeKey || prefix === activeScopeKey)
}

export async function refreshOutbox(explicitScope?: CacheScope): Promise<OutboxEntry[]> {
  const scope = explicitScope ?? getActiveCacheScope()
  if (!isValidScope(scope)) {
    stopOutboxReplay()
    return []
  }
  const prefix = buildScopePrefix(scope)
  if (activeScopeKey && activeScopeKey !== prefix) stopOutboxReplay()
  const generation = replayGeneration
  const ticket = ++latestRefresh
  activeScopeKey = prefix
  try {
    const records = await listScopedOutboxRecords(scope, 'outbox')
    const filtered = records.filter(
      (r) => r.scopePrefix === prefix && r.status !== 'acked',
    )
    const entries = filtered.map(recordToEntry)
    if (ticket === latestRefresh && ownsView(generation, prefix)) outboxPending.value = entries
    return entries
  } catch (err: unknown) {
    recordError('outbox_list_failed', err instanceof Error ? err.message : String(err))
    return []
  }
}

export async function enqueueScopedOutboxMessage(params: {
  scope?: CacheScope
  queueId?: string
  conversationId: string
  clientMsgId: string
  localMessageId: string
  body: string
  previewText: string
  payloadJson: Record<string, unknown>
  threadRootId?: string
  replyToId?: string
  topicTitle?: string
  maxAttempts?: number
}): Promise<ScopedOutboxRecord | null> {
  const scope = params.scope ?? getActiveCacheScope()
  if (!isValidScope(scope) || !params.conversationId.trim() || !params.clientMsgId.trim()) {
    return null
  }
  const generation = replayGeneration
  const scopePrefix = buildScopePrefix(scope)
  const convScopePrefix = buildConvScopePrefix({ ...scope, conversationId: params.conversationId })
  const now = Date.now()
  const record: ScopedOutboxRecord = {
    key: `${convScopePrefix}|outbox|${encodeURIComponent(params.clientMsgId.trim())}`,
    queueId: params.queueId ?? crypto.randomUUID(),
    scopePrefix,
    convScopePrefix,
    kind: 'outbox',
    serverOrigin: scope.serverOrigin,
    userId: scope.userId.trim(),
    channelId: scope.channelId.trim(),
    conversationId: params.conversationId.trim(),
    clientMsgId: params.clientMsgId.trim(),
    localMessageId: params.localMessageId,
    threadRootId: params.threadRootId,
    replyToId: params.replyToId,
    body: params.body,
    previewText: params.previewText,
    payloadJson: { ...params.payloadJson },
    topicTitle: params.topicTitle,
    status: 'pending',
    attempts: 0,
    maxAttempts: params.maxAttempts ?? OUTBOX_MAX_ATTEMPTS,
    nextRetryAt: now,
    createdAt: now,
    updatedAt: now,
  }
  await putScopedOutboxRecord(record)
  if (ownsView(generation, scopePrefix)) await refreshOutbox(scope)
  return record
}

export async function markOutboxAcked(
  clientMsgId: string, conversationId: string, scope: CacheScope, queueId: string | undefined,
): Promise<boolean> {
  if (!isValidScope(scope) || !conversationId.trim() || !clientMsgId.trim()) return false
  const generation = replayGeneration
  const prefix = buildConvScopePrefix({ ...scope, conversationId })
  const removed = await deleteScopedOutboxRecord(`${prefix}|outbox|${encodeURIComponent(clientMsgId.trim())}`, queueId)
  if (removed && generation === replayGeneration && activeScopeKey === buildScopePrefix(scope)) await refreshOutbox(scope)
  return removed
}

export async function replayScopedOutbox(
  explicitScope?: CacheScope,
  executorOverride?: OutboxSendExecutor,
): Promise<{ acked: number; retried: number; permanentFailed: number }> {
  const scope = explicitScope ?? getActiveCacheScope()
  const exec = executorOverride ?? activeExecutor
  if (!isValidScope(scope) || !exec) {
    return { acked: 0, retried: 0, permanentFailed: 0 }
  }
  const scopePrefix = buildScopePrefix(scope)
  const gen = replayGeneration
  const current = () => ownsView(gen, scopePrefix)
  const allowed = exec === activeExecutor ? canReplay : undefined
  if (!current() || replayInFlight) {
    return { acked: 0, retried: 0, permanentFailed: 0 }
  }

  activeScopeKey = scopePrefix
  replayInFlight = true
  clearReplayTimer()
  let acked = 0
  let retried = 0
  let permanentFailed = 0
  let earliestNextRetry = Number.POSITIVE_INFINITY

  try {
    const records = await listScopedOutboxRecords(scope, 'outbox')
    const now = Date.now()
    for (const rec of records) {
      if (!current()) break
      if (rec.scopePrefix !== scopePrefix || rec.status === 'acked' || rec.status === 'permanent_failed') continue
      if (allowed && !allowed(rec)) continue
      if (rec.status === 'retry_wait' && rec.nextRetryAt > now) {
        earliestNextRetry = Math.min(earliestNextRetry, rec.nextRetryAt)
        continue
      }

      const sending: ScopedOutboxRecord = {
        ...rec,
        status: 'sending',
        attempts: rec.attempts + 1,
        updatedAt: Date.now(),
      }
      if (!await putScopedOutboxRecord(sending, rec)) continue
      if (!current() || (allowed && !allowed(sending))) {
        await putScopedOutboxRecord(rec, sending)
        continue
      }
      let result: Awaited<ReturnType<OutboxSendExecutor>>
      try {
        result = await exec(sending)
        if (result.ok && !isMessageAck(result.message, sending.conversationId, sending.userId, sending.clientMsgId,
          isGlobalDmConversationId(sending.conversationId) ? '' : sending.channelId, sending.threadRootId)) {
          result = { ok: false, message: 'Message acknowledgement mismatch' }
        }
      } catch (err: unknown) {
        result = {
          ok: false,
          message: err instanceof Error ? err.message : String(err),
        }
      }

      if (result.ok) {
        if (!await deleteScopedOutboxRecord(sending.key, sending.queueId)) continue
        acked += 1
        if (!current()) break
        if (!allowed || allowed(sending)) onAckedCallback?.(sending, result.message)
        continue
      }

      // A group may have been archived while the POST was outstanding. Keep
      // the prior retry budget, but never recreate an entry purged by a leave/ACK.
      if (!current() || (allowed && !allowed(sending))) {
        await putScopedOutboxRecord(rec, sending)
        continue
      }
      const permanent = Boolean(result.permanent) || isPermanentFailureStatus(result.status) ||
        sending.attempts >= sending.maxAttempts
      const failedAt = Date.now()
      const failed: ScopedOutboxRecord = {
        ...sending,
        status: permanent ? 'permanent_failed' : 'retry_wait',
        nextRetryAt: permanent ? sending.nextRetryAt : failedAt + computeOutboxBackoffMs(sending.attempts),
        lastError: result.message,
        updatedAt: failedAt,
      }
      if (!await putScopedOutboxRecord(failed, sending)) continue
      if (!current() || (allowed && !allowed(failed))) {
        await putScopedOutboxRecord(rec, failed)
        continue
      }
      if (permanent) permanentFailed += 1
      else {
        retried += 1
        earliestNextRetry = Math.min(earliestNextRetry, failed.nextRetryAt)
      }
      onFailedCallback?.(failed, result.message, permanent)
    }
  } finally {
    if (current()) await refreshOutbox(scope)
    if (gen === replayGeneration) {
      replayInFlight = false
      if (current() && Number.isFinite(earliestNextRetry)) {
        const delay = Math.max(250, earliestNextRetry - Date.now())
        replayTimer = setTimeout(() => {
          if (current()) void replayScopedOutbox(scope, exec)
        }, delay)
      }
    }
  }

  return { acked, retried, permanentFailed }
}

/**
 * Atomically halts all Outbox replay activity and purges all IndexedDB cache/outbox/drafts/cursors
 * for the given scope before clearing credentials on logout.
 */
export async function stopOutboxAndPurgeScope(scope?: CacheScope): Promise<void> {
  stopOutboxReplay()
  const target = scope ?? getActiveCacheScope()
  if (isValidScope(target)) {
    await clearScopeData(target)
  }
}

/**
 * Classifies a historical message jump result across all 4 required Codex states:
 * 1. `loaded`: target exists in active window and is not recalled/deleted.
 * 2. `recalled_or_deleted`: target exists but was recalled or deleted.
 * 3. `out_of_window_loaded`: target was outside current window, fetched via `around_seq`, and is now present.
 * 4. `server_gap`: target seq/id is absent even after `around_seq` fetch (server gap or purged).
 */
export function classifyJumpResult(
  messages: readonly MessageDto[],
  targetMessageId: string,
  targetSeq?: number,
  wasOutOfWindowFetch = false,
): JumpMessageResult {
  // A sequence locates a page, not a message. Optimistic rows may share a sequence.
  const target = messages.find((m) => m.id === targetMessageId)
  const matchingSeq = targetSeq !== undefined ? messages.filter((m) => m.seq === targetSeq) : []

  if (!target) {
    return {
      state: 'server_gap',
      messageId: targetMessageId,
      seq: targetSeq,
      duplicateSeqCount: matchingSeq.length,
    }
  }
  if (target.recalled_at != null || target.payload_json?.recalled || target.payload_json?.deleted) {
    return {
      state: 'recalled_or_deleted',
      messageId: target.id,
      seq: target.seq,
      duplicateSeqCount: matchingSeq.length,
    }
  }
  return {
    state: wasOutOfWindowFetch ? 'out_of_window_loaded' : 'loaded',
    messageId: target.id,
    seq: target.seq,
    duplicateSeqCount: matchingSeq.length,
  }
}
