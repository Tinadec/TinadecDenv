import { computed, ref } from 'vue'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import type { ChatMessageAttachment } from '@denv/chat-kit/layout'
import {
  buildConvScopePrefix,
  buildScopePrefix,
  clearScopeData,
  deleteScopedOutboxRecord,
  getActiveCacheScope,
  isMessageAck,
  isValidScope,
  listScopedOutboxRecords,
  outboxKey,
  putScopedOutboxRecord,
  type CacheScope,
  type OutboxDeliveryStatus,
  type ScopedOutboxRecord,
} from './localCacheDb'
import { recordError } from './probe'
import { ApiRequestError, isGlobalDmConversationId, uploadConversationAttachment } from './realApi'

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
  signal: AbortSignal,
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
let canReplay: ((record: ScopedOutboxRecord, automatic: boolean) => boolean) | undefined
let activeScopeKey = ''
let replayGeneration = 0
let latestRefresh = 0
let replayTimer: ReturnType<typeof setTimeout> | null = null
let replayInFlight = false
const activeSends = new Map<string, { record: ScopedOutboxRecord; controller: AbortController }>()
const expiredSend = new DOMException('频道许可已过期，续期后请重试', 'AbortError')
let isReadOnly: ((conversationId: string) => boolean) | undefined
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
  canReplay?: (record: ScopedOutboxRecord, automatic: boolean) => boolean
  isReadOnly?: (conversationId: string) => boolean
  onAcked?: (record: ScopedOutboxRecord, persisted: MessageDto) => void
  onFailed?: (record: ScopedOutboxRecord, error: string, permanent: boolean) => void
}): void {
  // A replacement workspace must not inherit another account's active scope or requests.
  if (activeExecutor && activeExecutor !== opts.executor) stopOutboxReplay()
  activeExecutor = opts.executor ?? null
  canReplay = opts.canReplay
  isReadOnly = opts.isReadOnly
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
  for (const { controller } of activeSends.values()) controller.abort()
  activeSends.clear()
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
  attachmentSources?: ScopedOutboxRecord['attachmentSources']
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
    key: outboxKey({ ...scope, conversationId: params.conversationId }, params.clientMsgId),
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
    attachmentSources: params.attachmentSources,
    topicTitle: params.topicTitle,
    status: 'pending',
    attempts: 0,
    maxAttempts: params.maxAttempts ?? OUTBOX_MAX_ATTEMPTS,
    nextRetryAt: now,
    createdAt: now,
    updatedAt: now,
  }
  const pending = activeSends.get(record.key)
  if (pending && pending.record.queueId !== record.queueId) pending.controller.abort()
  await putScopedOutboxRecord(record)
  if (ownsView(generation, scopePrefix)) await refreshOutbox(scope)
  return record
}

export async function markOutboxAcked(
  clientMsgId: string, conversationId: string, scope: CacheScope, queueId: string | undefined,
): Promise<boolean> {
  if (!isValidScope(scope) || !conversationId.trim() || !clientMsgId.trim()) return false
  const generation = replayGeneration
  const key = outboxKey({ ...scope, conversationId }, clientMsgId)
  const pending = activeSends.get(key)
  if (pending && pending.record.queueId === queueId) pending.controller.abort()
  const removed = await deleteScopedOutboxRecord(key, queueId)
  if (removed && generation === replayGeneration && activeScopeKey === buildScopePrefix(scope)) await refreshOutbox(scope)
  return removed
}

export function pauseReadOnlySends(scope: CacheScope): void {
  const prefix = buildScopePrefix(scope)
  for (const { record, controller } of activeSends.values()) {
    if (record.scopePrefix === prefix && isReadOnly?.(record.conversationId)) controller.abort(expiredSend)
  }
}

export function pauseConversationSends(scope: CacheScope, conversationId: string): void {
  const prefix = buildConvScopePrefix({ ...scope, conversationId })
  for (const send of activeSends.values()) {
    if (send.record.convScopePrefix === prefix) send.controller.abort()
  }
}

// The same File can be submitted to a topic and the main chat together.
// A shared upload survives cancellation only while another send still needs it.
const uploads = new WeakMap<Blob, {
  target: string; request: ReturnType<typeof uploadConversationAttachment>
  controller: AbortController; users: number
}>()

async function uploadFile(file: Blob, item: ChatMessageAttachment, record: ScopedOutboxRecord, signal: AbortSignal) {
  let task = uploads.get(file)
  if (!task || task.target !== record.convScopePrefix || task.controller.signal.aborted) {
    const controller = new AbortController()
    const request = uploadConversationAttachment(file, {
      conversationId: record.conversationId, fileName: item.name, mimeType: item.mimeType,
    }, { signal: controller.signal })
    task = { target: record.convScopePrefix, request, controller, users: 0 }
    uploads.set(file, task)
  }
  const shared = task
  shared.users++
  const release = () => {
    shared.users--
    if (!shared.users) shared.controller.abort()
  }
  signal.addEventListener('abort', release, { once: true })
  try {
    return await shared.request
  } catch (err) {
    if (uploads.get(file) === shared) uploads.delete(file)
    throw err
  } finally {
    signal.removeEventListener('abort', release)
    if (!signal.aborted) shared.users--
  }
}

type SendResult = ScopedOutboxRecord | 'acked' | undefined

async function sendRecord(
  record: ScopedOutboxRecord, exec: OutboxSendExecutor, automatic: boolean,
): Promise<SendResult> {
  const generation = replayGeneration
  const allowed = exec === activeExecutor ? canReplay : undefined
  const previous = activeSends.get(record.key)
  if (previous && !previous.controller.signal.aborted) return
  const controller = new AbortController()
  const { signal } = controller
  const restricted = exec === activeExecutor ? isReadOnly : undefined
  const available = () => ownsView(generation, record.scopePrefix) && (!allowed || allowed(record, automatic))
  const current = () => !signal.aborted && available() && !restricted?.(record.conversationId)
  if (!available()) return
  activeSends.set(record.key, { controller, record })

  async function send(): Promise<SendResult> {
    let sending: ScopedOutboxRecord = {
      ...record, status: 'sending', attempts: record.attempts + (automatic ? 1 : 0),
      updatedAt: Math.max(Date.now(), record.updatedAt + 1),
    }
    // A policy pause requires an explicit retry, not a new retry budget or upload.
    async function pause(expected: ScopedOutboxRecord): Promise<undefined> {
      const expired = signal.reason === expiredSend || (available() && restricted?.(record.conversationId))
      if (!expired && expected === record) return
      const paused: ScopedOutboxRecord = {
        ...record, payloadJson: sending.payloadJson, attachmentSources: sending.attachmentSources,
      }
      if (expired) {
        paused.status = 'permanent_failed'
        paused.lastError = expiredSend.message
        paused.updatedAt = Math.max(Date.now(), expected.updatedAt + 1)
      }
      if (await putScopedOutboxRecord(paused, expected) && expired && available()) {
        onFailedCallback?.(paused, expiredSend.message, true)
      }
      return undefined
    }
    if (!current()) return pause(record)
    if (!await putScopedOutboxRecord(sending, record)) return

    let result: Awaited<ReturnType<OutboxSendExecutor>>
    try {
      if (!current()) return pause(sending)
      const attachments = sending.payloadJson.attachments
      if (attachments != null) {
        const sources = sending.attachmentSources
        if (!Array.isArray(attachments) || !sources || sources.length !== attachments.length ||
            attachments.some((item, i) => !item?.name || !(sources[i] instanceof Blob ||
              (typeof sources[i] === 'string' && sources[i] === item.id && item.id &&
                item.url === `/api/v1/media/attachments/${encodeURIComponent(item.id)}`)))) {
          throw new ApiRequestError('附件未保存，请移除此消息后重新选择文件', 422, 'attachment_missing')
        }
        for (const [i, source] of sources.entries()) {
          if (!(source instanceof Blob)) continue
          if (!current()) return pause(sending)
          const item = attachments[i] as ChatMessageAttachment
          const upload = await uploadFile(source, item, record, signal)
          if (!current() && signal.reason !== expiredSend) return pause(sending)
          if (typeof upload?.id !== 'string' || !upload.id.trim() || upload.size_bytes !== source.size ||
              (upload.channel_id && upload.channel_id !== record.channelId) ||
              (upload.uploader_id && upload.uploader_id !== record.userId) ||
              (upload.scope_kind && upload.scope_kind !== 'conversation') ||
              (upload.scope_id && upload.scope_id !== record.conversationId)) {
            uploads.delete(source)
            throw new ApiRequestError('附件上传回执不匹配', 422, 'attachment_mismatch')
          }
          // The media resolver obtains fresh access on demand. Never persist signed URLs.
          const url = `/api/v1/media/attachments/${encodeURIComponent(upload.id)}`
          const saved = { ...item, id: upload.id, name: upload.file_name || item.name,
            size: upload.size_bytes, mimeType: upload.mime_type || item.mimeType, url, previewUrl: url }
          const nextAttachments = (sending.payloadJson.attachments as ChatMessageAttachment[]).slice()
          nextAttachments[i] = saved
          const nextSources = sending.attachmentSources!.slice()
          nextSources[i] = upload.id
          const checkpoint = { ...sending, payloadJson: { ...sending.payloadJson, attachments: nextAttachments },
            attachmentSources: nextSources, updatedAt: Math.max(Date.now(), sending.updatedAt + 1) }
          if (!await putScopedOutboxRecord(checkpoint, sending)) return
          sending = checkpoint
        }
      }
      if (!current()) return pause(sending)
      result = await exec(sending, signal)
      if (result.ok && !isMessageAck(result.message, sending.conversationId, sending.userId, sending.clientMsgId,
        isGlobalDmConversationId(sending.conversationId) ? '' : sending.channelId, sending.threadRootId)) {
        result = { ok: false, message: 'Message acknowledgement mismatch' }
      }
    } catch (err) {
      result = { ok: false, status: err instanceof ApiRequestError ? err.status : undefined,
        message: err instanceof Error ? err.message : String(err) }
    }

    if (result.ok) {
      if (!await deleteScopedOutboxRecord(sending.key, sending.queueId)) return
      if (available() && (!signal.aborted || signal.reason === expiredSend)) onAckedCallback?.(sending, result.message)
      return 'acked'
    }
    if (!current()) return pause(sending)
    const permanent = Boolean(result.permanent) || isPermanentFailureStatus(result.status) ||
      sending.attempts >= sending.maxAttempts
    const failedAt = Date.now()
    const failed: ScopedOutboxRecord = {
      ...sending, status: permanent ? 'permanent_failed' : automatic ? 'retry_wait' : 'pending',
      nextRetryAt: automatic && !permanent ? failedAt + computeOutboxBackoffMs(sending.attempts) : failedAt,
      lastError: result.message, updatedAt: Math.max(failedAt, sending.updatedAt + 1),
    }
    if (!await putScopedOutboxRecord(failed, sending)) return
    if (!current()) return pause(failed)
    onFailedCallback?.(failed, result.message, permanent)
    return failed
  }

  try {
    // A different window can see a sending row. A closed window releases its lock automatically.
    if (typeof navigator !== 'undefined' && navigator.locks) {
      return await navigator.locks.request('denv:outbox:' + record.key, { ifAvailable: true },
        (lock) => lock ? send() : undefined)
    }
    return await send()
  } finally {
    if (activeSends.get(record.key)?.controller === controller) activeSends.delete(record.key)
  }
}

export async function sendQueuedOutboxNow(record: ScopedOutboxRecord): Promise<boolean> {
  if (!activeExecutor) return false
  const generation = replayGeneration
  const outcome = await sendRecord(record, activeExecutor, false)
  if (ownsView(generation, record.scopePrefix)) await refreshOutbox(record)
  return outcome === 'acked'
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
      if ((allowed && !allowed(rec, true)) || (exec === activeExecutor && isReadOnly?.(rec.conversationId))) continue
      if (rec.status === 'retry_wait' && rec.nextRetryAt > now) {
        earliestNextRetry = Math.min(earliestNextRetry, rec.nextRetryAt)
        continue
      }

      const outcome = await sendRecord(rec, exec, true)
      if (outcome === 'acked') acked += 1
      else if (outcome?.status === 'permanent_failed') permanentFailed += 1
      else if (outcome?.status === 'retry_wait') {
        retried += 1
        earliestNextRetry = Math.min(earliestNextRetry, outcome.nextRetryAt)
      }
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
