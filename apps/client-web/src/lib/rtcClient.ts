import { computed, ref, shallowRef } from 'vue'
import {
  WireChannel,
  WireOp,
  type IceServerDto,
  type MessageDto,
  type WorkItemDto,
} from '@denv/ui-core/generated/contracts.gen'
import { activeChannelEntry, getActiveBaseUrl, normalizeServerBaseUrl } from './channelRegistry'
import { deviceId, session } from './client'
import { onWireEvent, sendWireFrame } from './wireClient'

/**
 * Full WebRTC Voice/Video/Screen Share & AI Meeting Notes Client (`apps/client-web`).
 *
 * Supports:
 * - `builtin_pion`: Built-in Pion SFU (`sfu_join` / `offer` / `answer` / `ice_candidate` / `sfu_leave`)
 *   and 1v1 P2P Mesh signaling over `rtc.signal`.
 * - `livekit` & `external_sfu`: Authenticates via `/api/v1/rtc/rooms` & `/api/v1/rtc/rooms/{id}/token`
 *   and connects with the returned provider endpoint + HS256 JWT token.
 * - Full media controls: mic mute, camera toggle, screen share (`getDisplayMedia`), device switching,
 *   Picture-in-Picture (PiP), lightweight video background blur, and `AnalyserNode` audio level meter.
 * - First-class AI Meeting Notes pipeline: Browser STT (`SpeechRecognition`), audio clip STT upload,
 *   manual transcript notes, live `rtc.transcript_added` WS sync, 3-tier AI note generation,
 *   and publish-to-channel + WorkItem creation.
 * - Strict idempotent teardown of all `MediaStreamTrack`s, `RTCPeerConnection`, `AudioContext`,
 *   `requestAnimationFrame`, `SpeechRecognition`, and WebSocket handles on hangup/dispose.
 */

export type RtcProviderKind = 'builtin_pion' | 'livekit' | 'external_sfu'
export type RtcCallMode = 'audio' | 'video' | 'screen'
export type RtcCallPhase = 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'ended' | 'error'

export interface DerpServerConfig {
  region_id?: number
  region_code?: string
  region_name?: string
  host_name?: string
  port?: number
  stun_port?: number
  url?: string
}

export interface RtcPublicConfigDto {
  provider: RtcProviderKind
  endpoint?: string
  stun_servers: string[]
  turn_configured: boolean
  derp_servers?: DerpServerConfig[]
  ai_notes?: {
    enabled: boolean
    llm_configured: boolean
    stt_configured: boolean
    office_bridge_enabled: boolean
    active_tier: 'llm' | 'office_bridge' | 'offline_extractor'
  }
}

export interface RtcRoomParticipantDto {
  user_id: string
  display_name: string
  avatar_url?: string
  joined_at?: number
}

export interface RtcActiveCallRoomDto {
  room_id: string
  conversation_id: string
  mode: RtcCallMode
  meeting_id?: string
  initiator_user_id: string
  initiator_name: string
  participants: RtcRoomParticipantDto[]
  started_at: number
  status: 'active' | 'ended'
  call_message_id?: string
  duration_sec?: number
  note_id?: string
}

export interface RtcActiveRoomResponseDto {
  active: boolean
  room?: RtcActiveCallRoomDto
}

export interface RtcRoomSessionDto {
  room_id: string
  conversation_id: string
  ice_servers: IceServerDto[]
  participants: string[]
  provider?: RtcProviderKind
  endpoint?: string
  token?: string
  expires_at?: number
  derp_servers?: DerpServerConfig[]
  mode?: RtcCallMode
  meeting_id?: string
  call_message_id?: string
  room?: RtcActiveCallRoomDto
}

export interface RtcJoinRoomResponseDto {
  room: RtcActiveCallRoomDto
  room_id: string
  conversation_id: string
  provider?: RtcProviderKind
  endpoint?: string
  token?: string
  expires_at?: number
  ice_servers: IceServerDto[]
  derp_servers?: DerpServerConfig[]
}

export interface RtcLeaveRoomResponseDto {
  room: RtcActiveCallRoomDto
  ended: boolean
}

export interface IncomingRtcCallState {
  conversationId: string
  conversationTitle: string
  roomId: string
  mode: RtcCallMode
  meetingId?: string
  initiatorUserId: string
  initiatorName: string
  participants: RtcRoomParticipantDto[]
  startedAt: number
}

export interface RtcViewingMeetingNoteState {
  note: RtcMeetingNoteDto
  meetingTitle: string
  conversationId: string
}

export interface RtcTurnCredentialsDto {
  ice_servers: IceServerDto[]
  expires_at: number
  provider?: RtcProviderKind
  derp_servers?: DerpServerConfig[]
  nat_1to1_ips?: string[]
}

export interface RtcMeetingParticipantDto {
  user_id: string
  display_name: string
  segment_count?: number
  word_count?: number
}

export interface RtcMeetingDto {
  id: string
  room_id: string
  channel_id?: string
  conversation_id: string
  title?: string
  status?: string
  participants?: RtcMeetingParticipantDto[]
  started_at?: number
  ended_at?: number
  created_by?: string
}

export interface RtcTranscriptSegmentDto {
  id: string
  meeting_id: string
  seq?: number
  source: 'browser_stt' | 'stt_provider' | 'manual'
  speaker_id?: string
  speaker_name: string
  text: string
  language?: string
  start_ms: number
  end_ms: number
  created_at?: number
}

export interface RtcActionItemDto {
  title: string
  assignee_name?: string
  assignee_user_id?: string
  due_hint?: string
  work_item_id?: string
}

export interface RtcTimelineRefDto {
  segment_id?: string
  start_ms: number
  speaker_name: string
  label?: string
  excerpt: string
}

export interface RtcMeetingNoteDto {
  id: string
  meeting_id: string
  channel_id?: string
  conversation_id?: string
  version?: number
  generator_tier: 'llm' | 'office_bridge' | 'offline_extractor'
  generator_model?: string
  title: string
  summary: string
  decisions: string[]
  action_items: RtcActionItemDto[]
  participants: RtcMeetingParticipantDto[]
  timeline_refs: RtcTimelineRefDto[]
  markdown?: string
  published_message_id?: string
  published_at?: number
  created_work_item_ids?: string[]
  created_by?: string
  created_at?: number
  updated_at?: number
}

export interface RtcMeetingResponseDto {
  meeting: RtcMeetingDto
  segments: RtcTranscriptSegmentDto[]
  latest_note?: RtcMeetingNoteDto
}

export interface RtcConversationMeetingSummaryDto {
  meeting: RtcMeetingDto
  segment_count: number
  latest_note?: RtcMeetingNoteDto
  notes?: RtcMeetingNoteDto[]
}

export interface RtcRemoteParticipantStream {
  streamId: string
  peerId: string
  stream: MediaStream
}

export interface ActiveRtcCallState {
  roomId: string
  conversationId: string
  conversationTitle: string
  mode: RtcCallMode
  provider: RtcProviderKind
  endpoint?: string
  phase: RtcCallPhase
  startedAt: number
  participants: string[]
  sessionRef: string
  overlayMode: 'floating' | 'expanded' | 'collapsed'
}

// ---- REST helpers ----

function resolveRtcUrl(path: string): string {
  const base = normalizeServerBaseUrl(getActiveBaseUrl())
  return base ? `${base.replace(/\/+$/, '')}${path}` : path
}

async function rtcRequestJson<T>(
  path: string,
  options: { method?: string; body?: unknown; isFormData?: boolean } = {},
): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (session.accessToken) {
    headers.Authorization = `Bearer ${session.accessToken}`
  }
  const officialChannelId =
    activeChannelEntry.value?.hostMode === 'official' ? activeChannelEntry.value.channelId : ''
  if (officialChannelId) {
    headers['X-Channel-Id'] = officialChannelId
  }
  let body: BodyInit | undefined
  if (options.isFormData && options.body instanceof FormData) {
    body = options.body
  } else if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(options.body)
  }
  const res = await fetch(resolveRtcUrl(path), {
    method: options.method ?? 'GET',
    headers,
    body,
  })
  const text = await res.text()
  let parsed: unknown = null
  if (text.trim()) {
    try {
      parsed = JSON.parse(text)
    } catch {
      parsed = null
    }
  }
  if (!res.ok) {
    const errObj = parsed as { message?: string; detail?: string; error?: string; code?: string } | null
    const msg = errObj?.message || errObj?.detail || errObj?.error || `RTC request ${path} failed (${res.status})`
    const err = new Error(msg) as Error & { status?: number; code?: string }
    err.status = res.status
    err.code = errObj?.code
    throw err
  }
  return parsed as T
}

export function getRtcPublicConfig(): Promise<RtcPublicConfigDto> {
  return rtcRequestJson<RtcPublicConfigDto>('/api/v1/rtc/config')
}

export function getRtcTurnCredentials(): Promise<RtcTurnCredentialsDto> {
  return rtcRequestJson<RtcTurnCredentialsDto>('/api/v1/rtc/turn-credentials')
}

export function createRtcRoom(
  conversationId: string,
  mediaKind: 'audio' | 'audio_screen',
  mode?: RtcCallMode,
): Promise<RtcRoomSessionDto> {
  return rtcRequestJson<RtcRoomSessionDto>('/api/v1/rtc/rooms', {
    method: 'POST',
    body: {
      conversation_id: conversationId,
      media_kind: mediaKind,
      ...(mode ? { mode } : {}),
    },
  })
}

export function getActiveCallRoomApi(conversationId: string): Promise<RtcActiveRoomResponseDto> {
  if (!conversationId || conversationId.startsWith('dmc_')) {
    return Promise.resolve({ active: false })
  }
  return rtcRequestJson<RtcActiveRoomResponseDto>(
    `/api/v1/rtc/conversations/${encodeURIComponent(conversationId)}/active-room`,
  )
}

export function joinRtcRoomApi(
  roomId: string,
  payload: { conversation_id?: string; mode?: RtcCallMode } = {},
): Promise<RtcJoinRoomResponseDto> {
  return rtcRequestJson<RtcJoinRoomResponseDto>(
    `/api/v1/rtc/rooms/${encodeURIComponent(roomId)}/join`,
    { method: 'POST', body: payload },
  )
}

export function leaveRtcRoomApi(roomId: string): Promise<RtcLeaveRoomResponseDto> {
  return rtcRequestJson<RtcLeaveRoomResponseDto>(
    `/api/v1/rtc/rooms/${encodeURIComponent(roomId)}/leave`,
    { method: 'POST', body: {} },
  )
}

export function requestRtcRoomToken(
  roomId: string,
  conversationId?: string,
): Promise<RtcRoomSessionDto> {
  return rtcRequestJson<RtcRoomSessionDto>(`/api/v1/rtc/rooms/${encodeURIComponent(roomId)}/token`, {
    method: 'POST',
    body: conversationId ? { conversation_id: conversationId } : {},
  })
}

export function createOrGetRtcMeeting(
  roomId: string,
  payload: { conversation_id: string; title?: string; participants?: Array<{ user_id: string; display_name?: string }> },
): Promise<RtcMeetingResponseDto> {
  return rtcRequestJson<RtcMeetingResponseDto>(`/api/v1/rtc/rooms/${encodeURIComponent(roomId)}/meetings`, {
    method: 'POST',
    body: payload,
  })
}

export function getActiveRtcMeeting(roomId: string): Promise<RtcMeetingResponseDto> {
  return rtcRequestJson<RtcMeetingResponseDto>(`/api/v1/rtc/rooms/${encodeURIComponent(roomId)}/meetings/active`)
}

export function endRtcMeeting(meetingId: string): Promise<{ meeting: RtcMeetingDto }> {
  return rtcRequestJson<{ meeting: RtcMeetingDto }>(`/api/v1/rtc/meetings/${encodeURIComponent(meetingId)}/end`, {
    method: 'POST',
    body: {},
  })
}

export function appendRtcTranscript(
  meetingId: string,
  payload: {
    source?: 'browser_stt' | 'stt_provider' | 'manual'
    speaker_id?: string
    speaker_name?: string
    text: string
    language?: string
    start_ms?: number
    end_ms?: number
  },
): Promise<{ segment: RtcTranscriptSegmentDto }> {
  return rtcRequestJson<{ segment: RtcTranscriptSegmentDto }>(
    `/api/v1/rtc/meetings/${encodeURIComponent(meetingId)}/transcripts`,
    { method: 'POST', body: payload },
  )
}

export function transcribeRtcAudioClip(
  meetingId: string,
  audioBlob: Blob,
  opts: {
    fileName?: string
    speaker_id?: string
    speaker_name?: string
    language?: string
    start_ms?: number
    end_ms?: number
  } = {},
): Promise<{ segments: RtcTranscriptSegmentDto[]; text: string; provider_model: string }> {
  const form = new FormData()
  form.append('audio', audioBlob, opts.fileName || 'meeting-clip.webm')
  if (opts.speaker_id) form.append('speaker_id', opts.speaker_id)
  if (opts.speaker_name) form.append('speaker_name', opts.speaker_name)
  if (opts.language) form.append('language', opts.language)
  if (opts.start_ms !== undefined) form.append('start_ms', String(Math.max(0, Math.round(opts.start_ms))))
  if (opts.end_ms !== undefined) form.append('end_ms', String(Math.max(0, Math.round(opts.end_ms))))
  return rtcRequestJson(`/api/v1/rtc/meetings/${encodeURIComponent(meetingId)}/audio-transcribe`, {
    method: 'POST',
    body: form,
    isFormData: true,
  })
}

export function generateRtcMeetingNotes(
  meetingId: string,
  payload: {
    title?: string
    custom_prompt?: string
    language?: string
    prefer_tier?: 'auto' | 'llm' | 'office_bridge' | 'offline_extractor'
    companion_id?: string
  } = {},
): Promise<{ note: RtcMeetingNoteDto; fallback_reason?: string }> {
  return rtcRequestJson(`/api/v1/rtc/meetings/${encodeURIComponent(meetingId)}/notes/generate`, {
    method: 'POST',
    body: payload,
  })
}

export function publishRtcMeetingNotes(
  meetingId: string,
  payload: {
    note_id?: string
    create_work_items?: boolean
    action_item_indices?: number[]
  } = {},
): Promise<{ note: RtcMeetingNoteDto; message: MessageDto; work_items: WorkItemDto[] }> {
  return rtcRequestJson(`/api/v1/rtc/meetings/${encodeURIComponent(meetingId)}/notes/publish`, {
    method: 'POST',
    body: payload,
  })
}

export function listConversationRtcMeetings(
  conversationId: string,
): Promise<{ conversation_id: string; items: RtcConversationMeetingSummaryDto[] }> {
  return rtcRequestJson(`/api/v1/rtc/conversations/${encodeURIComponent(conversationId)}/meetings`)
}

// ---- Reactive Call & AI Meeting Notes State ----

export const activeRtcCall = ref<ActiveRtcCallState | null>(null)
export const rtcPublicConfig = ref<RtcPublicConfigDto | null>(null)
export const rtcLocalStream = shallowRef<MediaStream | null>(null)
export const rtcScreenStream = shallowRef<MediaStream | null>(null)
export const rtcRemoteStreams = shallowRef<RtcRemoteParticipantStream[]>([])
export const rtcMuted = ref(false)
export const rtcCameraEnabled = ref(false)
export const rtcScreenSharing = ref(false)
export const rtcBackgroundBlur = ref(false)
export const rtcPipActive = ref(false)
export const rtcAudioLevel = ref(0)
export const rtcDevices = ref<MediaDeviceInfo[]>([])
export const rtcSelectedAudioInput = ref('')
export const rtcSelectedVideoInput = ref('')
export const rtcError = ref<string | null>(null)
export const rtcBusy = ref(false)

export const rtcMeeting = ref<RtcMeetingDto | null>(null)
export const rtcTranscripts = ref<RtcTranscriptSegmentDto[]>([])
export const rtcLatestNote = ref<RtcMeetingNoteDto | null>(null)
export const rtcNoteFallbackReason = ref<string | null>(null)
export const rtcGeneratingNotes = ref(false)
export const rtcPublishingNotes = ref(false)
export const rtcSttActive = ref(false)
export const rtcSttInterimText = ref('')
export const rtcHistoricalMeetings = ref<RtcConversationMeetingSummaryDto[]>([])
export const activeRoomsByConversation = ref<Record<string, RtcActiveCallRoomDto>>({})
export const incomingRtcCall = ref<IncomingRtcCallState | null>(null)
export const viewingMeetingNote = ref<RtcViewingMeetingNoteState | null>(null)

export const isInRtcCall = computed(
  () => activeRtcCall.value !== null && activeRtcCall.value.phase !== 'idle' && activeRtcCall.value.phase !== 'ended',
)

// Internal runtime handles strictly cleaned up on hangup/dispose.
let peerConnection: RTCPeerConnection | null = null
let livekitSocket: WebSocket | null = null
let audioContext: AudioContext | null = null
let audioLevelRafId: number | null = null
let sttRecognition: {
  lang: string
  continuous: boolean
  interimResults: boolean
  onresult: ((event: unknown) => void) | null
  onerror: ((event: unknown) => void) | null
  onend: (() => void) | null
  start: () => void
  stop: () => void
  abort?: () => void
} | null = null
let pendingRemoteIceCandidates: RTCIceCandidateInit[] = []
let remoteDescReady = false
let wireListenersInstalled = false
let onPublishedCallback: ((message: MessageDto, workItems: WorkItemDto[]) => void) | null = null
let conversationMetaResolver: ((conversationId: string) => { title: string; kind: string } | null) | null = null

export function setRtcPublishedCallback(cb: (message: MessageDto, workItems: WorkItemDto[]) => void): void {
  onPublishedCallback = cb
}

export function setRtcConversationResolver(
  cb: (conversationId: string) => { title: string; kind: string } | null,
): void {
  conversationMetaResolver = cb
}

function isDmKind(kind: string | undefined): boolean {
  return kind === 'dm' || kind === 'member_dm'
}

export function applyRtcRoomState(raw: RtcActiveCallRoomDto | null | undefined): void {
  if (!raw || !raw.conversation_id || !raw.room_id) return
  const convId = raw.conversation_id
  const nextMap = { ...activeRoomsByConversation.value }

  if (raw.status === 'ended') {
    if (nextMap[convId]?.room_id === raw.room_id) {
      delete nextMap[convId]
      activeRoomsByConversation.value = nextMap
    }
    if (incomingRtcCall.value?.roomId === raw.room_id) {
      incomingRtcCall.value = null
    }
    return
  }

  nextMap[convId] = raw
  activeRoomsByConversation.value = nextMap

  if (activeRtcCall.value && activeRtcCall.value.roomId === raw.room_id) {
    activeRtcCall.value = {
      ...activeRtcCall.value,
      participants: (raw.participants ?? []).map((p) => p.user_id),
    }
  }

  const selfId = session.userId || ''
  const selfInRoom =
    (activeRtcCall.value?.roomId === raw.room_id && activeRtcCall.value.phase !== 'ended') ||
    (Boolean(selfId) && (raw.participants ?? []).some((p) => p.user_id === selfId))

  if (selfInRoom) {
    if (incomingRtcCall.value?.roomId === raw.room_id) {
      incomingRtcCall.value = null
    }
    return
  }

  const convMeta = conversationMetaResolver?.(convId) ?? null
  const isIncomingDm =
    isDmKind(convMeta?.kind) &&
    Boolean(raw.initiator_user_id) &&
    raw.initiator_user_id !== selfId

  if (isIncomingDm) {
    incomingRtcCall.value = {
      conversationId: convId,
      conversationTitle: convMeta?.title || raw.initiator_name || convId,
      roomId: raw.room_id,
      mode: raw.mode || 'audio',
      meetingId: raw.meeting_id,
      initiatorUserId: raw.initiator_user_id,
      initiatorName: raw.initiator_name || raw.initiator_user_id,
      participants: raw.participants ?? [],
      startedAt: raw.started_at || Date.now(),
    }
  }
}

export function declineIncomingRtcCall(): void {
  incomingRtcCall.value = null
}

export async function fetchActiveCallRoom(conversationId: string): Promise<RtcActiveCallRoomDto | null> {
  if (!conversationId || !session.accessToken) return null
  try {
    const res = await getActiveCallRoomApi(conversationId)
    if (res.active && res.room && res.room.status === 'active') {
      applyRtcRoomState(res.room)
      return res.room
    }
    if (activeRoomsByConversation.value[conversationId]) {
      const nextMap = { ...activeRoomsByConversation.value }
      delete nextMap[conversationId]
      activeRoomsByConversation.value = nextMap
    }
    if (incomingRtcCall.value?.conversationId === conversationId) {
      incomingRtcCall.value = null
    }
    return null
  } catch {
    return activeRoomsByConversation.value[conversationId] ?? null
  }
}

export async function openMeetingNoteById(
  conversationId: string,
  noteId?: string | null,
  meetingId?: string | null,
): Promise<RtcMeetingNoteDto | null> {
  if (!conversationId || !session.accessToken) return null
  try {
    const res = await listConversationRtcMeetings(conversationId)
    rtcHistoricalMeetings.value = res.items ?? []
    for (const entry of res.items ?? []) {
      if (noteId) {
        if (entry.latest_note?.id === noteId) {
          viewingMeetingNote.value = {
            note: entry.latest_note,
            meetingTitle: entry.meeting?.title || entry.latest_note.title,
            conversationId,
          }
          return entry.latest_note
        }
        const matched = entry.notes?.find((n) => n.id === noteId)
        if (matched) {
          viewingMeetingNote.value = {
            note: matched,
            meetingTitle: entry.meeting?.title || matched.title,
            conversationId,
          }
          return matched
        }
      }
      if (meetingId && entry.meeting?.id === meetingId && entry.latest_note) {
        viewingMeetingNote.value = {
          note: entry.latest_note,
          meetingTitle: entry.meeting?.title || entry.latest_note.title,
          conversationId,
        }
        return entry.latest_note
      }
    }
    const fallbackEntry = (res.items ?? []).find((e) => e.latest_note)
    if (fallbackEntry?.latest_note) {
      viewingMeetingNote.value = {
        note: fallbackEntry.latest_note,
        meetingTitle: fallbackEntry.meeting?.title || fallbackEntry.latest_note.title,
        conversationId,
      }
      return fallbackEntry.latest_note
    }
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
  }
  return null
}

export function closeViewingMeetingNote(): void {
  viewingMeetingNote.value = null
}

export function resetRtcDiscoveryState(): void {
  activeRoomsByConversation.value = {}
  incomingRtcCall.value = null
  viewingMeetingNote.value = null
}

function stopStreamTracks(stream: MediaStream | null): void {
  if (!stream) return
  for (const track of stream.getTracks()) {
    try {
      track.onended = null
      track.stop()
    } catch {
      // Ignore track stop errors
    }
  }
}

function stopAudioLevelMeter(): void {
  if (audioLevelRafId !== null && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(audioLevelRafId)
  }
  audioLevelRafId = null
  rtcAudioLevel.value = 0
  if (audioContext) {
    const ctx = audioContext
    audioContext = null
    try {
      if (ctx.state !== 'closed') {
        void ctx.close()
      }
    } catch {
      // Ignore
    }
  }
}

function startAudioLevelMeter(stream: MediaStream): void {
  stopAudioLevelMeter()
  const scope = (typeof window !== 'undefined' ? window : globalThis) as unknown as {
    AudioContext?: typeof AudioContext
    webkitAudioContext?: typeof AudioContext
  }
  const AudioCtx = scope.AudioContext || scope.webkitAudioContext
  if (!AudioCtx || stream.getAudioTracks().length === 0) return

  try {
    const ctx = new AudioCtx()
    audioContext = ctx
    const source = ctx.createMediaStreamSource(stream)
    const analyser = ctx.createAnalyser()
    analyser.fftSize = 256
    source.connect(analyser)
    const data = new Uint8Array(analyser.frequencyBinCount)

    const sample = () => {
      if (!audioContext || audioContext !== ctx) return
      analyser.getByteTimeDomainData(data)
      let sum = 0
      for (let i = 0; i < data.length; i += 1) {
        const v = (data[i]! - 128) / 128
        sum += v * v
      }
      const rms = Math.sqrt(sum / Math.max(1, data.length))
      rtcAudioLevel.value = rtcMuted.value ? 0 : Math.min(100, Math.round(rms * 240))
      if (typeof requestAnimationFrame === 'function') {
        audioLevelRafId = requestAnimationFrame(sample)
      }
    }
    if (typeof requestAnimationFrame === 'function') {
      audioLevelRafId = requestAnimationFrame(sample)
    }
  } catch {
    stopAudioLevelMeter()
  }
}

export async function refreshRtcDevices(): Promise<MediaDeviceInfo[]> {
  if (typeof navigator === 'undefined' || !navigator.mediaDevices?.enumerateDevices) {
    rtcDevices.value = []
    return []
  }
  try {
    const list = await navigator.mediaDevices.enumerateDevices()
    rtcDevices.value = list
    if (!rtcSelectedAudioInput.value) {
      const mic = list.find((d) => d.kind === 'audioinput')
      if (mic) rtcSelectedAudioInput.value = mic.deviceId
    }
    if (!rtcSelectedVideoInput.value) {
      const cam = list.find((d) => d.kind === 'videoinput')
      if (cam) rtcSelectedVideoInput.value = cam.deviceId
    }
    return list
  } catch {
    return rtcDevices.value
  }
}

function mapIceServers(servers: IceServerDto[] | undefined): RTCIceServer[] {
  if (!servers || servers.length === 0) {
    return [{ urls: ['stun:stun.l.google.com:19302'] }]
  }
  return servers.map((s) => ({
    urls: s.urls,
    ...(s.username ? { username: s.username } : {}),
    ...(s.credential ? { credential: s.credential } : {}),
  }))
}

async function sendRtcWireSignal(payload: Record<string, unknown>): Promise<boolean> {
  const sent = await sendWireFrame(WireChannel.Signal, WireOp.RtcSignal, payload)
  if (!sent) {
    rtcError.value = 'Live signaling unavailable'
    if (activeRtcCall.value) activeRtcCall.value = { ...activeRtcCall.value, phase: 'error' }
  }
  return sent
}

function attachPeerConnection(
  room: RtcRoomSessionDto,
  sessionRef: string,
  localStream: MediaStream | null,
  screenStream: MediaStream | null,
): RTCPeerConnection | null {
  if (typeof RTCPeerConnection === 'undefined') return null
  const pc = new RTCPeerConnection({ iceServers: mapIceServers(room.ice_servers) })
  peerConnection = pc
  remoteDescReady = false
  pendingRemoteIceCandidates = []

  if (localStream) {
    for (const track of localStream.getTracks()) {
      pc.addTrack(track, localStream)
    }
  }
  if (screenStream) {
    for (const track of screenStream.getTracks()) {
      pc.addTrack(track, screenStream)
    }
  }

  pc.onicecandidate = (event) => {
    if (!event.candidate || !activeRtcCall.value) return
    sendRtcWireSignal({
      kind: 'ice_candidate',
      session_ref: sessionRef,
      room_id: room.room_id,
      conversation_id: room.conversation_id,
      candidate: {
        candidate: event.candidate.candidate,
        sdp_mid: event.candidate.sdpMid ?? undefined,
        sdp_mline_index: event.candidate.sdpMLineIndex ?? undefined,
      },
    })
  }

  pc.ontrack = (event) => {
    const stream = event.streams?.[0] ?? new MediaStream([event.track])
    const streamId = stream.id || `remote_${Date.now()}`
    const existingIdx = rtcRemoteStreams.value.findIndex((r) => r.streamId === streamId)
    if (existingIdx < 0) {
      rtcRemoteStreams.value = [
        ...rtcRemoteStreams.value,
        { streamId, peerId: streamId, stream },
      ]
    }
    event.track.onended = () => {
      const remaining = stream.getTracks().filter((t) => t.readyState === 'live')
      if (remaining.length === 0) {
        rtcRemoteStreams.value = rtcRemoteStreams.value.filter((r) => r.streamId !== streamId)
      }
    }
  }

  pc.onconnectionstatechange = () => {
    if (!activeRtcCall.value) return
    if (pc.connectionState === 'connected') {
      activeRtcCall.value = { ...activeRtcCall.value, phase: 'connected' }
    } else if (pc.connectionState === 'disconnected') {
      activeRtcCall.value = { ...activeRtcCall.value, phase: 'reconnecting' }
    } else if (pc.connectionState === 'failed') {
      activeRtcCall.value = { ...activeRtcCall.value, phase: 'error' }
      rtcError.value = 'WebRTC connection failed'
    }
  }

  return pc
}

function connectLiveKitAdapter(endpoint: string, token: string): void {
  if (!endpoint || !token || typeof WebSocket === 'undefined') return
  try {
    const base = endpoint.replace(/^http:/i, 'ws:').replace(/^https:/i, 'wss:').replace(/\/+$/, '')
    const url = `${base}/rtc?access_token=${encodeURIComponent(token)}&auto_subscribe=1&sdk=js&protocol=15`
    const ws = new WebSocket(url)
    livekitSocket = ws
    ws.onopen = () => {
      if (livekitSocket === ws && activeRtcCall.value) {
        activeRtcCall.value = { ...activeRtcCall.value, phase: 'connected' }
      }
    }
    ws.onerror = () => {
      // Keep local preview + AI meeting notes usable even if external LiveKit cluster isn't reachable.
    }
    ws.onclose = () => {
      if (livekitSocket === ws) livekitSocket = null
    }
  } catch {
    // Non-fatal
  }
}

export function ensureRtcWireListeners(): void {
  if (wireListenersInstalled) return
  wireListenersInstalled = true

  onWireEvent(WireOp.RtcSignal, (_op, raw) => {
    if (!raw || typeof raw !== 'object' || !peerConnection || !activeRtcCall.value) return
    const sig = raw as {
      kind?: string
      room_id?: string
      session_ref?: string
      sdp?: string
      candidate?: { candidate: string; sdp_mid?: string; sdp_mline_index?: number }
      from_user_id?: string
    }
    if (sig.room_id && sig.room_id !== activeRtcCall.value.roomId) return
    const pc = peerConnection

    if (sig.kind === 'offer' && sig.sdp) {
      void (async () => {
        try {
          await pc.setRemoteDescription({ type: 'offer', sdp: sig.sdp })
          remoteDescReady = true
          const queued = pendingRemoteIceCandidates
          pendingRemoteIceCandidates = []
          for (const c of queued) {
            await pc.addIceCandidate(c).catch(() => {})
          }
          const answer = await pc.createAnswer()
          await pc.setLocalDescription(answer)
          sendRtcWireSignal({
            kind: 'answer',
            session_ref: activeRtcCall.value?.sessionRef || sig.session_ref || '',
            room_id: activeRtcCall.value?.roomId,
            conversation_id: activeRtcCall.value?.conversationId,
            sdp: answer.sdp,
          })
        } catch {
          // Ignore renegotiation race
        }
      })()
      return
    }

    if (sig.kind === 'answer' && sig.sdp) {
      void (async () => {
        try {
          await pc.setRemoteDescription({ type: 'answer', sdp: sig.sdp })
          remoteDescReady = true
          const queued = pendingRemoteIceCandidates
          pendingRemoteIceCandidates = []
          for (const c of queued) {
            await pc.addIceCandidate(c).catch(() => {})
          }
          if (activeRtcCall.value) {
            activeRtcCall.value = { ...activeRtcCall.value, phase: 'connected' }
          }
        } catch {
          // Ignore
        }
      })()
      return
    }

    if (sig.kind === 'ice_candidate' && sig.candidate) {
      const init: RTCIceCandidateInit = {
        candidate: sig.candidate.candidate,
        sdpMid: sig.candidate.sdp_mid ?? null,
        sdpMLineIndex: sig.candidate.sdp_mline_index ?? null,
      }
      if (remoteDescReady) {
        void pc.addIceCandidate(init).catch(() => {})
      } else {
        pendingRemoteIceCandidates.push(init)
      }
    }
  })

  onWireEvent('rtc.transcript_added', (_op, raw) => {
    if (!raw || typeof raw !== 'object') return
    const payload = raw as {
      meeting_id?: string
      segment?: RtcTranscriptSegmentDto
    }
    if (!payload.segment) return
    if (rtcMeeting.value && payload.meeting_id && payload.meeting_id !== rtcMeeting.value.id) return
    upsertTranscriptSegment(payload.segment)
  })

  onWireEvent('rtc.room_state', (_op, raw) => {
    if (!raw || typeof raw !== 'object') return
    const candidate = (raw as { room?: RtcActiveCallRoomDto }).room ?? (raw as RtcActiveCallRoomDto)
    applyRtcRoomState(candidate)
  })
}

function upsertTranscriptSegment(seg: RtcTranscriptSegmentDto): void {
  const idx = rtcTranscripts.value.findIndex((s) => s.id === seg.id)
  if (idx >= 0) {
    rtcTranscripts.value = rtcTranscripts.value.map((s, i) => (i === idx ? seg : s))
  } else {
    rtcTranscripts.value = [...rtcTranscripts.value, seg]
  }
}

async function connectMediaAndSessionForRoom(params: {
  room: RtcRoomSessionDto
  conversationId: string
  conversationTitle: string
  mode: RtcCallMode
  selfUserId?: string
  selfDisplayName?: string
  joiningExisting?: boolean
}): Promise<boolean> {
  const { room } = params
  const provider: RtcProviderKind = room.provider ?? 'builtin_pion'
  const sessionRef = `rtcs_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`

  if (room.room) {
    applyRtcRoomState(room.room)
  }

  // Acquire local audio / video stream gracefully (degrade cleanly if camera/mic unavailable)
  let localStream: MediaStream | null = null
  if (typeof navigator !== 'undefined' && navigator.mediaDevices?.getUserMedia) {
    try {
      localStream = await navigator.mediaDevices.getUserMedia({
        audio: rtcSelectedAudioInput.value
          ? { deviceId: { ideal: rtcSelectedAudioInput.value } }
          : true,
        video:
          params.mode === 'video'
            ? rtcSelectedVideoInput.value
              ? { deviceId: { ideal: rtcSelectedVideoInput.value } }
              : true
            : false,
      })
    } catch (mediaErr: unknown) {
      if (params.mode === 'video') {
        try {
          localStream = await navigator.mediaDevices.getUserMedia({ audio: true, video: false })
        } catch {
          rtcError.value = mediaErr instanceof Error ? mediaErr.message : 'Microphone unavailable'
        }
      } else {
        rtcError.value = mediaErr instanceof Error ? mediaErr.message : 'Microphone unavailable'
      }
    }
  }

  let screenStream: MediaStream | null = null
  if (
    !params.joiningExisting &&
    params.mode === 'screen' &&
    typeof navigator !== 'undefined' &&
    navigator.mediaDevices?.getDisplayMedia
  ) {
    try {
      screenStream = await navigator.mediaDevices.getDisplayMedia({ video: true, audio: false })
    } catch (screenErr: unknown) {
      rtcError.value = screenErr instanceof Error ? screenErr.message : 'Screen share cancelled'
    }
  }

  rtcLocalStream.value = localStream
  rtcScreenStream.value = screenStream
  rtcMuted.value = false
  rtcCameraEnabled.value = Boolean(localStream && localStream.getVideoTracks().length > 0)
  rtcScreenSharing.value = Boolean(screenStream && screenStream.getVideoTracks().length > 0)

  if (screenStream) {
    for (const track of screenStream.getVideoTracks()) {
      track.onended = () => {
        stopScreenShare()
      }
    }
  }

  if (localStream) {
    startAudioLevelMeter(localStream)
  }

  activeRtcCall.value = {
    roomId: room.room_id,
    conversationId: params.conversationId,
    conversationTitle: params.conversationTitle,
    mode: params.mode,
    provider,
    endpoint: room.endpoint,
    phase: 'connecting',
    startedAt: room.room?.started_at || Date.now(),
    participants:
      room.room?.participants?.map((p) => p.user_id) ??
      room.participants ??
      [],
    sessionRef,
    overlayMode: 'floating',
  }

  if (incomingRtcCall.value?.roomId === room.room_id) {
    incomingRtcCall.value = null
  }

  if (provider === 'livekit' && room.endpoint && room.token) {
    connectLiveKitAdapter(room.endpoint, room.token)
  } else if (provider === 'external_sfu' && room.endpoint) {
    activeRtcCall.value = { ...activeRtcCall.value, phase: 'connected' }
  } else {
    const pc = attachPeerConnection(room, sessionRef, localStream, screenStream)
    if (pc) {
      const joined = await sendRtcWireSignal({
        kind: 'sfu_join',
        session_ref: sessionRef,
        room_id: room.room_id,
        conversation_id: params.conversationId,
      })
      if (!joined) throw new Error('Live signaling unavailable')
      try {
        const offer = await pc.createOffer()
        await pc.setLocalDescription(offer)
        const sent = await sendRtcWireSignal({
          kind: 'offer',
          session_ref: sessionRef,
          room_id: room.room_id,
          conversation_id: params.conversationId,
          sdp: offer.sdp,
        })
        if (!sent) throw new Error('Live signaling unavailable')
        if (activeRtcCall.value) {
          activeRtcCall.value = { ...activeRtcCall.value, phase: 'connected' }
        }
      } catch (err) {
        rtcError.value = err instanceof Error ? err.message : String(err)
        if (activeRtcCall.value) activeRtcCall.value = { ...activeRtcCall.value, phase: 'error' }
        throw err
      }
    } else if (activeRtcCall.value) {
      activeRtcCall.value = { ...activeRtcCall.value, phase: 'connected' }
    }
  }

  void refreshRtcDevices()
  void getRtcPublicConfig()
    .then((cfg) => {
      rtcPublicConfig.value = cfg
    })
    .catch(() => {})

  // Automatically initialize or join the shared AI Meeting Notes session for this call room
  try {
    let meetingRes: RtcMeetingResponseDto | null = null
    if (params.joiningExisting) {
      meetingRes = await getActiveRtcMeeting(room.room_id).catch(() => null)
    }
    if (!meetingRes) {
      meetingRes = await createOrGetRtcMeeting(room.room_id, {
        conversation_id: params.conversationId,
        title: `${params.conversationTitle} 会议`,
        participants: params.selfUserId
          ? [{ user_id: params.selfUserId, display_name: params.selfDisplayName || params.selfUserId }]
          : undefined,
      })
    }
    rtcMeeting.value = meetingRes.meeting
    rtcTranscripts.value = meetingRes.segments ?? []
    rtcLatestNote.value = meetingRes.latest_note ?? null
  } catch {
    // Non-fatal if meeting notes service is unavailable on older server
  }

  return true
}

export async function startRtcCall(params: {
  conversationId: string
  conversationTitle: string
  mode: RtcCallMode
  selfUserId?: string
  selfDisplayName?: string
}): Promise<boolean> {
  ensureRtcWireListeners()
  if (activeRtcCall.value && activeRtcCall.value.phase !== 'ended') {
    await hangupRtcCall()
  }

  rtcBusy.value = true
  rtcError.value = null
  rtcTranscripts.value = []
  rtcLatestNote.value = null
  rtcNoteFallbackReason.value = null
  rtcMeeting.value = null

  try {
    const mediaKind: 'audio' | 'audio_screen' = params.mode === 'audio' ? 'audio' : 'audio_screen'
    const room = await createRtcRoom(params.conversationId, mediaKind, params.mode)
    return await connectMediaAndSessionForRoom({
      room,
      conversationId: params.conversationId,
      conversationTitle: params.conversationTitle,
      mode: params.mode,
      selfUserId: params.selfUserId,
      selfDisplayName: params.selfDisplayName,
      joiningExisting: false,
    })
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
    return false
  } finally {
    rtcBusy.value = false
  }
}

export async function joinRtcCall(params: {
  roomId: string
  conversationId: string
  conversationTitle?: string
  mode?: RtcCallMode
  meetingId?: string | null
  selfUserId?: string
  selfDisplayName?: string
}): Promise<boolean> {
  ensureRtcWireListeners()
  if (activeRtcCall.value && activeRtcCall.value.roomId === params.roomId && activeRtcCall.value.phase !== 'ended') {
    setRtcOverlayMode('floating')
    return true
  }
  if (activeRtcCall.value && activeRtcCall.value.phase !== 'ended') {
    await hangupRtcCall()
  }

  rtcBusy.value = true
  rtcError.value = null
  rtcTranscripts.value = []
  rtcLatestNote.value = null
  rtcNoteFallbackReason.value = null
  rtcMeeting.value = null
  if (incomingRtcCall.value?.roomId === params.roomId) {
    incomingRtcCall.value = null
  }

  try {
    const joined = await joinRtcRoomApi(params.roomId, {
      conversation_id: params.conversationId,
      mode: params.mode,
    })
    const convMeta = conversationMetaResolver?.(params.conversationId)
    const effectiveMode: RtcCallMode = joined.room?.mode ?? params.mode ?? 'audio'
    const sessionDto: RtcRoomSessionDto = {
      room_id: joined.room_id || params.roomId,
      conversation_id: joined.conversation_id || params.conversationId,
      ice_servers: joined.ice_servers ?? [],
      participants: (joined.room?.participants ?? []).map((p) => p.user_id),
      provider: joined.provider,
      endpoint: joined.endpoint,
      token: joined.token,
      expires_at: joined.expires_at,
      derp_servers: joined.derp_servers,
      mode: effectiveMode,
      meeting_id: joined.room?.meeting_id ?? params.meetingId ?? undefined,
      room: joined.room,
    }
    return await connectMediaAndSessionForRoom({
      room: sessionDto,
      conversationId: sessionDto.conversation_id,
      conversationTitle:
        params.conversationTitle || convMeta?.title || joined.room?.initiator_name || sessionDto.conversation_id,
      mode: effectiveMode,
      selfUserId: params.selfUserId,
      selfDisplayName: params.selfDisplayName,
      joiningExisting: true,
    })
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
    return false
  } finally {
    rtcBusy.value = false
  }
}

export function toggleRtcMute(): boolean {
  const next = !rtcMuted.value
  rtcMuted.value = next
  if (rtcLocalStream.value) {
    for (const track of rtcLocalStream.value.getAudioTracks()) {
      track.enabled = !next
    }
  }
  if (next) rtcAudioLevel.value = 0
  return next
}

export async function toggleRtcCamera(): Promise<boolean> {
  const next = !rtcCameraEnabled.value
  if (!next) {
    if (rtcLocalStream.value) {
      for (const track of rtcLocalStream.value.getVideoTracks()) {
        track.stop()
        rtcLocalStream.value.removeTrack(track)
      }
    }
    rtcCameraEnabled.value = false
    return false
  }

  if (typeof navigator === 'undefined' || !navigator.mediaDevices?.getUserMedia) {
    rtcError.value = 'Camera unavailable'
    return false
  }
  try {
    const camStream = await navigator.mediaDevices.getUserMedia({
      video: rtcSelectedVideoInput.value ? { deviceId: { ideal: rtcSelectedVideoInput.value } } : true,
    })
    const videoTrack = camStream.getVideoTracks()[0]
    if (!videoTrack) return false
    if (!rtcLocalStream.value) {
      rtcLocalStream.value = new MediaStream([videoTrack])
    } else {
      rtcLocalStream.value.addTrack(videoTrack)
    }
    if (peerConnection) {
      const videoSender = peerConnection.getSenders().find((s) => s.track?.kind === 'video')
      if (videoSender) {
        await videoSender.replaceTrack(videoTrack)
      } else {
        peerConnection.addTrack(videoTrack, rtcLocalStream.value)
      }
    }
    rtcCameraEnabled.value = true
    return true
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
    return false
  }
}

export function stopScreenShare(): void {
  if (rtcScreenStream.value) {
    const tracks = rtcScreenStream.value.getTracks()
    if (peerConnection) {
      for (const sender of peerConnection.getSenders()) {
        if (sender.track && tracks.includes(sender.track)) {
          try {
            peerConnection.removeTrack(sender)
          } catch {
            // Ignore
          }
        }
      }
    }
    stopStreamTracks(rtcScreenStream.value)
    rtcScreenStream.value = null
  }
  rtcScreenSharing.value = false
}

export async function toggleRtcScreenShare(): Promise<boolean> {
  if (rtcScreenSharing.value) {
    stopScreenShare()
    return false
  }
  if (typeof navigator === 'undefined' || !navigator.mediaDevices?.getDisplayMedia) {
    rtcError.value = 'Screen sharing is not supported in this browser'
    return false
  }
  try {
    const stream = await navigator.mediaDevices.getDisplayMedia({ video: true, audio: false })
    rtcScreenStream.value = stream
    rtcScreenSharing.value = true
    for (const track of stream.getTracks()) {
      track.onended = () => stopScreenShare()
      if (peerConnection) {
        peerConnection.addTrack(track, stream)
      }
    }
    return true
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
    return false
  }
}

export async function switchRtcAudioInput(deviceIdValue: string): Promise<void> {
  rtcSelectedAudioInput.value = deviceIdValue
  if (!activeRtcCall.value || typeof navigator === 'undefined' || !navigator.mediaDevices?.getUserMedia) return
  try {
    const nextAudio = await navigator.mediaDevices.getUserMedia({
      audio: { deviceId: { exact: deviceIdValue } },
    })
    const newTrack = nextAudio.getAudioTracks()[0]
    if (!newTrack) return
    newTrack.enabled = !rtcMuted.value
    if (rtcLocalStream.value) {
      for (const old of rtcLocalStream.value.getAudioTracks()) {
        old.stop()
        rtcLocalStream.value.removeTrack(old)
      }
      rtcLocalStream.value.addTrack(newTrack)
    } else {
      rtcLocalStream.value = new MediaStream([newTrack])
    }
    if (peerConnection) {
      const sender = peerConnection.getSenders().find((s) => s.track?.kind === 'audio')
      if (sender) await sender.replaceTrack(newTrack)
      else peerConnection.addTrack(newTrack, rtcLocalStream.value)
    }
    startAudioLevelMeter(rtcLocalStream.value)
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
  }
}

export async function switchRtcVideoInput(deviceIdValue: string): Promise<void> {
  rtcSelectedVideoInput.value = deviceIdValue
  if (!rtcCameraEnabled.value || typeof navigator === 'undefined' || !navigator.mediaDevices?.getUserMedia) return
  try {
    const nextCam = await navigator.mediaDevices.getUserMedia({
      video: { deviceId: { exact: deviceIdValue } },
    })
    const newTrack = nextCam.getVideoTracks()[0]
    if (!newTrack) return
    if (rtcLocalStream.value) {
      for (const old of rtcLocalStream.value.getVideoTracks()) {
        old.stop()
        rtcLocalStream.value.removeTrack(old)
      }
      rtcLocalStream.value.addTrack(newTrack)
    } else {
      rtcLocalStream.value = new MediaStream([newTrack])
    }
    if (peerConnection) {
      const sender = peerConnection.getSenders().find((s) => s.track?.kind === 'video')
      if (sender) await sender.replaceTrack(newTrack)
      else peerConnection.addTrack(newTrack, rtcLocalStream.value)
    }
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
  }
}

export function toggleRtcBackgroundBlur(): boolean {
  rtcBackgroundBlur.value = !rtcBackgroundBlur.value
  return rtcBackgroundBlur.value
}

export async function toggleRtcPictureInPicture(videoEl: HTMLVideoElement | null): Promise<boolean> {
  if (typeof document === 'undefined') return false
  try {
    if (document.pictureInPictureElement) {
      await document.exitPictureInPicture()
      rtcPipActive.value = false
      return false
    }
    if (videoEl && typeof videoEl.requestPictureInPicture === 'function') {
      await videoEl.requestPictureInPicture()
      rtcPipActive.value = true
      return true
    }
  } catch {
    // Browser may block PiP if stream not yet playing
  }
  return rtcPipActive.value
}

export function setRtcOverlayMode(mode: 'floating' | 'expanded' | 'collapsed'): void {
  if (!activeRtcCall.value) return
  activeRtcCall.value = { ...activeRtcCall.value, overlayMode: mode }
}

// ---- Browser STT & AI Meeting Notes Actions ----

export function isBrowserSttSupported(): boolean {
  if (typeof window === 'undefined') return false
  const win = window as unknown as {
    SpeechRecognition?: unknown
    webkitSpeechRecognition?: unknown
  }
  return Boolean(win.SpeechRecognition || win.webkitSpeechRecognition)
}

export function stopBrowserStt(): void {
  if (sttRecognition) {
    const rec = sttRecognition
    sttRecognition = null
    try {
      rec.onresult = null
      rec.onerror = null
      rec.onend = null
      rec.stop()
    } catch {
      // Ignore
    }
  }
  rtcSttActive.value = false
  rtcSttInterimText.value = ''
}

export function startBrowserStt(opts: {
  speakerId?: string
  speakerName?: string
  language?: string
} = {}): boolean {
  if (typeof window === 'undefined') return false
  const win = window as unknown as {
    SpeechRecognition?: new () => NonNullable<typeof sttRecognition>
    webkitSpeechRecognition?: new () => NonNullable<typeof sttRecognition>
  }
  const Ctor = win.SpeechRecognition || win.webkitSpeechRecognition
  if (!Ctor) {
    rtcError.value = 'Browser SpeechRecognition is unavailable; use audio clip STT or manual note input.'
    return false
  }
  stopBrowserStt()
  const rec = new Ctor()
  rec.lang = opts.language || 'zh-CN'
  rec.continuous = true
  rec.interimResults = true
  sttRecognition = rec

  const callStart = activeRtcCall.value?.startedAt ?? Date.now()

  rec.onresult = (rawEvent: unknown) => {
    const ev = rawEvent as {
      resultIndex?: number
      results?: ArrayLike<{
        isFinal?: boolean
        0?: { transcript?: string }
      }>
    }
    if (!ev.results) return
    let interim = ''
    for (let i = ev.resultIndex ?? 0; i < ev.results.length; i += 1) {
      const item = ev.results[i]
      const text = item?.[0]?.transcript?.trim() ?? ''
      if (!text) continue
      if (item?.isFinal) {
        const now = Date.now()
        const endMs = Math.max(0, now - callStart)
        const startMs = Math.max(0, endMs - 2500)
        void addTranscriptSegment({
          source: 'browser_stt',
          speakerId: opts.speakerId,
          speakerName: opts.speakerName || 'Me',
          text,
          language: rec.lang,
          startMs,
          endMs,
        })
      } else {
        interim += text
      }
    }
    rtcSttInterimText.value = interim
  }

  rec.onerror = () => {
    rtcSttActive.value = false
  }

  rec.onend = () => {
    if (sttRecognition === rec && rtcSttActive.value) {
      try {
        rec.start()
      } catch {
        rtcSttActive.value = false
      }
    }
  }

  try {
    rec.start()
    rtcSttActive.value = true
    return true
  } catch (err: unknown) {
    stopBrowserStt()
    rtcError.value = err instanceof Error ? err.message : String(err)
    return false
  }
}

export async function addTranscriptSegment(params: {
  source: 'browser_stt' | 'stt_provider' | 'manual'
  speakerId?: string
  speakerName: string
  text: string
  language?: string
  startMs?: number
  endMs?: number
}): Promise<RtcTranscriptSegmentDto | null> {
  const clean = params.text.trim()
  if (!clean) return null
  const now = Date.now()
  const callStart = activeRtcCall.value?.startedAt ?? now
  const startMs = params.startMs ?? Math.max(0, now - callStart)
  const endMs = params.endMs ?? startMs + 1000

  if (rtcMeeting.value?.id) {
    try {
      const res = await appendRtcTranscript(rtcMeeting.value.id, {
        source: params.source,
        speaker_id: params.speakerId,
        speaker_name: params.speakerName,
        text: clean,
        language: params.language,
        start_ms: startMs,
        end_ms: endMs,
      })
      if (res.segment) {
        upsertTranscriptSegment(res.segment)
        return res.segment
      }
    } catch (err: unknown) {
      rtcError.value = err instanceof Error ? err.message : String(err)
    }
  }

  const localSeg: RtcTranscriptSegmentDto = {
    id: `seg_local_${now}_${Math.random().toString(36).slice(2, 6)}`,
    meeting_id: rtcMeeting.value?.id ?? 'local',
    source: params.source,
    speaker_id: params.speakerId,
    speaker_name: params.speakerName,
    text: clean,
    language: params.language,
    start_ms: startMs,
    end_ms: endMs,
    created_at: now,
  }
  upsertTranscriptSegment(localSeg)
  return localSeg
}

export async function uploadAudioClipForTranscription(
  blob: Blob,
  opts: { fileName?: string; speakerId?: string; speakerName?: string; language?: string } = {},
): Promise<RtcTranscriptSegmentDto[]> {
  if (!rtcMeeting.value?.id) {
    throw new Error('No active meeting session')
  }
  const now = Date.now()
  const callStart = activeRtcCall.value?.startedAt ?? now
  const res = await transcribeRtcAudioClip(rtcMeeting.value.id, blob, {
    fileName: opts.fileName,
    speaker_id: opts.speakerId,
    speaker_name: opts.speakerName,
    language: opts.language,
    start_ms: Math.max(0, now - callStart),
    end_ms: Math.max(1000, now - callStart + 2000),
  })
  const segs = res.segments ?? []
  for (const s of segs) upsertTranscriptSegment(s)
  return segs
}

export async function triggerGenerateMeetingNotes(opts: {
  title?: string
  preferTier?: 'auto' | 'llm' | 'office_bridge' | 'offline_extractor'
  language?: string
} = {}): Promise<RtcMeetingNoteDto | null> {
  if (!rtcMeeting.value?.id) return null
  rtcGeneratingNotes.value = true
  rtcError.value = null
  try {
    const res = await generateRtcMeetingNotes(rtcMeeting.value.id, {
      title: opts.title,
      prefer_tier: opts.preferTier ?? 'auto',
      language: opts.language,
    })
    rtcLatestNote.value = res.note
    rtcNoteFallbackReason.value = res.fallback_reason ?? null
    return res.note
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
    return null
  } finally {
    rtcGeneratingNotes.value = false
  }
}

export async function triggerPublishMeetingNotes(opts: {
  createWorkItems?: boolean
  actionItemIndices?: number[]
} = {}): Promise<{ note: RtcMeetingNoteDto; message: MessageDto; work_items: WorkItemDto[] } | null> {
  if (!rtcMeeting.value?.id || !rtcLatestNote.value?.id) return null
  rtcPublishingNotes.value = true
  rtcError.value = null
  try {
    const res = await publishRtcMeetingNotes(rtcMeeting.value.id, {
      note_id: rtcLatestNote.value.id,
      create_work_items: opts.createWorkItems,
      action_item_indices: opts.actionItemIndices,
    })
    rtcLatestNote.value = res.note
    onPublishedCallback?.(res.message, res.work_items ?? [])
    return res
  } catch (err: unknown) {
    rtcError.value = err instanceof Error ? err.message : String(err)
    return null
  } finally {
    rtcPublishingNotes.value = false
  }
}

export async function loadConversationMeetingHistory(conversationId: string): Promise<void> {
  if (!conversationId || !session.accessToken) return
  try {
    const res = await listConversationRtcMeetings(conversationId)
    rtcHistoricalMeetings.value = res.items ?? []
  } catch {
    // Non-fatal
  }
}

/**
 * Strictly idempotent teardown: stops all local/screen/remote tracks, closes `AudioContext`,
 * cancels `requestAnimationFrame`, stops `SpeechRecognition`, closes `RTCPeerConnection` and
 * external LiveKit WebSocket, sends `sfu_leave`, and ends the active meeting cleanly.
 */
export function disposeRtcResources(): void {
  stopBrowserStt()
  stopAudioLevelMeter()
  stopScreenShare()

  stopStreamTracks(rtcLocalStream.value)
  rtcLocalStream.value = null

  for (const remote of rtcRemoteStreams.value) {
    stopStreamTracks(remote.stream)
  }
  rtcRemoteStreams.value = []

  if (peerConnection) {
    const pc = peerConnection
    peerConnection = null
    try {
      pc.onicecandidate = null
      pc.ontrack = null
      pc.onconnectionstatechange = null
      pc.oniceconnectionstatechange = null
      for (const sender of pc.getSenders()) {
        try {
          sender.track?.stop()
        } catch {
          // Ignore
        }
      }
      pc.close()
    } catch {
      // Ignore
    }
  }

  if (livekitSocket) {
    const ws = livekitSocket
    livekitSocket = null
    try {
      ws.onopen = null
      ws.onmessage = null
      ws.onerror = null
      ws.onclose = null
      ws.close(1000, 'call_ended')
    } catch {
      // Ignore
    }
  }

  pendingRemoteIceCandidates = []
  remoteDescReady = false
  rtcMuted.value = false
  rtcCameraEnabled.value = false
  rtcScreenSharing.value = false
  rtcPipActive.value = false
}

export async function hangupRtcCall(): Promise<void> {
  const call = activeRtcCall.value
  const meetingId = rtcMeeting.value?.id

  if (call) {
    sendRtcWireSignal({
      kind: 'sfu_leave',
      session_ref: call.sessionRef,
      room_id: call.roomId,
      conversation_id: call.conversationId,
      from_device_id: deviceId(),
    })
  }

  disposeRtcResources()
  activeRtcCall.value = null

  let roomEnded = true
  if (call && session.accessToken) {
    try {
      const res = await leaveRtcRoomApi(call.roomId)
      if (res?.room) {
        applyRtcRoomState(res.room)
      }
      roomEnded = Boolean(res?.ended)
    } catch {
      // Legacy server without /leave endpoint: fall through to endRtcMeeting
      roomEnded = true
    }
  }

  if (roomEnded && meetingId && session.accessToken) {
    await endRtcMeeting(meetingId).catch(() => {})
  }
}
