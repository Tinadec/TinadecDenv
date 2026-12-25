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
  const { conversation_id, sender_id, client_msg_id } = message
  if (!conversation_id?.trim() || !sender_id?.trim() || !client_msg_id?.trim()) return null
  return JSON.stringify([conversation_id, sender_id, client_msg_id])
}

export function isMessageAck(message: MessageDto, conversationId: string, senderId: string, clientMsgId: string): boolean {
  return Boolean(message.id && !message.id.startsWith('local_') &&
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
        conversation_id: existing.conversation_id || msg.conversation_id,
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
  let result = raw
  for (const key in raw) {
    const child = cacheValue(raw[key])
    if (child === raw[key]) continue
    if (result === raw) result = (Array.isArray(raw) ? raw.slice() : { ...raw }) as typeof raw
    result[key] = child
  }
  return result
}

// ---- Conversations Cache ----

export async function putScopedConversations(
  scope: CacheScope,
  items: readonly (ConversationDto & Record<string, unknown>)[],
): Promise<void> {
  if (!isValidScope(scope)) return
  const prefix = buildScopePrefix(scope)
  const origin = normalizeScopeOrigin(scope.serverOrigin)
  const now = Date.now()
  const records: ScopedConversationRecord[] = items.map((c) => ({
    key: `${prefix}|${encodeURIComponent(c.id)}`,
    scopePrefix: prefix,
    serverOrigin: origin,
    userId: scope.userId.trim(),
    channelId: scope.channelId.trim(),
    conversationId: c.id,
    data: { ...cacheValue(c) },
    updatedAt: now,
  }))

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

export async function putScopedOutboxRecord(record: ScopedOutboxRecord, mode: 'enqueue' | 'update' = 'enqueue'): Promise<boolean> {
  if (!record.userId.trim() || !record.channelId.trim() || !record.conversationId.trim()) return false
  const db = await openDb()
  // A wire ACK may have deleted this send while its replay was in flight.
  if (!db) {
    if (mode === 'update' && !memBacking.drafts_and_outbox.has(record.key)) return false
    memBacking.drafts_and_outbox.set(record.key, cacheValue(record))
    return true
  }
  const tx = db.transaction(STORE_DRAFTS_OUTBOX, 'readwrite')
  const done = idbTxDone(tx)
  const store = tx.objectStore(STORE_DRAFTS_OUTBOX)
  const write = mode === 'enqueue' || await idbReq(store.getKey(record.key)) !== undefined
  if (write) store.put(cacheValue(record))
  await done
  return write
}

export async function deleteScopedOutboxRecord(key: string): Promise<void> {
  if (!key) return
  const db = await openDb()
  if (!db) {
    memBacking.drafts_and_outbox.delete(key)
    return
  }
  const tx = db.transaction(STORE_DRAFTS_OUTBOX, 'readwrite')
  tx.objectStore(STORE_DRAFTS_OUTBOX).delete(key)
  await idbTxDone(tx)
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
