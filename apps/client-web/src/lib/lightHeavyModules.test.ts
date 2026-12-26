import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { WireChannel, WireFlag, WireFrameKind, type MessageDto } from '@denv/ui-core/generated/contracts.gen'
import { adapter, session } from './client'
import {
  P2P_CHUNK_SIZE,
  P2P_CONNECT_TIMEOUT_MS,
  acceptIncomingP2pTransfer,
  computeSha256Hex,
  configureP2pTransfer,
  dispatchUnifiedFileTransfer,
  disposeAllP2pTransfers,
  fetchStorageTransferPolicy,
  handleIncomingP2pSignal,
  p2pTransfers,
  resetStorageTransferPolicyForTest,
  shouldAttemptDirectTransfer,
  startP2pFileTransfer,
  triggerP2pFallbackUpload,
} from './p2pTransfer'
import {
  downloadAuthenticatedAttachment,
  pinMessage,
  resolveAuthenticatedAttachmentUrl,
  resolveMediaAssetUrl,
  searchChannelApi,
  unpinMessage,
  uploadMyAvatar,
} from './realApi'
import {
  activeRoomsByConversation,
  activeRtcCall,
  addTranscriptSegment,
  declineIncomingRtcCall,
  disposeRtcResources,
  ensureRtcWireListeners,
  fetchActiveCallRoom,
  hangupRtcCall,
  incomingRtcCall,
  joinRtcCall,
  resetRtcDiscoveryState,
  rtcCameraEnabled,
  rtcLatestNote,
  rtcMuted,
  rtcTranscripts,
  setRtcConversationResolver,
  setRtcPublishedCallback,
  startRtcCall,
  toggleRtcBackgroundBlur,
  toggleRtcMute,
  triggerGenerateMeetingNotes,
  triggerPublishMeetingNotes,
} from './rtcClient'
import {
  decodeWireFrame,
  encodeWireJsonFrame,
  encodeWirePingFrame,
  injectWireEventForTest,
  sendWireFrame,
} from './wireClient'
import { useWorkspaceStore } from '../stores/workspace'
import { clearAllLocalCacheForTest } from './localCacheDb'
import { workItems } from './work'
import profileSectionSrc from '../components/settings/ProfileAccountSection.vue?raw'
import rtcOverlaySrc from '../components/RtcCallOverlay.vue?raw'
import p2pTraySrc from '../components/P2pTransferTray.vue?raw'
import appVueSrc from '../App.vue?raw'
import inspectorDrawerSrc from '../components/InspectorDrawer.vue?raw'
import mainStageSrc from '../components/MainStage.vue?raw'
import semanticCardSrc from '../components/SemanticCard.vue?raw'

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function openEngineeringWorkspace() {
  const workspace = useWorkspaceStore()
  workspace.channels = [{
    id: 'chn_1', name: 'Engineering', description: '', default_chat_style: 'compact',
    owner_user_id: 'usr_me', created_at: 1, updated_at: 1,
  }]
  workspace.conversations = [{
    id: 'cnv_1', channel_id: 'chn_1', kind: 'group', title: 'Engineering', visibility: 'members',
    last_seq: 1, read_seq: 1, mention_unread: 0, pinned: false, muted: false, created_at: 1, updated_at: 1,
  }]
  workspace.activeSpaceId = 'chn_1'
  workspace.activeConvId = 'cnv_1'
  return workspace
}

describe('TinadecDenv Light+Heavy Modules 1-4 (client-web)', () => {
  const originalFetch = globalThis.fetch

  beforeEach(() => {
    setActivePinia(createPinia())
    session.saveAuth('tok_test_jwt', 'ref_test', 'usr_me')
    disposeRtcResources()
    disposeAllP2pTransfers()
  })

  afterEach(async () => {
    if (activeRtcCall.value) await hangupRtcCall()
    useWorkspaceStore().$dispose()
    workItems.value = []
    await clearAllLocalCacheForTest()
    globalThis.fetch = originalFetch
    vi.unstubAllGlobals()
    disposeRtcResources()
    disposeAllP2pTransfers()
    session.clear()
    vi.restoreAllMocks()
  })

  it('sends transient signaling through the adapter and reports rejected sends without replaying them', async () => {
    const command = vi.spyOn(adapter, 'command').mockResolvedValue({})
    expect(await sendWireFrame(WireChannel.Signal, 'rtc.signal', { kind: 'offer', sdp: 'offer' })).toBe(true)
    expect(command).toHaveBeenLastCalledWith(expect.objectContaining({
      op: 'channel.send_wire_frame',
      data: expect.objectContaining({ wire_channel: WireChannel.Signal, op: 'rtc.signal', data: { kind: 'offer', sdp: 'offer' } }),
    }))
    command.mockRejectedValueOnce(new Error('offline'))
    expect(await sendWireFrame(WireChannel.Signal, 'typing.update', { is_typing: true })).toBe(false)
    command.mockResolvedValue({})
    expect(await sendWireFrame(WireChannel.Signal, 'typing.update', { is_typing: false })).toBe(true)
    expect(command).toHaveBeenCalledTimes(3)
  })

  it('encodes and decodes 16-byte Big-Endian Wire Protocol v1 frames accurately', () => {
    const encoded = encodeWireJsonFrame(
      WireChannel.Signal,
      'typing.update',
      { conversation_id: 'cnv_1', is_typing: true },
      { reqId: 42, flags: WireFlag.ExpectAck },
    )
    expect(encoded[0]).toBe(68)
    expect(encoded[1]).toBe(1)
    expect(encoded[2]).toBe(WireChannel.Signal)
    expect(encoded[3]).toBe(WireFrameKind.JsonEvent)

    const decoded = decodeWireFrame(encoded)
    expect(decoded).not.toBeNull()
    expect(decoded?.channelId).toBe(WireChannel.Signal)
    expect(decoded?.reqId).toBe(42)
    expect(decoded?.op).toBe('typing.update')
    expect((decoded?.data as { conversation_id: string }).conversation_id).toBe('cnv_1')

    const ping = decodeWireFrame(encodeWirePingFrame(7))
    expect(ping?.op).toBe('ctrl.ping')
    expect(ping?.reqId).toBe(7)

    // Bad magic or truncated buffer returns null cleanly
    expect(decodeWireFrame(new Uint8Array([0, 1, 0, 1]))).toBeNull()
  })

  it('uploads cropped avatar as multipart/form-data to POST /api/v1/auth/me/avatar', async () => {
    const fetchSpy = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      expect(url).toContain('/api/v1/auth/me/avatar')
      expect(init?.method).toBe('POST')
      const headers = init?.headers as Record<string, string>
      expect(headers.Authorization).toBe('Bearer tok_test_jwt')
      expect(init?.body).toBeInstanceOf(FormData)
      return jsonResponse({
        avatar_id: 'avt_abc123',
        avatar_url: '/api/v1/media/avatars/avt_abc123',
        storage_backend: 'local',
        user: { id: 'usr_me', handle: 'me', display_name: 'Me', avatar_url: '/api/v1/media/avatars/avt_abc123' },
      })
    })
    globalThis.fetch = fetchSpy as unknown as typeof fetch

    const res = await uploadMyAvatar(new Blob([new Uint8Array([1, 2, 3])], { type: 'image/webp' }), 'image/webp')
    expect(res.avatar_url).toBe('/api/v1/media/avatars/avt_abc123')
    expect(fetchSpy).toHaveBeenCalledTimes(1)
  })

  it('persists message pin/unpin via POST/DELETE /api/v1/messages/{id}/pin and syncs via message.updated WS', async () => {
    const calls: Array<{ url: string; method: string }> = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      calls.push({ url, method })
      return jsonResponse({
        id: 'msg_1',
        channel_id: 'chn_1',
        conversation_id: 'cnv_1',
        seq: 1,
        sender_kind: 'user',
        sender_id: 'usr_me',
        client_msg_id: 'cli_1',
        kind: 'text',
        body_text: 'Important decision',
        payload_json: { pinned: method === 'POST', pinned_at: method === 'POST' ? 123456 : undefined },
        created_at: 1000,
      })
    }) as unknown as typeof fetch

    const workspace = openEngineeringWorkspace()
    workspace.messages = [
      {
        id: 'msg_1',
        channel_id: 'chn_1',
        conversation_id: 'cnv_1',
        seq: 1,
        sender_kind: 'user',
        sender_id: 'usr_me',
        client_msg_id: 'cli_1',
        kind: 'text',
        body_text: 'Important decision',
        payload_json: {},
        created_at: 1000,
      } as MessageDto,
    ]

    expect(workspace.togglePinMessage('msg_1')).toBe(true)
    await vi.waitFor(() => expect(workspace.messages[0]?.payload_json?.pinned_at).toBe(123456))
    expect(calls[0]).toEqual({ url: '/api/v1/messages/msg_1/pin', method: 'POST' })
    expect(workspace.pinnedMessageIds).toContain('msg_1')

    expect(workspace.togglePinMessage('msg_1')).toBe(false)
    await vi.waitFor(() => expect(workspace.messages[0]?.payload_json).toStrictEqual({ pinned: false }))
    expect(calls[1]).toEqual({ url: '/api/v1/messages/msg_1/pin', method: 'DELETE' })
    expect(workspace.pinnedMessageIds).not.toContain('msg_1')

    // Remote WS `message.updated` pins the message live
    injectWireEventForTest('message.updated', {
      message: {
        ...workspace.messages[0]!,
        payload_json: { pinned: true, pinned_at: 999999 },
      },
    })
    expect(workspace.pinnedMessageIds).toContain('msg_1')

    // Direct API helpers also hit the exact contract routes
    await pinMessage('msg_2')
    await unpinMessage('msg_2')
    expect(calls.some((c) => c.url === '/api/v1/messages/msg_2/pin' && c.method === 'POST')).toBe(true)
    expect(calls.some((c) => c.url === '/api/v1/messages/msg_2/pin' && c.method === 'DELETE')).toBe(true)
  })

  it('handles live typing.update WS events and queries GET /api/v1/search with highlights', async () => {
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/api/v1/search')) {
        expect(url).toContain('q=release')
        expect(url).toContain('conversation_id=cnv_1')
        return jsonResponse({
          messages: [],
          highlights: [
            {
              message_id: 'msg_99',
              conversation_id: 'cnv_1',
              seq: 99,
              sender_id: 'usr_alice',
              created_at: 2000,
              snippet: 'Ready for release v1',
              match_start: 10,
              match_end: 17,
            },
          ],
        })
      }
      return jsonResponse({ items: [] })
    }) as unknown as typeof fetch

    const workspace = useWorkspaceStore()
    workspace.activeConvId = 'cnv_1'

    // Typing from self is ignored; typing from peer shows up and clears cleanly
    injectWireEventForTest('typing.update', {
      conversation_id: 'cnv_1',
      user_id: 'usr_me',
      display_name: 'Me',
      is_typing: true,
    })
    expect(workspace.activeTypingUsers.length).toBe(0)

    injectWireEventForTest('typing.update', {
      conversation_id: 'cnv_1',
      user_id: 'usr_alice',
      display_name: 'Alice',
      is_typing: true,
      ttl_ms: 5000,
    })
    expect(workspace.activeTypingUsers).toHaveLength(1)
    expect(workspace.activeTypingUsers[0]?.displayName).toBe('Alice')

    injectWireEventForTest('typing.update', {
      conversation_id: 'cnv_1',
      user_id: 'usr_alice',
      display_name: 'Alice',
      is_typing: false,
    })
    expect(workspace.activeTypingUsers).toHaveLength(0)

    const searchRes = await searchChannelApi({ q: 'release', conversation_id: 'cnv_1', limit: 10 })
    expect(searchRes.highlights).toHaveLength(1)
    expect(searchRes.highlights?.[0]?.message_id).toBe('msg_99')
  })

  it('resolves persisted attachment URLs via short-lived HMAC media-token without leaking JWT in URLs', async () => {
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      expect(url).toBe('/api/v1/attachments/att_123/media-token')
      expect(init?.method).toBe('POST')
      return jsonResponse({
        attachment_id: 'att_123',
        media_token: 'mt_short_hmac',
        media_url: '/api/v1/media/attachments/att_123?mt=mt_short_hmac',
        download_url: '/api/v1/media/attachments/att_123?mt=mt_short_hmac&download=1',
        expires_at: Date.now() + 900_000,
      })
    }) as unknown as typeof fetch

    const mediaUrl = await resolveAuthenticatedAttachmentUrl({
      id: 'att_123',
      url: '/api/v1/media/attachments/att_123',
    })
    expect(mediaUrl).toContain('mt=mt_short_hmac')
    expect(mediaUrl).not.toContain('tok_test_jwt')
    expect(resolveMediaAssetUrl('/api/v1/media/avatars/avt_1', 'http://127.0.0.1:8090')).toBe(
      'http://127.0.0.1:8090/api/v1/media/avatars/avt_1',
    )
  })

  it('authorizes only local attachment media and drops completed downloads on account changes', async () => {
    const click = vi.fn()
    vi.stubGlobal('window', { location: { origin: 'https://chat.example' } })
    vi.stubGlobal('document', {
      baseURI: 'https://chat.example/', body: { appendChild: vi.fn() },
      createElement: () => ({ click, style: {}, remove: vi.fn() }),
    })
    session.saveAuth('current', '', 'u1')
    const payload = Promise.withResolvers<Blob>()
    const sent = vi.fn(async (_url: RequestInfo | URL, _opts?: RequestInit) => new Response('ok'))
    globalThis.fetch = sent
    await downloadAuthenticatedAttachment({ url: 'https://files.example/file.txt' })
    await downloadAuthenticatedAttachment({ url: '/api/v1/media/attachments/item?mt=temporary' })
    await downloadAuthenticatedAttachment({ url: '/api/v1/media/attachments/item' })
    expect(sent.mock.calls.map(([, opts]) => new Headers(opts?.headers).has('Authorization'))).toEqual([false, false, true])
    expect(click).toHaveBeenCalledTimes(3)
    const reading = Promise.withResolvers<void>()
    sent.mockResolvedValueOnce({ ok: true, blob: () => { reading.resolve(); return payload.promise } } as Response)
    const download = downloadAuthenticatedAttachment({ url: '/api/v1/media/attachments/pending' })
    await reading.promise
    session.saveAuth('other', '', 'u2')
    payload.resolve(new Blob(['received']))
    await download
    await downloadAuthenticatedAttachment({ url: 'javascript:void(0)' })
    expect(click).toHaveBeenCalledTimes(3)
    expect(sent).toHaveBeenCalledTimes(4)
  })

  it('does not reuse media authorization for the same attachment ID under a different account', async () => {
    const issue = vi.fn(async () => jsonResponse({ attachment_id: 'same', expires_at: Date.now() + 90_000,
      media_url: '/api/v1/media/attachments/same?viewer=' + session.userId }))
    globalThis.fetch = issue as typeof fetch
    const att = { id: 'same', url: '/api/v1/media/attachments/same' }
    for (const uid of ['userA', 'userB']) {
      session.saveAuth('test-' + uid, '', uid)
      expect(await resolveAuthenticatedAttachmentUrl(att)).toBe(att.url + '?viewer=' + uid)
    }
    expect(issue).toHaveBeenCalledTimes(2)
  })

  it('computes WebCrypto SHA-256 and falls back P2P transfer cleanly to BlobStore when signaling/NAT unavailable', async () => {
    expect(P2P_CHUNK_SIZE).toBe(65536)
    expect(P2P_CONNECT_TIMEOUT_MS).toBe(8000)

    const payload = new TextEncoder().encode('hello tinadec p2p')
    const hash1 = await computeSha256Hex(payload)
    const hash2 = await computeSha256Hex(payload)
    expect(hash1).toHaveLength(64)
    expect(hash1).toBe(hash2)

    const uploadedFallback = vi.fn(async () => {})
    configureP2pTransfer({
      resolvePeerName: () => 'Bob',
      fallbackUpload: uploadedFallback,
    })

    const file = new File([payload], 'report.pdf', { type: 'application/pdf' })
    const transfer = await startP2pFileTransfer({
      file,
      conversationId: 'cnv_1',
      peerUserId: 'usr_bob',
      peerName: 'Bob',
      autoFallback: false,
    })
    // Without live WS socket, immediately marks fallback_ready with verified expected SHA-256
    expect(transfer.expectedSha256).toBe(hash1)
    expect(transfer.status).toBe('fallback_ready')

    const fellBack = await triggerP2pFallbackUpload(transfer.id)
    expect(fellBack).toBe(true)
    expect(uploadedFallback).toHaveBeenCalledTimes(1)
    expect(p2pTransfers.value.find((t) => t.id === transfer.id)?.status).toBe('fallback_sent')

    // Incoming offer creates pending_accept card cleanly
    await handleIncomingP2pSignal({
      kind: 'p2p_file_offer',
      session_ref: 'p2p_in_1',
      conversation_id: 'cnv_1',
      from_user_id: 'usr_bob',
      file_offer: {
        transfer_id: 'p2p_in_1',
        file_name: 'design.zip',
        mime_type: 'application/zip',
        size_bytes: 2048,
        sha256_hex: hash1,
      },
    })
    expect(p2pTransfers.value.find((t) => t.id === 'p2p_in_1')?.status).toBe('pending_accept')
  })

  it('runs RTC call lifecycle, AI Meeting Notes generation/publish, and tears down all tracks/AudioContext/PC with zero leaks', async () => {
    const signalCommand = vi.spyOn(adapter, 'command').mockResolvedValue({})
    const trackStopSpy = vi.fn()
    const audioCtxCloseSpy = vi.fn(async () => {})
    const pcCloseSpy = vi.fn()

    const fakeTrack = {
      kind: 'audio',
      enabled: true,
      readyState: 'live',
      onended: null as null | (() => void),
      stop: trackStopSpy,
    }
    const fakeStream = {
      id: 'stream_local',
      getTracks: () => [fakeTrack],
      getAudioTracks: () => [fakeTrack],
      getVideoTracks: () => [],
      addTrack: vi.fn(),
      removeTrack: vi.fn(),
    }

    vi.stubGlobal('navigator', {
      mediaDevices: {
        getUserMedia: vi.fn(async () => fakeStream),
        enumerateDevices: vi.fn(async () => []),
      },
    })
    vi.stubGlobal(
      'RTCPeerConnection',
      class FakePC {
        connectionState = 'new'
        onicecandidate: unknown = null
        ontrack: unknown = null
        onconnectionstatechange: unknown = null
        oniceconnectionstatechange: unknown = null
        addTrack = vi.fn()
        getSenders = () => [{ track: fakeTrack }]
        createOffer = vi.fn(async () => ({ type: 'offer', sdp: 'v=0' }))
        setLocalDescription = vi.fn(async () => {})
        close = pcCloseSpy
      },
    )
    vi.stubGlobal(
      'AudioContext',
      class FakeAudioCtx {
        state = 'running'
        createMediaStreamSource = () => ({ connect: vi.fn() })
        createAnalyser = () => ({ fftSize: 256, frequencyBinCount: 128, getByteTimeDomainData: vi.fn() })
        close = audioCtxCloseSpy
      },
    )

    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/v1/rtc/rooms')) {
        return jsonResponse({
          room_id: 'rtc_1',
          conversation_id: 'cnv_1',
          ice_servers: [{ urls: ['stun:stun.l.google.com:19302'] }],
          participants: ['usr_me'],
          provider: 'builtin_pion',
        })
      }
      if (url.endsWith('/api/v1/rtc/config')) {
        return jsonResponse({
          provider: 'builtin_pion',
          stun_servers: ['stun:stun.l.google.com:19302'],
          turn_configured: false,
          ai_notes: { enabled: true, llm_configured: false, stt_configured: false, office_bridge_enabled: true, active_tier: 'offline_extractor' },
        })
      }
      if (url.endsWith('/api/v1/rtc/rooms/rtc_1/meetings')) {
        return jsonResponse({
          meeting: { id: 'mtg_1', room_id: 'rtc_1', conversation_id: 'cnv_1', title: 'Sync' },
          segments: [],
        })
      }
      if (url.endsWith('/api/v1/rtc/meetings/mtg_1/transcripts')) {
        const body = JSON.parse(String(init?.body ?? '{}')) as { text: string; speaker_name: string }
        return jsonResponse({
          segment: {
            id: 'seg_1',
            meeting_id: 'mtg_1',
            source: 'manual',
            speaker_name: body.speaker_name,
            text: body.text,
            start_ms: 1000,
            end_ms: 2000,
          },
        })
      }
      if (url.endsWith('/api/v1/rtc/meetings/mtg_1/notes/generate')) {
        return jsonResponse({
          note: {
            id: 'note_1',
            meeting_id: 'mtg_1',
            generator_tier: 'offline_extractor',
            title: 'Sync Meeting Notes',
            summary: 'Agreed to ship BlobStore and LiveKit.',
            decisions: ['Ship v1 this week'],
            action_items: [{ title: 'Verify S3 SigV4 tests', assignee_name: 'Alice' }],
            participants: [],
            timeline_refs: [],
          },
        })
      }
      if (url.endsWith('/api/v1/rtc/meetings/mtg_1/notes/publish')) {
        return jsonResponse({
          note: {
            id: 'note_1',
            meeting_id: 'mtg_1',
            generator_tier: 'offline_extractor',
            title: 'Sync Meeting Notes',
            summary: 'Agreed to ship BlobStore and LiveKit.',
            decisions: ['Ship v1 this week'],
            action_items: [{ title: 'Verify S3 SigV4 tests', assignee_name: 'Alice', work_item_id: 'wrk_77' }],
            participants: [],
            timeline_refs: [],
            published_message_id: 'msg_note_1',
            created_work_item_ids: ['wrk_77'],
          },
          message: {
            id: 'msg_note_1',
            channel_id: 'chn_1',
            conversation_id: 'cnv_1',
            seq: 50,
            sender_kind: 'user',
            sender_id: 'usr_me',
            client_msg_id: 'cli_note_1',
            kind: 'rtc_event',
            body_text: 'Sync Meeting Notes',
            payload_json: { card_type: 'ai_meeting_notes' },
            created_at: 5000,
          },
          work_items: [{ id: 'wrk_77', channel_id: 'chn_1', title: 'Verify S3 SigV4 tests', status: 'todo' }],
        })
      }
      if (url.endsWith('/api/v1/rtc/rooms/rtc_1/leave')) {
        return jsonResponse({ ended: true })
      }
      if (url.endsWith('/api/v1/rtc/meetings/mtg_1/end')) {
        return jsonResponse({ meeting: { id: 'mtg_1', status: 'ended' } })
      }
      return jsonResponse({})
    }) as unknown as typeof fetch

    const workspace = openEngineeringWorkspace()
    ensureRtcWireListeners()
    setRtcPublishedCallback((msg, items) => workspace.ingestPublishedMessage(msg, items))

    const started = await startRtcCall({
      conversationId: 'cnv_1',
      conversationTitle: 'Engineering',
      mode: 'audio',
      selfUserId: 'usr_me',
      selfDisplayName: 'Me',
    })
    expect(started).toBe(true)
    expect(activeRtcCall.value?.roomId).toBe('rtc_1')
    expect(signalCommand).toHaveBeenCalledWith(expect.objectContaining({
      op: 'channel.send_wire_frame',
      data: expect.objectContaining({ op: 'rtc.signal', data: expect.objectContaining({ kind: 'offer' }) }),
    }))
    expect(rtcCameraEnabled.value).toBe(false)

    expect(toggleRtcMute()).toBe(true)
    expect(rtcMuted.value).toBe(true)
    expect(fakeTrack.enabled).toBe(false)
    expect(toggleRtcBackgroundBlur()).toBe(true)

    await addTranscriptSegment({ source: 'manual', speakerName: 'Me', text: 'Ship v1 this week' })
    expect(rtcTranscripts.value).toHaveLength(1)

    // Remote WS `rtc.transcript_added` appends live
    injectWireEventForTest('rtc.transcript_added', {
      meeting_id: 'mtg_1',
      segment: {
        id: 'seg_2',
        meeting_id: 'mtg_1',
        source: 'browser_stt',
        speaker_name: 'Alice',
        text: 'I will verify S3 SigV4 tests',
        start_ms: 3000,
        end_ms: 5000,
      },
    })
    expect(rtcTranscripts.value).toHaveLength(2)

    const note = await triggerGenerateMeetingNotes()
    expect(note?.id).toBe('note_1')
    expect(rtcLatestNote.value?.decisions).toContain('Ship v1 this week')

    const pub = await triggerPublishMeetingNotes({ createWorkItems: true, actionItemIndices: [0] })
    expect(pub?.message.id).toBe('msg_note_1')
    expect(workspace.messages.some((m) => m.id === 'msg_note_1')).toBe(true)
    expect(workItems.value.map((item) => item.id)).toEqual(['wrk_77'])
    injectWireEventForTest('im.event', { message: pub!.message })
    expect(workspace.activeMessages.map((m) => m.id)).toEqual(['msg_note_1'])

    // Hangup strictly stops tracks, closes AudioContext and RTCPeerConnection
    await hangupRtcCall()
    expect(activeRtcCall.value).toBeNull()
    expect(signalCommand).toHaveBeenCalledWith(expect.objectContaining({
      op: 'channel.send_wire_frame',
      data: expect.objectContaining({ op: 'rtc.signal', data: expect.objectContaining({ kind: 'sfu_leave', room_id: 'rtc_1' }) }),
    }))
    expect(globalThis.fetch).toHaveBeenCalledWith('/api/v1/rtc/rooms/rtc_1/leave', expect.objectContaining({ method: 'POST' }))
    expect(globalThis.fetch).toHaveBeenCalledWith('/api/v1/rtc/meetings/mtg_1/end', expect.objectContaining({ method: 'POST' }))
    expect(trackStopSpy).toHaveBeenCalled()
    expect(audioCtxCloseSpy).toHaveBeenCalledTimes(1)
    expect(pcCloseSpy).toHaveBeenCalledTimes(1)
  })

  it('enforces Pure Monochrome Zinc, opaque frosted overlays, DenvAvatarCropper wiring, and zero legacy Teal', () => {
    for (const src of [profileSectionSrc, rtcOverlaySrc, p2pTraySrc, mainStageSrc, semanticCardSrc]) {
      expect(src).not.toContain('#1f6f68')
      expect(src).not.toContain('#2ec4b6')
      expect(src).not.toContain('?token=')
    }
    expect(profileSectionSrc).toContain('DenvAvatarCropper')
    expect(profileSectionSrc).toContain('uploadMyAvatar')
    expect(profileSectionSrc).not.toContain('readAvatarFileAsDataUrl')
    expect(rtcOverlaySrc).toContain('96%')
    expect(rtcOverlaySrc).toContain('backdrop-filter: blur(14px)')
    expect(p2pTraySrc).toContain('96%')
    expect(p2pTraySrc).toContain('backdrop-filter: blur(14px)')
    expect(mainStageSrc).toContain('typing-indicator-bar')
    expect(mainStageSrc).toContain('chat-call-audio-btn')
    expect(mainStageSrc).toContain('resolveAuthenticatedAttachmentUrl')
    expect(semanticCardSrc).toContain('ai_meeting_notes')
  })

  it('Phase 1: fail-closed WebCrypto SHA-256, immutable offer hash, serialized receiver queue, size cap and RtcCallOverlay cleanup', async () => {
    vi.spyOn(adapter, 'command').mockResolvedValue({})
    // P1-1: Missing WebCrypto fails closed -> fallback_ready, NEVER FNV-1a or verifiedSha256=true
    const origCrypto = globalThis.crypto
    vi.stubGlobal('crypto', {})
    await expect(computeSha256Hex(new Uint8Array([1, 2, 3]))).rejects.toThrow(/WebCrypto SHA-256/)
    const unverifiedFile = new File([new Uint8Array([1, 2, 3])], 'a.bin')
    const failedHashTx = await startP2pFileTransfer({
      file: unverifiedFile,
      conversationId: 'cnv_1',
      peerUserId: 'usr_bob',
      peerName: 'Bob',
    })
    expect(failedHashTx.status).toBe('fallback_ready')
    expect(failedHashTx.verifiedSha256).toBe(false)
    vi.stubGlobal('crypto', origCrypto)

    // P1-2: Incoming offer with empty/invalid sha256_hex is rejected immediately
    await handleIncomingP2pSignal({
      kind: 'p2p_file_offer',
      session_ref: 'p2p_bad_offer',
      conversation_id: 'cnv_1',
      from_user_id: 'usr_bob',
      file_offer: {
        transfer_id: 'p2p_bad_offer',
        file_name: 'evil.bin',
        mime_type: 'application/octet-stream',
        size_bytes: 5,
        sha256_hex: '',
      },
    })
    expect(p2pTransfers.value.find((t) => t.id === 'p2p_bad_offer')).toBeUndefined()

    // P1-2 & P1-3: Valid offer with serialized Blob chunks + size overflow & forged EOF rejection
    const part1 = new TextEncoder().encode('hello ')
    const part2 = new TextEncoder().encode('world')
    const fullBytes = new Uint8Array(part1.byteLength + part2.byteLength)
    fullBytes.set(part1, 0)
    fullBytes.set(part2, part1.byteLength)
    const realHash = await computeSha256Hex(fullBytes)

    let createdPc: { ondatachannel: ((ev: { channel: unknown }) => void) | null } | null = null
    vi.stubGlobal(
      'RTCPeerConnection',
      class FakeP2pPC {
        ondatachannel: ((ev: { channel: unknown }) => void) | null = null
        onicecandidate: unknown = null
        onconnectionstatechange: unknown = null
        oniceconnectionstatechange: unknown = null
        close = vi.fn()
        constructor() {
          createdPc = this
        }
      },
    )

    // Case A: Serialized async Blob chunks + EOF -> exact order preserved and verifiedSha256 === true
    await handleIncomingP2pSignal({
      kind: 'p2p_file_offer',
      session_ref: 'p2p_serial_ok',
      conversation_id: 'cnv_1',
      from_user_id: 'usr_bob',
      file_offer: {
        transfer_id: 'p2p_serial_ok',
        file_name: 'ok.txt',
        mime_type: 'text/plain',
        size_bytes: fullBytes.byteLength,
        sha256_hex: realHash,
      },
    })
    await acceptIncomingP2pTransfer('p2p_serial_ok')
    const sentAcks: string[] = []
    const fakeDc = {
      binaryType: 'arraybuffer',
      readyState: 'open',
      bufferedAmount: 0,
      bufferedAmountLowThreshold: 0,
      onopen: null as null | (() => void),
      onmessage: null as null | ((e: MessageEvent) => void),
      onclose: null as null | (() => void),
      onerror: null as null | (() => void),
      send: (d: string) => sentAcks.push(d),
      close: vi.fn(),
    }
    createdPc!.ondatachannel?.({ channel: fakeDc })
    fakeDc.onopen?.()
    // Fire slow Blob chunk 1, fast ArrayBuffer chunk 2, and EOF synchronously back-to-back
    const slowBlob1 = new Blob([part1])
    const origArrBuf = slowBlob1.arrayBuffer.bind(slowBlob1)
    slowBlob1.arrayBuffer = () =>
      new Promise<ArrayBuffer>((resolve) => setTimeout(() => resolve(origArrBuf()), 25))
    fakeDc.onmessage?.({ data: slowBlob1 } as MessageEvent)
    fakeDc.onmessage?.({ data: part2.buffer.slice(0) } as MessageEvent)
    fakeDc.onmessage?.({ data: JSON.stringify({ type: 'eof', sha256_hex: realHash }) } as MessageEvent)
    await new Promise((r) => setTimeout(r, 80))
    const okItem = p2pTransfers.value.find((t) => t.id === 'p2p_serial_ok')
    expect(okItem?.status).toBe('completed')
    expect(okItem?.verifiedSha256).toBe(true)
    expect(sentAcks.some((a) => JSON.parse(a).ok === true)).toBe(true)

    // Case B: Oversized chunk beyond offerSizeBytes fails immediately
    await handleIncomingP2pSignal({
      kind: 'p2p_file_offer',
      session_ref: 'p2p_overflow',
      conversation_id: 'cnv_1',
      from_user_id: 'usr_bob',
      file_offer: {
        transfer_id: 'p2p_overflow',
        file_name: 'tiny.txt',
        mime_type: 'text/plain',
        size_bytes: 4,
        sha256_hex: realHash,
      },
    })
    await acceptIncomingP2pTransfer('p2p_overflow')
    const overflowDc = { ...fakeDc, send: vi.fn(), close: vi.fn() }
    createdPc!.ondatachannel?.({ channel: overflowDc })
    overflowDc.onopen?.()
    overflowDc.onmessage?.({ data: new Uint8Array(10).buffer } as MessageEvent)
    await new Promise((r) => setTimeout(r, 20))
    const overflowItem = p2pTransfers.value.find((t) => t.id === 'p2p_overflow')
    expect(overflowItem?.status).toBe('failed')
    expect(overflowItem?.verifiedSha256).toBe(false)


    // P1-6: RtcCallOverlay.vue unmount stops browser STT and detaches all media srcObjects
    expect(rtcOverlaySrc).toContain('stopBrowserStt()')
    expect(rtcOverlaySrc).toContain('localVideoRef.value.srcObject = null')
    expect(rtcOverlaySrc).toContain('screenVideoRef.value.srcObject = null')
    expect(rtcOverlaySrc).toContain('boundRemoteMediaEls.clear()')
  })

  it('Wave 2B Fix #2: discovers active group/DM call rooms, triggers DM incoming banner, joins shared meeting, leaves on hangup, and scrubs all RTC engineer jargon', async () => {
    resetRtcDiscoveryState()
    ensureRtcWireListeners()
    session.saveAuth('tok_wave2b', 'ref_wave2b', 'usr_me')
    setRtcConversationResolver((convId) => {
      if (convId === 'cnv_dm') return { title: 'Bob', kind: 'member_dm' }
      if (convId === 'cnv_grp') return { title: 'Product Team', kind: 'group' }
      return null
    })

    let leaveCalledForRoom = ''
    let joinCalledForRoom = ''
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/v1/rtc/conversations/cnv_grp/active-room')) {
        return jsonResponse({
          active: true,
          room: {
            room_id: 'rtc_grp_1',
            conversation_id: 'cnv_grp',
            mode: 'video',
            meeting_id: 'mtg_grp_1',
            initiator_user_id: 'usr_alice',
            initiator_name: 'Alice',
            participants: [{ user_id: 'usr_alice', display_name: 'Alice', joined_at: 1000 }],
            started_at: 1000,
            status: 'active',
          },
        })
      }
      if (url.endsWith('/api/v1/rtc/rooms/rtc_dm_1/join') && init?.method === 'POST') {
        joinCalledForRoom = 'rtc_dm_1'
        return jsonResponse({
          room_id: 'rtc_dm_1',
          conversation_id: 'cnv_dm',
          provider: 'builtin_pion',
          ice_servers: [{ urls: ['stun:stun.l.google.com:19302'] }],
          room: {
            room_id: 'rtc_dm_1',
            conversation_id: 'cnv_dm',
            mode: 'audio',
            meeting_id: 'mtg_dm_1',
            initiator_user_id: 'usr_bob',
            initiator_name: 'Bob',
            participants: [
              { user_id: 'usr_bob', display_name: 'Bob', joined_at: 2000 },
              { user_id: 'usr_me', display_name: 'Me', joined_at: 2100 },
            ],
            started_at: 2000,
            status: 'active',
          },
        })
      }
      if (url.endsWith('/api/v1/rtc/rooms/rtc_dm_1/meetings/active')) {
        return jsonResponse({
          meeting: { id: 'mtg_dm_1', room_id: 'rtc_dm_1', conversation_id: 'cnv_dm', title: 'Bob 会议' },
          segments: [
            { id: 'seg_shared', meeting_id: 'mtg_dm_1', source: 'manual', speaker_name: 'Bob', text: 'Shared transcript line', start_ms: 100, end_ms: 500 },
          ],
        })
      }
      if (url.endsWith('/api/v1/rtc/rooms/rtc_dm_1/leave') && init?.method === 'POST') {
        leaveCalledForRoom = 'rtc_dm_1'
        return jsonResponse({
          ended: true,
          room: {
            room_id: 'rtc_dm_1',
            conversation_id: 'cnv_dm',
            mode: 'audio',
            meeting_id: 'mtg_dm_1',
            initiator_user_id: 'usr_bob',
            initiator_name: 'Bob',
            participants: [],
            started_at: 2000,
            status: 'ended',
            duration_sec: 42,
          },
        })
      }
      if (url.endsWith('/api/v1/rtc/config')) {
        return jsonResponse({ provider: 'builtin_pion', stun_servers: [], turn_configured: false })
      }
      if (url.endsWith('/api/v1/rtc/meetings/mtg_dm_1/end')) {
        return jsonResponse({ meeting: { id: 'mtg_dm_1', status: 'ended' } })
      }
      return jsonResponse({})
    }) as unknown as typeof fetch

    // 1. Entering group fetches active room without triggering DM incoming toast
    const grpRoom = await fetchActiveCallRoom('cnv_grp')
    expect(grpRoom?.room_id).toBe('rtc_grp_1')
    expect(activeRoomsByConversation.value.cnv_grp?.participants).toHaveLength(1)
    expect(incomingRtcCall.value).toBeNull()

    // 2. Live WS rtc.room_state for DM triggers global incoming call banner
    injectWireEventForTest('rtc.room_state', {
      room_id: 'rtc_dm_1',
      conversation_id: 'cnv_dm',
      mode: 'audio',
      meeting_id: 'mtg_dm_1',
      initiator_user_id: 'usr_bob',
      initiator_name: 'Bob',
      participants: [{ user_id: 'usr_bob', display_name: 'Bob', joined_at: 2000 }],
      started_at: 2000,
      status: 'active',
    })
    expect(incomingRtcCall.value?.roomId).toBe('rtc_dm_1')
    expect(incomingRtcCall.value?.initiatorName).toBe('Bob')

    // Decline clears incoming banner
    declineIncomingRtcCall()
    expect(incomingRtcCall.value).toBeNull()

    // Re-receive active DM room state -> accept via joinRtcCall joins room & shared meeting transcript
    injectWireEventForTest('rtc.room_state', {
      room_id: 'rtc_dm_1',
      conversation_id: 'cnv_dm',
      mode: 'audio',
      meeting_id: 'mtg_dm_1',
      initiator_user_id: 'usr_bob',
      initiator_name: 'Bob',
      participants: [{ user_id: 'usr_bob', display_name: 'Bob', joined_at: 2000 }],
      started_at: 2000,
      status: 'active',
    })
    const joined = await joinRtcCall({
      roomId: 'rtc_dm_1',
      conversationId: 'cnv_dm',
      mode: 'audio',
      meetingId: 'mtg_dm_1',
    })
    expect(joined).toBe(true)
    expect(joinCalledForRoom).toBe('rtc_dm_1')
    expect(incomingRtcCall.value).toBeNull()
    expect(activeRtcCall.value?.roomId).toBe('rtc_dm_1')
    expect(rtcTranscripts.value.some((s) => s.text === 'Shared transcript line')).toBe(true)

    // Hangup calls /leave and removes ended room from activeRoomsByConversation
    await hangupRtcCall()
    expect(leaveCalledForRoom).toBe('rtc_dm_1')
    expect(activeRoomsByConversation.value.cnv_dm).toBeUndefined()

    // Static check: zero engineer jargon in RtcCallOverlay & full Call Card / Banner wiring
    expect(rtcOverlaySrc).not.toContain('Pion SFU')
    expect(rtcOverlaySrc).not.toContain('External SFU')
    expect(rtcOverlaySrc).not.toContain('Built-in Extractor')
    expect(rtcOverlaySrc).not.toContain('LiveKit SFU')
    expect(rtcOverlaySrc).toContain('通话已加密连接')
    expect(mainStageSrc).toContain('data-testid="active-call-banner"')
    expect(mainStageSrc).toContain('data-testid="active-call-join-btn"')
    expect(mainStageSrc).toContain('data-testid="active-call-expand-btn"')
    expect(mainStageSrc).toContain('@join-call="handleCallCardJoin"')
    expect(mainStageSrc).toContain('@open-meeting-note="handleCallCardOpenNote"')
    expect(inspectorDrawerSrc).toContain('@join-call="handleTopicJoinCall"')
    expect(appVueSrc).toContain('data-testid="incoming-call-banner"')
    expect(appVueSrc).toContain('data-testid="incoming-call-accept-btn"')
    expect(appVueSrc).toContain('data-testid="incoming-call-decline-btn"')
  })

  it('Wave 2B Fix #3: unified server-policy file transfer honors server_only / auto / direct_prefer with silent fallback and ZERO user-facing P2P jargon', async () => {
    resetStorageTransferPolicyForTest()
    session.saveAuth('tok_wave2b', 'ref_wave2b', 'usr_me')

    // Fetch policy from GET /api/v1/storage/transfer-policy
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/api/v1/storage/transfer-policy')) {
        return jsonResponse({ transfer_mode: 'auto', direct_threshold_mb: 20 })
      }
      return jsonResponse({})
    }) as unknown as typeof fetch

    const fetchedPolicy = await fetchStorageTransferPolicy(true)
    expect(fetchedPolicy).toEqual({ transfer_mode: 'auto', direct_threshold_mb: 20 })

    // Pure policy decision matrix
    const mb = 1024 * 1024
    expect(shouldAttemptDirectTransfer({ policy: { transfer_mode: 'server_only', direct_threshold_mb: 1 }, fileSize: 100 * mb, isDm: true, peerOnline: true })).toBe(false)
    expect(shouldAttemptDirectTransfer({ policy: { transfer_mode: 'auto', direct_threshold_mb: 20 }, fileSize: 5 * mb, isDm: true, peerOnline: true })).toBe(false)
    expect(shouldAttemptDirectTransfer({ policy: { transfer_mode: 'auto', direct_threshold_mb: 20 }, fileSize: 25 * mb, isDm: true, peerOnline: true })).toBe(true)
    expect(shouldAttemptDirectTransfer({ policy: { transfer_mode: 'auto', direct_threshold_mb: 20 }, fileSize: 25 * mb, isDm: false, peerOnline: true })).toBe(false)
    expect(shouldAttemptDirectTransfer({ policy: { transfer_mode: 'auto', direct_threshold_mb: 20 }, fileSize: 25 * mb, isDm: true, peerOnline: false })).toBe(false)
    expect(shouldAttemptDirectTransfer({ policy: { transfer_mode: 'direct_prefer', direct_threshold_mb: 20 }, fileSize: 1024, isDm: true, peerOnline: true })).toBe(true)
    expect(shouldAttemptDirectTransfer({ policy: { transfer_mode: 'direct_prefer', direct_threshold_mb: 20 }, fileSize: 1024, isDm: true, peerOnline: false })).toBe(false)

    // Dispatcher: server_only uploads directly without creating P2P queue entry
    const blobUploads: string[] = []
    const smallFile = new File([new Uint8Array([1, 2, 3, 4])], 'notes.txt', { type: 'text/plain' })
    const resServer = await dispatchUnifiedFileTransfer({
      file: smallFile,
      conversationId: 'cnv_dm',
      isDm: true,
      peerUserId: 'usr_bob',
      peerName: 'Bob',
      peerOnline: true,
      policy: { transfer_mode: 'server_only', direct_threshold_mb: 20 },
      uploadViaBlobStore: async (f) => {
        blobUploads.push(f.name)
      },
    })
    expect(resServer.mode).toBe('server')
    expect(blobUploads).toEqual(['notes.txt'])

    // Dispatcher: direct_prefer silently attempts direct transfer and automatically silently falls back to BlobStore when WS is offline
    const resDirect = await dispatchUnifiedFileTransfer({
      file: smallFile,
      conversationId: 'cnv_dm',
      isDm: true,
      peerUserId: 'usr_bob',
      peerName: 'Bob',
      peerOnline: true,
      policy: { transfer_mode: 'direct_prefer', direct_threshold_mb: 20 },
      uploadViaBlobStore: async (f) => {
        blobUploads.push(`fallback:${f.name}`)
      },
    })
    expect(resDirect.mode).toBe('direct_attempted')
    expect(blobUploads).toContain('fallback:notes.txt')
    expect(resDirect.transfer?.status).toBe('fallback_sent')

    // Static check: ZERO user-facing P2P entry points or jargon in MainStage, P2pTransferTray, App
    expect(mainStageSrc).not.toContain('p2p-enabled')
    expect(mainStageSrc).not.toContain('p2p-trigger')
    expect(mainStageSrc).not.toContain('P2P 直传')
    expect(appVueSrc).not.toContain('p2pPickerOpen')
    expect(appVueSrc).not.toContain('open-p2p-picker')
    expect(p2pTraySrc).not.toContain('P2P')
    expect(p2pTraySrc).not.toContain('DataChannel')
    expect(p2pTraySrc).not.toContain('WebRTC')
    expect(p2pTraySrc).not.toContain('BlobStore')
    expect(p2pTraySrc).not.toContain('手动切换')
    expect(p2pTraySrc).not.toContain('降级到云端')
    expect(p2pTraySrc).toContain('文件传输')
  })
})
