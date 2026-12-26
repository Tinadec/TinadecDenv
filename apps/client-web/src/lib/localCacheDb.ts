import { toRaw } from 'vue'
import type { ConversationDto, MessageDto } from '@denv/ui-core/generated/contracts.gen'
import { getActiveBaseUrl, normalizeServerBaseUrl } from './channelRegistry'
import { activeChannelId, session } from './client'

/**
 * Strictly Multi-Scope Isolated IndexedDB Offline Cache (`apps/client-web` Pillar 1.2).
 *
 * Security & Isolation Invariants (Codex P0 #1 & #2):
 * - Every record in every store (`conversations`, `messages`, `sync_cursors`, `drafts_and_outbox`)
 *   is keyed by an explicit composite scope `(serverOrigin, userId, channelId, conversationId?)`.
 * - Empty `serverOrigin` / `userId` / `channelId` queries are NEVER allowed to return cross-tenant
 *   or cross-account data.
 * - `clearScopeData(scope)` atomically purges all cached messages, conversations, sync cursors,
 *   drafts, and outbox entries for a scope on logout / account switch / server switch.
 * - `mergeScopedMessages()` provides provable deterministic ordering by `(serverOrigin, conversationId, seq)`
 *   with deduplication by message ID or the sender's in-conversation client ID.
 */

export const LOCAL_CACHE_DB_NAME = 'denv_scoped_cache_v2'
export const LOCAL_CACHE_DB_VERSION = 1

export const STORE_CONVERSATIONS = 'conversations'
export const STORE_MESSAGES = 'messages'
export const STORE_SYNC_CURSORS = 'sync_cursors'
export const STORE_DRAFTS_OUTBOX = 'drafts_and_outbox'

export interface CacheScope {
  serverOrigin: string
  userId: string
  channelId: string
}

export interface ConversationCacheScope extends CacheScope {
  conversationId: string
}

export interface ScopedConversationRecord {
  key: string
  scopePrefix: string
  serverOrigin: string
  userId: string
  channelId: string
  conversationId: string
  data: ConversationDto & Record<string, unknown>
  updatedAt: number
}

export interface ScopedMessageRecord {
  key: string
  scopePrefix: string
  convScopePrefix: string
  serverOrigin: string
  userId: string
  channelId: string
  conversationId: string
  messageId: string
  clientMsgId: string
  seq: number
  createdAt: number
  data: MessageDto
}

export interface ScopedSyncCursorRecord {
  key: string
  scopePrefix: string
  serverOrigin: string
  userId: string
  channelId: string
  conversationId: string
  lastSeq: number
  lastReadSeq: number
  syncedAt: number
}

export type OutboxDeliveryStatus =
  | 'pending'
  | 'sending'
  | 'acked'
  | 'retry_wait'
  | 'permanent_failed'

export interface ScopedOutboxRecord {
  key: string
  scopePrefix: string
  convScopePrefix: string
  kind: 'outbox' | 'draft'
  // Absent on legacy rows. Each new enqueue owns a distinct ID, even with the same key.
  queueId?: string
  serverOrigin: string
  userId: string
  channelId: string
  conversationId: string
  clientMsgId: string
  localMessageId: string
  threadRootId?: string
  replyToId?: string
  body: string
  previewText: string
  payloadJson: Record<string, unknown>
  // One slot per attachment: original bytes until the upload receipt replaces them with its server ID.
  attachmentSources?: (Blob | string | null)[]
  topicTitle?: string
  status: OutboxDeliveryStatus
  attempts: number
  maxAttempts: number
  nextRetryAt: number
  lastError?: string
  createdAt: number
  updatedAt: number
}

function normalizeScopeOrigin(raw?: string): string {
  const normalized = normalizeServerBaseUrl(raw ?? '')
  if (normalized) return normalized.toLowerCase()
  if (typeof window !== 'undefined' && window.location?.origin) {
    return window.location.origin.toLowerCase()
  }
  return 'local://origin'
}

export function buildScopePrefix(scope: CacheScope): string {
  const origin = normalizeScopeOrigin(scope.serverOrigin)
  const uid = (scope.userId || '').trim()
  const cid = (scope.channelId || '').trim()
  return `${encodeURIComponent(origin)}|${encodeURIComponent(uid)}|${encodeURIComponent(cid)}`
}

export function buildConvScopePrefix(scope: ConversationCacheScope): string {
  return `${buildScopePrefix(scope)}|${encodeURIComponent((scope.conversationId || '').trim())}`
}

export function isValidScope(scope: CacheScope): boolean {
  return Boolean(scope.userId.trim() && scope.channelId.trim())
}

export function getActiveCacheScope(overrides?: Partial<CacheScope>): CacheScope {
  return {
    serverOrigin: normalizeScopeOrigin(overrides?.serverOrigin ?? getActiveBaseUrl()),
    userId: (overrides?.userId ?? session.userId ?? '').trim(),
    channelId: (overrides?.channelId ?? activeChannelId() ?? '').trim(),
  }
}

// Older cached DTOs may lack any part of this key. Only their server ID is reliable.
export function clientMessageKey(message: MessageDto): string | null {
  const { channel_id, conversation_id, sender_kind, sender_id, client_msg_id } = message
  if (typeof channel_id !== 'string' || !sender_kind || !conversation_id?.trim() || !sender_id?.trim() || !client_msg_id?.trim()) return null
  return JSON.stringify([channel_id, conversation_id, sender_kind, sender_id, client_msg_id])
}

export function isMessageAck(
  message: MessageDto, conversationId: string, senderId: string, clientMsgId: string, channelId: string, threadRootId?: string,
): boolean {
  return Boolean(message.id && !message.id.startsWith('local_') &&
    message.channel_id === channelId && message.sender_kind === 'user' &&
    (message.thread_root_id || undefined) === threadRootId &&
    senderId?.trim() && message.sender_id === senderId &&
    conversationId?.trim() && message.conversation_id === conversationId &&
    clientMsgId?.trim() && message.client_msg_id === clientMsgId)
}

/**
 * Deterministic merge within a server scope:
 * - A persisted server message replaces the matching sender's optimistic pending row.
 * - Preserves authoritative server fields on duplicate ACK / out-of-order WS events.
 * - Sorts strictly by `(seq, created_at, id)` for persisted messages, keeping unpersisted `local_*`
 *   messages ordered after the last known seq by `created_at`.
 */
export function mergeScopedMessages(
  existing: readonly MessageDto[],
  incoming: readonly MessageDto[],
): MessageDto[] {
  const byId = new Map<string, MessageDto>()
  const idByClientKey = new Map<string, string>()

  const upsert = (msg: MessageDto) => {
    if (!msg?.id) return
    const existing = byId.get(msg.id)
    if (existing) {
      // Partial updates of a known ID must not erase its identity or leave a stale index.
      const [older, newer] = existing.seq > msg.seq ? [msg, existing] : [existing, msg]
      msg = {
        ...older,
        ...newer,
        channel_id: existing.channel_id ?? msg.channel_id,
        conversation_id: existing.conversation_id || msg.conversation_id,
        sender_kind: existing.sender_kind || msg.sender_kind,
        sender_id: existing.sender_id || msg.sender_id,
        client_msg_id: existing.client_msg_id?.trim() ? existing.client_msg_id : msg.client_msg_id,
        payload_json: { ...older.payload_json, ...newer.payload_json },
      }
    }
    const key = clientMessageKey(msg)
    if (key) {
      const prevId = idByClientKey.get(key)
      if (prevId && prevId !== msg.id) {
        const prev = byId.get(prevId)!
        if (!prevId.startsWith('local_') && (msg.id.startsWith('local_') || prev.seq > msg.seq)) return
        byId.delete(prevId)
      }
      idByClientKey.set(key, msg.id)
    }
    byId.set(msg.id, msg)
  }

  for (const m of existing) upsert(m)
  for (const m of incoming) upsert(m)

  return [...byId.values()].sort((a, b) => {
    const aLocal = a.id.startsWith('local_')
    const bLocal = b.id.startsWith('local_')
    if (aLocal !== bLocal) {
      if (a.seq !== b.seq) return a.seq - b.seq
      return aLocal ? 1 : -1
    }
    if (a.seq !== b.seq) return a.seq - b.seq
    if (a.created_at !== b.created_at) return a.created_at - b.created_at
    return a.id.localeCompare(b.id)
  })
}

// ---- Storage Engine (IndexedDB with automatic in-memory fallback for Node/Vitest/private mode) ----

interface MemoryBacking {
  conversations: Map<string, ScopedConversationRecord>
  messages: Map<string, ScopedMessageRecord>
  sync_cursors: Map<string, ScopedSyncCursorRecord>
  drafts_and_outbox: Map<string, ScopedOutboxRecord>
}

const memBacking: MemoryBacking = {
  conversations: new Map(),
  messages: new Map(),
  sync_cursors: new Map(),
  drafts_and_outbox: new Map(),
}

let dbPromise: Promise<IDBDatabase | null> | null = null

function hasIndexedDb(): boolean {
  return typeof indexedDB !== 'undefined' && typeof indexedDB.open === 'function'
}

async function openDb(): Promise<IDBDatabase | null> {
  if (!hasIndexedDb()) return null
  if (dbPromise) return dbPromise
  dbPromise = new Promise<IDBDatabase | null>((resolve) => {
    try {
      const req = indexedDB.open(LOCAL_CACHE_DB_NAME, LOCAL_CACHE_DB_VERSION)
      req.onupgradeneeded = () => {
        const db = req.result
        if (!db.objectStoreNames.contains(STORE_CONVERSATIONS)) {
          const st = db.createObjectStore(STORE_CONVERSATIONS, { keyPath: 'key' })
          st.createIndex('scopePrefix', 'scopePrefix', { unique: false })
        }
        if (!db.objectStoreNames.contains(STORE_MESSAGES)) {
          const st = db.createObjectStore(STORE_MESSAGES, { keyPath: 'key' })
          st.createIndex('scopePrefix', 'scopePrefix', { unique: false })
          st.createIndex('convScopePrefix', 'convScopePrefix', { unique: false })
        }
        if (!db.objectStoreNames.contains(STORE_SYNC_CURSORS)) {
          const st = db.createObjectStore(STORE_SYNC_CURSORS, { keyPath: 'key' })
          st.createIndex('scopePrefix', 'scopePrefix', { unique: false })
        }
        if (!db.objectStoreNames.contains(STORE_DRAFTS_OUTBOX)) {
          const st = db.createObjectStore(STORE_DRAFTS_OUTBOX, { keyPath: 'key' })
          st.createIndex('scopePrefix', 'scopePrefix', { unique: false })
          st.createIndex('convScopePrefix', 'convScopePrefix', { unique: false })
        }
      }
      req.onsuccess = () => resolve(req.result)
      req.onerror = () => resolve(null)
    } catch {
      resolve(null)
    }
  })
  return dbPromise
}

function idbReq<T>(req: IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error ?? new Error('IndexedDB request failed'))
  })
}

function idbTxDone(tx: IDBTransaction): Promise<void> {
  return new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve()
    tx.onerror = () => reject(tx.error ?? new Error('IndexedDB transaction failed'))
    tx.onabort = () => reject(tx.error ?? new Error('IndexedDB transaction aborted'))
  })
}

// Structured clone rejects Vue proxies, including nested members or attachment
// arrays retained by a shallow spread. Only copy branches that contain a proxy.
function cacheValue<T>(value: T): T {
  if (!value || typeof value !== 'object') return value
  const raw = toRaw(value)
  if (typeof Blob !== 'undefined' && raw instanceof Blob) return raw
  let result = raw
  for (const key in raw) {
    const child = cacheValue(raw[key])
    if (child === raw[key]) continue
    if (result === raw) result = (Array.isArray(raw) ? raw.slice() : { ...raw }) as typeof raw
    result[key] = child
  }
  return result
}

// A temporary omission hides the summary. History, cursors and pending work need confirmed removal.
export async function clearConversationData(scope: ConversationCacheScope, purge = true): Promise<void> {
  if (!isValidScope(scope) || !scope.conversationId.trim()) return
  const key = buildConvScopePrefix(scope)
  const db = await openDb()
  if (!db) {
    memBacking.conversations.delete(key)
    if (!purge) return
    memBacking.sync_cursors.delete(key)
    for (const rows of [memBacking.messages, memBacking.drafts_and_outbox]) {
      for (const [id, record] of rows) if (record.convScopePrefix === key) rows.delete(id)
    }
    return
  }
  const stores = purge ? [STORE_CONVERSATIONS, STORE_MESSAGES, STORE_SYNC_CURSORS, STORE_DRAFTS_OUTBOX] : [STORE_CONVERSATIONS]
  const tx = db.transaction(stores, 'readwrite')
  const done = idbTxDone(tx)
  tx.objectStore(STORE_CONVERSATIONS).delete(key)
  if (!purge) return done
  tx.objectStore(STORE_SYNC_CURSORS).delete(key)
  for (const name of [STORE_MESSAGES, STORE_DRAFTS_OUTBOX]) {
    const rows = tx.objectStore(name)
    const request = rows.index('convScopePrefix').openKeyCursor(IDBKeyRange.only(key))
    request.onsuccess = () => {
      const cursor = request.result
      if (!cursor) return
      rows.delete(cursor.primaryKey)
      cursor.continue()
    }
  }
  await done
}

// ---- Conversations Cache ----

function conversationRecord(
  scope: CacheScope,
  data: ConversationDto,
  prefix = buildScopePrefix(scope),
  origin = normalizeScopeOrigin(scope.serverOrigin),
  now = Date.now(),
): ScopedConversationRecord {
  return {
    key: `${prefix}|${encodeURIComponent(data.id)}`,
    scopePrefix: prefix,
    serverOrigin: origin,
    userId: scope.userId.trim(),
    channelId: scope.channelId.trim(),
    conversationId: data.id,
    data: { ...cacheValue(data) },
    updatedAt: now,
  }
}

export async function putScopedConversation(scope: CacheScope, item: ConversationDto): Promise<void> {
  if (!isValidScope(scope) || !item.id) return
  const record = conversationRecord(scope, item)
  const db = await openDb()
  if (!db) {
    memBacking.conversations.set(record.key, record)
    return
  }
  const tx = db.transaction(STORE_CONVERSATIONS, 'readwrite')
  const done = idbTxDone(tx)
  tx.objectStore(STORE_CONVERSATIONS).put(record)
  await done
}

export async function putScopedConversations(
  scope: CacheScope,
  items: readonly ConversationDto[],
): Promise<void> {
  if (!isValidScope(scope)) return
  const prefix = buildScopePrefix(scope)
  const origin = normalizeScopeOrigin(scope.serverOrigin)
  const now = Date.now()
  const records = items.map((c) => conversationRecord(scope, c, prefix, origin, now))

  const db = await openDb()
  if (!db) {
    for (const [k, rec] of memBacking.conversations.entries()) {
      if (rec.scopePrefix === prefix) memBacking.conversations.delete(k)
    }
    for (const rec of records) memBacking.conversations.set(rec.key, rec)
    return
  }

  const tx = db.transaction(STORE_CONVERSATIONS, 'readwrite')
  const store = tx.objectStore(STORE_CONVERSATIONS)
  const existingKeys = await idbReq(store.index('scopePrefix').getAllKeys(IDBKeyRange.only(prefix)))
  for (const k of existingKeys) store.delete(k)
  for (const rec of records) store.put(rec)
  await idbTxDone(tx)
}

export async function getScopedConversations(
  scope: CacheScope,
): Promise<Array<ConversationDto & Record<string, unknown>>> {
  if (!isValidScope(scope)) return []
  const prefix = buildScopePrefix(scope)
  const db = await openDb()
  if (!db) {
    return [...memBacking.conversations.values()]
      .filter((r) => r.scopePrefix === prefix)
      .map((r) => ({ ...r.data }))
  }
  const tx = db.transaction(STORE_CONVERSATIONS, 'readonly')
  const rows = (await idbReq(
    tx.objectStore(STORE_CONVERSATIONS).index('scopePrefix').getAll(IDBKeyRange.only(prefix)),
  )) as ScopedConversationRecord[]
  return rows.filter((r) => r.scopePrefix === prefix).map((r) => r.data)
}

// ---- Messages Cache ----

export async function putScopedMessages(
  scope: ConversationCacheScope,
  items: readonly MessageDto[],
  maxRetained = 500,
): Promise<MessageDto[]> {
  if (!isValidScope(scope) || !scope.conversationId.trim()) return []
  const scopePrefix = buildScopePrefix(scope)
  const convScopePrefix = buildConvScopePrefix(scope)
  const db = await openDb()
  // Reading, upserting, eviction and the cursor share one readwrite transaction.
  // IndexedDB serializes overlapping writers, including writers in another tab.
  const tx = db?.transaction([STORE_MESSAGES, STORE_SYNC_CURSORS], 'readwrite')
  const done = tx ? idbTxDone(tx) : null
  const store = tx?.objectStore(STORE_MESSAGES)
  const rows: ScopedMessageRecord[] = store
    ? await idbReq(store.index('convScopePrefix').getAll(IDBKeyRange.only(convScopePrefix)))
    : [...memBacking.messages.values()].filter((r) => r.convScopePrefix === convScopePrefix)
  const previous = new Map(rows.map((r) => [r.messageId, r]))
  const merged = mergeScopedMessages(rows.map((r) => r.data), items)
  const retained = Math.max(0, Math.floor(maxRetained))
  const trimmed = retained === 0 ? [] : merged.slice(-retained)
  const retainedIds = new Set(trimmed.map((m) => m.id))
  for (const row of rows) {
    if (!retainedIds.has(row.messageId)) {
      if (store) store.delete(row.key)
      else memBacking.messages.delete(row.key)
    }
  }
  for (const m of trimmed) {
    if (previous.get(m.id)?.data === m) continue
    const record: ScopedMessageRecord = {
      key: `${convScopePrefix}|${encodeURIComponent(m.id)}`,
      scopePrefix,
      convScopePrefix,
      serverOrigin: normalizeScopeOrigin(scope.serverOrigin),
      userId: scope.userId.trim(),
      channelId: scope.channelId.trim(),
      conversationId: scope.conversationId.trim(),
      messageId: m.id,
      clientMsgId: m.client_msg_id || '',
      seq: m.seq,
      createdAt: m.created_at,
      data: cacheValue(m),
    }
    if (store) store.put(record)
    else memBacking.messages.set(record.key, record)
  }
  const cursorStore = tx?.objectStore(STORE_SYNC_CURSORS)
  const existingCursor: ScopedSyncCursorRecord | undefined = cursorStore
    ? await idbReq(cursorStore.get(convScopePrefix))
    : memBacking.sync_cursors.get(convScopePrefix)
  const cursor: ScopedSyncCursorRecord = {
    key: convScopePrefix,
    scopePrefix,
    serverOrigin: normalizeScopeOrigin(scope.serverOrigin),
    userId: scope.userId.trim(),
    channelId: scope.channelId.trim(),
    conversationId: scope.conversationId.trim(),
    lastSeq: trimmed.reduce((seq, m) => m.id.startsWith('local_') ? seq : Math.max(seq, m.seq), 0),
    lastReadSeq: existingCursor?.lastReadSeq ?? 0,
    syncedAt: Date.now(),
  }
  if (cursorStore) cursorStore.put(cursor)
  else memBacking.sync_cursors.set(convScopePrefix, cursor)
  if (done) await done
  return trimmed
}

export async function getScopedMessages(scope: ConversationCacheScope): Promise<MessageDto[]> {
  if (!isValidScope(scope) || !scope.conversationId.trim()) return []
  const convScopePrefix = buildConvScopePrefix(scope)
  const db = await openDb()
  if (!db) {
    const rows = [...memBacking.messages.values()].filter((r) => r.convScopePrefix === convScopePrefix)
    return mergeScopedMessages([], rows.map((r) => r.data))
  }
  const tx = db.transaction(STORE_MESSAGES, 'readonly')
  const rows = (await idbReq(
    tx.objectStore(STORE_MESSAGES).index('convScopePrefix').getAll(IDBKeyRange.only(convScopePrefix)),
  )) as ScopedMessageRecord[]
  return mergeScopedMessages(
    [],
    rows.filter((r) => r.convScopePrefix === convScopePrefix).map((r) => r.data),
  )
}

// ---- Sync Cursors ----

export async function putScopedSyncCursor(
  scope: ConversationCacheScope,
  patch: { lastSeq?: number; lastReadSeq?: number },
): Promise<ScopedSyncCursorRecord | null> {
  if (!isValidScope(scope) || !scope.conversationId.trim()) return null
  const scopePrefix = buildScopePrefix(scope)
  const key = buildConvScopePrefix(scope)
  const db = await openDb()
  const tx = db?.transaction(STORE_SYNC_CURSORS, 'readwrite')
  const done = tx ? idbTxDone(tx) : null
  const store = tx?.objectStore(STORE_SYNC_CURSORS)
  const existing: ScopedSyncCursorRecord | undefined = store
    ? await idbReq(store.get(key))
    : memBacking.sync_cursors.get(key)
  const record: ScopedSyncCursorRecord = {
    key,
    scopePrefix,
    serverOrigin: normalizeScopeOrigin(scope.serverOrigin),
    userId: scope.userId.trim(),
    channelId: scope.channelId.trim(),
    conversationId: scope.conversationId.trim(),
    // Only a committed message transaction may advance the message cursor.
    lastSeq: existing?.lastSeq ?? 0,
    lastReadSeq: Math.max(existing?.lastReadSeq ?? 0, patch.lastReadSeq ?? 0),
    syncedAt: Date.now(),
  }

  if (store) store.put(record)
  else memBacking.sync_cursors.set(key, record)
  if (done) await done
  return record
}

export async function getScopedSyncCursor(
  scope: ConversationCacheScope,
): Promise<ScopedSyncCursorRecord | null> {
  if (!isValidScope(scope) || !scope.conversationId.trim()) return null
  const key = buildConvScopePrefix(scope)
  const db = await openDb()
  if (!db) {
    return memBacking.sync_cursors.get(key) ?? null
  }
  const tx = db.transaction(STORE_SYNC_CURSORS, 'readonly')
  const row = (await idbReq(tx.objectStore(STORE_SYNC_CURSORS).get(key))) as
    | ScopedSyncCursorRecord
    | undefined
  return row && row.key === key ? row : null
}

// ---- Scoped Drafts & Outbox Store ----

export function outboxKey(scope: ConversationCacheScope, clientMsgId: string): string {
  return `${buildConvScopePrefix(scope)}|outbox|${encodeURIComponent(clientMsgId.trim())}`
}

export async function getScopedOutboxRecord(
  scope: ConversationCacheScope, clientMsgId: string,
): Promise<ScopedOutboxRecord | undefined> {
  if (!isValidScope(scope) || !scope.conversationId.trim() || !clientMsgId.trim()) return
  const key = outboxKey(scope, clientMsgId)
  const db = await openDb()
  if (!db) return memBacking.drafts_and_outbox.get(key)
  return idbReq(db.transaction(STORE_DRAFTS_OUTBOX).objectStore(STORE_DRAFTS_OUTBOX).get(key))
}

// Compare and mutate in the same transaction. A retry owns one version; an
// ACK settles the entire enqueue, even after a subsequent retry.
async function mutateOutbox(
  key: string, next: ScopedOutboxRecord | undefined,
  expected?: ScopedOutboxRecord | Pick<ScopedOutboxRecord, 'queueId'>,
): Promise<boolean> {
  const matches = (row: ScopedOutboxRecord | undefined) => row !== undefined && expected !== undefined &&
    row.queueId === expected.queueId && (!('attempts' in expected) ||
      (row.attempts === expected.attempts && row.status === expected.status && row.updatedAt === expected.updatedAt))
  const db = await openDb()
  if (!db) {
    const rows = memBacking.drafts_and_outbox
    if (expected && !matches(rows.get(key))) return false
    if (next) rows.set(key, cacheValue(next))
    else rows.delete(key)
    return true
  }
  const tx = db.transaction(STORE_DRAFTS_OUTBOX, 'readwrite')
  const done = idbTxDone(tx)
  const store = tx.objectStore(STORE_DRAFTS_OUTBOX)
  const write = !expected || matches(await idbReq(store.get(key)))
  if (write) {
    if (next) store.put(cacheValue(next))
    else store.delete(key)
  }
  await done
  return write
}

export async function putScopedOutboxRecord(record: ScopedOutboxRecord, expected?: ScopedOutboxRecord): Promise<boolean> {
  if (!record.userId.trim() || !record.channelId.trim() || !record.conversationId.trim()) return false
  return mutateOutbox(record.key, record, expected)
}

export async function deleteScopedOutboxRecord(key: string, queueId: string | undefined): Promise<boolean> {
  return mutateOutbox(key, undefined, { queueId })
}

export async function listScopedOutboxRecords(
  scope: CacheScope,
  kind: 'outbox' | 'draft' = 'outbox',
): Promise<ScopedOutboxRecord[]> {
  if (!isValidScope(scope)) return []
  const prefix = buildScopePrefix(scope)
  const db = await openDb()
  if (!db) {
    return [...memBacking.drafts_and_outbox.values()]
      .filter((r) => r.scopePrefix === prefix && r.kind === kind)
      .sort((a, b) => a.createdAt - b.createdAt)
  }
  const tx = db.transaction(STORE_DRAFTS_OUTBOX, 'readonly')
  const rows = (await idbReq(
    tx.objectStore(STORE_DRAFTS_OUTBOX).index('scopePrefix').getAll(IDBKeyRange.only(prefix)),
  )) as ScopedOutboxRecord[]
  return rows
    .filter((r) => r.scopePrefix === prefix && r.kind === kind)
    .sort((a, b) => a.createdAt - b.createdAt)
}

// ---- Scoped Conversation ID Enumeration ----

// Encoded IDs never sort above this terminator, so it bounds a prefix range.
const SCOPE_PREFIX_RANGE_END = String.fromCharCode(0xffff)

function collectConversationIds(
  target: Set<string>, scopePrefix: string, primaryKey: IDBValidKey | undefined,
): void {
  const key = String(primaryKey ?? '')
  const boundary = `${scopePrefix}|`
  if (!key.startsWith(boundary)) return
  const fragment = key.slice(boundary.length)
  if (!fragment) return
  try {
    target.add(decodeURIComponent(fragment))
  } catch {
    // Undecodable key fragments belong to no conversation.
  }
}

export async function listScopedConversationIds(scope: CacheScope): Promise<string[]> {
  if (!isValidScope(scope)) return []
  const scopePrefix = buildScopePrefix(scope)
  const ids = new Set<string>()
  const db = await openDb()
  if (!db) {
    const maps: Array<ReadonlyMap<string, { scopePrefix: string; conversationId: string }>> = [
      memBacking.conversations, memBacking.messages, memBacking.sync_cursors, memBacking.drafts_and_outbox,
    ]
    for (const rows of maps) {
      for (const row of rows.values()) {
        if (row.scopePrefix !== scopePrefix) continue
        if (row.conversationId) ids.add(row.conversationId)
      }
    }
    return [...ids]
  }
  const range = IDBKeyRange.bound(`${scopePrefix}|`, `${scopePrefix}|${SCOPE_PREFIX_RANGE_END}`)
  const tx = db.transaction([STORE_CONVERSATIONS, STORE_MESSAGES, STORE_SYNC_CURSORS, STORE_DRAFTS_OUTBOX], 'readonly')
  const done = idbTxDone(tx)
  // Conversations and sync cursors carry the conversation ID in their primary key.
  for (const name of [STORE_CONVERSATIONS, STORE_SYNC_CURSORS]) {
    const store = tx.objectStore(name)
    const request = store.openKeyCursor(range)
    request.onsuccess = () => {
      const cursor = request.result
      if (!cursor) return
      collectConversationIds(ids, scopePrefix, cursor.primaryKey)
      cursor.continue()
    }
  }
  // Messages and drafts/outbox index the full conversation prefix.
  for (const name of [STORE_MESSAGES, STORE_DRAFTS_OUTBOX]) {
    const store = tx.objectStore(name)
    const request = store.index('convScopePrefix').openKeyCursor(range, 'nextunique')
    request.onsuccess = () => {
      const cursor = request.result
      if (!cursor) return
      collectConversationIds(ids, scopePrefix, cursor.key)
      cursor.continue()
    }
  }
  await done
  return [...ids]
}

// ---- Atomic Scope Purge (Logout / Account Switch / Server Switch) ----

export async function clearScopeData(scope: CacheScope): Promise<void> {
  if (!isValidScope(scope)) return
  const prefix = buildScopePrefix(scope)

  const db = await openDb()
  if (!db) {
    for (const [k, r] of memBacking.conversations.entries()) {
      if (r.scopePrefix === prefix) memBacking.conversations.delete(k)
    }
    for (const [k, r] of memBacking.messages.entries()) {
      if (r.scopePrefix === prefix) memBacking.messages.delete(k)
    }
    for (const [k, r] of memBacking.sync_cursors.entries()) {
      if (r.scopePrefix === prefix) memBacking.sync_cursors.delete(k)
    }
    for (const [k, r] of memBacking.drafts_and_outbox.entries()) {
      if (r.scopePrefix === prefix) memBacking.drafts_and_outbox.delete(k)
    }
    return
  }

  const stores = [STORE_CONVERSATIONS, STORE_MESSAGES, STORE_SYNC_CURSORS, STORE_DRAFTS_OUTBOX]
  const tx = db.transaction(stores, 'readwrite')
  for (const storeName of stores) {
    const st = tx.objectStore(storeName)
    const keys = await idbReq(st.index('scopePrefix').getAllKeys(IDBKeyRange.only(prefix)))
    for (const k of keys) st.delete(k)
  }
  await idbTxDone(tx)
}

export async function clearAllLocalCacheForTest(): Promise<void> {
  memBacking.conversations.clear()
  memBacking.messages.clear()
  memBacking.sync_cursors.clear()
  memBacking.drafts_and_outbox.clear()
  const db = await openDb()
  if (!db) return
  const stores = [STORE_CONVERSATIONS, STORE_MESSAGES, STORE_SYNC_CURSORS, STORE_DRAFTS_OUTBOX]
  const tx = db.transaction(stores, 'readwrite')
  for (const s of stores) tx.objectStore(s).clear()
  await idbTxDone(tx)
}
