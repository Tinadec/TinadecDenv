export interface CachedEndpoint {
  channel_id: string
  kind?: string
  endpoint_url?: string
  ws_url?: string
  updated_at?: number
}

export interface CachedConversation {
  id: string
  channel_id: string
  updated_at?: number
  [key: string]: unknown
}

export interface CachedMessage {
  id: string
  channel_id: string
  conversation_id: string
  seq?: number
  client_msg_id?: string
  created_at?: number
  [key: string]: unknown
}

export interface OutboxEntry {
  local_id: string
  channel_id: string
  conversation_id: string
  client_msg_id: string
  kind: string
  body_text: string
  state: 'pending' | 'sending' | 'acked' | 'failed'
  attempts: number
  created_at: number
  updated_at: number
  last_error?: string
}

export interface P2pPartMeta {
  transfer_id: string
  file_name: string
  total_bytes: number
  chunk_bytes: number
  total_chunks: number
  received_chunks: number[]
  updated_at: number
}

export interface WorkerCacheStore {
  close?(): void
  upsertEndpoint(row: CachedEndpoint): Promise<void>
  listEndpoints(): Promise<CachedEndpoint[]>
  upsertConversations(channelId: string, items: CachedConversation[]): Promise<void>
  listConversations(channelId: string): Promise<CachedConversation[]>
  upsertMessages(channelId: string, items: CachedMessage[]): Promise<void>
  applyMessage(channelId: string, message: CachedMessage, acknowledgedId?: string): Promise<void>
  listMessages(channelId: string, conversationId: string, limit?: number): Promise<CachedMessage[]>
  getCursor(channelId: string, conversationId: string): Promise<number>
  setCursor(channelId: string, conversationId: string, seq: number): Promise<void>
  putOutbox(entry: OutboxEntry): Promise<void>
  listOutbox(channelId?: string): Promise<OutboxEntry[]>
  deleteOutbox(localId: string): Promise<void>
  upsertTodayInbox(items: Array<{ id: string; [key: string]: unknown }>): Promise<void>
  removeTodayInboxItem(id: string): Promise<void>
  listTodayInbox(): Promise<Array<{ id: string; [key: string]: unknown }>>
  getVault(key: string): Promise<string | null>
  setVault(key: string, value: string): Promise<void>
  deleteVault(key: string): Promise<void>
  putP2pMeta(meta: P2pPartMeta): Promise<void>
  getP2pMeta(transferId: string): Promise<P2pPartMeta | null>
  deleteP2pMeta(transferId: string): Promise<void>
}

export function createMemoryCacheStore(): WorkerCacheStore {
  const endpoints = new Map<string, CachedEndpoint>()
  const conversations = new Map<string, CachedConversation>()
  const messages = new Map<string, CachedMessage>()
  const cursors = new Map<string, number>()
  const outbox = new Map<string, OutboxEntry>()
  const inbox = new Map<string, { id: string; [key: string]: unknown }>()
  const vault = new Map<string, string>()
  const p2pMeta = new Map<string, P2pPartMeta>()

  const cursorKey = (ch: string, cnv: string) => `${ch}\0${cnv}`

  return {
    async upsertEndpoint(row) {
      endpoints.set(row.channel_id, { ...row, updated_at: row.updated_at ?? Date.now() })
    },
    async listEndpoints() {
      return [...endpoints.values()]
    },
    async upsertConversations(channelId, items) {
      for (const item of items) {
        if (!item?.id) continue
        conversations.set(`${channelId}\0${item.id}`, { ...item, channel_id: channelId })
      }
    },
    async listConversations(channelId) {
      return [...conversations.values()]
        .filter((c) => c.channel_id === channelId)
        .sort((a, b) => (b.updated_at ?? 0) - (a.updated_at ?? 0))
    },
    async upsertMessages(channelId, items) {
      for (const item of items) {
        if (!item?.id) continue
        messages.set(`${channelId}\0${item.id}`, { ...item, channel_id: channelId })
      }
    },
    async applyMessage(channelId, message, acknowledgedId) {
      await this.upsertMessages(channelId, [message])
      if (typeof message.seq === 'number') await this.setCursor(channelId, message.conversation_id, message.seq)
      if (acknowledgedId) await this.deleteOutbox(acknowledgedId)
    },
    async listMessages(channelId, conversationId, limit = 100) {
      const list = [...messages.values()]
        .filter((m) => m.channel_id === channelId && m.conversation_id === conversationId)
        .sort((a, b) => {
          const sa = typeof a.seq === 'number' ? a.seq : -1
          const sb = typeof b.seq === 'number' ? b.seq : -1
          if (sa !== sb) return sa - sb
          return (a.created_at ?? 0) - (b.created_at ?? 0)
        })
      return limit > 0 && list.length > limit ? list.slice(list.length - limit) : list
    },
    async getCursor(channelId, conversationId) {
      return cursors.get(cursorKey(channelId, conversationId)) ?? 0
    },
    async setCursor(channelId, conversationId, seq) {
      const key = cursorKey(channelId, conversationId)
      const prev = cursors.get(key) ?? 0
      if (seq > prev) cursors.set(key, seq)
    },
    async putOutbox(entry) {
      outbox.set(entry.local_id, { ...entry })
    },
    async listOutbox(channelId) {
      return [...outbox.values()]
        .filter((e) => !channelId || e.channel_id === channelId)
        .sort((a, b) => a.created_at - b.created_at)
    },
    async deleteOutbox(localId) {
      outbox.delete(localId)
    },
    async upsertTodayInbox(items) {
      for (const item of items) {
        if (item?.id) inbox.set(item.id, { ...item })
      }
    },
    async removeTodayInboxItem(id) {
      inbox.delete(id)
    },
    async listTodayInbox() {
      return [...inbox.values()]
    },
    async getVault(key) {
      return vault.get(key) ?? null
    },
    async setVault(key, value) {
      vault.set(key, value)
    },
    async deleteVault(key) {
      vault.delete(key)
    },
    async putP2pMeta(meta) {
      p2pMeta.set(meta.transfer_id, { ...meta, received_chunks: [...meta.received_chunks] })
    },
    async getP2pMeta(transferId) {
      const row = p2pMeta.get(transferId)
      return row ? { ...row, received_chunks: [...row.received_chunks] } : null
    },
    async deleteP2pMeta(transferId) {
      p2pMeta.delete(transferId)
    },
  }
}

const IDB_DB_VERSION = 1

function reqPromise<T>(req: IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error ?? new Error('IndexedDB request failed'))
  })
}

function txDone(tx: IDBTransaction): Promise<void> {
  return new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve()
    tx.onerror = () => reject(tx.error ?? new Error('IndexedDB transaction failed'))
    tx.onabort = () => reject(tx.error ?? new Error('IndexedDB transaction aborted'))
  })
}

function messageRow(channelId: string, message: CachedMessage) {
  return {
    channel_id: channelId, conversation_id: message.conversation_id, id: message.id,
    seq: typeof message.seq === 'number' ? message.seq : -1,
    created_at: message.created_at ?? 0,
    message: { ...message, channel_id: channelId },
  }
}

function advanceCursor(tx: IDBTransaction, channelId: string, conversationId: string, seq: number) {
  const key = JSON.stringify([channelId, conversationId])
  const cursors = tx.objectStore('sync_cursors')
  const previous = cursors.get(key)
  previous.onsuccess = () => {
    if (seq > (previous.result?.seq ?? 0)) {
      cursors.put({ key, channel_id: channelId, conversation_id: conversationId, seq })
    }
  }
}

export function createIdbCacheStore(userId: string, endpoint: string, channelId: string): WorkerCacheStore {
  // The old origin-wide database has no reliable owner for pending messages.
  // Keep it intact, but never replay it under a newly authenticated account.
  if (typeof indexedDB === 'undefined' || !userId || !channelId) return createMemoryCacheStore()
  let server: URL
  try { server = new URL(endpoint) } catch { return createMemoryCacheStore() }
  const scope = [server.origin, server.pathname, userId, channelId]
  const databaseName = 'tinadec_denv_cache_v2:' + JSON.stringify(scope)

  let dbPromise: Promise<IDBDatabase> | null = null
  const fallback = createMemoryCacheStore()
  let degraded = false

  const openDb = (): Promise<IDBDatabase> => {
    if (degraded) return Promise.reject(new Error('idb_degraded'))
    if (dbPromise) return dbPromise
    dbPromise = new Promise<IDBDatabase>((resolve, reject) => {
      try {
        const req = indexedDB.open(databaseName, IDB_DB_VERSION)
        req.onupgradeneeded = () => {
          const db = req.result
          if (!db.objectStoreNames.contains('endpoints')) db.createObjectStore('endpoints', { keyPath: 'channel_id' })
          if (!db.objectStoreNames.contains('conversations')) {
            const s = db.createObjectStore('conversations', { keyPath: ['channel_id', 'id'] })
            s.createIndex('by_channel', 'channel_id', { unique: false })
          }
          if (!db.objectStoreNames.contains('messages')) {
            const s = db.createObjectStore('messages', { keyPath: ['channel_id', 'id'] })
            s.createIndex('by_sequence', ['channel_id', 'conversation_id', 'seq', 'created_at'])
          }
          if (!db.objectStoreNames.contains('sync_cursors')) {
            const s = db.createObjectStore('sync_cursors', { keyPath: 'key' })
            s.createIndex('by_channel', 'channel_id', { unique: false })
          }
          if (!db.objectStoreNames.contains('exec_cursors')) db.createObjectStore('exec_cursors', { keyPath: 'channel_id' })
          if (!db.objectStoreNames.contains('outbox')) {
            const s = db.createObjectStore('outbox', { keyPath: 'local_id' })
            s.createIndex('by_channel', 'channel_id', { unique: false })
          }
          if (!db.objectStoreNames.contains('today_inbox')) db.createObjectStore('today_inbox', { keyPath: 'id' })
          if (!db.objectStoreNames.contains('p2p_parts_meta')) db.createObjectStore('p2p_parts_meta', { keyPath: 'transfer_id' })
          if (!db.objectStoreNames.contains('p2p_chunks')) {
            const s = db.createObjectStore('p2p_chunks', { keyPath: 'key' })
            s.createIndex('by_transfer', 'transfer_id', { unique: false })
          }
          if (!db.objectStoreNames.contains('secrets')) db.createObjectStore('secrets', { keyPath: 'key' })
        }
        req.onsuccess = () => resolve(req.result)
        req.onerror = () => {
          degraded = true
          reject(req.error ?? new Error('Failed to open IndexedDB'))
        }
      } catch (err) {
        degraded = true
        reject(err)
      }
    })
    return dbPromise
  }

  const withDb = async <T>(fn: (db: IDBDatabase) => Promise<T>, fb: () => Promise<T>): Promise<T> => {
    // Only fall back when storage is unavailable. Once open, report a failed
    // transaction to its caller instead of silently splitting state across stores.
    const db = await openDb().catch(() => null)
    return db ? fn(db) : fb()
  }

  return {
    close() {
      degraded = true
      void dbPromise?.then((db) => db.close(), () => {})
    },

    upsertEndpoint: (row) => withDb(async (db) => {
      const tx = db.transaction('endpoints', 'readwrite')
      tx.objectStore('endpoints').put({ ...row, updated_at: row.updated_at ?? Date.now() })
      await txDone(tx)
    }, () => fallback.upsertEndpoint(row)),

    listEndpoints: () => withDb(async (db) => {
      const tx = db.transaction('endpoints', 'readonly')
      return (await reqPromise(tx.objectStore('endpoints').getAll())) as CachedEndpoint[]
    }, () => fallback.listEndpoints()),

    upsertConversations: (channelId, items) => withDb(async (db) => {
      const tx = db.transaction('conversations', 'readwrite')
      const store = tx.objectStore('conversations')
      for (const item of items) if (item?.id) store.put({ ...item, channel_id: channelId })
      await txDone(tx)
    }, () => fallback.upsertConversations(channelId, items)),

    listConversations: (channelId) => withDb(async (db) => {
      const tx = db.transaction('conversations', 'readonly')
      const rows = (await reqPromise(tx.objectStore('conversations').index('by_channel').getAll(channelId))) as CachedConversation[]
      return rows.sort((a, b) => (b.updated_at ?? 0) - (a.updated_at ?? 0))
    }, () => fallback.listConversations(channelId)),

    upsertMessages: (channelId, items) => withDb(async (db) => {
      const tx = db.transaction('messages', 'readwrite')
      const store = tx.objectStore('messages')
      for (const item of items) if (item?.id) store.put(messageRow(channelId, item))
      await txDone(tx)
    }, () => fallback.upsertMessages(channelId, items)),

    applyMessage: (channelId, message, acknowledgedId) => withDb(async (db) => {
      const stores = ['messages', 'sync_cursors']
      if (acknowledgedId) stores.push('outbox')
      const tx = db.transaction(stores, 'readwrite')
      tx.objectStore('messages').put(messageRow(channelId, message))
      if (typeof message.seq === 'number') advanceCursor(tx, channelId, message.conversation_id, message.seq)
      if (acknowledgedId) tx.objectStore('outbox').delete(acknowledgedId)
      await txDone(tx)
    }, () => fallback.applyMessage(channelId, message, acknowledgedId)),

    listMessages: (channelId, conversationId, limit = 100) => withDb(async (db) => {
      const tx = db.transaction('messages', 'readonly')
      const index = tx.objectStore('messages').index('by_sequence')
      // An array sorts after any numeric sequence. Walk only the requested tail.
      const range = IDBKeyRange.bound([channelId, conversationId], [channelId, conversationId, []])
      const rows: CachedMessage[] = []
      const request = index.openCursor(range, 'prev')
      request.onsuccess = () => {
        const cursor = request.result
        if (!cursor) return
        rows.push(cursor.value.message)
        if (limit <= 0 || rows.length < limit) cursor.continue()
      }
      await txDone(tx)
      return rows.reverse()
    }, () => fallback.listMessages(channelId, conversationId, limit)),

    getCursor: (channelId, conversationId) => withDb(async (db) => {
      const tx = db.transaction('sync_cursors', 'readonly')
      const row = await reqPromise(tx.objectStore('sync_cursors').get(JSON.stringify([channelId, conversationId])))
      return typeof row?.seq === 'number' ? row.seq : 0
    }, () => fallback.getCursor(channelId, conversationId)),

    setCursor: (channelId, conversationId, seq) => withDb(async (db) => {
      const tx = db.transaction('sync_cursors', 'readwrite')
      advanceCursor(tx, channelId, conversationId, seq)
      await txDone(tx)
    }, () => fallback.setCursor(channelId, conversationId, seq)),

    putOutbox: (entry) => withDb(async (db) => {
      const tx = db.transaction('outbox', 'readwrite')
      tx.objectStore('outbox').put(entry)
      await txDone(tx)
    }, () => fallback.putOutbox(entry)),

    listOutbox: (channelId) => withDb(async (db) => {
      const tx = db.transaction('outbox', 'readonly')
      const rows = (channelId
        ? await reqPromise(tx.objectStore('outbox').index('by_channel').getAll(channelId))
        : await reqPromise(tx.objectStore('outbox').getAll())) as OutboxEntry[]
      return rows.sort((a, b) => a.created_at - b.created_at)
    }, () => fallback.listOutbox(channelId)),

    deleteOutbox: (localId) => withDb(async (db) => {
      const tx = db.transaction('outbox', 'readwrite')
      tx.objectStore('outbox').delete(localId)
      await txDone(tx)
    }, () => fallback.deleteOutbox(localId)),

    upsertTodayInbox: (items) => withDb(async (db) => {
      const tx = db.transaction('today_inbox', 'readwrite')
      const store = tx.objectStore('today_inbox')
      for (const item of items) if (item?.id) store.put(item)
      await txDone(tx)
    }, () => fallback.upsertTodayInbox(items)),

    removeTodayInboxItem: (id) => withDb(async (db) => {
      const tx = db.transaction('today_inbox', 'readwrite')
      tx.objectStore('today_inbox').delete(id)
      await txDone(tx)
    }, () => fallback.removeTodayInboxItem(id)),

    listTodayInbox: () => withDb(async (db) => {
      const tx = db.transaction('today_inbox', 'readonly')
      return (await reqPromise(tx.objectStore('today_inbox').getAll())) as Array<{ id: string; [key: string]: unknown }>
    }, () => fallback.listTodayInbox()),

    getVault: (key) => withDb(async (db) => {
      const tx = db.transaction('secrets', 'readonly')
      const row = (await reqPromise(tx.objectStore('secrets').get(key))) as { value?: string } | undefined
      return typeof row?.value === 'string' ? row.value : null
    }, () => fallback.getVault(key)),

    setVault: (key, value) => withDb(async (db) => {
      const tx = db.transaction('secrets', 'readwrite')
      tx.objectStore('secrets').put({ key, value })
      await txDone(tx)
    }, () => fallback.setVault(key, value)),

    deleteVault: (key) => withDb(async (db) => {
      const tx = db.transaction('secrets', 'readwrite')
      tx.objectStore('secrets').delete(key)
      await txDone(tx)
    }, () => fallback.deleteVault(key)),

    putP2pMeta: (meta) => withDb(async (db) => {
      const tx = db.transaction('p2p_parts_meta', 'readwrite')
      tx.objectStore('p2p_parts_meta').put(meta)
      await txDone(tx)
    }, () => fallback.putP2pMeta(meta)),

    getP2pMeta: (transferId) => withDb(async (db) => {
      const tx = db.transaction('p2p_parts_meta', 'readonly')
      const row = (await reqPromise(tx.objectStore('p2p_parts_meta').get(transferId))) as P2pPartMeta | undefined
      return row ?? null
    }, () => fallback.getP2pMeta(transferId)),

    deleteP2pMeta: (transferId) => withDb(async (db) => {
      const tx = db.transaction('p2p_parts_meta', 'readwrite')
      tx.objectStore('p2p_parts_meta').delete(transferId)
      await txDone(tx)
    }, () => fallback.deleteP2pMeta(transferId)),
  }
}
