/// <reference lib="es2024.promise" />
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import { dispatchShellShortcut } from '../composables/useShortcuts'
import { session } from './client'
import {
  clearAllLocalCacheForTest,
  getScopedConversations,
  listScopedOutboxRecords,
  getScopedMessages,
  mergeScopedMessages,
  putScopedConversations,
  putScopedMessages,
  type CacheScope,
} from './localCacheDb'
import {
  classifyJumpResult,
  configureOutboxCallbacks,
  enqueueScopedOutboxMessage,
  outboxPending,
  refreshOutbox,
  replayScopedOutbox,
  stopOutboxAndPurgeScope,
  markOutboxAcked,
  stopOutboxReplay,
  type OutboxSendExecutor,
} from './outbox'
import {
  cancelCompanionDispatch,
  clearOfficeBridgeState,
  decideDiffApproval,
  diffApprovalCards,
  handleBridgeSseEvent,
  activeCompanionStreams,
} from './officeBridge'
import { shouldRegisterServiceWorker } from './pwa'
import { listAuthSessions, revokeAuthSession, revokeOtherAuthSessions } from './realApi'
import { applyDesktopUpdaterStatus, desktopUpdaterState, resetUpdateReminders } from './updateReminder'
import { useWorkspaceStore } from '../stores/workspace'

import indexHtmlSrc from '../../index.html?raw'
import swJsSrc from '../../public/sw.js?raw'
const __dir = path.dirname(fileURLToPath(import.meta.url))
const shellCssSrc = readFileSync(path.resolve(__dir, '../styles/shell.css'), 'utf8')
import actionInboxSrc from '../components/ActionInboxView.vue?raw'
import companionBannerSrc from '../components/CompanionStreamBanner.vue?raw'
import profileSectionSrc from '../components/settings/ProfileAccountSection.vue?raw'
import updateIslandSrc from '../components/UpdateReminderIsland.vue?raw'
import outboxSrc from './outbox.ts?raw'

function makeMsg(overrides: Partial<MessageDto> & { id: string; seq: number }): MessageDto {
  return {
    channel_id: 'chn_1',
    conversation_id: 'cnv_1',
    sender_kind: 'user',
    sender_id: 'usr_a',
    client_msg_id: `cli_${overrides.id}`,
    kind: 'text',
    body_text: `msg ${overrides.seq}`,
    payload_json: {},
    created_at: overrides.seq * 1000,
    ...overrides,
  }
}

describe('Phase 2 v2 Elevation — Positive & Negative Security/Isolation Suite (client-web)', () => {
  const originalFetch = globalThis.fetch

  beforeEach(async () => {
    setActivePinia(createPinia())
    await clearAllLocalCacheForTest()
    resetUpdateReminders()
    activeCompanionStreams.value = {}
    diffApprovalCards.value = []
    session.saveAuth('tok_phase2', 'ref_phase2', 'usr_a')
  })

  afterEach(async () => {
    stopOutboxReplay()
    configureOutboxCallbacks({})
    vi.useRealTimers()
    globalThis.fetch = originalFetch
    await clearAllLocalCacheForTest()
    resetUpdateReminders()
    session.clear()
    vi.restoreAllMocks()
  })

  it('Pillar 1.2 (Negative): enforces strict composite (serverOrigin, userId, channelId, conversationId) IDB isolation and atomic logout purge', async () => {
    // Outbox must NEVER use empty channel_id global listing
    expect(outboxSrc).not.toContain("channel_id: ''")

    const scopeA: CacheScope = { serverOrigin: 'https://server-a.example', userId: 'usr_a', channelId: 'chn_1' }
    const scopeB: CacheScope = { serverOrigin: 'https://server-b.example', userId: 'usr_b', channelId: 'chn_1' }

    await putScopedConversations(scopeA, [{ id: 'cnv_1', channel_id: 'chn_1', title: 'Secret A' } as never])
    await putScopedConversations(scopeB, [{ id: 'cnv_1', channel_id: 'chn_1', title: 'Secret B' } as never])
    await putScopedMessages({ ...scopeA, conversationId: 'cnv_1' }, [makeMsg({ id: 'msg_a1', seq: 1, body_text: 'Alpha' })])
    await putScopedMessages({ ...scopeB, conversationId: 'cnv_1' }, [makeMsg({ id: 'msg_b1', seq: 1, body_text: 'Beta' })])

    await enqueueScopedOutboxMessage({
      scope: scopeA,
      conversationId: 'cnv_1',
      clientMsgId: 'cli_a_out',
      localMessageId: 'local_cli_a_out',
      body: 'Queued for A',
      previewText: 'Queued for A',
      payloadJson: {},
    })
    await enqueueScopedOutboxMessage({
      scope: scopeB,
      conversationId: 'cnv_1',
      clientMsgId: 'cli_b_out',
      localMessageId: 'local_cli_b_out',
      body: 'Queued for B',
      previewText: 'Queued for B',
      payloadJson: {},
    })

    // Cross-server / cross-account isolation: zero leakage between Scope A and Scope B
    const convsA = await getScopedConversations(scopeA)
    const msgsA = await getScopedMessages({ ...scopeA, conversationId: 'cnv_1' })
    const outboxA = await refreshOutbox(scopeA)
    expect(convsA.map((c) => c.title)).toEqual(['Secret A'])
    expect(msgsA.map((m) => m.body_text)).toEqual(['Alpha'])
    expect(outboxA.map((e) => e.client_msg_id)).toEqual(['cli_a_out'])

    // Atomic logout purge of Scope A clears ONLY Scope A and preserves Scope B cleanly
    await stopOutboxAndPurgeScope(scopeA)
    expect(await getScopedConversations(scopeA)).toHaveLength(0)
    expect(await getScopedMessages({ ...scopeA, conversationId: 'cnv_1' })).toHaveLength(0)
    expect(await refreshOutbox(scopeA)).toHaveLength(0)

    expect((await getScopedMessages({ ...scopeB, conversationId: 'cnv_1' }))[0]?.body_text).toBe('Beta')
    expect((await refreshOutbox(scopeB)).map((e) => e.client_msg_id)).toEqual(['cli_b_out'])
  })

  it('never reactivates the prior view when enqueue or ACK storage finishes across account changes', async () => {
    const peer = { ...queueScope, userId: 'usr_b' }
    const old = enqueue('late')
    stopOutboxReplay()
    await enqueue('peer', 'cnv_1', peer)
    const row = await old
    expect(outboxPending.value.map((item) => item.body)).toEqual(['peer'])
    await refreshOutbox(queueScope)
    const ack = markOutboxAcked('same', 'cnv_1', queueScope, row!.queueId)
    stopOutboxReplay()
    await refreshOutbox(peer)
    expect(await ack).toBe(true)
    expect(outboxPending.value.map((item) => item.user_id)).toEqual(['usr_b'])
    expect(await listScopedOutboxRecords(queueScope)).toEqual([])
  })

  it('rejects foreign-channel ACKs and cancels the retry timer when switching accounts', async () => {
    vi.useFakeTimers()
    const run = pauseSend()
    await enqueue('original')
    run.response.resolve(success('cnv_1', 'other'))
    expect((await replayScopedOutbox(queueScope)).retried).toBe(1)
    expect(run.onAcked).not.toHaveBeenCalled()
    expect(await listScopedOutboxRecords(queueScope)).toMatchObject([{ status: 'retry_wait', attempts: 1 }])
    await refreshOutbox({ ...queueScope, userId: 'usr_b' })
    await vi.advanceTimersByTimeAsync(5000)
    expect(run.executor).toHaveBeenCalledTimes(1)
    expect(outboxPending.value).toEqual([])
  })

  it('accepts a channel-less global DM, but not an agent echo with the same sender ID', async () => {
    const run = pauseSend()
    await enqueue('global', 'dmc_global')
    await enqueue('user message')
    run.executor.mockResolvedValueOnce(success('dmc_global', ''))
    run.response.resolve({ ok: true, message: { ...success().message, sender_kind: 'agent' } })
    expect(await replayScopedOutbox(queueScope)).toEqual({ acked: 1, retried: 1, permanentFailed: 0 })
    expect(outboxPending.value.map((item) => item.body)).toEqual(['user message'])
  })

  it('Pillar 1.2: provable merge deduplicates id & client_msg_id, atomically replaces pending, orders out-of-order seq, and runs Outbox state machine', async () => {
    const localPending = makeMsg({ id: 'local_cli_99', client_msg_id: 'cli_99', seq: 5, body_text: 'Hello' })
    const serverAck = makeMsg({ id: 'msg_99', client_msg_id: 'cli_99', seq: 4, body_text: 'Hello' })
    const olderMsg = makeMsg({ id: 'msg_2', client_msg_id: 'cli_2', seq: 2, body_text: 'Earlier' })

    // Duplicate ACK + out-of-order seq + pending replacement -> strictly 2 sorted messages, zero duplicates
    const merged = mergeScopedMessages([localPending], [serverAck, serverAck, olderMsg, localPending])
    expect(merged.map((m) => `${m.id}:${m.seq}`)).toEqual(['msg_2:2', 'msg_99:4'])

    // Outbox state machine: 409 Conflict -> permanent_failed immediately; 503 -> retry_wait; 200 -> acked
    const scope: CacheScope = { serverOrigin: 'https://srv.example', userId: 'usr_a', channelId: 'chn_1' }
    await enqueueScopedOutboxMessage({
      scope,
      conversationId: 'cnv_1',
      clientMsgId: 'cli_conflict',
      localMessageId: 'local_cli_conflict',
      body: 'Bad idempotency',
      previewText: 'Bad idempotency',
      payloadJson: {},
    })
    await enqueueScopedOutboxMessage({
      scope,
      conversationId: 'cnv_1',
      clientMsgId: 'cli_transient',
      localMessageId: 'local_cli_transient',
      body: 'Transient',
      previewText: 'Transient',
      payloadJson: {},
    })

    const res = await replayScopedOutbox(scope, async (rec) => {
      if (rec.clientMsgId === 'cli_conflict') {
        return { ok: false, status: 409, message: 'client_msg_id_conflict' }
      }
      return { ok: false, status: 503, message: 'temporarily unavailable' }
    })
    expect(res.permanentFailed).toBe(1)
    expect(res.retried).toBe(1)
    expect(outboxPending.value.find((e) => e.client_msg_id === 'cli_conflict')?.status).toBe('permanent_failed')
    expect(outboxPending.value.find((e) => e.client_msg_id === 'cli_transient')?.status).toBe('retry_wait')
  })

  const queueScope: CacheScope = { serverOrigin: 'https://srv.example', userId: 'usr_a', channelId: 'chn_1' }
  const enqueue = (body: string, conversationId = 'cnv_1', scope = queueScope) => enqueueScopedOutboxMessage({
    scope, conversationId, clientMsgId: 'same', localMessageId: 'local_same', body, previewText: body, payloadJson: {},
  })
  const success = (conversation_id = 'cnv_1', channel_id = 'chn_1') => ({
    ok: true as const, message: makeMsg({ id: 'accepted', seq: 8, client_msg_id: 'same', conversation_id, channel_id }),
  })
  function pauseSend() {
    const sent = Promise.withResolvers<void>()
    const response = Promise.withResolvers<Awaited<ReturnType<OutboxSendExecutor>>>()
    const onAcked = vi.fn()
    const onFailed = vi.fn()
    const hidden = new Set<string>()
    const executor = vi.fn<OutboxSendExecutor>(async (rec) => {
      if (rec.conversationId !== 'cnv_1') return success(rec.conversationId)
      sent.resolve()
      return response.promise
    })
    configureOutboxCallbacks({ executor, onAcked, onFailed, canReplay: (r) => !hidden.has(r.conversationId) })
    return { sent: sent.promise, response, onAcked, onFailed, hidden, executor }
  }

  it('pauses an archived send without spending a retry and keeps sibling delivery active', async () => {
    const run = pauseSend()
    await enqueue('archived')
    await enqueue('sibling', 'cnv_2')
    const replay = replayScopedOutbox(queueScope)
    await run.sent
    run.hidden.add('cnv_1')
    run.response.resolve({ ok: false, status: 403, message: 'archived' })
    expect(await replay).toEqual({ acked: 1, retried: 0, permanentFailed: 0 })
    expect(run.onFailed).not.toHaveBeenCalled()
    expect(outboxPending.value).toMatchObject([{ body: 'archived', attempts: 0, status: 'pending' }])
    await replayScopedOutbox(queueScope)
    expect(run.executor).toHaveBeenCalledTimes(2)
    run.hidden.clear()
    run.executor.mockResolvedValueOnce(success())
    expect((await replayScopedOutbox(queueScope)).acked).toBe(1)
    expect(await listScopedOutboxRecords(queueScope)).toEqual([])
  })

  it.each(['archive', 'switch'])('persists a successful ACK after %s without delivering to a hidden UI', async (reason) => {
    const run = pauseSend()
    await enqueue('original')
    const replay = replayScopedOutbox(queueScope)
    await run.sent
    if (reason === 'archive') run.hidden.add('cnv_1')
    else {
      stopOutboxReplay()
      await enqueue('other account', 'cnv_1', { ...queueScope, userId: 'usr_b' })
    }
    run.response.resolve(success())
    await replay
    expect(run.onAcked).not.toHaveBeenCalled()
    expect(await listScopedOutboxRecords(queueScope)).toEqual([])
    if (reason === 'switch') expect(outboxPending.value.map((e) => e.body)).toEqual(['other account'])
    run.hidden.clear()
    await refreshOutbox(queueScope)
    await replayScopedOutbox(queueScope)
    expect(run.executor).toHaveBeenCalledTimes(1)
  })

  it.each(['success', 'failure'])('does not let a late %s settle a same-key replacement, even in the same millisecond', async (outcome) => {
    vi.useFakeTimers()
    const run = pauseSend()
    const original = await enqueue('original')
    const replay = replayScopedOutbox(queueScope)
    await run.sent
    await markOutboxAcked('same', 'cnv_1', queueScope, original!.queueId)
    await enqueue('new')
    run.response.resolve(outcome === 'success' ? success() : { ok: false, status: 409, message: 'late' })
    expect(await replay).toEqual({ acked: 0, permanentFailed: 0, retried: 0 })
    expect(await markOutboxAcked('same', 'cnv_1', queueScope, original!.queueId)).toBe(false)
    expect(await listScopedOutboxRecords(queueScope)).toMatchObject([{ body: 'new', status: 'pending', attempts: 0 }])
    expect(run.onAcked).not.toHaveBeenCalled()
    expect(run.onFailed).not.toHaveBeenCalled()
  })

  it('Pillar 1.1: around_seq jump classifies all 4 states (loaded, out_of_window_loaded, recalled_or_deleted, server_gap)', () => {
    const msgs = [
      makeMsg({ id: 'msg_10', seq: 10, body_text: 'Active' }),
      makeMsg({ id: 'msg_11', seq: 11, body_text: '', recalled_at: 1500 }),
    ]
    expect(classifyJumpResult(msgs, 'msg_10', 10, false).state).toBe('loaded')
    expect(classifyJumpResult(msgs, 'msg_10', 10, true).state).toBe('out_of_window_loaded')
    expect(classifyJumpResult(msgs, 'msg_11', 11, false).state).toBe('recalled_or_deleted')
    expect(classifyJumpResult(msgs, 'other', 11, true)).toMatchObject({ state: 'server_gap', messageId: 'other' })
    expect(classifyJumpResult([makeMsg({ id: 'recall', seq: 12, payload_json: { recalled: true } })], 'recall').state)
      .toBe('recalled_or_deleted')
    expect(classifyJumpResult(msgs, 'msg_999', 999, true).state).toBe('server_gap')
  })

  it('Pillar 4 (Negative): forbids Service Worker registration in native desktop host mode and ensures sw.js never caches Authorization or /api/*', () => {
    expect(shouldRegisterServiceWorker('desktop_wasm', 'http:', '127.0.0.1')).toBe(false)
    expect(shouldRegisterServiceWorker('desktop_daemon', 'http:', '127.0.0.1')).toBe(false)
    expect(shouldRegisterServiceWorker('web_hosted', 'https:', 'chat.tinadec.dev')).toBe(true)
    expect(shouldRegisterServiceWorker('web_hosted', 'http:', 'localhost')).toBe(true)
    expect(shouldRegisterServiceWorker('web_hosted', 'http:', 'insecure.example.com')).toBe(false)

    // Verify sw.js security invariants
    expect(swJsSrc).toContain("request.headers.has('authorization')")
    expect(swJsSrc).toContain("p.startsWith('/api/')")
    expect(swJsSrc).toContain("response.type !== 'basic'")
    expect(swJsSrc).toContain("request.mode === 'navigate'")

    // Verify mobile viewport-fit=cover & safe-area-inset + 100dvh
    expect(indexHtmlSrc).toContain('viewport-fit=cover')
    expect(shellCssSrc).toContain('100dvh')
    expect(shellCssSrc).toContain('env(safe-area-inset-bottom)')
    expect(shellCssSrc).toContain('min-height: 44px')
  })

  it('Pillar 6: shortcuts strictly respect IME isComposing, Alt+Up/Down & Alt+Shift+Up/Down work, and muted convs never increment global unread', () => {
    const quickSpy = vi.fn()
    const prevSpy = vi.fn()
    const nextUnreadSpy = vi.fn()
    const handlers = {
      isOnSettings: () => false,
      isInChat: () => true,
      onQuickSwitcher: quickSpy,
      onInChatSearch: vi.fn(),
      onToggleLeftPanel: vi.fn(),
      onToggleRightPanel: vi.fn(),
      onPrevConversation: prevSpy,
      onNextUnreadConversation: nextUnreadSpy,
      onEscape: () => false,
    }

    // Negative IME test: MUST NOT fire while isComposing is true
    const composingEvt = {
      key: 'k',
      ctrlKey: true,
      metaKey: false,
      altKey: false,
      shiftKey: false,
      isComposing: true,
      defaultPrevented: false,
      preventDefault: vi.fn(),
    } as unknown as KeyboardEvent
    expect(dispatchShellShortcut(composingEvt, handlers)).toBe(false)
    expect(quickSpy).not.toHaveBeenCalled()

    // Alt+ArrowUp switches conversation; Alt+Shift+ArrowDown jumps unread
    const altUp = {
      key: 'ArrowUp',
      altKey: true,
      ctrlKey: false,
      metaKey: false,
      shiftKey: false,
      isComposing: false,
      defaultPrevented: false,
      preventDefault: vi.fn(),
    } as unknown as KeyboardEvent
    expect(dispatchShellShortcut(altUp, handlers)).toBe(true)
    expect(prevSpy).toHaveBeenCalledTimes(1)

    const altShiftDown = {
      key: 'ArrowDown',
      altKey: true,
      ctrlKey: false,
      metaKey: false,
      shiftKey: true,
      isComposing: false,
      defaultPrevented: false,
      preventDefault: vi.fn(),
    } as unknown as KeyboardEvent
    expect(dispatchShellShortcut(altShiftDown, handlers)).toBe(true)
    expect(nextUnreadSpy).toHaveBeenCalledTimes(1)

    // Muted conversation excluded from globalUnreadSummary + monotonic read_ack.sync
    const workspace = useWorkspaceStore()
    workspace.conversations = [
      { id: 'cnv_normal', channel_id: 'chn_1', kind: 'group', title: 'Normal', last_seq: 10, read_seq: 7, mention_unread: 1, muted: false, notification_pref: 'all' } as never,
      { id: 'cnv_muted', channel_id: 'chn_1', kind: 'group', title: 'Muted', last_seq: 50, read_seq: 0, mention_unread: 5, muted: true, notification_pref: 'muted' } as never,
    ]
    expect(workspace.globalUnreadSummary.count).toBe(3)
    expect(workspace.globalUnreadSummary.mentionCount).toBe(1)

    // Monotonic read_ack.sync: newer seq advances, older seq NEVER regresses read_seq
    workspace.applyReadAckSync({ conversation_id: 'cnv_normal', last_read_seq: 9, source_device_id: 'dev_other' })
    expect(workspace.conversations[0]?.read_seq).toBe(9)
    workspace.applyReadAckSync({ conversation_id: 'cnv_normal', last_read_seq: 4, source_device_id: 'dev_other' })
    expect(workspace.conversations[0]?.read_seq).toBe(9)
  })

  it('keeps the server’s winning diff decision and ignores a late response after a workspace reset', async () => {
    const card = { approval_id: 'apr_race', space_id: 'spc_1', conversation_id: 'cnv_1', file_path: 'src/app.ts',
      unified_diff: '-old\n+new', decision: 'pending' }
    handleBridgeSseEvent('office.chat_diff_approval', card)
    globalThis.fetch = vi.fn(async () => Response.json({
      ok: true, applied: false, already_decided: true, approval: { ...card, decision: 'rejected' },
    })) as unknown as typeof fetch
    await decideDiffApproval(card.space_id, card.approval_id, { action: 'approve' })
    handleBridgeSseEvent('office.diff_decision_result', { approval_id: card.approval_id, apply_status: 'skipped' })
    expect(diffApprovalCards.value[0]?.decision).toBe('rejected')

    clearOfficeBridgeState()
    handleBridgeSseEvent('office.chat_diff_approval', card)
    const pending = decideDiffApproval(card.space_id, card.approval_id, { action: 'approve' })
    clearOfficeBridgeState()
    handleBridgeSseEvent('office.chat_diff_approval', { ...card, conversation_id: 'cnv_other' })
    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
    expect(diffApprovalCards.value[0]).toMatchObject({ conversationId: 'cnv_other', decision: 'pending' })
  })

  it('keeps an expired diff closed when an old request event is replayed', async () => {
    const card = { approval_id: 'apr_expired', space_id: 'spc_1', conversation_id: 'cnv_1', file_path: 'src/app.ts' }
    handleBridgeSseEvent('office.chat_diff_approval', card)
    globalThis.fetch = vi.fn(async () => Response.json({ code: 'diff_approval_expired' }, { status: 410 })) as unknown as typeof fetch
    try {
      await expect(decideDiffApproval(card.space_id, card.approval_id, { action: 'approve' }))
        .rejects.toMatchObject({ code: 'diff_approval_expired' })
      handleBridgeSseEvent('office.chat_diff_approval', card)
      expect(diffApprovalCards.value[0]?.decision).toBe('expired')
    } finally {
      clearOfficeBridgeState()
    }
  })

  it('Pillars 2, 5.2 & 7.1: desktop updater state machine, tool trace/cancel, diff approval, and sessions endpoints work end-to-end', async () => {
    applyDesktopUpdaterStatus({ state: 'checking', currentVersion: '0.1.0' })
    expect(desktopUpdaterState.value.state).toBe('checking')
    applyDesktopUpdaterStatus({ state: 'available', availableVersion: '0.2.0' })
    expect(desktopUpdaterState.value.availableVersion).toBe('0.2.0')
    applyDesktopUpdaterStatus({ state: 'downloading', availableVersion: '0.2.0', progressPct: 62 })
    expect(desktopUpdaterState.value.progressPct).toBe(62)
    applyDesktopUpdaterStatus({ state: 'ready_to_install', availableVersion: '0.2.0', progressPct: 100 })
    expect(desktopUpdaterState.value.state).toBe('ready_to_install')

    // Live SSE tool_event + diff_approval + stale delta drop after cancel
    handleBridgeSseEvent('office.chat_tool_event', {
      dispatch_id: 'dsp_1',
      space_id: 'spc_1',
      conversation_id: 'cnv_1',
      companion_id: 'cmp_1',
      tool_call_id: 'tc_1',
      tool_name: 'read_file',
      status: 'running',
      args_preview: 'main.go',
    })
    expect(activeCompanionStreams.value['cnv_1:cmp_1']?.toolSteps).toHaveLength(1)

    handleBridgeSseEvent('office.chat_diff_approval', {
      approval_id: 'apr_diff_1',
      space_id: 'spc_1',
      conversation_id: 'cnv_1',
      file_path: 'src/app.ts',
      unified_diff: '@@ -1 +1 @@\n-old\n+new',
      risk_level: 'high',
      base_sha256: 'aaa',
      diff_sha256: 'bbb',
      nonce: 'n1',
      decision: 'pending',
    })
    expect(diffApprovalCards.value).toHaveLength(1)

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/dispatches/dsp_1/cancel')) {
        return new Response(JSON.stringify({ ok: true, cancelled: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      if (url.includes('/diff-approvals/apr_diff_1/decision')) {
        expect(init?.method).toBe('POST')
        return new Response(
          JSON.stringify({ ok: true, applied: true, approval: {
            approval_id: 'apr_diff_1', space_id: 'spc_1', decision: 'approved', decided_at: 5000,
          } }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.endsWith('/api/v1/auth/me/sessions')) {
        return new Response(
          JSON.stringify({
            current_session_id: 'ses_1',
            sessions: [{ id: 'ses_1', device_name: 'Win Desktop', is_current: true, created_at: 1000 }],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url.endsWith('/api/v1/auth/me/sessions/ses_2')) {
        return new Response(JSON.stringify({ revoked: true, session_id: 'ses_2' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      if (url.endsWith('/api/v1/auth/me/sessions/revoke-others')) {
        return new Response(JSON.stringify({ revoked_count: 2 }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })
    }) as unknown as typeof fetch

    await cancelCompanionDispatch('spc_1', 'dsp_1')
    expect(activeCompanionStreams.value['cnv_1:cmp_1']?.status).toBe('cancelled')

    await decideDiffApproval('spc_1', 'apr_diff_1', { action: 'approve', expected_base_sha256: 'aaa' })
    expect(diffApprovalCards.value[0]?.decision).toBe('approved')

    const sessions = await listAuthSessions()
    expect(sessions.sessions).toHaveLength(1)
    expect((await revokeAuthSession('ses_2')).revoked).toBe(true)
    expect((await revokeOtherAuthSessions()).revoked_count).toBe(2)

    // Monochrome & zero legacy Teal invariants across all new Phase 2 SFCs
    for (const src of [actionInboxSrc, companionBannerSrc, profileSectionSrc, updateIslandSrc]) {
      expect(src).not.toContain('#1f6f68')
      expect(src).not.toContain('#2ec4b6')
      expect(src).not.toContain('?token=')
    }
    expect(profileSectionSrc).toContain('settings-sessions-card')
    expect(updateIslandSrc).toContain('update-client-install-btn')
  })
})
