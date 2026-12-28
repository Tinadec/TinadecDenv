import {
  WireChannel,
  WireFlag,
  WireFrameKind,
  WireProtocol,
} from '../generated/contracts.gen.ts'
import {
  type CachedConversation,
  type CachedMessage,
  createIdbCacheStore,
  type OutboxEntry,
  type P2pPartMeta,
  type WorkerCacheStore,
} from './idbStore.ts'
import {
  decodeWireEnvelope,
  decodeWireFrame,
  encodeWireControlFrame,
  encodeWireJsonFrame,
  WireDecodeError,
} from './wireCodec.ts'

export interface WorkerWebSocketLike {
  binaryType: string
  readonly readyState: number
  onopen: ((ev: unknown) => void) | null
  onmessage: ((ev: { data: unknown }) => void) | null
  onclose: ((ev: { code?: number; reason?: string }) => void) | null
  onerror: ((ev: unknown) => void) | null
  send(data: Uint8Array | ArrayBuffer): void
  close(code?: number, reason?: string): void
}

export interface WorkerEngineOptions {
  emit: (event: Record<string, unknown>) => void
  store?: WorkerCacheStore
  createWebSocket?: (url: string) => WorkerWebSocketLike
  pingIntervalMs?: number
  maxBackoffMs?: number
}

interface ChannelSession {
  channelId: string
  wsUrl: string
  token: string
  deviceId: string
  ws: WorkerWebSocketLike | null
  connected: boolean
  authFailed: boolean
  stopped: boolean
  backoffMs: number
  pingTimer: ReturnType<typeof setInterval> | null
  reconnectTimer: ReturnType<typeof setTimeout> | null
}

const WS_OPEN = 1

export function buildChannelWsUrl(rawUrl: string, channelId: string): string {
  if (!rawUrl) return ''
  try {
    const u = new URL(rawUrl)
    if (u.protocol === 'https:') u.protocol = 'wss:'
    else if (u.protocol === 'http:') u.protocol = 'ws:'
    const trimmedPath = u.pathname.replace(/\/+$/, '')
    if (!trimmedPath.toLowerCase().endsWith('/ws/v1')) {
      u.pathname = `${trimmedPath}/ws/v1`
    }
    const cid = channelId.trim()
    const low = cid.toLowerCase()
    if (cid && low !== 'official_home' && low !== 'home' && low !== 'chn_default') {
      u.searchParams.set('channel_id', cid)
    }
    return u.toString()
  } catch {
    return rawUrl
  }
}

export function sanitizeP2pFileName(name: string): string {
  const base = name.replace(/\\/g, '/').split('/').pop() ?? 'file'
  const cleaned = base.replace(/[\u0000-\u001f<>:"|?*]/g, '_').trim()
  return cleaned && cleaned !== '.' && cleaned !== '..' ? cleaned : 'file'
}

async function computeSha256Hex(bytes: Uint8Array): Promise<string> {
  const copy = new Uint8Array(bytes.byteLength)
  copy.set(bytes)
  const digest = await crypto.subtle.digest('SHA-256', copy)
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, '0')).join('')
}

function toBytes(data: unknown): Promise<Uint8Array | null> {
  if (data instanceof Uint8Array) return Promise.resolve(data)
  if (data instanceof ArrayBuffer) return Promise.resolve(new Uint8Array(data))
  if (typeof Blob !== 'undefined' && data instanceof Blob) {
    return data.arrayBuffer().then((buf) => new Uint8Array(buf))
  }
  return Promise.resolve(null)
}

export function createWorkerEngine(options: WorkerEngineOptions) {
  const emit = options.emit
  const store = options.store ?? createIdbCacheStore()
  const makeWs =
    options.createWebSocket ??
    ((url: string): WorkerWebSocketLike => {
      const ws = new WebSocket(url)
      ws.binaryType = 'arraybuffer'
      return ws
    })
  const pingIntervalMs = options.pingIntervalMs ?? Math.min(20_000, WireProtocol.PingIntervalMs)
  const maxBackoffMs = options.maxBackoffMs ?? 15_000

  const sessions = new Map<string, ChannelSession>()
  let userId = ''
  let deviceId = `dev_${Date.now()}`
  let reqSeq = 1

  function stopSession(channelId: string): void {
    const st = sessions.get(channelId)
    if (!st) return
    st.stopped = true
    st.connected = false
    if (st.pingTimer) {
      clearInterval(st.pingTimer)
      st.pingTimer = null
    }
    if (st.reconnectTimer) {
      clearTimeout(st.reconnectTimer)
      st.reconnectTimer = null
    }
    if (st.ws) {
      try {
        st.ws.close(1000, 'restarting')
      } catch {
        // Ignore close errors
      }
      st.ws = null
    }
    sessions.delete(channelId)
  }

  function sendJsonOverSession(
    st: ChannelSession,
    wireChannel: number,
    op: string,
    data: unknown,
    opts?: { frameType?: number; flags?: number; reqId?: number },
  ): boolean {
    if (!st.ws || st.ws.readyState !== WS_OPEN) return false
    const frame = encodeWireJsonFrame(wireChannel, op, data, {
      frameType: opts?.frameType ?? WireFrameKind.JsonEvent,
      flags: opts?.flags ?? WireFlag.None,
      reqId: opts?.reqId ?? ++reqSeq,
    })
    st.ws.send(frame)
    return true
  }

  async function replayPendingOutbox(channelId: string): Promise<number> {
    const st = sessions.get(channelId)
    if (!st || !st.connected || !st.ws || st.ws.readyState !== WS_OPEN) return 0
    const rows = await store.listOutbox(channelId)
    let replayed = 0
    for (const entry of rows) {
      if (entry.state === 'acked') continue
      const sent = sendJsonOverSession(
        st,
        WireChannel.Im,
        'im.send',
        {
          channel_id: entry.channel_id,
          conversation_id: entry.conversation_id,
          client_msg_id: entry.client_msg_id,
          kind: entry.kind,
          body: entry.body_text,
          body_text: entry.body_text,
        },
        { flags: WireFlag.ExpectAck },
      )
      if (!sent) break
      entry.attempts += 1
      entry.state = 'sending'
      entry.updated_at = Date.now()
      await store.putOutbox(entry)
      replayed += 1
    }
    return replayed
  }

  async function startSession(cfg: {
    channelId: string
    wsUrl: string
    token: string
    deviceId?: string
  }): Promise<void> {
    const channelId = cfg.channelId.trim() || 'chn_default'
    const wsUrl = buildChannelWsUrl(cfg.wsUrl, channelId)
    stopSession(channelId)
    if (!wsUrl || !cfg.token) return

    await store.upsertEndpoint({
      channel_id: channelId,
      ws_url: wsUrl,
      endpoint_url: wsUrl,
      token: cfg.token,
      updated_at: Date.now(),
    })

    const st: ChannelSession = {
      channelId,
      wsUrl,
      token: cfg.token,
      deviceId: cfg.deviceId || deviceId,
      ws: null,
      connected: false,
      authFailed: false,
      stopped: false,
      backoffMs: 1000,
      pingTimer: null,
      reconnectTimer: null,
    }
    sessions.set(channelId, st)

    const connect = () => {
      if (st.stopped || st.authFailed) return
      if (st.reconnectTimer) {
        clearTimeout(st.reconnectTimer)
        st.reconnectTimer = null
      }
      let ws: WorkerWebSocketLike
      try {
        ws = makeWs(st.wsUrl)
        ws.binaryType = 'arraybuffer'
      } catch (err) {
        emit({ type: 'worker.error', channel_id: channelId, code: 'ws_dial_failed', message: String(err) })
        return
      }
      st.ws = ws

      ws.onopen = () => {
        if (st.ws !== ws || st.stopped) return
        try {
          sendJsonOverSession(
            st,
            WireChannel.Ctrl,
            'ctrl.hello',
            {
              token: st.token,
              client_kind: 'web',
              device_id: st.deviceId,
              device_role: 'viewer',
              subscriptions: [],
              exec_cursor: 0,
            },
            { flags: WireFlag.ExpectAck },
          )
        } catch (err) {
          emit({ type: 'worker.error', channel_id: channelId, code: 'ws_hello_failed', message: String(err) })
        }
      }

      ws.onmessage = async (ev) => {
        if (st.ws !== ws || st.stopped) return
        const bytes = await toBytes(ev.data)
        if (!bytes) return

        let frame
        try {
          frame = decodeWireFrame(bytes)
        } catch (err) {
          const code = err instanceof WireDecodeError ? err.code : 'decode_failed'
          emit({ type: 'worker.error', channel_id: channelId, code, message: String(err) })
          return
        }

        if (frame.frameType === WireFrameKind.Ping) {
          if (ws.readyState === WS_OPEN) {
            ws.send(encodeWireControlFrame(WireFrameKind.Pong, frame.reqId))
          }
          return
        }
        if (frame.frameType === WireFrameKind.Pong) return

        const env = decodeWireEnvelope(frame)
        if (!env) return

        if (env.op === 'ctrl.hello_ok') {
          st.connected = true
          st.backoffMs = 1000
          if (!st.pingTimer) {
            st.pingTimer = setInterval(() => {
              if (st.ws && st.ws.readyState === WS_OPEN) {
                try {
                  st.ws.send(encodeWireControlFrame(WireFrameKind.Ping, ++reqSeq))
                } catch {
                  // onclose drives reconnect
                }
              }
            }, pingIntervalMs)
          }
          emit({ type: 'ws.hello_ok', channel_id: channelId, occurred_at: Date.now(), payload: env.data })
          emit({ type: 'channel.wire_event', channel_id: channelId, payload: env })
          void replayPendingOutbox(channelId)
          return
        }

        if (env.op === 'ctrl.error' && (frame.flags & WireFlag.Error) !== 0) {
          const d = env.data && typeof env.data === 'object' ? (env.data as Record<string, unknown>) : {}
          const status = Number(d.status ?? 0)
          const code = String(d.code ?? '')
          if (status === 401 || status === 403 || code === 'unauthorized' || code === 'forbidden') {
            st.authFailed = true
            st.connected = false
            emit({
              type: 'ws.auth_error',
              channel_id: channelId,
              occurred_at: Date.now(),
              code: code || 'unauthorized',
              message: String(d.message ?? 'authentication required'),
              payload: env.data,
            })
            return
          }
        }

        if (env.op === 'im.event' && env.data && typeof env.data === 'object') {
          const d = env.data as Record<string, unknown>
          const msg = d.message && typeof d.message === 'object' ? (d.message as CachedMessage) : null
          if (msg?.id && msg.conversation_id) {
            await store.upsertMessages(channelId, [msg])
            if (typeof msg.seq === 'number') {
              await store.setCursor(channelId, msg.conversation_id, msg.seq)
            }
            if (msg.client_msg_id) {
              const outboxRows = await store.listOutbox(channelId)
              for (const row of outboxRows) {
                if (row.client_msg_id === msg.client_msg_id) {
                  await store.deleteOutbox(row.local_id)
                }
              }
            }
          }
        }

        emit({ type: 'channel.wire_event', channel_id: channelId, payload: env })
      }

      ws.onclose = (ev) => {
        st.connected = false
        if (st.pingTimer) {
          clearInterval(st.pingTimer)
          st.pingTimer = null
        }
        if (st.ws === ws) st.ws = null
        if (st.stopped) return
        emit({
          type: 'ws.disconnected',
          channel_id: channelId,
          occurred_at: Date.now(),
          message: ev?.reason || `ws closed (${ev?.code || 1000})`,
        })
        if (!st.authFailed) {
          const jitter = Math.floor(Math.random() * 250)
          const delay = st.backoffMs + jitter
          st.backoffMs = Math.min(maxBackoffMs, st.backoffMs * 2)
          st.reconnectTimer = setTimeout(connect, delay)
        }
      }

      ws.onerror = () => {
        // onclose drives reconnect cleanly
      }
    }

    connect()
  }

  function resolveSession(channelId?: string): ChannelSession | undefined {
    if (channelId && sessions.has(channelId)) return sessions.get(channelId)
    return sessions.values().next().value
  }

  async function dispatchCommand(msg: Record<string, unknown>): Promise<{ ok: boolean; op: string; data?: unknown; error?: { code: string; message: string } }> {
    const op = String(msg.op ?? '')
    const chId = String(msg.channel_id ?? (msg.data as Record<string, unknown> | undefined)?.channel_id ?? 'chn_default')
    const data = (msg.data && typeof msg.data === 'object' ? msg.data : {}) as Record<string, unknown>

    switch (op) {
      case 'channel.register':
      case 'channel.connect': {
        await startSession({
          channelId: chId,
          wsUrl: String(data.ws_url ?? data.wsUrl ?? data.endpoint_url ?? ''),
          token: String(data.token ?? ''),
          deviceId: data.device_id ? String(data.device_id) : deviceId,
        })
        return { ok: true, op, data: { channel_id: chId } }
      }
      case 'channel.disconnect': {
        stopSession(chId)
        return { ok: true, op, data: { disconnected: true, channel_id: chId } }
      }
      case 'channel.status': {
        const st = resolveSession(chId)
        return {
          ok: true,
          op,
          data: {
            channel_id: st?.channelId ?? chId,
            connected: Boolean(st?.connected),
            auth_failed: Boolean(st?.authFailed),
            ws_url: st?.wsUrl ?? '',
          },
        }
      }
      case 'channel.send_wire_frame': {
        const st = resolveSession(chId)
        if (!st || !st.ws || st.ws.readyState !== WS_OPEN) {
          return { ok: false, op, error: { code: 'ws_disconnected', message: 'WebSocket is not open' } }
        }
        sendJsonOverSession(
          st,
          Number(data.wire_channel ?? WireChannel.Ctrl),
          String(data.op ?? ''),
          data.data ?? null,
          {
            frameType: Number(data.frame_type ?? WireFrameKind.JsonEvent),
            flags: Number(data.flags ?? 0),
            reqId: Number(data.request_or_stream_id ?? ++reqSeq),
          },
        )
        return { ok: true, op, data: { sent: true } }
      }
      case 'im.send': {
        const payload = (data.payload && typeof data.payload === 'object' ? data.payload : data) as Record<string, unknown>
        const forceOffline = Boolean(data.force_offline ?? data.forceOffline)
        const now = Date.now()
        const clientMsgId = String(payload.client_msg_id ?? `cmsg_${now}_${++reqSeq}`)
        const entry: OutboxEntry = {
          local_id: `${chId}:${clientMsgId}`,
          channel_id: chId,
          conversation_id: String(payload.conversation_id ?? 'cnv_general'),
          client_msg_id: clientMsgId,
          kind: String(payload.kind ?? 'text'),
          body_text: String(payload.body_text ?? payload.body ?? ''),
          state: 'pending',
          attempts: 0,
          created_at: now,
          updated_at: now,
        }
        await store.putOutbox(entry)
        const st = resolveSession(chId)
        let sent = false
        if (!forceOffline && st && st.connected && st.ws && st.ws.readyState === WS_OPEN) {
          sent = sendJsonOverSession(
            st,
            WireChannel.Im,
            'im.send',
            {
              channel_id: entry.channel_id,
              conversation_id: entry.conversation_id,
              client_msg_id: entry.client_msg_id,
              kind: entry.kind,
              body: entry.body_text,
              body_text: entry.body_text,
            },
            { flags: WireFlag.ExpectAck },
          )
          if (sent) {
            entry.attempts = 1
            entry.state = 'sending'
            entry.updated_at = Date.now()
            await store.putOutbox(entry)
          }
        }
        return { ok: true, op, data: { local_id: entry.local_id, queued: !sent, sent } }
      }
      case 'im.apply_gap_fill': {
        const convId = String(data.conversation_id ?? '')
        const items = Array.isArray(data.messages) ? (data.messages as CachedMessage[]) : []
        await store.upsertMessages(chId, items)
        let maxSeq = await store.getCursor(chId, convId)
        for (const m of items) {
          if (typeof m?.seq === 'number' && m.seq > maxSeq) maxSeq = m.seq
        }
        if (convId && maxSeq > 0) await store.setCursor(chId, convId, maxSeq)
        return { ok: true, op, data: { applied: items.length, last_seq: maxSeq } }
      }
      case 'outbox.list': {
        return { ok: true, op, data: { items: await store.listOutbox(data.channel_id ? String(data.channel_id) : undefined) } }
      }
      case 'outbox.replay': {
        const count = await replayPendingOutbox(chId)
        return { ok: true, op, data: { replayed: count } }
      }
      case 'cache.upsert_conversations': {
        const items = Array.isArray(data.items) ? (data.items as CachedConversation[]) : []
        await store.upsertConversations(chId, items)
        return { ok: true, op, data: { count: items.length } }
      }
      case 'cache.list_conversations': {
        return { ok: true, op, data: { items: await store.listConversations(chId) } }
      }
      case 'cache.upsert_messages': {
        const items = Array.isArray(data.items) ? (data.items as CachedMessage[]) : []
        await store.upsertMessages(chId, items)
        return { ok: true, op, data: { count: items.length } }
      }
      case 'cache.list_messages': {
        const convId = String(data.conversation_id ?? '')
        const limit = typeof data.limit === 'number' ? data.limit : 100
        return { ok: true, op, data: { items: await store.listMessages(chId, convId, limit) } }
      }
      case 'cache.upsert_today_inbox': {
        const items = Array.isArray(data.items) ? (data.items as Array<{ id: string; [key: string]: unknown }>) : []
        await store.upsertTodayInbox(items)
        return { ok: true, op, data: { count: items.length } }
      }
      case 'cache.remove_today_inbox_item': {
        await store.removeTodayInboxItem(String(data.id ?? ''))
        return { ok: true, op, data: { removed: true } }
      }
      case 'cache.get_today_inbox': {
        return { ok: true, op, data: { items: await store.listTodayInbox() } }
      }
      case 'vault.get': {
        return { ok: true, op, data: { value: await store.getVault(String(data.key ?? '')) } }
      }
      case 'vault.set': {
        await store.setVault(String(data.key ?? ''), String(data.value ?? ''))
        return { ok: true, op, data: { saved: true } }
      }
      case 'vault.delete': {
        await store.deleteVault(String(data.key ?? ''))
        return { ok: true, op, data: { deleted: true } }
      }
      case 'p2p.init_receive': {
        const totalBytes = Math.max(0, Number(data.total_bytes ?? 0))
        const chunkBytes = Math.max(1024, Number(data.chunk_bytes ?? 65_536))
        const meta: P2pPartMeta = {
          transfer_id: String(data.transfer_id ?? `p2p_${Date.now()}`),
          file_name: sanitizeP2pFileName(String(data.file_name ?? 'file')),
          total_bytes: totalBytes,
          chunk_bytes: chunkBytes,
          total_chunks: Math.ceil(totalBytes / chunkBytes),
          received_chunks: [],
          updated_at: Date.now(),
        }
        await store.putP2pMeta(meta)
        return { ok: true, op, data: meta }
      }
      case 'p2p.get_missing_chunks': {
        const meta = await store.getP2pMeta(String(data.transfer_id ?? ''))
        if (!meta) return { ok: false, op, error: { code: 'not_found', message: 'transfer not found' } }
        const got = new Set(meta.received_chunks)
        const missing: number[] = []
        for (let i = 0; i < meta.total_chunks; i++) if (!got.has(i)) missing.push(i)
        return { ok: true, op, data: { transfer_id: meta.transfer_id, missing } }
      }
      case 'p2p.finalize': {
        await store.deleteP2pMeta(String(data.transfer_id ?? ''))
        return { ok: true, op, data: { finalized: true } }
      }
      case 'p2p.compute_chunk_sha256': {
        const raw = data.bytes instanceof Uint8Array
          ? data.bytes
          : data.buffer instanceof ArrayBuffer
            ? new Uint8Array(data.buffer)
            : new Uint8Array(0)
        return { ok: true, op, data: { sha256: await computeSha256Hex(raw) } }
      }
      default:
        return { ok: false, op, error: { code: 'unsupported_op', message: `Unsupported worker op: ${op}` } }
    }
  }

  async function handleMessage(msg: unknown): Promise<void> {
    if (!msg || typeof msg !== 'object') return
    const rec = msg as Record<string, unknown>
    const requestId = (rec.request_id ?? rec.requestId) as string | undefined

    if (rec.type === 'init') {
      userId = String(rec.user_id ?? rec.userId ?? '')
      deviceId = String(rec.device_id ?? rec.deviceId ?? deviceId)
      const channelId = String(rec.channel_id ?? rec.channelId ?? 'chn_default')
      const wsUrl = String(rec.wsUrl ?? rec.ws_url ?? rec.endpoint_url ?? rec.endpointUrl ?? '')
      const token = String(rec.token ?? '')
      if (wsUrl && token) {
        await startSession({ channelId, wsUrl, token, deviceId })
      }
      emit({
        type: 'worker.ready',
        occurred_at: Date.now(),
        payload: { ok: true, user_id: userId, device_id: deviceId, client_kind: 'web', mode: 'ts_worker' },
      })
      return
    }

    if (rec.type === 'reconnect_all') {
      for (const st of sessions.values()) {
        if (!st.connected && !st.authFailed && !st.stopped) {
          void startSession({ channelId: st.channelId, wsUrl: st.wsUrl, token: st.token, deviceId: st.deviceId })
        }
      }
      return
    }

    if (rec.type === 'disconnect') {
      stopSession(String(rec.channel_id ?? 'chn_default'))
      return
    }

    if (rec.type === 'decode_raw_frame') {
      const bytes = await toBytes(rec.bytes ?? rec.buffer)
      if (!bytes) return
      try {
        const frame = decodeWireFrame(bytes)
        emit({ type: 'worker.decoded_frame', ok: true, frame, envelope: decodeWireEnvelope(frame) })
      } catch (err) {
        const code = err instanceof WireDecodeError ? err.code : 'decode_failed'
        emit({ type: 'worker.error', code, message: String(err) })
      }
      return
    }

    if (typeof rec.op === 'string') {
      const res = await dispatchCommand(rec)
      if (requestId) {
        emit({ type: 'worker.command_response', request_id: requestId, ...res })
      }
    }
  }

  function shutdown(): void {
    for (const id of [...sessions.keys()]) stopSession(id)
  }

  return { handleMessage, dispatchCommand, shutdown, startSession, stopSession, replayPendingOutbox }
}
