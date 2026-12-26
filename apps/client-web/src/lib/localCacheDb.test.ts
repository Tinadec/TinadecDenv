import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { reactive } from 'vue'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import {
  clearAllLocalCacheForTest, getScopedMessages, getScopedSyncCursor,
  buildScopePrefix, buildConvScopePrefix, clearConversationData, getScopedConversations,
  listScopedConversationIds, listScopedOutboxRecords, putScopedConversation, putScopedOutboxRecord,
  mergeScopedMessages, putScopedMessages, putScopedSyncCursor, type ConversationCacheScope,
} from './localCacheDb'

const scope: ConversationCacheScope = {
  serverOrigin: 'https://cache.example', userId: 'user', channelId: 'channel', conversationId: 'conversation',
}
function message(seq: number, overrides: Partial<MessageDto> = {}): MessageDto {
  return {
    id: `message_${seq}`, channel_id: scope.channelId, conversation_id: scope.conversationId,
    seq, sender_kind: 'user', sender_id: 'peer', client_msg_id: `client_${seq}`,
    kind: 'text', body_text: `message ${seq}`, payload_json: {}, created_at: seq, ...overrides,
  }
}

describe('scoped incremental message cache', () => {
  beforeEach(clearAllLocalCacheForTest)
  afterEach(clearAllLocalCacheForTest)

  it('stores cloneable messages when a plain DTO contains a reactive payload', async () => {
    const payload = reactive({ attachments: [{ id: 'att_1' }] })
    await putScopedMessages(scope, [message(1, { payload_json: { ...payload } })])
    const cached = structuredClone(await getScopedMessages(scope))
    expect(cached[0]?.payload_json).toEqual({ attachments: [{ id: 'att_1' }] })
  })

  it('preserves concurrent batches, replaces optimistic duplicates and orders late arrivals', async () => {
    await putScopedMessages(scope, [message(3, { id: 'local_pending', client_msg_id: 'pending' })])
    await Promise.all([
      putScopedMessages(scope, [message(3, { client_msg_id: 'pending' }), message(1)]),
      putScopedMessages(scope, [message(2), message(1)]),
    ])
    expect((await getScopedMessages(scope)).map((m) => m.id)).toEqual(['message_1', 'message_2', 'message_3'])
    expect((await getScopedSyncCursor(scope))?.lastSeq).toBe(3)
    await putScopedMessages(scope, [message(4, { client_msg_id: 'pending' })])
    expect((await getScopedMessages(scope)).map((m) => m.id)).toEqual(['message_1', 'message_2', 'message_4'])
  })

  it('keeps both authors across cache writes, replacing only the pending sender on duplicate ACKs', async () => {
    const mine = message(3, { sender_id: scope.userId, client_msg_id: 'shared' })
    const local = { ...mine, id: 'local_pending' }
    const peer = message(2, { client_msg_id: 'shared' })
    await putScopedMessages(scope, [local])
    await putScopedMessages(scope, [peer, peer])
    expect((await getScopedMessages(scope)).map((m) => m.id)).toEqual([peer.id, local.id])
    await putScopedMessages(scope, [mine, mine, local, peer])
    expect((await getScopedMessages(scope)).map((m) => m.id)).toEqual([peer.id, mine.id])
  })

  it('uses only server IDs for incomplete legacy keys and does not conflate conversations', () => {
    const shared = { client_msg_id: 'shared' }
    const rows = [
      message(1, shared), message(2, { ...shared, conversation_id: 'other' }),
      message(3, { client_msg_id: '' }), message(4, { client_msg_id: '' }),
      message(5, { client_msg_id: ' ' }), message(6, { client_msg_id: ' ' }),
      message(7, { ...shared, sender_id: '' }), message(8, { ...shared, sender_id: '' }),
      message(9, shared), message(10, shared),
    ]
    for (const row of rows.slice(-2)) Reflect.deleteProperty(row, 'sender_id')
    const partial = { ...rows[0]!, body_text: 'updated' }
    Reflect.deleteProperty(partial, 'client_msg_id')
    const merged = mergeScopedMessages(rows, [partial, rows[2]!])
    expect(merged.map((m) => m.id)).toEqual(rows.map((m) => m.id))
    expect(merged[0]).toMatchObject({ body_text: 'updated', client_msg_id: 'shared' })
  })

  it('retains only the latest 500 messages and does not let an unpersisted cursor skip messages', async () => {
    await Promise.all([
      putScopedMessages(scope, Array.from({ length: 300 }, (_, i) => message(i + 1))),
      putScopedMessages(scope, Array.from({ length: 300 }, (_, i) => message(i + 301))),
    ])
    await putScopedMessages(scope, [message(2), message(599), message(600)])
    const items = await getScopedMessages(scope)
    expect(items.map((m) => m.seq)).toEqual(Array.from({ length: 500 }, (_, i) => i + 101))
    await putScopedSyncCursor(scope, { lastSeq: 999, lastReadSeq: 5 })
    expect(await getScopedSyncCursor(scope)).toMatchObject({ lastSeq: 600, lastReadSeq: 5 })
    await putScopedMessages(scope, [], 0)
    expect(await getScopedMessages(scope)).toEqual([])
    expect((await getScopedSyncCursor(scope))?.lastSeq).toBe(0)
  })

  it('enumerates cache-only and cursor-only conversations within the exact server, account and channel', async () => {
    const orphan = { ...scope, conversationId: 'id:with|escaped /字符' }
    await putScopedSyncCursor(orphan, { lastReadSeq: 9 })
    await putScopedMessages(scope, [message(1), message(2)])
    for (const other of [{ ...scope, channelId: 'channel2' }, { ...scope, userId: 'user2' },
      { ...scope, serverOrigin: 'https://peer.example' }]) {
      await putScopedSyncCursor({ ...other, conversationId: 'hidden' }, { lastReadSeq: 1 })
    }
    expect((await listScopedConversationIds(scope)).sort()).toEqual([scope.conversationId, orphan.conversationId])
    await clearConversationData(orphan)
    expect(await listScopedConversationIds(scope)).toEqual([scope.conversationId])
  })

  it('purges only the dissolved conversation, preserving sibling drafts and other accounts', async () => {
    const targets = [scope, { ...scope, conversationId: 'conversation:two' }, { ...scope, userId: 'peer' },
      { ...scope, channelId: 'other' }, { ...scope, serverOrigin: 'https://another.example' }]
    for (const target of targets) {
      const id = target.conversationId
      await putScopedConversation(target, {
        id, channel_id: target.channelId, title: id, kind: 'group', visibility: 'private', created_at: 1, updated_at: 1,
        last_seq: 1, read_seq: 0, mention_unread: 0, pinned: false, muted: false,
      })
      await putScopedMessages(target, [message(1, { conversation_id: id, channel_id: target.channelId })])
      const prefix = buildConvScopePrefix(target)
      for (const kind of ['draft', 'outbox'] as const) {
        await putScopedOutboxRecord({ ...target, key: prefix + kind, scopePrefix: buildScopePrefix(target), convScopePrefix: prefix,
          kind, clientMsgId: 'pending', localMessageId: 'local_pending', body: 'unsent', previewText: 'unsent', payloadJson: {},
          status: 'pending', attempts: 0, maxAttempts: 3, nextRetryAt: 0, createdAt: 1, updatedAt: 1 })
      }
    }
    await clearConversationData(scope, false)
    expect((await listScopedConversationIds(scope)).sort()).toEqual(['conversation', 'conversation:two'])
    expect((await listScopedOutboxRecords(scope)).map((r) => r.conversationId)).toEqual(['conversation', 'conversation:two'])
    expect((await getScopedConversations(scope)).map((c) => c.id)).toEqual(['conversation:two'])
    expect((await getScopedMessages(scope)).map((m) => m.seq)).toEqual([1])
    expect((await getScopedSyncCursor(scope))?.lastSeq).toBe(1)
    await clearConversationData(scope)
    for (const target of targets) {
      const retained = target !== scope
      expect((await getScopedConversations(target)).some((c) => c.id === target.conversationId)).toBe(retained)
      expect((await getScopedMessages(target)).map((m) => m.seq)).toEqual(retained ? [1] : [])
      expect((await getScopedSyncCursor(target))?.lastSeq).toBe(retained ? 1 : undefined)
      for (const kind of ['draft', 'outbox'] as const) {
        const rows = await listScopedOutboxRecords(target, kind)
        expect(rows.some((r) => r.conversationId === target.conversationId && r.body === 'unsent')).toBe(retained)
      }
    }
  })

  it('isolates every server, user, channel and conversation dimension during parallel writes', async () => {
    const scopes = [scope, { ...scope, serverOrigin: 'https://other.example' },
      { ...scope, userId: 'other' }, { ...scope, channelId: 'other' }, { ...scope, conversationId: 'other' }]
    await Promise.all(scopes.map((target, i) => putScopedMessages(target, [message(i + 1)])))
    for (const [i, target] of scopes.entries()) {
      expect((await getScopedMessages(target)).map((m) => m.seq)).toEqual([i + 1])
      expect((await getScopedSyncCursor(target))?.lastSeq).toBe(i + 1)
    }
  })
})
