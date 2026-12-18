import { computed, ref } from 'vue'
import { WireChannel } from '@denv/ui-core/generated/contracts.gen'
import { getActiveBaseUrl, normalizeServerBaseUrl } from './channelRegistry'
import { deviceId, session } from './client'
import {
  getStorageTransferPolicyApi,
  type StorageTransferMode,
  type StorageTransferPolicyDto,
} from './realApi'
import { onWireEvent, sendWireFrame } from './wireClient'

/**
 * WebRTC `RTCDataChannel` P2P Direct File Transfer Engine (`apps/client-web`).
 *
 * Protocol:
 * - Signaling: WS `p2p.signal` on `WireChannel.Signal` (`4`):
 *   `p2p_file_offer` -> `p2p_file_accept` / `p2p_file_reject` -> `offer` / `answer` / `ice_candidate` / `hangup`.
 * - Transport: `RTCDataChannel` with 64 KiB chunks + `bufferedAmountLowThreshold` (256 KiB) backpressure.
 * - Integrity: End-to-end WebCrypto `SHA-256` digest computed & verified on both peers.
 * - Fallback: 8-second connection/acceptance timeout (`P2P_CONNECT_TIMEOUT_MS = 8000`) transitions
 *   cleanly to `fallback_ready` / invokes BlobStore upload fallback when peer is offline or NAT fails.
 */

export const P2P_CHUNK_SIZE = 64 * 1024 // 64 KiB
export const P2P_BUFFERED_LOW_THRESHOLD = 256 * 1024 // 256 KiB
export const P2P_BUFFERED_HIGH_WATER = 1024 * 1024 // 1 MiB
export const P2P_CONNECT_TIMEOUT_MS = 8000
export const P2P_TRANSFER_STALL_TIMEOUT_MS = 15_000
export const P2P_MAX_TRANSFER_BYTES = 512 * 1024 * 1024 // 512 MiB hard memory-safe cap
export const SHA256_HEX_RE = /^[0-9a-f]{64}$/i

export function isValidSha256Hex(value: unknown): value is string {
  return typeof value === 'string' && SHA256_HEX_RE.test(value.trim())
}

export type P2pSignalKind =
  | 'p2p_file_offer'
  | 'p2p_file_accept'
  | 'p2p_file_reject'
  | 'offer'
  | 'answer'
  | 'ice_candidate'
  | 'hangup'

export interface P2pFileOfferPayload {
  transfer_id: string
  file_name: string
  mime_type: string
  size_bytes: number
  sha256_hex: string
}

export interface P2pSignalPayload {
  kind: P2pSignalKind
  session_ref: string
  conversation_id?: string
  from_user_id?: string
  from_device_id?: string
  to_user_id?: string
  to_device_id?: string
  sdp?: string
  candidate?: {
    candidate: string
    sdp_mid?: string
    sdp_mline_index?: number
  }
  file_offer?: P2pFileOfferPayload
}

export type P2pTransferDirection = 'outgoing' | 'incoming'

export type P2pTransferStatus =
  | 'hashing'
  | 'offering'
  | 'pending_accept'
  | 'connecting'
  | 'transferring'
  | 'verifying'
  | 'completed'
  | 'fallback_ready'
  | 'falling_back'
  | 'fallback_sent'
  | 'rejected'
  | 'cancelled'
  | 'failed'

export interface P2pTransferItem {
  id: string
  direction: P2pTransferDirection
  conversationId: string
  peerUserId: string
  peerName: string
  peerDeviceId?: string
  fileName: string
  mimeType: string
  sizeBytes: number
  bytesTransferred: number
  progressPct: number
  speedBytesPerSec: number
  expectedSha256: string
  verifiedSha256: boolean
  status: P2pTransferStatus
  error?: string
  startedAt: number
  updatedAt: number
  downloadUrl?: string
}

interface ActiveTransferRuntime {
  pc: RTCPeerConnection | null
  dc: RTCDataChannel | null
  connectTimer: ReturnType<typeof setTimeout> | null
  stallTimer: ReturnType<typeof setTimeout> | null
  file?: File
  offerSha256: string
  offerSizeBytes: number
  receivedChunks: Uint8Array[]
  receivedBytes: number
  receiveQueue: Promise<void>
  eofReceived: boolean
  lastSpeedAt: number
  lastSpeedBytes: number
  aborted: boolean
  abortWaiters: Set<() => void>
  pendingCandidates: RTCIceCandidateInit[]
  remoteDescSet: boolean
  autoFallback?: boolean
  fallbackHandler?: (file: File, conversationId: string) => Promise<void>
}

export interface P2pTurnIceServer {
  urls: string[] | string
  username?: string
  credential?: string
}

export type TurnCredentialsFetcher = () => Promise<P2pTurnIceServer[]>

const DEFAULT_STUN_SERVERS: RTCIceServer[] = [{ urls: ['stun:stun.l.google.com:19302'] }]

export type StorageTransferPolicy = StorageTransferPolicyDto
export const DEFAULT_STORAGE_TRANSFER_POLICY: StorageTransferPolicy = {
  transfer_mode: 'server_only',
  direct_threshold_mb: 20,
}

export const storageTransferPolicy = ref<StorageTransferPolicy>({ ...DEFAULT_STORAGE_TRANSFER_POLICY })
let cachedPolicyOrigin: string | null = null
let policyInFlight: Promise<StorageTransferPolicy> | null = null

function normalizeTransferPolicy(raw: Partial<StorageTransferPolicy> | null | undefined): StorageTransferPolicy {
  const mode: StorageTransferMode =
    raw?.transfer_mode === 'auto' || raw?.transfer_mode === 'direct_prefer' || raw?.transfer_mode === 'server_only'
      ? raw.transfer_mode
      : 'server_only'
  const rawMb = typeof raw?.direct_threshold_mb === 'number' ? Math.round(raw.direct_threshold_mb) : 20
  const directThresholdMb = Number.isFinite(rawMb) && rawMb >= 1 && rawMb <= 2048 ? rawMb : 20
  return {
    transfer_mode: mode,
    direct_threshold_mb: directThresholdMb,
  }
}

export async function fetchStorageTransferPolicy(force = false): Promise<StorageTransferPolicy> {
  const origin = normalizeServerBaseUrl(getActiveBaseUrl()) || '__same_origin__'
  if (!force && cachedPolicyOrigin === origin) {
    return storageTransferPolicy.value
  }
  if (!session.accessToken) {
    storageTransferPolicy.value = { ...DEFAULT_STORAGE_TRANSFER_POLICY }
    return storageTransferPolicy.value
  }
  if (!force && policyInFlight) {
    return policyInFlight
  }
  policyInFlight = getStorageTransferPolicyApi()
    .then((res) => {
      const normalized = normalizeTransferPolicy(res)
      storageTransferPolicy.value = normalized
      cachedPolicyOrigin = origin
      return normalized
    })
    .catch(() => {
      storageTransferPolicy.value = { ...DEFAULT_STORAGE_TRANSFER_POLICY }
      return storageTransferPolicy.value
    })
    .finally(() => {
      policyInFlight = null
    })
  return policyInFlight
}

export function resetStorageTransferPolicyForTest(): void {
  storageTransferPolicy.value = { ...DEFAULT_STORAGE_TRANSFER_POLICY }
  cachedPolicyOrigin = null
  policyInFlight = null
}

/**
 * Pure server-policy decision helper for the unified「发送文件」pipeline:
 * - `server_only` (default): ALWAYS upload directly via BlobStore.
 * - `auto`: 1v1 DM with an online peer AND file.size >= direct_threshold_mb MiB -> silent direct attempt (auto-fallback to BlobStore).
 * - `direct_prefer`: 1v1 DM with an online peer -> silent direct attempt first (auto-fallback to BlobStore).
 * - Group conversations or offline peers ALWAYS upload directly via BlobStore.
 */
export function shouldAttemptDirectTransfer(params: {
  policy: StorageTransferPolicy
  fileSize: number
  isDm: boolean
  peerOnline: boolean
}): boolean {
  if (!params.isDm || !params.peerOnline) return false
  if (params.policy.transfer_mode === 'server_only') return false
  if (params.fileSize > P2P_MAX_TRANSFER_BYTES) return false
  if (params.policy.transfer_mode === 'direct_prefer') return true
  const thresholdBytes = Math.max(1, params.policy.direct_threshold_mb) * 1024 * 1024
  return params.fileSize >= thresholdBytes
}

export async function dispatchUnifiedFileTransfer(params: {
  file: File
  conversationId: string
  isDm: boolean
  peerUserId?: string
  peerName?: string
  peerOnline?: boolean
  policy?: StorageTransferPolicy
  timeoutMs?: number
  uploadViaBlobStore: (file: File, conversationId: string) => Promise<unknown>
}): Promise<{ mode: 'server' | 'direct_attempted'; transfer?: P2pTransferItem }> {
  const policy = params.policy ?? (await fetchStorageTransferPolicy())
  const canDirect =
    Boolean(params.peerUserId) &&
    shouldAttemptDirectTransfer({
      policy,
      fileSize: params.file.size,
      isDm: params.isDm,
      peerOnline: Boolean(params.peerOnline),
    })

  if (!canDirect || !params.peerUserId) {
    await params.uploadViaBlobStore(params.file, params.conversationId)
    return { mode: 'server' }
  }

  const transfer = await startP2pFileTransfer({
    file: params.file,
    conversationId: params.conversationId,
    peerUserId: params.peerUserId,
    peerName: params.peerName || params.peerUserId,
    autoFallback: true,
    timeoutMs: params.timeoutMs,
    onFallbackUpload: async (fallbackFile, convId) => {
      await params.uploadViaBlobStore(fallbackFile, convId)
    },
  })
  return { mode: 'direct_attempted', transfer }
}

export const p2pTransfers = ref<P2pTransferItem[]>([])
export const hasActiveP2pTransfers = computed(() =>
  p2pTransfers.value.some((t) =>
    ['hashing', 'offering', 'pending_accept', 'connecting', 'transferring', 'verifying', 'fallback_ready', 'falling_back'].includes(t.status),
  ),
)

const runtimes = new Map<string, ActiveTransferRuntime>()
let turnFetcher: TurnCredentialsFetcher | null = null
let peerNameResolver: ((userId: string) => string) | null = null
let defaultFallbackUploader: ((file: File, conversationId: string) => Promise<void>) | null = null
let wireSubscribed = false

export function configureP2pTransfer(opts: {
  fetchIceServers?: TurnCredentialsFetcher
  resolvePeerName?: (userId: string) => string
  fallbackUpload?: (file: File, conversationId: string) => Promise<void>
}): void {
  if (opts.fetchIceServers) turnFetcher = opts.fetchIceServers
  if (opts.resolvePeerName) peerNameResolver = opts.resolvePeerName
  if (opts.fallbackUpload) defaultFallbackUploader = opts.fallbackUpload
}

export async function computeSha256Hex(input: Blob | ArrayBuffer | Uint8Array): Promise<string> {
  if (typeof crypto === 'undefined' || !crypto.subtle || typeof crypto.subtle.digest !== 'function') {
    throw new Error('WebCrypto SHA-256 is unavailable in this environment; refusing unverified P2P transfer')
  }
  let bytes: Uint8Array
  if (input instanceof Uint8Array) {
    bytes = input
  } else if (input instanceof ArrayBuffer) {
    bytes = new Uint8Array(input)
  } else {
    bytes = new Uint8Array(await input.arrayBuffer())
  }
  // Copy into a standalone ArrayBuffer so SharedArrayBuffer / offset views are safe.
  const buf = new ArrayBuffer(bytes.byteLength)
  new Uint8Array(buf).set(bytes)
  const digest = await crypto.subtle.digest('SHA-256', buf)
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('')
}

function updateTransfer(id: string, patch: Partial<P2pTransferItem>): void {
  const idx = p2pTransfers.value.findIndex((t) => t.id === id)
  if (idx < 0) return
  const prev = p2pTransfers.value[idx]!
  const next: P2pTransferItem = {
    ...prev,
    ...patch,
    updatedAt: Date.now(),
  }
  p2pTransfers.value = p2pTransfers.value.map((t, i) => (i === idx ? next : t))
}

function getTransfer(id: string): P2pTransferItem | undefined {
  return p2pTransfers.value.find((t) => t.id === id)
}

function cleanupRuntime(id: string, preserveFile = false): void {
  const rt = runtimes.get(id)
  if (!rt) return
  rt.aborted = true
  for (const wake of rt.abortWaiters) {
    try {
      wake()
    } catch {
      // Ignore
    }
  }
  rt.abortWaiters.clear()
  if (rt.connectTimer) {
    clearTimeout(rt.connectTimer)
    rt.connectTimer = null
  }
  if (rt.stallTimer) {
    clearTimeout(rt.stallTimer)
    rt.stallTimer = null
  }
  if (rt.dc) {
    try {
      rt.dc.onopen = null
      rt.dc.onmessage = null
      rt.dc.onclose = null
      rt.dc.onerror = null
      rt.dc.onbufferedamountlow = null
      if (rt.dc.readyState === 'open' || rt.dc.readyState === 'connecting') {
        rt.dc.close()
      }
    } catch {
      // Ignore
    }
    rt.dc = null
  }
  if (rt.pc) {
    try {
      rt.pc.onicecandidate = null
      rt.pc.onconnectionstatechange = null
      rt.pc.oniceconnectionstatechange = null
      rt.pc.ondatachannel = null
      rt.pc.close()
    } catch {
      // Ignore
    }
    rt.pc = null
  }
  rt.receivedChunks = []
  rt.pendingCandidates = []
  if (!preserveFile) {
    rt.file = undefined
    runtimes.delete(id)
  }
}

async function resolveIceServers(): Promise<RTCIceServer[]> {
  if (!turnFetcher) return DEFAULT_STUN_SERVERS
  try {
    const fetched = await turnFetcher()
    if (Array.isArray(fetched) && fetched.length > 0) {
      return fetched.map((s) => ({
        urls: s.urls,
        ...(s.username ? { username: s.username } : {}),
        ...(s.credential ? { credential: s.credential } : {}),
      }))
    }
  } catch {
    // Fall back to default STUN.
  }
  return DEFAULT_STUN_SERVERS
}

async function sendP2pSignal(payload: P2pSignalPayload): Promise<boolean> {
  const sent = await sendWireFrame(WireChannel.Signal, 'p2p.signal', {
    ...payload,
    from_user_id: session.userId ?? undefined,
    from_device_id: deviceId(),
  })
  const transfer = getTransfer(payload.session_ref)
  if (!sent && transfer && !['completed', 'cancelled', 'rejected', 'fallback_sent', 'falling_back'].includes(transfer.status)) {
    cleanupRuntime(payload.session_ref, transfer.direction === 'outgoing')
    updateTransfer(payload.session_ref, {
      status: transfer.direction === 'outgoing' ? 'fallback_ready' : 'failed',
      error: 'Live signaling unavailable',
    })
  }
  return sent
}

async function createPeerConnectionForTransfer(
  transferId: string,
  targetUserId: string,
  conversationId: string,
  targetDeviceId?: string,
): Promise<RTCPeerConnection> {
  if (typeof RTCPeerConnection === 'undefined') {
    throw new Error('WebRTC RTCPeerConnection is unavailable in this environment')
  }
  const iceServers = await resolveIceServers()
  const pc = new RTCPeerConnection({ iceServers })

  pc.onicecandidate = (event) => {
    if (!event.candidate) return
    sendP2pSignal({
      kind: 'ice_candidate',
      session_ref: transferId,
      conversation_id: conversationId,
      to_user_id: targetUserId,
      to_device_id: targetDeviceId,
      candidate: {
        candidate: event.candidate.candidate,
        sdp_mid: event.candidate.sdpMid ?? undefined,
        sdp_mline_index: event.candidate.sdpMLineIndex ?? undefined,
      },
    })
  }

  const handleFailure = () => {
    const current = getTransfer(transferId)
    if (!current || ['completed', 'cancelled', 'rejected', 'fallback_sent', 'falling_back'].includes(current.status)) {
      return
    }
    if (current.direction === 'outgoing') {
      const autoFallback = Boolean(runtimes.get(transferId)?.autoFallback)
      cleanupRuntime(transferId, true)
      updateTransfer(transferId, {
        status: 'fallback_ready',
        error: 'Direct connection unavailable; uploading via server.',
      })
      if (autoFallback) {
        void triggerP2pFallbackUpload(transferId)
      }
    } else {
      cleanupRuntime(transferId, false)
      updateTransfer(transferId, {
        status: 'failed',
        error: 'Connection lost before transfer completed',
      })
    }
  }

  pc.oniceconnectionstatechange = () => {
    if (pc.iceConnectionState === 'failed' || pc.iceConnectionState === 'closed') {
      handleFailure()
    }
  }
  pc.onconnectionstatechange = () => {
    if (pc.connectionState === 'failed') {
      handleFailure()
    }
  }

  return pc
}

function armTransferStallWatchdog(
  transferId: string,
  rt: ActiveTransferRuntime,
  isOutgoing: boolean,
): void {
  if (rt.stallTimer) {
    clearTimeout(rt.stallTimer)
    rt.stallTimer = null
  }
  rt.stallTimer = setTimeout(() => {
    const cur = getTransfer(transferId)
    if (!cur || !['transferring', 'verifying'].includes(cur.status)) return
    if (isOutgoing) {
      cleanupRuntime(transferId, true)
      updateTransfer(transferId, {
        status: 'fallback_ready',
        error: 'P2P transfer stalled before completion. Fallback to BlobStore is ready.',
      })
      if (rt.autoFallback) {
        void triggerP2pFallbackUpload(transferId)
      }
    } else {
      cleanupRuntime(transferId, false)
      updateTransfer(transferId, {
        status: 'failed',
        verifiedSha256: false,
        error: 'P2P transfer stalled before completion',
      })
    }
  }, P2P_TRANSFER_STALL_TIMEOUT_MS)
}

async function waitForDataChannelDrain(dc: RTCDataChannel, rt: ActiveTransferRuntime): Promise<void> {
  if (rt.aborted || dc.readyState !== 'open') {
    throw new Error('DataChannel closed during backpressure wait')
  }
  if (dc.bufferedAmount <= P2P_BUFFERED_HIGH_WATER) return
  await new Promise<void>((resolve, reject) => {
    let settled = false
    const finishResolve = () => {
      if (settled) return
      settled = true
      cleanup()
      resolve()
    }
    const finishReject = (err: Error) => {
      if (settled) return
      settled = true
      cleanup()
      reject(err)
    }
    const onLow = () => finishResolve()
    const onClose = () => finishReject(new Error('DataChannel closed while draining'))
    const onError = () => finishReject(new Error('DataChannel errored while draining'))
    const onAbort = () => finishReject(new Error('Transfer aborted while draining'))
    const cleanup = () => {
      rt.abortWaiters.delete(onAbort)
      dc.removeEventListener?.('bufferedamountlow', onLow)
      dc.removeEventListener?.('close', onClose)
      dc.removeEventListener?.('error', onError)
      if (typeof dc.addEventListener !== 'function') {
        if (dc.onbufferedamountlow === onLow) dc.onbufferedamountlow = null
      }
    }

    dc.bufferedAmountLowThreshold = P2P_BUFFERED_LOW_THRESHOLD
    rt.abortWaiters.add(onAbort)
    if (typeof dc.addEventListener === 'function') {
      dc.addEventListener('bufferedamountlow', onLow, { once: true })
      dc.addEventListener('close', onClose, { once: true })
      dc.addEventListener('error', onError, { once: true })
    } else {
      dc.onbufferedamountlow = onLow
    }

    // Re-check AFTER attaching listeners so a drain/close in the gap never hangs.
    if (rt.aborted || dc.readyState !== 'open') {
      finishReject(new Error('DataChannel closed during backpressure wait'))
      return
    }
    if (dc.bufferedAmount <= P2P_BUFFERED_HIGH_WATER) {
      finishResolve()
    }
  })
}

async function pumpFileOverDataChannel(transferId: string, dc: RTCDataChannel, rt: ActiveTransferRuntime): Promise<void> {
  const item = getTransfer(transferId)
  const file = rt.file
  if (!item || !file) return

  if (rt.connectTimer) {
    clearTimeout(rt.connectTimer)
    rt.connectTimer = null
  }
  if (!isValidSha256Hex(rt.offerSha256)) {
    cleanupRuntime(transferId, true)
    updateTransfer(transferId, {
      status: 'fallback_ready',
      verifiedSha256: false,
      error: 'Missing valid SHA-256 digest for P2P transfer; fallback to BlobStore is ready.',
    })
    return
  }

  updateTransfer(transferId, { status: 'transferring', error: undefined })
  armTransferStallWatchdog(transferId, rt, true)

  try {
    dc.binaryType = 'arraybuffer'
    dc.bufferedAmountLowThreshold = P2P_BUFFERED_LOW_THRESHOLD

    // Send metadata header frame first.
    dc.send(
      JSON.stringify({
        type: 'meta',
        transfer_id: transferId,
        file_name: file.name,
        mime_type: file.type || 'application/octet-stream',
        size_bytes: file.size,
        sha256_hex: rt.offerSha256,
      }),
    )

    let offset = 0
    rt.lastSpeedAt = Date.now()
    rt.lastSpeedBytes = 0

    while (offset < file.size) {
      if (rt.aborted || dc.readyState !== 'open') {
        throw new Error('DataChannel closed before transfer completed')
      }
      await waitForDataChannelDrain(dc, rt)
      if (rt.aborted || dc.readyState !== 'open') {
        throw new Error('DataChannel closed before chunk send')
      }

      const slice = file.slice(offset, Math.min(offset + P2P_CHUNK_SIZE, file.size))
      const chunkBuf = await slice.arrayBuffer()
      if (rt.aborted || dc.readyState !== 'open') {
        throw new Error('DataChannel closed during chunk read')
      }
      dc.send(chunkBuf)
      offset += chunkBuf.byteLength
      armTransferStallWatchdog(transferId, rt, true)

      const now = Date.now()
      const elapsedMs = Math.max(1, now - rt.lastSpeedAt)
      let speed = getTransfer(transferId)?.speedBytesPerSec ?? 0
      if (elapsedMs >= 250 || offset >= file.size) {
        speed = Math.round(((offset - rt.lastSpeedBytes) * 1000) / elapsedMs)
        rt.lastSpeedAt = now
        rt.lastSpeedBytes = offset
      }
      const pct = file.size > 0 ? Math.min(100, Math.round((offset / file.size) * 100)) : 100
      updateTransfer(transferId, {
        bytesTransferred: offset,
        progressPct: pct,
        speedBytesPerSec: speed,
      })
    }

    dc.send(JSON.stringify({ type: 'eof', sha256_hex: rt.offerSha256 }))
    armTransferStallWatchdog(transferId, rt, true)
    updateTransfer(transferId, { status: 'verifying' })
  } catch (err: unknown) {
    const current = getTransfer(transferId)
    if (!current || ['completed', 'cancelled', 'rejected', 'fallback_sent', 'falling_back'].includes(current.status)) {
      return
    }
    cleanupRuntime(transferId, true)
    updateTransfer(transferId, {
      status: 'fallback_ready',
      verifiedSha256: false,
      error: err instanceof Error ? err.message : 'P2P send failed; fallback to BlobStore is ready.',
    })
    if (rt.autoFallback) {
      void triggerP2pFallbackUpload(transferId)
    }
  }
}

function failReceiverTransfer(
  transferId: string,
  dc: RTCDataChannel,
  ackError: string,
  message: string,
): void {
  try {
    dc.send(JSON.stringify({ type: 'ack', ok: false, error: ackError }))
  } catch {
    // Ignore
  }
  cleanupRuntime(transferId, false)
  updateTransfer(transferId, {
    status: 'failed',
    verifiedSha256: false,
    error: message,
  })
}

async function processReceiverMessage(
  transferId: string,
  dc: RTCDataChannel,
  rt: ActiveTransferRuntime,
  data: unknown,
): Promise<void> {
  if (rt.aborted) return
  const item = getTransfer(transferId)
  if (!item) return

  if (typeof data === 'string') {
    let ctrl: {
      type?: string
      transfer_id?: string
      size_bytes?: number
      sha256_hex?: string
      ok?: boolean
      error?: string
    }
    try {
      ctrl = JSON.parse(data)
    } catch {
      return
    }

    if (ctrl.type === 'meta') {
      if (
        (typeof ctrl.transfer_id === 'string' && ctrl.transfer_id !== transferId) ||
        (typeof ctrl.size_bytes === 'number' && ctrl.size_bytes !== rt.offerSizeBytes) ||
        (typeof ctrl.sha256_hex === 'string' && ctrl.sha256_hex.toLowerCase() !== rt.offerSha256)
      ) {
        failReceiverTransfer(
          transferId,
          dc,
          'metadata_mismatch',
          'Peer transfer metadata does not match the accepted offer',
        )
      }
      return
    }

    if (ctrl.type === 'eof') {
      rt.eofReceived = true
      updateTransfer(transferId, { status: 'verifying' })
      if (!isValidSha256Hex(rt.offerSha256)) {
        failReceiverTransfer(
          transferId,
          dc,
          'missing_offer_sha256',
          'Missing authoritative SHA-256 hash in accepted transfer offer',
        )
        return
      }
      const eofHash = typeof ctrl.sha256_hex === 'string' ? ctrl.sha256_hex.trim().toLowerCase() : ''
      if (!isValidSha256Hex(eofHash) || eofHash !== rt.offerSha256) {
        failReceiverTransfer(
          transferId,
          dc,
          'eof_sha256_mismatch',
          'EOF SHA-256 digest does not match accepted offer hash',
        )
        return
      }
      if (rt.receivedBytes !== rt.offerSizeBytes) {
        failReceiverTransfer(
          transferId,
          dc,
          'size_mismatch',
          `Received byte count (${rt.receivedBytes}) does not match declared size (${rt.offerSizeBytes})`,
        )
        return
      }

      const blob = new Blob(rt.receivedChunks as BlobPart[], { type: item.mimeType || 'application/octet-stream' })
      let actual: string
      try {
        actual = (await computeSha256Hex(blob)).toLowerCase()
      } catch (err: unknown) {
        failReceiverTransfer(
          transferId,
          dc,
          'webcrypto_unavailable',
          err instanceof Error ? err.message : 'WebCrypto SHA-256 verification unavailable',
        )
        return
      }
      if (rt.aborted) return
      if (!isValidSha256Hex(actual) || actual !== rt.offerSha256) {
        failReceiverTransfer(
          transferId,
          dc,
          'sha256_mismatch',
          'SHA-256 integrity verification failed',
        )
        return
      }

      const downloadUrl =
        typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function'
          ? URL.createObjectURL(blob)
          : undefined
      try {
        dc.send(JSON.stringify({ type: 'ack', ok: true, sha256_hex: actual }))
      } catch {
        // Ignore
      }
      cleanupRuntime(transferId, false)
      updateTransfer(transferId, {
        status: 'completed',
        bytesTransferred: rt.offerSizeBytes,
        progressPct: 100,
        verifiedSha256: true,
        downloadUrl,
      })
    }
    return
  }

  if (rt.eofReceived) {
    failReceiverTransfer(
      transferId,
      dc,
      'unexpected_chunk_after_eof',
      'Received unexpected binary chunk after EOF',
    )
    return
  }

  let chunkBytes: Uint8Array | null = null
  if (data instanceof ArrayBuffer) {
    chunkBytes = new Uint8Array(data)
  } else if (ArrayBuffer.isView(data)) {
    chunkBytes = new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
  } else if (typeof Blob !== 'undefined' && data instanceof Blob) {
    chunkBytes = new Uint8Array(await data.arrayBuffer())
  }
  if (!chunkBytes || rt.aborted) return

  const nextTotal = rt.receivedBytes + chunkBytes.byteLength
  if (nextTotal > rt.offerSizeBytes || nextTotal > P2P_MAX_TRANSFER_BYTES) {
    failReceiverTransfer(
      transferId,
      dc,
      'size_limit_exceeded',
      'Incoming P2P transfer exceeded declared file size limit',
    )
    return
  }

  rt.receivedChunks.push(chunkBytes)
  rt.receivedBytes = nextTotal
  armTransferStallWatchdog(transferId, rt, false)

  const now = Date.now()
  const elapsedMs = Math.max(1, now - rt.lastSpeedAt)
  let speed = item.speedBytesPerSec
  if (elapsedMs >= 250 || rt.receivedBytes >= rt.offerSizeBytes) {
    speed = Math.round(((rt.receivedBytes - rt.lastSpeedBytes) * 1000) / elapsedMs)
    rt.lastSpeedAt = now
    rt.lastSpeedBytes = rt.receivedBytes
  }
  const pct = rt.offerSizeBytes > 0 ? Math.min(100, Math.round((rt.receivedBytes / rt.offerSizeBytes) * 100)) : 0
  updateTransfer(transferId, {
    bytesTransferred: rt.receivedBytes,
    progressPct: pct,
    speedBytesPerSec: speed,
  })
}

function attachReceiverDataChannel(transferId: string, dc: RTCDataChannel, rt: ActiveTransferRuntime): void {
  rt.dc = dc
  dc.binaryType = 'arraybuffer'

  dc.onopen = () => {
    if (rt.connectTimer) {
      clearTimeout(rt.connectTimer)
      rt.connectTimer = null
    }
    rt.lastSpeedAt = Date.now()
    rt.lastSpeedBytes = 0
    armTransferStallWatchdog(transferId, rt, false)
    updateTransfer(transferId, { status: 'transferring', error: undefined })
  }

  dc.onmessage = (event: MessageEvent) => {
    if (rt.aborted) return
    const payload = event.data
    rt.receiveQueue = rt.receiveQueue
      .then(() => processReceiverMessage(transferId, dc, rt, payload))
      .catch((err: unknown) => {
        if (rt.aborted) return
        failReceiverTransfer(
          transferId,
          dc,
          'receiver_error',
          err instanceof Error ? err.message : String(err),
        )
      })
  }
}

export async function startP2pFileTransfer(params: {
  file: File
  conversationId: string
  peerUserId: string
  peerName: string
  autoFallback?: boolean
  timeoutMs?: number
  onFallbackUpload?: (file: File, conversationId: string) => Promise<void>
}): Promise<P2pTransferItem> {
  ensureP2pSignalListener()
  const transferId = `p2p_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`
  const now = Date.now()
  const item: P2pTransferItem = {
    id: transferId,
    direction: 'outgoing',
    conversationId: params.conversationId,
    peerUserId: params.peerUserId,
    peerName: params.peerName,
    fileName: params.file.name,
    mimeType: params.file.type || 'application/octet-stream',
    sizeBytes: params.file.size,
    bytesTransferred: 0,
    progressPct: 0,
    speedBytesPerSec: 0,
    expectedSha256: '',
    verifiedSha256: false,
    status: 'hashing',
    startedAt: now,
    updatedAt: now,
  }
  p2pTransfers.value = [item, ...p2pTransfers.value]

  const rt: ActiveTransferRuntime = {
    pc: null,
    dc: null,
    connectTimer: null,
    stallTimer: null,
    file: params.file,
    offerSha256: '',
    offerSizeBytes: params.file.size,
    receivedChunks: [],
    receivedBytes: 0,
    receiveQueue: Promise.resolve(),
    eofReceived: false,
    lastSpeedAt: now,
    lastSpeedBytes: 0,
    aborted: false,
    abortWaiters: new Set(),
    pendingCandidates: [],
    remoteDescSet: false,
    autoFallback: params.autoFallback,
    fallbackHandler: params.onFallbackUpload ?? defaultFallbackUploader ?? undefined,
  }
  runtimes.set(transferId, rt)

  try {
    if (params.file.size > P2P_MAX_TRANSFER_BYTES) {
      throw new Error('File exceeds P2P in-memory transfer limit; using BlobStore upload')
    }
    const sha256Hex = (await computeSha256Hex(params.file)).toLowerCase()
    if (!isValidSha256Hex(sha256Hex)) {
      throw new Error('Invalid SHA-256 digest computed; refusing P2P transfer')
    }
    if (rt.aborted) return getTransfer(transferId) ?? item
    rt.offerSha256 = sha256Hex
    updateTransfer(transferId, { expectedSha256: sha256Hex, status: 'offering' })

    const sent = await sendP2pSignal({
      kind: 'p2p_file_offer',
      session_ref: transferId,
      conversation_id: params.conversationId,
      to_user_id: params.peerUserId,
      file_offer: {
        transfer_id: transferId,
        file_name: params.file.name,
        mime_type: params.file.type || 'application/octet-stream',
        size_bytes: params.file.size,
        sha256_hex: sha256Hex,
      },
    })

    const timeoutMs = params.timeoutMs ?? P2P_CONNECT_TIMEOUT_MS
    if (!sent) {
      updateTransfer(transferId, {
        status: 'fallback_ready',
        error: 'Live signaling unavailable; fallback to BlobStore upload is ready.',
      })
      if (params.autoFallback) {
        await triggerP2pFallbackUpload(transferId)
      }
      return getTransfer(transferId) ?? item
    }

    rt.connectTimer = setTimeout(() => {
      const cur = getTransfer(transferId)
      if (!cur || !['offering', 'connecting'].includes(cur.status)) return
      cleanupRuntime(transferId, true)
      updateTransfer(transferId, {
        status: 'fallback_ready',
        error: 'Peer offline or NAT traversal timed out (8s). Ready to send via BlobStore.',
      })
      if (params.autoFallback) {
        void triggerP2pFallbackUpload(transferId)
      }
    }, timeoutMs)
  } catch (err: unknown) {
    cleanupRuntime(transferId, true)
    updateTransfer(transferId, {
      status: 'fallback_ready',
      verifiedSha256: false,
      error: err instanceof Error ? err.message : String(err),
    })
    if (params.autoFallback) {
      await triggerP2pFallbackUpload(transferId)
    }
  }

  return getTransfer(transferId) ?? item
}

export async function acceptIncomingP2pTransfer(transferId: string): Promise<void> {
  const item = getTransfer(transferId)
  const rt = runtimes.get(transferId)
  if (!item || !rt || item.direction !== 'incoming' || item.status !== 'pending_accept') return
  updateTransfer(transferId, { status: 'connecting', error: undefined })

  const pc = await createPeerConnectionForTransfer(
    transferId,
    item.peerUserId,
    item.conversationId,
    item.peerDeviceId,
  )
  rt.pc = pc
  pc.ondatachannel = (event) => {
    attachReceiverDataChannel(transferId, event.channel, rt)
  }

  rt.connectTimer = setTimeout(() => {
    const cur = getTransfer(transferId)
    if (!cur || cur.status !== 'connecting') return
    cleanupRuntime(transferId, false)
    updateTransfer(transferId, {
      status: 'failed',
      error: 'P2P connection timed out (8s)',
    })
  }, P2P_CONNECT_TIMEOUT_MS)

  await sendP2pSignal({
    kind: 'p2p_file_accept',
    session_ref: transferId,
    conversation_id: item.conversationId,
    to_user_id: item.peerUserId,
    to_device_id: item.peerDeviceId,
  })
}

export function rejectIncomingP2pTransfer(transferId: string): void {
  const item = getTransfer(transferId)
  if (!item) return
  sendP2pSignal({
    kind: 'p2p_file_reject',
    session_ref: transferId,
    conversation_id: item.conversationId,
    to_user_id: item.peerUserId,
    to_device_id: item.peerDeviceId,
  })
  cleanupRuntime(transferId, false)
  updateTransfer(transferId, { status: 'rejected' })
}

export function cancelP2pTransfer(transferId: string): void {
  const item = getTransfer(transferId)
  if (!item) return
  sendP2pSignal({
    kind: 'hangup',
    session_ref: transferId,
    conversation_id: item.conversationId,
    to_user_id: item.peerUserId,
    to_device_id: item.peerDeviceId,
  })
  if (item.downloadUrl && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    URL.revokeObjectURL(item.downloadUrl)
  }
  cleanupRuntime(transferId, false)
  updateTransfer(transferId, { status: 'cancelled' })
}

export async function triggerP2pFallbackUpload(transferId: string): Promise<boolean> {
  const item = getTransfer(transferId)
  const rt = runtimes.get(transferId)
  const uploader = rt?.fallbackHandler ?? defaultFallbackUploader
  if (!item || !rt?.file || !uploader) return false

  updateTransfer(transferId, { status: 'falling_back', error: undefined })
  try {
    await uploader(rt.file, item.conversationId)
    cleanupRuntime(transferId, false)
    updateTransfer(transferId, {
      status: 'fallback_sent',
      progressPct: 100,
      bytesTransferred: item.sizeBytes,
    })
    return true
  } catch (err: unknown) {
    updateTransfer(transferId, {
      status: 'failed',
      error: err instanceof Error ? err.message : String(err),
    })
    return false
  }
}

export function dismissP2pTransfer(transferId: string): void {
  const item = getTransfer(transferId)
  if (item?.downloadUrl && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    URL.revokeObjectURL(item.downloadUrl)
  }
  cleanupRuntime(transferId, false)
  p2pTransfers.value = p2pTransfers.value.filter((t) => t.id !== transferId)
}

export function disposeAllP2pTransfers(): void {
  for (const item of [...p2pTransfers.value]) {
    if (item.downloadUrl && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
      URL.revokeObjectURL(item.downloadUrl)
    }
    cleanupRuntime(item.id, false)
  }
  p2pTransfers.value = []
}

async function flushRemoteCandidates(rt: ActiveTransferRuntime): Promise<void> {
  if (!rt.pc || !rt.remoteDescSet) return
  const queued = rt.pendingCandidates
  rt.pendingCandidates = []
  for (const cand of queued) {
    try {
      await rt.pc.addIceCandidate(cand)
    } catch {
      // Ignore late/stale candidate errors
    }
  }
}

export async function handleIncomingP2pSignal(raw: unknown): Promise<void> {
  if (!raw || typeof raw !== 'object') return
  const sig = raw as P2pSignalPayload
  if (!sig.kind || !sig.session_ref) return
  const transferId = sig.session_ref

  if (sig.kind === 'p2p_file_offer' && sig.file_offer) {
    const fromUser = sig.from_user_id || ''
    if (!fromUser || getTransfer(transferId)) return
    const offerHash = typeof sig.file_offer.sha256_hex === 'string' ? sig.file_offer.sha256_hex.trim().toLowerCase() : ''
    const offerSize = sig.file_offer.size_bytes
    if (
      !isValidSha256Hex(offerHash) ||
      typeof offerSize !== 'number' ||
      !Number.isSafeInteger(offerSize) ||
      offerSize < 0 ||
      offerSize > P2P_MAX_TRANSFER_BYTES
    ) {
      sendP2pSignal({
        kind: 'p2p_file_reject',
        session_ref: transferId,
        conversation_id: sig.conversation_id || '',
        to_user_id: fromUser,
        to_device_id: sig.from_device_id,
      })
      return
    }
    const now = Date.now()
    const incoming: P2pTransferItem = {
      id: transferId,
      direction: 'incoming',
      conversationId: sig.conversation_id || '',
      peerUserId: fromUser,
      peerName: peerNameResolver ? peerNameResolver(fromUser) : fromUser,
      peerDeviceId: sig.from_device_id,
      fileName: sig.file_offer.file_name,
      mimeType: sig.file_offer.mime_type || 'application/octet-stream',
      sizeBytes: offerSize,
      bytesTransferred: 0,
      progressPct: 0,
      speedBytesPerSec: 0,
      expectedSha256: offerHash,
      verifiedSha256: false,
      status: 'pending_accept',
      startedAt: now,
      updatedAt: now,
    }
    p2pTransfers.value = [incoming, ...p2pTransfers.value]
    runtimes.set(transferId, {
      pc: null,
      dc: null,
      connectTimer: null,
      stallTimer: null,
      offerSha256: offerHash,
      offerSizeBytes: offerSize,
      receivedChunks: [],
      receivedBytes: 0,
      receiveQueue: Promise.resolve(),
      eofReceived: false,
      lastSpeedAt: now,
      lastSpeedBytes: 0,
      aborted: false,
      abortWaiters: new Set(),
      pendingCandidates: [],
      remoteDescSet: false,
    })
    return
  }

  const item = getTransfer(transferId)
  const rt = runtimes.get(transferId)
  if (!item || !rt) return

  if (sig.kind === 'p2p_file_reject') {
    cleanupRuntime(transferId, true)
    updateTransfer(transferId, {
      status: 'rejected',
      error: 'Recipient declined P2P transfer',
    })
    return
  }

  if (sig.kind === 'hangup') {
    cleanupRuntime(transferId, item.direction === 'outgoing')
    updateTransfer(transferId, { status: 'cancelled' })
    return
  }

  if (sig.kind === 'p2p_file_accept' && item.direction === 'outgoing') {
    updateTransfer(transferId, {
      status: 'connecting',
      peerDeviceId: sig.from_device_id ?? item.peerDeviceId,
    })
    try {
      const pc = await createPeerConnectionForTransfer(
        transferId,
        item.peerUserId,
        item.conversationId,
        sig.from_device_id ?? item.peerDeviceId,
      )
      rt.pc = pc
      const dc = pc.createDataChannel('denv-p2p-file', { ordered: true })
      rt.dc = dc
      dc.onopen = () => {
        void pumpFileOverDataChannel(transferId, dc, rt)
      }
      dc.onmessage = (event: MessageEvent) => {
        if (typeof event.data !== 'string') return
        try {
          const msg = JSON.parse(event.data) as { type?: string; ok?: boolean; error?: string }
          if (msg.type === 'ack') {
            if (msg.ok) {
              cleanupRuntime(transferId, false)
              updateTransfer(transferId, {
                status: 'completed',
                verifiedSha256: true,
                progressPct: 100,
              })
            } else {
              const autoFallback = Boolean(rt.autoFallback)
              cleanupRuntime(transferId, true)
              updateTransfer(transferId, {
                status: 'fallback_ready',
                verifiedSha256: false,
                error: msg.error || 'Integrity check failed; uploading via server',
              })
              if (autoFallback) {
                void triggerP2pFallbackUpload(transferId)
              }
            }
          }
        } catch {
          // Ignore
        }
      }
      const offer = await pc.createOffer()
      await pc.setLocalDescription(offer)
      await sendP2pSignal({
        kind: 'offer',
        session_ref: transferId,
        conversation_id: item.conversationId,
        to_user_id: item.peerUserId,
        to_device_id: sig.from_device_id ?? item.peerDeviceId,
        sdp: offer.sdp,
      })
    } catch (err: unknown) {
      cleanupRuntime(transferId, true)
      updateTransfer(transferId, {
        status: 'fallback_ready',
        error: err instanceof Error ? err.message : String(err),
      })
    }
    return
  }

  if (sig.kind === 'offer' && sig.sdp && item.direction === 'incoming') {
    if (!rt.pc) return
    try {
      await rt.pc.setRemoteDescription({ type: 'offer', sdp: sig.sdp })
      rt.remoteDescSet = true
      await flushRemoteCandidates(rt)
      const answer = await rt.pc.createAnswer()
      await rt.pc.setLocalDescription(answer)
      await sendP2pSignal({
        kind: 'answer',
        session_ref: transferId,
        conversation_id: item.conversationId,
        to_user_id: item.peerUserId,
        to_device_id: sig.from_device_id ?? item.peerDeviceId,
        sdp: answer.sdp,
      })
    } catch (err: unknown) {
      cleanupRuntime(transferId, false)
      updateTransfer(transferId, {
        status: 'failed',
        error: err instanceof Error ? err.message : String(err),
      })
    }
    return
  }

  if (sig.kind === 'answer' && sig.sdp && item.direction === 'outgoing') {
    if (!rt.pc) return
    try {
      await rt.pc.setRemoteDescription({ type: 'answer', sdp: sig.sdp })
      rt.remoteDescSet = true
      await flushRemoteCandidates(rt)
    } catch (err: unknown) {
      cleanupRuntime(transferId, true)
      updateTransfer(transferId, {
        status: 'fallback_ready',
        error: err instanceof Error ? err.message : String(err),
      })
    }
    return
  }

  if (sig.kind === 'ice_candidate' && sig.candidate) {
    const init: RTCIceCandidateInit = {
      candidate: sig.candidate.candidate,
      sdpMid: sig.candidate.sdp_mid ?? null,
      sdpMLineIndex: sig.candidate.sdp_mline_index ?? null,
    }
    if (rt.pc && rt.remoteDescSet) {
      try {
        await rt.pc.addIceCandidate(init)
      } catch {
        // Ignore stale ICE candidate
      }
    } else {
      rt.pendingCandidates.push(init)
    }
  }
}

export function ensureP2pSignalListener(): void {
  if (wireSubscribed) return
  wireSubscribed = true
  onWireEvent('p2p.signal', (_op, data) => {
    void handleIncomingP2pSignal(data)
  })
}
