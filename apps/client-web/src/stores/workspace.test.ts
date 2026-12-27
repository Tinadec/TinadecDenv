/// <reference lib="es2024.promise" />
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AdapterEventHandler, AdapterStatus } from '@denv/ui-core/adapter'
import * as realApi from '../lib/realApi'
import { clearAllLocalCacheForTest, getActiveCacheScope, getScopedConversations, getScopedMessages,
  getScopedSyncCursor, listScopedOutboxRecords, putScopedMessages, putScopedSyncCursor } from '../lib/localCacheDb'
import { clearAllMemoryChatDrafts, loadChatDraft, saveChatDraft } from '@denv/chat-kit/drafts'
import { enqueueScopedOutboxMessage, refreshOutbox, replayScopedOutbox, stopOutboxReplay } from '../lib/outbox'

const realtime = vi.hoisted(() => ({
  token: null as string | null,
  events: new Set<AdapterEventHandler>(),
  statuses: new Set<(status: AdapterStatus) => void>(),
}))
import { createPinia, setActivePinia } from 'pinia'

const memoryStorage = new Map<string, string>()
const storageMock = {
  get length() { return memoryStorage.size },
  key: (index: number) => [...memoryStorage.keys()][index] ?? null,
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
import type { EffectivePolicy } from '@denv/ui-core/generated/contracts.gen'
import { beginPolicyLoad, noteExpiredHello } from '../lib/perm'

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
    clearAllMemoryChatDrafts()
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
  function pickedFile(name: string) {
    const file = new File([name], name, { type: 'text/plain' })
    return { id: 'local_' + name, name, isImage: false, size: file.size, mimeType: file.type, file, url: 'blob:' + name }
  }

  function uploadedFile(name: string): realApi.UploadedAttachmentDto {
    return { id: 'server_' + name, file_name: name, mime_type: 'text/plain', size_bytes: name.length,
      channel_id: 'chn_test', uploader_id: 'usr_test_self', scope_kind: 'conversation', scope_id: 'cnv_group_1',
      media_url: '/api/v1/media/attachments/server_' + name + '?mt=short-lived' }
  }

  function receiveQueued(store: ReturnType<typeof useWorkspaceStore>) {
    const base = store.messages[0]!
    let seq = 2
    return vi.spyOn(realApi, 'postConversationMessage').mockImplementation(async (conversationId, payload) => ({
      ...base, ...payload, kind: 'text', seq: ++seq, id: 'received_' + seq, conversation_id: conversationId,
      client_msg_id: payload.client_msg_id!, sender_id: store.selfUserId, sender_kind: 'user',
      payload_json: payload.payload_json ?? {},
    }))
  }

  function renewChannel() {
    beginPolicyLoad()({ channel: { id: 'chn_test' }, policy: { channel_id: 'chn_test', state: 'active' } as EffectivePolicy })
  }

  it('restores a failed delivery without replay when the expired channel cannot reload', async ({ onTestFinished }) => {
    onTestFinished(renewChannel)
    let store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const file = pickedFile('offline.txt')
    const upload = vi.spyOn(realApi, 'uploadConversationAttachment').mockResolvedValue(uploadedFile(file.name))
    const post = receiveQueued(store).mockRejectedValueOnce(new Error('offline'))
    const local = store.sendMessage('keep', { attachments: [file] })!
    await vi.waitFor(() => expect(store.failedActiveMessages[0]?.messageId).toBe(local.id))
    noteExpiredHello('chn_test')
    store.$dispose()
    setActivePinia(createPinia())
    store = useWorkspaceStore()
    hydrateTestFixtures(store)
    vi.spyOn(realApi, 'getPrimaryChannel').mockRejectedValue(new Error('policy offline'))
    vi.spyOn(realApi, 'listConversations').mockResolvedValue({ items: store.conversations })
    vi.spyOn(realApi, 'listSpaces').mockResolvedValue({ items: [] })
    vi.spyOn(realApi, 'getAuthMe').mockRejectedValue(new Error('offline'))
    await store.hydrateWorkspace()
    expect(store.failedActiveMessages.map(d => d.messageId)).toEqual([local.id])
    expect(await store.retryFailedMessage(local.id)).toBe(false)
    expect(post).toHaveBeenCalledTimes(1)
    renewChannel()
    expect(await store.retryFailedMessage(local.id)).toBe(true)
    expect(post.mock.calls[1]?.[1]).toMatchObject({ client_msg_id: local.client_msg_id,
      payload_json: { attachments: [{ id: 'server_offline.txt' }] } })
    expect(upload).toHaveBeenCalledTimes(1)
    expect(store.failedActiveMessages).toEqual([])
  })

  it('preserves an accepted upload on expiry and still delivers global direct messages', async ({ onTestFinished }) => {
    onTestFinished(renewChannel)
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const queued = pickedFile('kept.txt')
    const upload = vi.spyOn(realApi, 'uploadConversationAttachment').mockResolvedValue(uploadedFile(queued.name))
    const calls = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(Response.json({ code: 'readonly_expired' }, { status: 403 }))
    const local = store.sendMessage('channel', { attachments: [queued] })!
    await vi.waitFor(() => expect(store.failedActiveMessages[0]?.messageId).toBe(local.id))
    const [record] = await listScopedOutboxRecords(getActiveCacheScope())
    expect(record).toMatchObject({ attempts: 0, attachmentSources: ['server_kept.txt'] })
    expect(store.sendMessage('blocked')).toBeNull()
    expect(store.sendThreadReply('msg_1', 'blocked')).toBeNull()
    expect(store.toggleReaction('msg_1', 'yes')).toBe(false)
    expect(await store.retryFailedMessage(local.id)).toBe(false)
    await replayScopedOutbox()
    expect(calls).toHaveBeenCalledTimes(1)
    store.conversations.push({ ...store.conversations[1]!, id: 'dmc_peer', channel_id: '' })
    const post = receiveQueued(store).mockImplementationOnce(async (id, payload) => ({
      ...store.messages[0]!, id: 'direct', channel_id: '', conversation_id: id, seq: 3,
      client_msg_id: payload.client_msg_id!, body_text: payload.body_text, sender_id: store.selfUserId, sender_kind: 'user',
    }))
    const dm = store.sendMessage('private', { conversationId: 'dmc_peer' })!
    await vi.waitFor(() => expect(store.messages.some(m => m.id === 'direct' && m.client_msg_id === dm.client_msg_id)).toBe(true))
    expect(post).toHaveBeenCalledTimes(1)
    renewChannel()
    expect(await store.retryFailedMessage(local.id)).toBe(true)
    expect(upload).toHaveBeenCalledTimes(1)
    expect(post.mock.calls[1]?.[1].client_msg_id).toBe(record!.clientMsgId)
    expect(await listScopedOutboxRecords(getActiveCacheScope())).toEqual([])
  })

  it('interrupts a staged upload on a matching expiry without spending its replay or losing file bytes', async ({ onTestFinished }) => {
    onTestFinished(renewChannel)
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const file = pickedFile('original.txt')
    const started = Promise.withResolvers<AbortSignal>()
    const post = receiveQueued(store)
    vi.spyOn(realApi, 'uploadConversationAttachment').mockImplementationOnce((_file, _params, opts) => {
      const signal = opts!.signal!
      started.resolve(signal)
      return new Promise<realApi.UploadedAttachmentDto>((_, reject) => signal.addEventListener('abort', () => reject(signal.reason), { once: true }))
    })
    const local = store.sendMessage('', { attachments: [file] })!
    const signal = await started.promise
    const apply = beginPolicyLoad()
    noteExpiredHello('another')
    expect(signal.aborted).toBe(false)
    noteExpiredHello('chn_test')
    apply({ channel: { id: 'chn_test' }, policy: { channel_id: 'chn_test', state: 'active' } as EffectivePolicy })
    expect(signal.aborted).toBe(true)
    await vi.waitFor(() => expect(store.failedActiveMessages[0]?.messageId).toBe(local.id))
    const [record] = await listScopedOutboxRecords(getActiveCacheScope())
    expect(await (record!.attachmentSources![0] as Blob).text()).toBe(file.name)
    expect(record!.attempts).toBe(0)
    expect(post).not.toHaveBeenCalled()
    expect(store.discardFailedMessage(local.id)).toBe(true)
    await vi.waitFor(async () => expect(await listScopedOutboxRecords(getActiveCacheScope())).toEqual([]))
  })

  it('persists partial uploads and replays after a lost message response without uploading again', async () => {
    let store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const first = pickedFile('a.txt')
    const second = pickedFile('b.txt')
    const upload = vi.spyOn(realApi, 'uploadConversationAttachment')
      .mockResolvedValueOnce(uploadedFile(first.name)).mockRejectedValueOnce(new Error('interrupted'))
      .mockResolvedValueOnce(uploadedFile(second.name))
    const post = receiveQueued(store).mockRejectedValueOnce(new Error('message offline'))
    const local = store.sendMessage('two files', { attachments: [first, second] })!
    await vi.waitFor(() => expect(store.failedActiveMessages[0]?.error).toBe('interrupted'))
    expect(post).not.toHaveBeenCalled()
    const [partial] = await listScopedOutboxRecords(getActiveCacheScope())
    expect(partial!.attachmentSources?.[0]).toBe('server_a.txt')
    expect(await (partial!.attachmentSources?.[1] as Blob).text()).toBe(second.name)
    expect(await store.retryFailedMessage(local.id)).toBe(false)
    expect(upload.mock.calls.map(([, p]) => p.fileName)).toEqual(['a.txt', 'b.txt', 'b.txt'])
    const [ready] = await listScopedOutboxRecords(getActiveCacheScope())
    expect(ready!.attachmentSources).toEqual(['server_a.txt', 'server_b.txt'])
    expect(JSON.stringify(ready!.payloadJson)).not.toMatch(/blob:|short-lived/)
    store.$dispose()
    setActivePinia(createPinia())
    store = useWorkspaceStore()
    hydrateTestFixtures(store)
    await refreshOutbox()
    expect(store.failedActiveMessages[0]?.messageId).toBe(local.id)
    expect((await replayScopedOutbox()).acked).toBe(1)
    expect(post).toHaveBeenCalledTimes(2)
    expect(post.mock.calls[1]![1]).toMatchObject({ client_msg_id: local.client_msg_id,
      payload_json: { attachments: [{ id: 'server_a.txt' }, { id: 'server_b.txt' }] } })
    expect(post.mock.calls[1]![1]).toEqual(post.mock.calls[0]![1])
    expect(upload).toHaveBeenCalledTimes(3)
    expect(store.failedActiveMessages).toEqual([])
    expect(await refreshOutbox()).toEqual([])
  })

  it('keeps one owner when automatic and manual retries race during an upload', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const pending = Promise.withResolvers<realApi.UploadedAttachmentDto>()
    const upload = vi.spyOn(realApi, 'uploadConversationAttachment').mockRejectedValueOnce(new Error('offline'))
      .mockReturnValueOnce(pending.promise)
    const post = receiveQueued(store)
    const file = pickedFile('race.txt')
    const local = store.sendMessage('', { attachments: [file] })!
    await vi.waitFor(() => expect(store.failedActiveMessages[0]?.messageId).toBe(local.id))
    const auto = replayScopedOutbox()
    await vi.waitFor(() => expect(upload).toHaveBeenCalledTimes(2))
    const manual = store.retryFailedMessage(local.id)
    pending.resolve(uploadedFile(file.name))
    await Promise.all([auto, manual])
    expect(upload).toHaveBeenCalledTimes(2)
    expect(post).toHaveBeenCalledTimes(1)
    expect(post.mock.calls[0]![1].client_msg_id).toBe(local.client_msg_id)
    expect(await refreshOutbox()).toEqual([])
  })

  it.each(['discard', 'deleted', 'archive', 'switch', 'replaced', 'wire'])('cannot send after %s races upload', async (action) => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const old = { ...store.activeConversation! }
    const pending = Promise.withResolvers<realApi.UploadedAttachmentDto>()
    const upload = vi.spyOn(realApi, 'uploadConversationAttachment').mockReturnValueOnce(pending.promise)
    const post = receiveQueued(store)
    const file = pickedFile('held.txt')
    const local = store.sendMessage('held', { attachments: [file] })!
    await vi.waitFor(() => expect(upload).toHaveBeenCalledTimes(1))
    const signal = upload.mock.calls[0]![2]?.signal
    store.activeConvId = ''
    if (action === 'deleted') wire('conversation.deleted', { channel_id: old.channel_id, conversation_id: old.id })
    if (action === 'archive') wire('conversation.updated', { conversation: { ...old, archived: true } })
    if (action === 'switch') store.$dispose()
    if (action === 'wire') wire('im.event', { message: { ...local, id: 'received', seq: 3 } })
    if (action === 'discard') expect(store.discardFailedMessage(local.id)).toBe(true)
    if (action === 'replaced') {
      await enqueueScopedOutboxMessage({ conversationId: old.id, clientMsgId: local.client_msg_id,
        localMessageId: 'new', body: 'new', previewText: 'new', payloadJson: {} })
    }
    expect(signal?.aborted).toBe(true)
    pending.resolve(uploadedFile(file.name))
    await pending.promise
    await vi.waitFor(async () => {
      const rows = await listScopedOutboxRecords(getActiveCacheScope())
      if (action === 'archive' || action === 'switch') {
        expect(rows).toMatchObject([{ status: 'pending', attempts: 0, body: 'held' }])
      } else if (action === 'replaced') expect(rows).toMatchObject([{ body: 'new', status: 'pending' }])
      else expect(rows).toEqual([])
    })
    expect(post).not.toHaveBeenCalled()
  })

  it.each(['att_looks_remote', '7f965140-95f9-469d-ae9c-b68df45c4fa0'])('stops an unrecoverable legacy attachment %s with working discard', async (id) => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const send = receiveQueued(store)
    const upload = vi.spyOn(realApi, 'uploadConversationAttachment')
    await enqueueScopedOutboxMessage({ conversationId: store.activeConvId, clientMsgId: 'legacy', localMessageId: 'local_legacy',
      body: 'old', previewText: 'old', payloadJson: { attachments: [{ id, name: 'old', url: 'blob:expired' }] } })
    expect((await replayScopedOutbox()).permanentFailed).toBe(1)
    expect(store.failedActiveMessages[0]?.error).toContain('重新选择')
    expect(await store.retryFailedMessage('local_legacy')).toBe(false)
    expect(send).not.toHaveBeenCalled()
    expect(upload).not.toHaveBeenCalled()
    expect(store.discardFailedMessage('local_legacy')).toBe(true)
    expect(await refreshOutbox()).toEqual([])
  })

  it.each([{ scope_id: 'other' }, { uploader_id: 'other' }, { channel_id: 'other' }, { size_bytes: 0 }, { id: '' }])(
    'does not post invalid upload proof %o', async (wrong) => {
      const store = useWorkspaceStore()
      hydrateTestFixtures(store)
      realtime.token = 'session'
      const file = pickedFile('proof.txt')
      vi.spyOn(realApi, 'uploadConversationAttachment').mockResolvedValue({ ...uploadedFile(file.name), ...wrong })
      const send = receiveQueued(store)
      const root = store.startNewTopic('proof', '', [], [file])!
      await vi.waitFor(() => expect(store.failedActiveMessages[0]?.messageId).toBe(root.id))
      expect(send).not.toHaveBeenCalled()
      const [record] = await listScopedOutboxRecords(getActiveCacheScope())
      expect(record?.status).toBe('permanent_failed')
      expect(record?.attachmentSources?.[0]).toBeInstanceOf(Blob)
    },
  )

  it('delivers the real attachment to the thread and main chat with distinct receipts', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    await store.openThread('msg_2')
    realtime.token = 'session'
    const file = pickedFile('topic.txt')
    const upload = vi.spyOn(realApi, 'uploadConversationAttachment').mockResolvedValue(uploadedFile(file.name))
    const post = receiveQueued(store)
    store.sendThreadReply('msg_2', '', { attachments: [file], alsoSendToMain: true })
    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(2))
    expect(upload).toHaveBeenCalledTimes(1)
    const payloads = post.mock.calls.map(([, payload]) => payload)
    expect(new Set(payloads.map((m) => m.thread_root_id))).toEqual(new Set([undefined, 'msg_2']))
    expect(payloads[0]!.client_msg_id).not.toBe(payloads[1]!.client_msg_id)
    for (const message of payloads) expect(message.payload_json?.attachments).toMatchObject([
      { id: 'server_topic.txt', name: 'topic.txt', url: '/api/v1/media/attachments/server_topic.txt' },
    ])
    await vi.waitFor(async () => expect(await refreshOutbox()).toEqual([]))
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
    await vi.waitFor(() => expect(store.activeTopicReplies.map((m) => m.id)).toEqual([older.id, peer.id, mine.id]))
    expect(store.thread?.replies.map((m) => m.id)).toEqual([older.id, peer.id, mine.id])
    expect(store.topicSummariesByMsgId.msg_2?.replyCount).toBe(3)
    expect(await refreshOutbox()).toEqual([])
  })

  it.each(['deleted', 'left'])('never restores an in-flight replay after the group was %s', async (reason) => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.activeConversation!
    store.activeConvId = store.conversations[1]!.id
    realtime.token = 'session'
    const posted = Promise.withResolvers<void>()
    const response = Promise.withResolvers<Awaited<ReturnType<typeof realApi.postConversationMessage>>>()
    vi.spyOn(realApi, 'postConversationMessage').mockImplementationOnce(() => {
      posted.resolve()
      return response.promise
    })
    await enqueueScopedOutboxMessage({
      conversationId: conv.id, clientMsgId: 'pending', localMessageId: 'local_pending',
      body: 'queued', previewText: 'queued', payloadJson: {},
    })
    const replay = replayScopedOutbox()
    await posted.promise
    if (reason === 'deleted') wire('conversation.deleted', { channel_id: conv.channel_id, conversation_id: conv.id })
    else {
      vi.spyOn(realApi, 'removeConversationMember').mockResolvedValueOnce({
        removed: true, conversation_id: conv.id, member_id: store.selfUserId, member_kind: 'user',
      })
      expect(await store.leaveConversation(conv.id)).toBe(true)
    }
    response.reject(new Error('offline'))
    expect((await replay).retried).toBe(0)
    expect(await refreshOutbox()).toEqual([])
    expect(store.conversations.some((c) => c.id === conv.id)).toBe(false)
  })

  it.each(['removed', 'snapshot', 'failed', 'rejoined', 'switched'])('owns a delayed leave receipt after %s', async (order) => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const group = { ...store.activeConversation!, visibility: 'private' as const }
    const id = group.id
    const key = store.conversationDraftKey(id)
    const topic = store.conversationDraftKey(id, 'root')
    const other = store.conversations[1]!
    const sibling = store.conversationDraftKey(other.id)
    store.activeConvId = ''
    saveChatDraft(key, 'before leaving')
    saveChatDraft(topic, 'reply')
    saveChatDraft(sibling, 'other')
    await enqueueScopedOutboxMessage({
      conversationId: id, clientMsgId: 'old', localMessageId: 'local_old',
      body: 'before', previewText: 'before', payloadJson: {},
    })
    const receipt = Promise.withResolvers<Awaited<ReturnType<typeof realApi.removeConversationMember>>>()
    vi.spyOn(realApi, 'removeConversationMember').mockReturnValueOnce(receipt.promise)
    const list = vi.spyOn(realApi, 'listConversations').mockResolvedValue({ items: [other] })
    const leave = store.leaveConversation(id)
    if (order === 'snapshot') wire('ctrl.hello_ok', {})
    else wire('conversation.membership_removed', { channel_id: group.channel_id, conversation_id: id, user_id: store.selfUserId })
    await vi.waitFor(() => expect(store.conversations.map((c) => c.id)).toEqual([other.id]))
    expect(loadChatDraft(key)).toBe('before leaving')
    expect((await refreshOutbox()).map((r) => r.body)).toEqual(['before'])
    if (order === 'rejoined' || order === 'switched') {
      if (order === 'switched') {
        store.resetWorkspace()
        hydrateTestFixtures(store)
      } else {
        list.mockResolvedValue({ items: [group, other] })
        await store.findAvailableConversation(id, new AbortController().signal)
      }
      saveChatDraft(key, 'new membership')
      await enqueueScopedOutboxMessage({
        conversationId: id, clientMsgId: 'new', localMessageId: 'local_new',
        body: 'new', previewText: 'new', payloadJson: {},
      })
    }
    receipt.resolve({ removed: true, conversation_id: id, member_kind: 'user',
      member_id: order === 'failed' ? 'different-user' : store.selfUserId })
    const confirmed = order === 'removed' || order === 'snapshot'
    expect(await leave).toBe(confirmed)
    expect(loadChatDraft(sibling)).toBe('other')
    if (confirmed) {
      expect(loadChatDraft(key)).toBe('')
      expect(loadChatDraft(topic)).toBe('')
      expect(await refreshOutbox()).toEqual([])
    } else if (order === 'failed') {
      expect(loadChatDraft(topic)).toBe('reply')
      expect((await refreshOutbox()).map((r) => r.body)).toEqual(['before'])
    } else {
      expect(store.conversations.some((c) => c.id === id)).toBe(true)
      expect(loadChatDraft(key)).toBe('new membership')
      expect((await refreshOutbox()).map((r) => r.body)).toContain('new')
    }
  })

  it('reconciles only confirmed offline deletions, including topic, queue, history and cursor-only groups', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    store.activeConvId = ''
    realtime.token = 'session'
    const scope = getActiveCacheScope()
    const history = { ...scope, conversationId: 'history' }
    const cursor = { ...scope, conversationId: 'cursor' }
    const foreign = { ...scope, userId: 'other', conversationId: 'history' }
    const message = { ...store.messages[0]!, conversation_id: 'history' }
    await putScopedMessages(history, [message])
    await putScopedMessages(foreign, [message])
    await putScopedSyncCursor(cursor, { lastReadSeq: 5 })
    await enqueueScopedOutboxMessage({ conversationId: 'queued', clientMsgId: 'cli', localMessageId: 'local_cli',
      body: 'pending', previewText: 'pending', payloadJson: {} })
    const key = store.conversationDraftKey('draft')
    const topic = store.conversationDraftKey('topic', 'root')
    const temporary = store.conversationDraftKey('removed')
    const visible = store.conversationDraftKey(store.conversations[0]!.id)
    const archived = store.conversationDraftKey('archived')
    const dm = store.conversationDraftKey('dmc_peer')
    for (const draft of [key, temporary, visible, archived, dm]) saveChatDraft(draft, 'keep')
    clearAllMemoryChatDrafts()
    saveChatDraft(topic, 'memory topic', null)
    const groups = [...store.conversations, { ...store.conversations[0]!, id: 'archived', archived: true }]
    vi.spyOn(realApi, 'listConversations').mockResolvedValue({ items: groups })
    const proof = vi.spyOn(realApi, 'confirmedConversationDeletions')
      .mockRejectedValueOnce(new realApi.ApiRequestError('legacy server', 404))
      .mockResolvedValueOnce(['topic', 'draft', 'history', 'cursor', 'queued'])
    wire('ctrl.hello_ok', {})
    await vi.waitFor(() => expect(proof).toHaveBeenCalledTimes(1))
    const [user, channel, ids] = proof.mock.calls[0]!
    expect([user, channel]).toEqual([scope.userId, scope.channelId])
    expect([...ids].sort()).toEqual(['cursor', 'draft', 'history', 'queued', 'removed', 'topic'])
    expect(loadChatDraft(key)).toBe('keep')
    expect(loadChatDraft(topic)).toBe('memory topic')
    expect((await refreshOutbox()).map((r) => r.body)).toEqual(['pending'])
    expect((await getScopedMessages(history)).map((r) => r.id)).toEqual([message.id])
    wire('ctrl.hello_ok', {})
    await vi.waitFor(() => expect(loadChatDraft(topic)).toBe(''))
    expect(loadChatDraft(key)).toBe('')
    expect(await getScopedMessages(history)).toEqual([])
    expect(await getScopedSyncCursor(cursor)).toBeNull()
    expect(await refreshOutbox()).toEqual([])
    expect((await getScopedMessages(foreign)).map((r) => r.id)).toEqual([message.id])
    for (const draft of [temporary, visible, archived, dm]) expect(loadChatDraft(draft)).toBe('keep')
  })

  it.each(['rejoined', 'switched', 'newer snapshot'])('ignores late deletion proof after %s', async (order) => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    store.activeConvId = ''
    realtime.token = 'session'
    const group = { ...store.conversations[0]! }
    const key = store.conversationDraftKey(group.id)
    saveChatDraft(key, 'before')
    const second = store.conversations[1]!
    const list = vi.spyOn(realApi, 'listConversations').mockResolvedValue({ items: [second] })
    const result = Promise.withResolvers<string[]>()
    const proof = vi.spyOn(realApi, 'confirmedConversationDeletions').mockReturnValueOnce(result.promise).mockResolvedValue([])
    wire('ctrl.hello_ok', {})
    await vi.waitFor(() => expect(proof).toHaveBeenCalledTimes(1))
    if (order === 'switched') {
      store.resetWorkspace()
    } else if (order === 'rejoined') {
      list.mockResolvedValue({ items: [group, second] })
      await store.findAvailableConversation(group.id, new AbortController().signal)
    } else {
      wire('ctrl.hello_ok', {})
      await vi.waitFor(() => expect(proof).toHaveBeenCalledTimes(2))
    }
    saveChatDraft(key, 'new draft')
    result.resolve([group.id])
    await result.promise
    await nextTick()
    expect(loadChatDraft(key)).toBe('new draft')
    if (order === 'rejoined') expect(store.conversations.some((c) => c.id === group.id)).toBe(true)
  })

  it('accepts only our matching hidden thread receipt without restoring its timeline', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const conv = { ...store.activeConversation! }
    const msg = { ...store.messages[0]!, id: 'receipt', thread_root_id: 'root',
      sender_kind: 'user' as const, sender_id: store.selfUserId, client_msg_id: 'hidden', seq: 3 }
    const key = store.conversationDraftKey(conv.id, 'root')
    store.activeConvId = ''
    saveChatDraft(key, 'unsent reply')
    await enqueueScopedOutboxMessage({
      conversationId: conv.id, clientMsgId: msg.client_msg_id, localMessageId: 'local_hidden',
      threadRootId: 'root', body: 'sent', previewText: 'sent', payloadJson: {},
    })
    wire('conversation.updated', { conversation: { ...conv, archived: true } })
    for (const wrong of [{ sender_id: 'peer' }, { sender_kind: 'agent' }, { channel_id: 'foreign' },
      { thread_root_id: 'elsewhere' }, { client_msg_id: 'other' }]) {
      wire('im.event', { message: { ...msg, ...wrong } })
    }
    expect((await refreshOutbox()).map((r) => r.local_id)).toEqual(['local_hidden'])
    wire('im.event', { message: msg })
    await vi.waitFor(async () => expect(await refreshOutbox()).toEqual([]))
    expect(store.conversations.some((c) => c.id === conv.id)).toBe(false)
    expect(store.messages.some((m) => m.conversation_id === conv.id)).toBe(false)
    expect(loadChatDraft(key)).toBe('unsent reply')
  })

  it('keeps our personal state through profile and member signals until our own read arrives', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const current = store.activeConversation!
    const mine = { pinned: true, muted: false, notification_pref: 'mentions' as const, read_seq: 2, mention_unread: 2 }
    Object.assign(current, mine, { last_seq: 6 })
    const event = { conversation_id: current.id, channel_id: current.channel_id }
    wire('conversation.updated', { ...current, title: 'Edited', pinned: false, muted: true,
      notification_pref: 'muted', read_seq: 6, mention_unread: 0, updated_at: current.updated_at + 1 })
    const detail = { ...current, ...mine, title: 'Edited', members: [] }
    vi.spyOn(realApi, 'getConversationDetail').mockResolvedValueOnce(detail)
    wire('conversation.members_changed', event)
    await vi.waitFor(() => expect(store.activeConversation?.members).toEqual([]))
    wire('im.read_ack', { ...event, user_id: store.selfUserId, channel_id: 'other', read_seq: 6 })
    wire('read_ack.sync', { ...event, user_id: 'other', last_read_seq: 6 })
    wire('read_ack.sync', { ...event, channel_id: 'other', last_read_seq: 6 })
    expect(store.activeConversation).toMatchObject({ ...mine, title: 'Edited' })
    expect((await getScopedConversations(getActiveCacheScope())).find((c) => c.id === current.id)).toMatchObject(mine)
    wire('read_ack.sync', { ...event, user_id: store.selfUserId, last_read_seq: 6 })
    expect(store.activeConversation).toMatchObject({ ...mine, read_seq: 6, mention_unread: 0 })
  })

  it('settles an original HTTP success during archive without a duplicate replay or a resurrected row', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const conv = { ...store.activeConversation! }
    const reply = Promise.withResolvers<Awaited<ReturnType<typeof realApi.postConversationMessage>>>()
    const post = vi.spyOn(realApi, 'postConversationMessage').mockReturnValueOnce(reply.promise)
    const local = store.sendMessage('archiving')!
    const replay = await replayScopedOutbox()
    expect(replay).toEqual({ acked: 0, retried: 0, permanentFailed: 0 })
    await vi.waitFor(() => expect(post).toHaveBeenCalledTimes(1))
    expect(await refreshOutbox()).toMatchObject([{ attempts: 0, status: 'sending' }])
    store.activeConvId = store.conversations[1]!.id
    wire('conversation.updated', { conversation: { ...conv, archived: true } })
    reply.resolve({ ...local, id: 'persisted', seq: 4, payload_json: {} })
    await vi.waitFor(async () => expect(await refreshOutbox()).toEqual([]))
    expect(store.messages.some((item) => item.conversation_id === conv.id)).toBe(false)
    vi.spyOn(realApi, 'listConversations').mockResolvedValueOnce({ items: [conv] })
    await store.findAvailableConversation(conv.id, new AbortController().signal)
    await replayScopedOutbox()
    expect(post).toHaveBeenCalledTimes(1)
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
        messageId: 'local_recovered', queueId: 'recovered', clientMsgId: recovered.client_msg_id,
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

  it('coalesces invites that arrive while an older disconnected list still shows the group locally', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    store.activeConvId = ''
    const group = { ...store.conversations[0]!, title: 'Rejoined' }
    const other = store.conversations[1]!
    const page = Promise.withResolvers<{ items: realApi.ConversationDetailDto[] }>()
    const list = vi.spyOn(realApi, 'listConversations').mockReturnValueOnce(page.promise).mockResolvedValue({ items: [group, other] })
    wire('ctrl.hello_ok', {})
    for (let i = 0; i < 3; i++) {
      wire('conversation.members_changed', { conversation_id: group.id, channel_id: group.channel_id })
    }
    page.resolve({ items: [other] })
    await vi.waitFor(() => expect(store.conversations.find((c) => c.id === group.id)?.title).toBe('Rejoined'))
    expect(list).toHaveBeenCalledTimes(2)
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

  it('creates a private group with humans, workers and Office companions in one request', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    vi.spyOn(realApi, 'listWorkerAgents').mockResolvedValueOnce({ items: [{
      id: 'agt_worker', channel_id: 'chn_test', owner_user_id: 'usr_test_self', worker_device_id: 'dev_worker',
      core_agent_slug: 'worker', handle: 'worker', display_name: 'Worker', avatar_pet_key: 'default', bio_card: {},
      default_reply_mode: 'mention_only', approval_target: 'owner', state: 'active', created_at: 1, updated_at: 1,
    }] })
    await store.refreshWorkerAgents()
    realtime.token = null
    const created: realApi.ConversationDetailDto = {
      ...store.conversations[0]!, id: 'cnv_private', visibility: 'private',
      members: [
        { member_kind: 'user', member_id: 'usr_test_self', display_name: 'You', role: 'owner' },
        { member_kind: 'user', member_id: 'usr_peer', display_name: 'Lin' },
        { member_kind: 'agent', member_id: 'agt_worker', display_name: 'Worker' },
        { member_kind: 'companion', member_id: 'cmp_coder', display_name: 'Office Coder' },
      ],
    }
    const post = vi.spyOn(realApi, 'createConversation').mockResolvedValueOnce(created)
    const add = vi.spyOn(realApi, 'addConversationMembers')
    await store.createRealConversation({
      title: created.title, kind: 'group', visibility: 'private', userIds: ['usr_peer'],
      agents: [{ kind: 'agent', id: 'agt_worker' }, { kind: 'companion', id: 'cmp_coder' }],
    })
    expect(post).toHaveBeenCalledWith(expect.objectContaining({
      visibility: 'private', member_user_ids: ['usr_peer'], member_refs: [{ kind: 'agent', id: 'agt_worker' }],
      companion_ids: ['cmp_coder'], companion_policy: 'allowlist', allowed_companion_ids: ['agt_worker', 'cmp_coder'],
    }))
    expect(add).not.toHaveBeenCalled()
    expect(store.activeConvId).toBe(created.id)
    expect(store.conversationMembersByConvId[created.id]).toEqual(created.members)
  })

  it('does not report success on a rejected, public or incomplete private creation', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const created = { ...store.conversations[0]!, id: 'cnv_incomplete' }
    const error = new realApi.ApiRequestError('not in channel', 403)
    vi.spyOn(realApi, 'createConversation')
      .mockRejectedValueOnce(error)
      .mockResolvedValueOnce({ ...created, members: [{ member_kind: 'user', member_id: 'usr_peer', display_name: 'Lin' }] })
      .mockResolvedValueOnce({ ...created, visibility: 'private', members: [{ member_kind: 'agent', member_id: 'usr_peer', display_name: 'Not Lin' }] })
    const create = () => store.createRealConversation({ title: 'Private', kind: 'group', visibility: 'private', userIds: ['usr_peer'] })
    await expect(create()).rejects.toBe(error)
    await expect(create()).rejects.toThrow()
    await expect(create()).rejects.toThrow()
    expect(store.activeConvId).toBe('cnv_group_1')
    expect(store.conversations.some((c) => c.id === created.id)).toBe(false)
    expect(store.conversationMembersByConvId[created.id]).toBeUndefined()
  })

  it('ignores old admissions even after returning to the same channel and never falls back into a new DM scope', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const created = { ...store.conversations[0]!, id: 'cnv_old' }
    const group = Promise.withResolvers<realApi.ConversationDetailDto>()
    const dm = Promise.withResolvers<realApi.ConversationDetailDto>()
    const batch = Promise.withResolvers<Awaited<ReturnType<typeof realApi.addConversationMembers>>>()
    vi.spyOn(realApi, 'createConversation').mockReturnValueOnce(group.promise).mockReturnValueOnce(dm.promise)
    vi.spyOn(realApi, 'addConversationMembers').mockReturnValueOnce(batch.promise)
    const fallback = vi.spyOn(realApi, 'createDirectDm')
    realtime.token = 'session'
    const pending = [
      store.createRealConversation({ title: 'Public', kind: 'group', visibility: 'members' }),
      store.openMemberDm('usr_new', 'New'),
      store.addMembersToConversation('cnv_group_1', ['usr_new'], []),
    ]
    store.resetWorkspace()
    hydrateTestFixtures(store)
    const aborted = pending.map((p) => expect(p).rejects.toMatchObject({ name: 'AbortError' }))
    group.resolve(created)
    dm.reject(new realApi.ApiRequestError('unsupported', 404))
    batch.resolve({ conversation_id: 'cnv_group_1', added: 1, members: [{ member_id: 'usr_new', display_name: 'New' }] })
    await Promise.all(aborted)
    expect(fallback).not.toHaveBeenCalled()
    expect(store.conversations.some((c) => c.id === created.id)).toBe(false)
    expect(store.conversationMembersByConvId.cnv_group_1).toBeUndefined()
    expect(store.activeConvId).toBe('cnv_group_1')
    expect(store.workspaceError).toBeNull()
  })

  function wire(op: string, data: unknown): void {
    for (const handler of realtime.events) handler({ type: 'channel.wire_event', payload: { op, data } })
  }

  it('serializes preference writes and rolls back to the last receipt, not the stale optimistic value', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.activeConversation!
    realtime.token = 'session'
    const ack = Promise.withResolvers<Awaited<ReturnType<typeof realApi.putConversationNotificationPref>>>()
    const put = vi.spyOn(realApi, 'putConversationNotificationPref').mockReturnValueOnce(ack.promise)
      .mockResolvedValueOnce({ conversation_id: 'wrong', preference: 'muted', muted: true })
    const pending = store.setConversationNotificationPref(conv.id, 'mentions')
    const latest = store.setConversationNotificationPref(conv.id, 'muted')
    expect(put).toHaveBeenCalledTimes(1)
    expect(conv.muted).toBe(true)
    wire('conversation.updated', { conversation: { ...conv, title: 'New name', updated_at: conv.updated_at + 1, pinned: true, read_seq: 90 } })
    const cached = await getScopedConversations(getActiveCacheScope())
    expect(cached.find((c) => c.id === conv.id)).toMatchObject({ title: 'New name', muted: false, pinned: false, read_seq: 2 })
    ack.resolve({ conversation_id: conv.id, preference: 'mentions', muted: false })
    expect(await pending).toBe(true)
    expect(await latest).toBe(false)
    expect(put).toHaveBeenLastCalledWith(conv.id, 'muted')
    expect(store.activeConversation).toMatchObject({ title: 'New name', muted: false, notification_pref: 'mentions' })
  })

  it('uses only our channel and account for preference sync, even during a failed local write', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.activeConversation!
    const event = { channel_id: conv.channel_id, conversation_id: conv.id, user_id: store.selfUserId }
    realtime.token = 'session'
    const pin = Promise.withResolvers<Awaited<ReturnType<typeof realApi.putConversationPinned>>>()
    vi.spyOn(realApi, 'putConversationPinned').mockReturnValueOnce(pin.promise)
    const pending = store.togglePinConversation(conv.id)
    wire('conversation.preference', { ...event, pinned: true })
    wire('conversation.preference', { ...event, pinned: false, channel_id: 'elsewhere' })
    wire('conversation.preference', { ...event, pinned: false, user_id: 'other' })
    pin.reject(new Error('offline'))
    expect(await pending).toBe(false)
    expect(conv.pinned).toBe(true)
    conv.mention_unread = 2
    wire('conversation.preference', { ...event, preference: 'muted' })
    expect(conv).toMatchObject({ notification_pref: 'muted', muted: true, mention_unread: 0 })
    const old = Promise.withResolvers<Awaited<ReturnType<typeof realApi.putConversationPinned>>>()
    vi.mocked(realApi.putConversationPinned).mockReturnValueOnce(old.promise)
    const write = store.togglePinConversation(conv.id)
    store.resetWorkspace()
    hydrateTestFixtures(store)
    old.reject(new Error('old response'))
    expect(await write).toBe(false)
    expect(store.activeConversation?.pinned).toBe(false)
  })

  it('cannot resurrect a dissolved conversation with delayed lists, search jumps, messages or creation receipts', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = { ...store.activeConversation! }
    const peer = store.messages[0]!
    const other = store.conversations[1]!
    const key = store.conversationDraftKey(conv.id)
    const topicKey = store.conversationDraftKey(conv.id, peer.id)
    const otherKey = store.conversationDraftKey(other.id)
    saveChatDraft(key, 'group')
    saveChatDraft(topicKey, 'reply')
    saveChatDraft(otherKey, 'untouched')
    store.activeConvId = other.id
    realtime.token = 'session'
    const leave = vi.spyOn(realApi, 'removeConversationMember')
    const listing = Promise.withResolvers<{ items: realApi.ConversationDetailDto[] }>()
    vi.spyOn(realApi, 'listConversations').mockReturnValueOnce(listing.promise)
    const lookup = store.findAvailableConversation(conv.id, new AbortController().signal)
    const page = Promise.withResolvers<realApi.ConversationMessagesPageDto>()
    vi.spyOn(realApi, 'listConversationMessages').mockReturnValueOnce(page.promise)
    const messages = store.loadMessagesForConversation(conv.id)
    const created = Promise.withResolvers<realApi.ConversationDetailDto>()
    vi.spyOn(realApi, 'createConversation').mockReturnValueOnce(created.promise)
    const create = store.createRealConversation({ title: conv.title, kind: 'group', visibility: conv.visibility })
    const event = { channel_id: conv.channel_id, conversation_id: conv.id }
    wire('conversation.deleted', { ...event, channel_id: 'other' })
    expect(loadChatDraft(key)).toBe('group')
    wire('conversation.deleted', event)
    wire('conversation.created', { conversation: conv })
    wire('im.event', { message: peer })
    page.resolve({ items: [peer] })
    listing.resolve({ items: [conv, other] })
    created.resolve(conv)
    await expect(create).rejects.toThrow()
    await Promise.all([messages, lookup])
    expect(await store.jumpToMessageWithAroundSeq(conv.id, peer.id)).toEqual({ state: 'cancelled' })
    expect(store.activeConvId).toBe(other.id)
    expect(store.conversations.map((c) => c.id)).toEqual([other.id])
    expect(store.messages.some((m) => m.conversation_id === conv.id)).toBe(false)
    expect(leave).not.toHaveBeenCalled()
    expect(loadChatDraft(key)).toBe('')
    expect(loadChatDraft(topicKey)).toBe('')
    expect(loadChatDraft(otherKey)).toBe('untouched')
  })

  it('keeps unsent drafts on archive, rejects stale leave receipts and restores a verified rejoin', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = { ...store.activeConversation!, visibility: 'private' as const }
    const key = store.conversationDraftKey(conv.id)
    store.activeConvId = store.conversations[1]!.id
    saveChatDraft(key, 'keep me')
    realtime.token = 'session'
    vi.spyOn(realApi, 'patchConversation').mockRejectedValueOnce(new Error('forbidden'))
    expect(await store.renameConversation(conv.id, 'Not saved')).toBe(false)
    expect(store.conversations[0]!.title).toBe(conv.title)
    const remove = vi.spyOn(realApi, 'removeConversationMember')
      .mockResolvedValueOnce({ removed: true, member_kind: 'user', conversation_id: conv.id, member_id: 'someone-else' })
      .mockResolvedValueOnce({ removed: true, member_kind: 'user', conversation_id: conv.id, member_id: store.selfUserId })
    expect(await store.leaveConversation(conv.id)).toBe(false)
    expect(store.conversations[0]!.id).toBe(conv.id)
    wire('conversation.updated', { conversation: { ...conv, archived: true } })
    expect(loadChatDraft(key)).toBe('keep me')
    vi.spyOn(realApi, 'listConversations').mockResolvedValue({ items: [conv] })
    const lookup = () => store.findAvailableConversation(conv.id, new AbortController().signal)
    await lookup()
    const delayed = Promise.withResolvers<{ items: realApi.ConversationDetailDto[] }>()
    vi.mocked(realApi.listConversations).mockReturnValueOnce(delayed.promise)
    const stale = lookup()
    expect(await store.leaveConversation(conv.id)).toBe(true)
    delayed.resolve({ items: [conv] })
    await stale
    expect(store.conversations.some((c) => c.id === conv.id)).toBe(false)
    expect(loadChatDraft(key)).toBe('')
    await lookup()
    expect(store.conversations.find((c) => c.id === conv.id)?.title).toBe(conv.title)
    expect(remove).toHaveBeenCalledTimes(2)
  })

  it('resolves the exact DM recipient rather than treating a shared policy ID as a member', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const worker = { member_id: 'both', member_kind: 'agent' as const, display_name: 'Worker' }
    const office = { ...worker, member_kind: 'companion' as const, display_name: 'Office' }
    const base = { ...store.conversations[1]!, kind: 'agent_dm' as const, allowed_companion_ids: ['both'] }
    const a = { ...base, id: 'cnv_worker', members: [worker] }
    const b = { ...base, id: 'cnv_office' }
    store.conversations.push(a, b)
    store.conversationMembersByConvId[store.activeConvId] = [worker, office]
    expect(store.agentSenderKind('both')).toBeUndefined()
    realtime.token = 'session'
    const create = vi.spyOn(realApi, 'createConversation')
    const detail = vi.spyOn(realApi, 'getConversationDetail').mockImplementation(async (id) =>
      id === b.id ? { ...b, members: [office] } : a)
    vi.spyOn(realApi, 'listConversationMessages').mockResolvedValue({ items: [] })
    await expect(store.openAgentDm({ id: 'both', kind: 'companion' })).resolves.toMatchObject({ id: b.id })
    expect(detail).toHaveBeenCalledWith(b.id)
    expect(store.activeConvId).toBe(b.id)
    expect(store.agentSenderKind('both')).toBe('companion')
    await expect(store.openAgentDm({ id: 'both', kind: 'agent' })).resolves.toMatchObject({ id: a.id })
    expect(store.activeConvId).toBe(a.id)
    expect(create).not.toHaveBeenCalled()
  })

  it('invites only missing identities once, removes only the confirmed kind and ignores a stale roster', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.activeConversation!
    const worker = { member_id: 'both', member_kind: 'agent' as const, display_name: 'Worker' }
    const office = { ...worker, member_kind: 'companion' as const, display_name: 'Office' }
    const person = { ...worker, member_kind: 'user' as const, display_name: 'Member' }
    store.conversationMembersByConvId[conv.id] = [person, worker]
    const add = vi.spyOn(realApi, 'addConversationMembers').mockResolvedValue({
      conversation_id: conv.id, added: 1, members: [person, worker, office],
    })
    const invite = () => store.addMembersToConversation(conv.id, ['both'], [
      { id: 'both', kind: 'agent' }, { id: 'both', kind: 'companion' }, { id: 'both', kind: 'companion' },
    ])
    await invite()
    await invite()
    expect(add).toHaveBeenCalledTimes(1)
    expect(add).toHaveBeenCalledWith(conv.id, { user_ids: undefined, members: [{ id: 'both', kind: 'companion' }], emit_notice: true })
    const ack = { removed: true as const, conversation_id: conv.id, member_id: 'both', member_kind: 'agent' as const }
    const remove = vi.spyOn(realApi, 'removeConversationMember')
      .mockResolvedValueOnce({ ...ack, member_kind: 'companion' }).mockResolvedValueOnce(ack)
    await expect(store.removeMemberFromConversation(conv.id, 'both', 'agent')).rejects.toThrow(/receipt/)
    expect(store.activeConversationMembers).toEqual([person, worker, office])
    await store.removeMemberFromConversation(conv.id, 'both', 'agent')
    expect(remove).toHaveBeenCalledWith(conv.id, 'both', { kind: 'agent' })
    wire('conversation.updated', { ...conv, title: 'New title', members: [person, worker, office] })
    expect(store.activeConversationMembers).toEqual([person, office])
    expect(store.activeConversation?.members).toEqual([person, office])
    const pending = Promise.withResolvers<Awaited<ReturnType<typeof realApi.removeConversationMember>>>()
    remove.mockReturnValueOnce(pending.promise)
    const removing = store.removeMemberFromConversation(conv.id, 'both', 'companion')
    realtime.token = 'session'
    const current = [{ ...office, display_name: 'Returned' }, person]
    vi.spyOn(realApi, 'getConversationDetail').mockResolvedValueOnce({ ...conv, members: current })
    wire('conversation.members_changed', { channel_id: conv.channel_id, conversation_id: conv.id })
    await vi.waitFor(() => expect(store.activeConversationMembers).toEqual(current))
    pending.resolve({ ...ack, member_kind: 'companion' })
    await removing
    expect(store.activeConversationMembers).toEqual(current)
  })

  it('keeps the avatar on a partial event, clears an omitted full avatar and rejects old or foreign uploads', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.activeConversation!
    conv.avatar_url = 'old'
    wire('conversation.updated', { id: conv.id, topic: 'partial' })
    expect(store.activeConversation?.avatar_url).toBe('old')
    const full = { ...conv, topic: 'new', description: '', updated_at: conv.updated_at + 2 }
    delete full.avatar_url
    wire('conversation.updated', full)
    expect(store.activeConversation?.avatar_url).toBe('')
    const file = new Blob(['test'])
    const upload = vi.spyOn(realApi, 'uploadConversationAvatar')
    for (const wrong of [{ ...conv, avatar_url: 'new' }, { ...full, channel_id: 'other', avatar_url: 'new' }]) {
      upload.mockResolvedValueOnce({
        avatar_id: 'avatar', avatar_url: 'new', content_type: 'image/png', size_bytes: 4, width: 1, height: 1, conversation: wrong,
      })
      await expect(store.uploadGroupAvatar(conv.id, file)).rejects.toThrow(/receipt/)
    }
    expect(store.activeConversation?.avatar_url).toBe('')
    realtime.token = 'session'
    store.activeConversation!.avatar_url = 'temporary'
    vi.spyOn(realApi, 'getConversationDetail').mockResolvedValueOnce(full)
    await store.loadConversationDetails(conv.id)
    expect(store.activeConversation?.avatar_url).toBe('')
  })

  it('does not accept a same-ID agent instead of a user or write channel preferences to global DMs', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const conv = store.activeConversation!
    const post = vi.spyOn(realApi, 'addConversationMembers').mockResolvedValueOnce({
      conversation_id: conv.id, added: 1, members: [{ member_kind: 'agent', member_id: 'usr_peer', display_name: 'Other' }],
    })
    await expect(store.addMembersToConversation(conv.id, ['usr_peer', 'usr_peer'], [])).rejects.toThrow(/confirm/)
    expect(post).toHaveBeenCalledWith(conv.id, expect.objectContaining({ user_ids: ['usr_peer'] }))
    expect(store.conversationMembersByConvId[conv.id]).toBeUndefined()
    const pin = vi.spyOn(realApi, 'putConversationPinned')
    const pref = vi.spyOn(realApi, 'putConversationNotificationPref')
    for (const id of ['dm_legacy', 'dmc_global']) {
      store.conversations.push({ ...store.conversations[1]!, id })
      expect(await store.togglePinConversation(id)).toBe(false)
      expect(await store.toggleMuteConversation(id)).toBe(false)
    }
    expect(pin).not.toHaveBeenCalled()
    expect(pref).not.toHaveBeenCalled()
  })

  it('opens a channel member DM without a second membership write', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    realtime.token = 'session'
    const created: realApi.ConversationDetailDto = {
      ...store.conversations[1]!, id: 'cnv_new_dm', members: [{ member_kind: 'user', member_id: 'usr_new', display_name: 'New' }],
    }
    vi.spyOn(realApi, 'createConversation').mockResolvedValueOnce(created)
    vi.spyOn(realApi, 'getConversationDetail').mockResolvedValueOnce(created)
    vi.spyOn(realApi, 'listConversationMessages').mockResolvedValueOnce({ items: [] })
    const add = vi.spyOn(realApi, 'addConversationMembers')
    await expect(store.openMemberDm('usr_new', 'New')).resolves.toMatchObject({ id: created.id })
    expect(add).not.toHaveBeenCalled()
    expect(store.activeConvId).toBe(created.id)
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

  it('supports ConvList actions: pin, mute, mark read, rename, openAgentDm, and leave', async () => {
    const store = useWorkspaceStore()
    hydrateTestFixtures(store)
    const conv = store.conversations.find((c) => c.id === 'cnv_group_1')!
    conv.last_seq = 10
    conv.read_seq = 4
    conv.mention_unread = 2

    expect(await store.togglePinConversation('cnv_group_1')).toBe(true)
    expect(conv.pinned).toBe(true)
    expect(await store.toggleMuteConversation('cnv_group_1')).toBe(true)
    expect(conv.muted).toBe(true)

    store.markConversationRead('cnv_group_1')
    expect(conv.read_seq).toBe(10)
    expect(conv.mention_unread).toBe(0)

    expect(await store.renameConversation('cnv_group_1', '产品核心群')).toBe(true)
    expect(conv.title).toBe('产品核心群')
    expect(await store.renameConversation('cnv_group_1', '   ')).toBe(false)

    const dm = await store.openAgentDm({ id: 'cmp_coder', kind: 'companion' })
    expect(dm).not.toBeNull()
    expect(dm!.kind).toBe('agent_dm')
    expect(store.activeConvId).toBe(dm!.id)

    expect(await store.leaveConversation(dm!.id)).toBe(true)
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
