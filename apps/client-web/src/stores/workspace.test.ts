/// <reference lib="es2024.promise" />
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AdapterEventHandler, AdapterStatus } from '@denv/ui-core/adapter'
import * as realApi from '../lib/realApi'
import { clearAllLocalCacheForTest } from '../lib/localCacheDb'
import { enqueueScopedOutboxMessage, refreshOutbox, replayScopedOutbox, stopOutboxReplay } from '../lib/outbox'

const realtime = vi.hoisted(() => ({
  token: null as string | null,
  events: new Set<AdapterEventHandler>(),
  statuses: new Set<(status: AdapterStatus) => void>(),
}))
import { createPinia, setActivePinia } from 'pinia'

const memoryStorage = new Map<string, string>()
const storageMock = {
  getItem: (key: string) => memoryStorage.get(key) ?? null,
  setItem: (key: string, value: string) => {
    memoryStorage.set(key, String(value))
  },
  removeItem: (key: string) => {
    memoryStorage.delete(key)
  },
  clear: () => {
    memoryStorage.clear()
  },
}

Object.defineProperty(globalThis, 'localStorage', { value: storageMock, configurable: true })
Object.defineProperty(globalThis, 'window', {
  value: { localStorage: storageMock },
  configurable: true,
})

vi.mock('../lib/client', () => ({
  adapter: {
    status: 'ready',
    rest: { call: vi.fn(async () => ({})) },
    onEvent: vi.fn((handler: AdapterEventHandler) => {
      realtime.events.add(handler)
      return () => realtime.events.delete(handler)
    }),
    onStatus: vi.fn((handler: (status: AdapterStatus) => void) => {
      realtime.statuses.add(handler)
      return () => realtime.statuses.delete(handler)
    }),
    sendIm: vi.fn(async () => {}),
    command: vi.fn(async () => ({})),
  },
  channelBearer: { value: false },
  officialAccount: { value: null },
  fetchWithSession: (input: RequestInfo | URL, init: RequestInit) => fetch(input, init),
  adapterStatus: { value: 'ready' },
  session: {
    userId: 'usr_test_self',
    get accessToken() { return realtime.token },
    channelId: 'chn_test',
    channelTicket: null,
    saveChannelTicket: vi.fn(),
  },
  activeChannelId: () => 'chn_test',
  startAdapter: vi.fn(async () => {}),
  stopAdapter: vi.fn(async () => {}),
}))

import { nextTick } from 'vue'
import { usePrefs } from '../lib/prefs'
import { workItems } from '../lib/work'
import { useWorkspaceStore } from './workspace'

function hydrateTestFixtures(store: ReturnType<typeof useWorkspaceStore>) {
  store.spaces = [
    { id: 'home', name: 'Home', kind: 'home' },
    { id: 'chn_test', name: 'Test Space', kind: 'channel' },
  ]
  store.channels = [
    {
      id: 'chn_test',
      name: 'Test Space',
      description: 'Test',
      default_chat_style: 'compact',
      owner_user_id: 'usr_test_self',
      created_at: 1_700_000_000_000,
      updated_at: 1_700_000_000_000,
    },
  ]
  store.conversations = [
    {
      id: 'cnv_group_1',
      channel_id: 'chn_test',
      kind: 'group',
      title: 'Engineering Sync',
      visibility: 'members',
      last_seq: 2,
      read_seq: 2,
      mention_unread: 0,
      last_preview_text: 'Hello',
      last_message_at: 1_700_000_120_000,
      pinned: false,
      muted: false,
      created_at: 1_699_000_000_000,
      updated_at: 1_700_000_120_000,
    },
    {
      id: 'cnv_dm_1',
      channel_id: 'chn_test',
      kind: 'member_dm',
      title: 'Lin',
      visibility: 'private',
      last_seq: 1,
      read_seq: 1,
      mention_unread: 0,
      last_preview_text: 'Hi',
      last_message_at: 1_700_000_180_000,
      pinned: false,
      muted: false,
      created_at: 1_699_000_000_000,
      updated_at: 1_700_000_180_000,
    },
  ]
  store.principals = {
    usr_test_self: 'You',
    usr_peer: 'Lin',
    cmp_coder: 'Office Coder',
  }
  store.messages = [
    {
      id: 'msg_1',
      channel_id: 'chn_test',
      conversation_id: 'cnv_group_1',
      seq: 1,
      sender_kind: 'user',
      sender_id: 'usr_peer',
      client_msg_id: 'cli_1',
      kind: 'text',
      body_text: 'First real message',
      payload_json: {},
      created_at: 1_700_000_000_000,
    },
    {
      id: 'msg_2',
      channel_id: 'chn_test',
      conversation_id: 'cnv_group_1',
      seq: 2,
      sender_kind: 'agent',
      sender_id: 'cmp_coder',
      client_msg_id: 'cli_2',
      kind: 'text',
      body_text: 'Second real message',
      payload_json: { topic_title: 'Topic A' },
      created_at: 1_700_000_060_000,
    },
  ]
  workItems.value = [
    {
      id: 'wrk_test_1',
      channel_id: 'chn_test',
      title: 'Real SQLite Work Item',
      description_md: 'Persisted item',
      status: 'in_progress',
      priority: 'high',
      progress_pct: 50,
      labels: ['ui'],
      board_order: 0,
      created_by: 'usr_test_self',
      created_at: 1_700_000_000_000,
      updated_at: 1_700_000_000_000,
    },
  ]
  store.activeSpaceId = 'chn_test'
  store.activeConvId = 'cnv_group_1'
}

describe('Workspace store zero-seed start, per-kind chatStyle & Feishu topics', () => {
  beforeEach(() => {
    memoryStorage.clear()
    realtime.token = null
    workItems.value = []
    usePrefs().resetPrefs()
    setActivePinia(createPinia())
  })

  afterEach(async () => {
    useWorkspaceStore().$dispose()
    realtime.token = null
    stopOutboxReplay()
    await clearAllLocalCacheForTest()
    vi.restoreAllMocks()
  })

  it('consumes adapter wire messages once and does not duplicate a repeated delivery', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const message = { ...store.messages[0]!, id: 'message_live', client_msg_id: 'client_live', seq: 3 }
    const event = { type: 'channel.wire_event', payload: { op: 'im.event', data: { message } } }
    for (const handler of realtime.events) handler(event)
    for (const handler of realtime.events) handler(event)
    expect(store.activeMessages.map((m) => m.id)).toEqual(['msg_1', 'msg_2', 'message_live'])
    expect(store.conversations[0]?.last_seq).toBe(3)
  })

  it('joins out-of-order self sends across topics without treating peer receipts as ours', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.activeConversation!
    const emit = (op: string, data: unknown) => {
      for (const handler of realtime.events) handler({ type: 'channel.wire_event', payload: { op, data } })
    }
    const mine = { ...store.messages[1]!, sender_id: store.selfUserId, sender_kind: 'user' as const }
    emit('im.event', { message: { ...mine, id: 'reply', client_msg_id: 'reply', thread_root_id: 'msg_1', seq: 4 } })
    expect(conv).toMatchObject({ last_seq: 4, read_seq: 2 })
    emit('im.event', { message: { ...mine, id: 'prior', client_msg_id: 'prior', seq: 3 } })
    expect(conv.read_seq).toBe(4)
    emit('im.event', { message: { ...mine, id: 'another', sender_id: 'usr_peer', client_msg_id: 'another', seq: 5 } })
    const ack = { conversation_id: conv.id, read_seq: 5, user_id: 'usr_peer' }
    emit('im.read_ack', ack)
    expect(conv.read_seq).toBe(4)
    emit('im.read_ack', { ...ack, user_id: store.selfUserId })
    expect(conv.read_seq).toBe(5)
    emit('conversation.updated', { ...conv, title: 'renamed', read_seq: 2, last_seq: 3 })
    expect(store.activeConversation).toMatchObject({ title: 'renamed', last_seq: 5, read_seq: 5 })
  })

  it('retains seen topic replies across a covered main message without crossing an unseen thread', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    await store.openThread('msg_2', 'drawer')
    const conv = store.activeConversation!
    const peer = store.messages[0]!
    const push = (seq: number, root?: string) => {
      const message = { ...peer, id: `msg_` + seq, client_msg_id: `cli_` + seq, seq, created_at: 100 - seq, thread_root_id: root }
      store.ingestPublishedMessage(message)
      return message
    }
    push(3)
    push(4, 'msg_2')
    push(5, 'msg_1')
    const last = push(6, 'msg_2')
    expect(store.activeTopicReplies.map((m) => m.seq)).toEqual([4, 6])
    store.markVisibleRead(last)
    expect(conv.read_seq).toBe(2)
    store.closeThread()
    store.markVisibleRead(store.activeMessages.at(-1)!)
    expect(conv.read_seq).toBe(4)
    store.applyReadAckSync({ conversation_id: conv.id, last_read_seq: 5 })
    expect(conv.read_seq).toBe(6)
    const unopened = push(7, 'msg_2')
    store.markVisibleRead(unopened)
    expect(conv.read_seq).toBe(6)
  })

  it('holds a visible main message behind an unopened reply while a previous HTTP read is in flight', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'reader'
    const conv = store.activeConversation!
    const first = Promise.withResolvers<Awaited<ReturnType<typeof realApi.postConversationReadAck>>>()
    const post = vi.spyOn(realApi, 'postConversationReadAck')
      .mockReturnValueOnce(first.promise)
      .mockImplementation(async (conversation_id, read_seq) => ({ conversation_id, read_seq }))
    const push = (seq: number, root?: string) => {
      const message = { ...store.messages[0]!, id: 'msg_' + seq, client_msg_id: 'cli_' + seq, seq, thread_root_id: root }
      store.ingestPublishedMessage(message)
      return message
    }
    store.markVisibleRead(push(3))
    const reply = push(4, 'msg_2')
    store.markVisibleRead(push(5))
    first.resolve({ conversation_id: conv.id, read_seq: 3 })
    await vi.waitFor(() => expect(conv.read_seq).toBe(3))
    expect(post.mock.calls).toEqual([[conv.id, 3]])
    await store.openThread('msg_2', 'drawer')
    store.markVisibleRead(reply)
    store.closeThread()
    await vi.waitFor(() => expect(conv.read_seq).toBe(5))
    expect(post.mock.calls).toEqual([[conv.id, 3], [conv.id, 5]])

    push(6, 'msg_1')
    store.markVisibleRead(push(7))
    expect(post).toHaveBeenCalledTimes(2)
    store.markConversationRead(conv.id)
    await vi.waitFor(() => expect(conv.read_seq).toBe(7))
  })
  it('coalesces visible reads and ignores failures, a mismatched receipt and a previous workspace', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'reader'
    const conv = store.activeConversation!
    Object.assign(conv, { last_seq: 9, read_seq: 2, mention_unread: 1 })
    const first = Promise.withResolvers<Awaited<ReturnType<typeof realApi.postConversationReadAck>>>()
    const late = Promise.withResolvers<Awaited<ReturnType<typeof realApi.postConversationReadAck>>>()
    const post = vi.spyOn(realApi, 'postConversationReadAck')
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce({ conversation_id: conv.id, read_seq: 7 })
      .mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValueOnce({ conversation_id: 'cnv_dm_1', read_seq: 9 })
      .mockReturnValueOnce(late.promise)
    for (const n of [4, 5, 6, 9]) store.markConversationRead(conv.id, n)
    expect(post).toHaveBeenCalledTimes(1)
    expect(conv.read_seq).toBe(2)
    first.resolve({ conversation_id: conv.id, read_seq: 4 })
    await vi.waitFor(() => expect(conv.read_seq).toBe(7))
    expect(post.mock.calls).toEqual([[conv.id, 4], [conv.id, 9]])
    for (let attempt = 0; attempt < 2; attempt++) {
      store.markConversationRead(conv.id)
      await new Promise((resolve) => setTimeout(resolve, 0))
      expect(conv).toMatchObject({ read_seq: 7, mention_unread: 1 })
    }
    store.markConversationRead(conv.id)
    expect(post).toHaveBeenCalledTimes(5)
    store.resetWorkspace()
    hydrateTestFixtures(store)
    late.resolve({ conversation_id: conv.id, read_seq: 9 })
    await late.promise
    expect(store.activeConversation?.read_seq).toBe(2)
  })

  it('applies message.updated only when the adapter and the message belong to this channel', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const emit = (transportChannel: string, messageChannel: string) => {
      const message = { ...store.messages[0]!, channel_id: messageChannel, payload_json: { pinned: true } }
      for (const handler of realtime.events) handler({
        type: 'channel.wire_event', channel_id: transportChannel, payload: { op: 'message.updated', data: { message } },
      })
    }
    emit('chn_other', 'chn_test')
    expect(store.pinnedMessageIds).toEqual([])
    emit('chn_test', 'chn_other')
    expect(store.pinnedMessageIds).toEqual([])
    emit('chn_test', 'chn_test')
    expect(store.pinnedMessageIds).toEqual(['msg_1'])
  })

  it('keeps meeting notes and their action items in the publishing channel', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const note = { ...store.messages[0]!, id: 'msg_notes', client_msg_id: 'cli_notes', seq: 3 }
    const task = { ...workItems.value[0]!, id: 'wrk_notes' }
    const foreignTask = { ...task, id: 'wrk_other', channel_id: 'chn_other' }
    store.ingestPublishedMessage({ ...note, channel_id: 'chn_other' }, [foreignTask])
    expect(store.activeMessages.map((m) => m.id)).toEqual(['msg_1', 'msg_2'])
    expect(workItems.value.map((w) => w.id)).toEqual(['wrk_test_1'])
    store.ingestPublishedMessage(note, [task, foreignTask])
    expect(store.activeMessages.map((m) => m.id)).toEqual(['msg_1', 'msg_2', 'msg_notes'])
    expect(workItems.value.map((w) => w.id)).toEqual(['wrk_notes', 'wrk_test_1'])
  })
  it('keeps a peer echo separate through HTTP failure and accepts only our retry ACK once', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'send-token'
    const first = Promise.withResolvers<Awaited<ReturnType<typeof realApi.postConversationMessage>>>()
    const post = vi.spyOn(realApi, 'postConversationMessage').mockReturnValueOnce(first.promise)
    const local = store.sendMessage('mine')!
    expect(store.activeConversation).toMatchObject({ last_seq: 2, read_seq: 2 })
    const peer = { ...local, id: 'peer', sender_id: 'usr_peer', body_text: 'theirs', payload_json: {} }
    const emit = (message: typeof peer) => {
      for (const handler of realtime.events) handler({ type: 'channel.wire_event', payload: { op: 'im.event', data: { message } } })
    }
    emit(peer)
    emit(peer)
    emit({ ...peer, id: 'different-conv', conversation_id: 'cnv_dm_1', sender_id: store.selfUserId })
    expect(store.messageDeliveryById[local.id]?.status).toBe('pending')
    expect(store.activeMessages.map((m) => m.id)).toEqual(['msg_1', 'msg_2', peer.id, local.id])
    expect((await refreshOutbox()).map((row) => row.local_id)).toEqual([local.id])
    first.reject(new Error('offline'))
    await vi.waitFor(() => expect(store.failedActiveMessages[0]?.messageId).toBe(local.id))
    const ack = { ...local, id: 'mine', seq: 4, payload_json: {} }
    post.mockImplementationOnce(async () => {
      emit(ack)
      emit(ack)
      throw new Error('lost response')
    })
    expect(await store.retryFailedMessage(local.id)).toBe(true)
    expect(post.mock.calls[1]?.[1].client_msg_id).toBe(local.client_msg_id)
    expect(store.messageDeliveryById[local.id]).toBeUndefined()
    expect(store.activeMessages.map((m) => m.id)).toEqual(['msg_1', 'msg_2', peer.id, ack.id])
    expect(store.activeConversation).toMatchObject({ last_seq: 4, read_seq: 2 })
    store.applyReadAckSync({ conversation_id: local.conversation_id, last_read_seq: 3 })
    expect(store.activeConversation?.read_seq).toBe(4)
    expect(await refreshOutbox()).toEqual([])
  })

  it('keeps distinct authors in the open topic, in history and after the HTTP reply replaces its local row', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    await store.openThread('msg_2')
    realtime.token = 'thread-token'
    const reply = Promise.withResolvers<Awaited<ReturnType<typeof realApi.postConversationMessage>>>()
    vi.spyOn(realApi, 'postConversationMessage').mockReturnValueOnce(reply.promise)
    const local = store.sendThreadReply('msg_2', 'mine')!
    const peer = { ...local, id: 'peer', sender_id: 'usr_peer', created_at: 20, seq: 3, body_text: 'peer', payload_json: {} }
    store.ingestPublishedMessage(peer)
    store.ingestPublishedMessage(peer)
    expect(store.activeTopicReplies.map((m) => m.id)).toEqual([peer.id, local.id])
    expect(store.messageDeliveryById[local.id]?.status).toBe('pending')
    const older = { ...peer, id: 'earlier', sender_id: 'cmp_coder', seq: 1, created_at: 10 }
    store.messages = store.messages.filter((m) => m.seq > 1)
    vi.spyOn(realApi, 'listConversationMessages').mockResolvedValueOnce({ items: [older] })
    await store.loadOlderMessages()
    const mine = { ...local, id: 'mine', seq: 4, payload_json: {} }
    reply.resolve(mine)
    await reply.promise
    expect(store.activeTopicReplies.map((m) => m.id)).toEqual([older.id, peer.id, mine.id])
    expect(store.thread?.replies.map((m) => m.id)).toEqual([older.id, peer.id, mine.id])
    expect(store.topicSummariesByMsgId.msg_2?.replyCount).toBe(3)
    expect(await refreshOutbox()).toEqual([])
  })

  it('reconciles a restored send only with its author even if a replay fails after the wire ACK', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const peer = { ...store.messages[0]!, id: 'peer', seq: 3, client_msg_id: 'restored' }
    await enqueueScopedOutboxMessage({
      conversationId: peer.conversation_id, clientMsgId: peer.client_msg_id, localMessageId: 'local_restored',
      body: 'mine', previewText: 'mine', payloadJson: {},
    })
    store.ingestPublishedMessage(peer)
    expect((await refreshOutbox()).map((row) => row.local_id)).toEqual(['local_restored'])
    const mine = { ...peer, id: 'mine', sender_id: store.selfUserId, seq: 4 }
    const replay = await replayScopedOutbox(undefined, async () => {
      store.ingestPublishedMessage(mine)
      store.ingestPublishedMessage(mine)
      return { ok: false, message: 'lost response' }
    })
    expect(replay.retried).toBe(0)
    expect(await refreshOutbox()).toEqual([])
    expect(store.activeMessages.map((m) => m.id)).toEqual(['msg_1', 'msg_2', peer.id, mine.id])
  })

  it('opens the exact topic reply rather than a local message sharing its sequence', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'inbox-token'
    const reply = { ...store.messages[1]!, id: 'msg_reply', client_msg_id: 'reply', thread_root_id: 'msg_1' }
    vi.spyOn(realApi, 'listConversationMessages').mockResolvedValueOnce({ items: [reply], target_status: 'found' })
    const jump = await store.jumpToMessageWithAroundSeq('cnv_group_1', reply.id, reply.seq)
    expect(jump).toMatchObject({ state: 'out_of_window_loaded', messageId: reply.id })
    expect(store.threadRootId).toBe('msg_1')
    expect(store.activeTopicReplies.map((msg) => msg.id)).toEqual(['msg_reply'])
  })

  it('does not reopen a topic when a newer same-conversation jump wins', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'inbox-token'
    const reply = { ...store.messages[1]!, seq: 10, id: 'old_reply', client_msg_id: 'reply', thread_root_id: 'msg_1' }
    const page = Promise.withResolvers<realApi.ConversationMessagesPageDto>()
    vi.spyOn(realApi, 'listConversationMessages').mockReturnValueOnce(page.promise)
    const old = store.jumpToMessageWithAroundSeq('cnv_group_1', reply.id, reply.seq)
    const latest = await store.jumpToMessageWithAroundSeq('cnv_group_1', 'msg_2', 2)
    page.resolve({ items: [reply] })
    expect(latest).toMatchObject({ state: 'loaded', messageId: 'msg_2' })
    expect((await old).state).toBe('cancelled')
    expect(store.isTopicFocusMode).toBe(false)
  })

  it('reconciles reaction echoes and rolls back only the failed user, not concurrent reactions', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'reaction-token'
    const delta = { message_id: 'msg_1', emoji: 'yes', user_id: 'usr_test_self', added: true, counts: { yes: 1 } }
    const first = Promise.withResolvers<typeof delta>()
    const toggle = vi.spyOn(realApi, 'toggleMessageReaction').mockReturnValueOnce(first.promise).mockRejectedValueOnce(new Error('offline'))
    const emit = (reaction: typeof delta) => {
      for (const handler of realtime.events) handler({ type: 'channel.wire_event', payload: {
        op: 'im.event', data: { event_kind: 'reaction.toggled', conversation_id: 'cnv_group_1', reaction },
      } })
    }
    expect(store.toggleReaction('msg_1', 'yes')).toBe(true)
    emit(delta)
    emit(delta)
    expect(store.reactionsByMsgId.msg_1?.[0]).toMatchObject({ count: 1, reactedBySelf: true })
    // A wire echo updates membership but does not settle the in-flight HTTP toggle.
    expect(store.toggleReaction('msg_1', 'yes')).toBe(false)
    first.resolve(delta)
    await first.promise
    await nextTick()
    expect(store.toggleReaction('msg_1', 'yes')).toBe(true)
    emit({ ...delta, user_id: 'usr_peer', counts: { yes: 2 } })
    await vi.waitFor(() => expect(store.reactionsByMsgId.msg_1?.[0]).toMatchObject({ count: 2, reactedBySelf: true }))
    expect(toggle).toHaveBeenCalledTimes(2)
    expect(store.messages[0]?.body_text).toBe('First real message')
  })
  it('recovers the current messages, conversation list and acknowledged send state after reconnect', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'recovery-token'
    const recovered = { ...store.messages[0]!, sender_id: store.selfUserId, id: 'message_recovered', client_msg_id: 'client_recovered', seq: 3 }
    const conversation = { ...store.conversations[0]!, title: 'Recovered title', last_seq: 3 }
    store.messageDeliveryById = {
      local_recovered: {
        messageId: 'local_recovered', clientMsgId: recovered.client_msg_id,
        conversationId: recovered.conversation_id, body: recovered.body_text,
        previewText: recovered.body_text, payloadJson: {}, status: 'pending',
      },
    }
    const listing = vi.spyOn(realApi, 'listConversations').mockResolvedValue({ items: [conversation] })
    const messages = vi.spyOn(realApi, 'listConversationMessages').mockResolvedValue({ items: [recovered], has_more: false })
    vi.spyOn(realApi, 'getConversationDetail').mockResolvedValue({ ...conversation, members: [] })
    vi.spyOn(realApi, 'listConversationMembers').mockResolvedValue({ items: [] })
    for (const handler of realtime.statuses) handler('error')
    for (const handler of realtime.events) handler({
      type: 'channel.wire_event', channel_id: 'chn_test', payload: { op: 'ctrl.hello_ok', data: {} },
    })
    await vi.waitFor(() => {
      expect(store.activeMessages.some((m) => m.id === recovered.id)).toBe(true)
      expect(store.messageDeliveryById.local_recovered).toBeUndefined()
      expect(store.conversations[0]?.title).toBe('Recovered title')
      expect(store.conversations[0]?.read_seq).toBe(3)
    })
    expect(listing).toHaveBeenCalled()
    expect(messages).toHaveBeenCalledWith(recovered.conversation_id, expect.objectContaining({ after_seq: 2 }))
  })

  it('keeps thread, wire and local reply precedence, chronology and participant order in topic summaries', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    await store.openThread('msg_2')
    const base = store.messages[0]!
    const serverReply = { ...base, id: 'reply_server', client_msg_id: 'same-client', thread_root_id: 'msg_2', seq: 4, created_at: 40, body_text: 'server reply' }
    const wireDuplicate = { ...serverReply, id: 'reply_wire', body_text: 'duplicate wire' }
    const earlier = { ...base, id: 'reply_early', client_msg_id: 'earlier', thread_root_id: 'msg_2', sender_id: 'cmp_coder', seq: 3, created_at: 30 }
    store.thread = { root_message: store.messages[1]!, replies: [serverReply], linked_work_items: [], has_more: false }
    store.messages.push(wireDuplicate, earlier)
    store.sendThreadReply('msg_2', 'local last reply')
    expect(store.activeTopicReplies.map((m) => m.body_text)).toEqual([earlier.body_text, 'server reply', 'local last reply'])
    expect(store.topicSummariesByMsgId.msg_2).toMatchObject({ replyCount: 3, lastReplyPreview: 'local last reply' })
    expect(store.topicSummariesByMsgId.msg_2?.participants.map((p) => p.id)).toEqual(['cmp_coder', 'usr_peer', 'usr_test_self'])
  })

  it('starts completely empty with ZERO fake seed spaces, conversations, messages, or work items', () => {
    const store = useWorkspaceStore()
    expect(store.spaces.map((s) => s.id)).toEqual(['home'])
    expect(store.channels).toEqual([])
    expect(store.conversations).toEqual([])
    expect(store.messages).toEqual([])
    expect(workItems.value).toEqual([])
  })

  it('defaults both group and DM conversations to Plan A compact with per-kind overrides', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    expect(store.activeConversationStyleKind).toBe('group')
    expect(store.chatStyle).toBe('compact')

    store.selectConversation('cnv_dm_1')
    expect(store.activeConversationStyleKind).toBe('dm')
    expect(store.chatStyle).toBe('compact')

    store.toggleChatStyle()
    expect(store.chatStyle).toBe('bubble')

    store.selectConversation('cnv_group_1')
    expect(store.chatStyle).toBe('compact')
    store.toggleChatStyle()
    expect(store.chatStyle).toBe('bubble')
  })

  it('defaults detailViewMode to drawer, switches Drawer <-> Focus live, persists pref, and supports mirrored replies', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const { prefs } = usePrefs()
    expect(prefs.value.detailViewMode).toBe('drawer')

    await store.openThread('msg_2')
    expect(store.isTopicDrawerOpen).toBe(true)
    expect(store.isTopicFocusMode).toBe(false)

    store.expandTopicToFocus()
    await nextTick()
    expect(store.isTopicFocusMode).toBe(true)
    expect(store.isTopicDrawerOpen).toBe(false)
    expect(prefs.value.detailViewMode).toBe('focus')

    store.dockTopicToDrawer()
    await nextTick()
    expect(store.isTopicDrawerOpen).toBe(true)
    expect(store.isTopicFocusMode).toBe(false)
    expect(prefs.value.detailViewMode).toBe('drawer')

    const beforeMainCount = store.activeMessages.length
    store.sendThreadReply('msg_2', '同步到主对话的结论', { alsoSendToMain: true })
    expect(store.activeTopicReplies.length).toBe(1)
    expect(store.topicSummariesByMsgId['msg_2']?.replyCount).toBe(1)
    expect(store.activeMessages.length).toBe(beforeMainCount + 1)

    const mirroredMsg = store.activeMessages[store.activeMessages.length - 1]!
    expect(store.mirroredTopicRefs[mirroredMsg.id]?.rootMessageId).toBe('msg_2')
  })

  it('starts a new titled topic following detailViewMode (drawer by default, focus when configured)', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const { setPref } = usePrefs()
    const created = store.startNewTopic('发布检查清单', '请确认所有单元测试通过')
    expect(created).not.toBeNull()
    expect(store.threadRootId).toBe(created!.id)
    expect(store.activeTopicTitle).toBe('发布检查清单')
    expect(store.isTopicDrawerOpen).toBe(true)

    setPref('detailViewMode', 'focus')
    const second = store.startNewTopic('全屏专注话题', '在主区打开')
    expect(second).not.toBeNull()
    expect(store.isTopicFocusMode).toBe(true)
  })

  it('opens Work Item detail in Drawer by default, toggles to Focus Layer with persistence, and preserves scroll/return view', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const { prefs } = usePrefs()

    store.saveChatScrollTop('cnv_group_1', 420)
    expect(store.getSavedChatScrollTop('cnv_group_1')).toBe(420)

    store.openWorkItemDetail('wrk_test_1')
    expect(store.isWorkItemDrawerOpen).toBe(true)
    expect(store.isWorkItemFocusMode).toBe(false)
    expect(store.activeWorkItem?.id).toBe('wrk_test_1')

    store.expandWorkItemToFocus()
    await nextTick()
    expect(store.isWorkItemFocusMode).toBe(true)
    expect(store.hasActiveFocusLayer).toBe(true)
    expect(prefs.value.detailViewMode).toBe('focus')

    store.dockWorkItemToDrawer()
    await nextTick()
    expect(store.isWorkItemDrawerOpen).toBe(true)
    expect(prefs.value.detailViewMode).toBe('drawer')

    store.closeWorkItemDetail()
    expect(store.isWorkItemFocusMode).toBe(false)
    expect(store.activeWorkItem).toBeNull()
    expect(store.mainView).toBe('chat')
    expect(store.getSavedChatScrollTop('cnv_group_1')).toBe(420)
    store.clearSavedChatScrollTop('cnv_group_1')
    expect(store.getSavedChatScrollTop('cnv_group_1')).toBeNull()
  })

  it('supports ConvList actions: pin, mute, mark read, rename, openAgentDm, and leave', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.conversations.find((c) => c.id === 'cnv_group_1')!
    conv.last_seq = 10
    conv.read_seq = 4
    conv.mention_unread = 2

    expect(store.togglePinConversation('cnv_group_1')).toBe(true)
    expect(conv.pinned).toBe(true)
    expect(store.toggleMuteConversation('cnv_group_1')).toBe(true)
    expect(conv.muted).toBe(true)

    store.markConversationRead('cnv_group_1')
    expect(conv.read_seq).toBe(10)
    expect(conv.mention_unread).toBe(0)

    expect(store.renameConversation('cnv_group_1', '产品核心群')).toBe(true)
    expect(conv.title).toBe('产品核心群')
    expect(store.renameConversation('cnv_group_1', '   ')).toBe(false)

    const dm = store.openAgentDm('cmp_coder')
    expect(dm).not.toBeNull()
    expect(dm!.kind).toBe('agent_dm')
    expect(store.activeConvId).toBe(dm!.id)

    expect(store.leaveConversation(dm!.id)).toBe(true)
    expect(store.conversations.some((c) => c.id === dm!.id)).toBe(false)
    expect(store.activeConvId).not.toBe(dm!.id)
  })

  it('wires reactions, structured quotes, pin/unpin, inline edit, recall/delete, attachments, search, and edit-last-own', () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    store.selectConversation('cnv_group_1')

    store.setQuotedMessage({
      messageId: 'msg_1',
      authorName: 'Lin',
      excerpt: 'First real message',
      senderKind: 'user',
    })
    const sent = store.sendMessage('收到，已接入引用回复与附件', {
      attachments: [
        {
          id: 'att_1',
          name: 'design.png',
          mimeType: 'image/png',
          size: 4096,
          url: 'blob:design',
          previewUrl: 'blob:design',
          isImage: true,
        },
      ],
    })
    expect(sent).not.toBeNull()
    expect(store.quotedMessage).toBeNull()
    expect(sent!.reply_to_id).toBe('msg_1')

    expect(store.toggleReaction(sent!.id, '👍')).toBe(true)
    expect(store.reactionsByMsgId[sent!.id]).toEqual([
      { emoji: '👍', count: 1, reactedBySelf: true, userIds: ['usr_test_self'] },
    ])
    expect(store.toggleReaction(sent!.id, '👍')).toBe(true)
    expect(store.reactionsByMsgId[sent!.id]).toBeUndefined()

    expect(store.togglePinMessage(sent!.id)).toBe(true)
    expect(store.pinnedMessageIds).toContain(sent!.id)
    expect(store.togglePinMessage(sent!.id)).toBe(false)

    expect(store.lastOwnActiveMessage?.id).toBe(sent!.id)
    expect(store.editMessage('msg_1', 'tamper')).toBe(false)
    expect(store.startEditingMessage(sent!.id)).toBe(true)
    expect(store.editMessage(sent!.id, '已更新：引用回复与附件全部就绪')).toBe(true)
    expect(store.editingMessageId).toBeNull()

    const hits = store.searchActiveMessages('附件全部就绪')
    expect(hits.map((m) => m.id)).toEqual([sent!.id])

    expect(store.deleteMessage('msg_1')).toBe(false)
    expect(store.deleteMessage(sent!.id)).toBe(true)
    expect(store.searchActiveMessages('附件全部就绪')).toEqual([])
  })
})
