import crypto from 'node:crypto';
import fs from 'node:fs';
import zlib from 'node:zlib';
import { HttpTestClient } from '../../src/helpers/http.ts';
import {
  allocateEphemeralPort,
  spawnManaged,
  waitForHttpReady,
} from '../../src/helpers/process.ts';
import {
  ChannelId,
  decodeFrame,
  encodeFrame,
  FrameFlags,
  FrameType,
  MAX_PAYLOAD_BYTES,
  type WireFrame,
  ZSTD_COMPRESS_THRESHOLD_BYTES,
} from '../../src/helpers/ws_frame.ts';
import { MissingLiveCapabilityError, type TestContext } from '../../src/types.ts';
import {
  type BaseRole,
  type M2MockOptions,
  type M2MockServer,
  startM2MockServer,
} from './_mock_harness.ts';

export function assert(condition: unknown, message: string): asserts condition {
  if (!condition) {
    throw new Error(`Assertion failed: ${message}`);
  }
}

export function assertEqual<T>(actual: T, expected: T, message: string): void {
  if (actual !== expected) {
    throw new Error(
      `${message}: expected ${JSON.stringify(expected)}, got ${JSON.stringify(actual)}`,
    );
  }
}

export function genClientId(prefix: string): string {
  return `${prefix}${crypto.randomBytes(12).toString('hex')}`;
}

export interface DecodedWireMessage {
  frame: WireFrame;
  envelope?: { op: string; data: Record<string, unknown> };
}

export function encodeWireFrame(
  input: Omit<WireFrame, 'magic' | 'version' | 'reserved'> & {
    magic?: number;
    version?: number;
    reserved?: number;
  },
): Uint8Array {
  // Wire protocol v1 requires Reserved bytes 6..7 to be zeroed on write
  return encodeFrame({
    ...input,
    reserved: 0x0000,
  });
}

export function decompressZstdStrict(payload: Uint8Array): Uint8Array {
  if (payload.byteLength < 4) {
    throw new Error(`Invalid zstd frame: length ${payload.byteLength} < 4 bytes`);
  }
  const isStandardZstd =
    payload[0] === 0x28 &&
    payload[1] === 0xb5 &&
    payload[2] === 0x2f &&
    payload[3] === 0xfd;
  const isSkippableZstd =
    (payload[0]! & 0xf0) === 0x50 &&
    payload[1] === 0x2a &&
    payload[2] === 0x4d &&
    payload[3] === 0x18;
  if (!isStandardZstd && !isSkippableZstd) {
    throw new Error('Invalid zstd frame magic header');
  }
  const zstdOut = zlib.zstdDecompressSync(payload, {
    maxOutputLength: MAX_PAYLOAD_BYTES,
  });
  if (zstdOut.byteLength > MAX_PAYLOAD_BYTES) {
    throw new Error(`Zstd decompressed size ${zstdOut.byteLength} exceeds 4 MiB`);
  }
  const strictOut = Bun.zstdDecompressSync(payload);
  if (strictOut.byteLength > MAX_PAYLOAD_BYTES) {
    throw new Error(`Zstd decompressed size ${strictOut.byteLength} exceeds 4 MiB`);
  }
  if (strictOut.byteLength !== zstdOut.byteLength) {
    throw new Error(
      `Zstd decompression mismatch (zlib=${zstdOut.byteLength}, strict=${strictOut.byteLength})`,
    );
  }
  return new Uint8Array(strictOut);
}

export function encodeZstdJsonFrame(
  channelId: number,
  op: string,
  data: unknown,
  opts: { reqId?: number; flags?: number; frameType?: number; forceZstd?: boolean } = {},
): Uint8Array {
  const rawBytes = new TextEncoder().encode(JSON.stringify({ op, data }));
  let flags = opts.flags ?? FrameFlags.NONE;
  let payload: Uint8Array = rawBytes;
  const frameType = opts.frameType ?? FrameType.JSON_EVENT;

  if (
    frameType !== FrameType.PING &&
    frameType !== FrameType.PONG &&
    (opts.forceZstd || rawBytes.byteLength > ZSTD_COMPRESS_THRESHOLD_BYTES)
  ) {
    const compressed = new Uint8Array(zlib.zstdCompressSync(rawBytes));
    if (opts.forceZstd || compressed.byteLength < rawBytes.byteLength) {
      payload = compressed;
      flags |= FrameFlags.COMPRESSED_ZSTD;
    }
  }

  return encodeWireFrame({
    channelId,
    frameType,
    flags,
    reqId: opts.reqId ?? 0,
    payload,
  });
}

export function decodeAnyWireFrame(raw: Uint8Array): DecodedWireMessage {
  const { frame, bytesRead } = decodeFrame(raw);
  if (bytesRead !== raw.byteLength) {
    throw new Error(`Unexpected trailing bytes: ${raw.byteLength - bytesRead}`);
  }
  let payload = frame.payload;
  if ((frame.flags & FrameFlags.COMPRESSED_ZSTD) !== 0) {
    payload = decompressZstdStrict(payload);
  }
  const normalizedFrame: WireFrame = {
    ...frame,
    payload,
  };
  if (frame.frameType === FrameType.JSON_EVENT || frame.frameType === FrameType.ACK) {
    const text = new TextDecoder().decode(payload);
    const envelope = JSON.parse(text) as { op: string; data: Record<string, unknown> };
    return { frame: normalizedFrame, envelope };
  }
  return { frame: normalizedFrame };
}

export class M2WsClient {
  private readonly ws: WebSocket;
  private readonly queue: DecodedWireMessage[] = [];
  private readonly waiters: Array<{
    predicate: (msg: DecodedWireMessage) => boolean;
    resolve: (msg: DecodedWireMessage) => void;
    reject: (err: Error) => void;
    timer: ReturnType<typeof setTimeout>;
  }> = [];
  private closeEvent: { code: number; reason: string } | null = null;
  private lastDecodeError: Error | null = null;
  private readonly closeWaiters: Array<{
    resolve: (ev: { code: number; reason: string }) => void;
    reject: (err: Error) => void;
    timer: ReturnType<typeof setTimeout>;
  }> = [];
  private nextReqId = 1;

  private constructor(ws: WebSocket) {
    this.ws = ws;
    ws.binaryType = 'arraybuffer';
    ws.addEventListener('message', (ev) => {
      if (typeof ev.data === 'string') return;
      const raw =
        ev.data instanceof ArrayBuffer
          ? new Uint8Array(ev.data)
          : new Uint8Array(ev.data as ArrayBufferLike);
      let decoded: DecodedWireMessage;
      try {
        decoded = decodeAnyWireFrame(raw);
      } catch (err) {
        const decodeErr = err instanceof Error ? err : new Error(String(err));
        this.lastDecodeError = decodeErr;
        while (this.waiters.length > 0) {
          const w = this.waiters.shift()!;
          clearTimeout(w.timer);
          w.reject(decodeErr);
        }
        return;
      }
      for (let i = 0; i < this.waiters.length; i++) {
        const w = this.waiters[i]!;
        if (w.predicate(decoded)) {
          this.waiters.splice(i, 1);
          clearTimeout(w.timer);
          w.resolve(decoded);
          return;
        }
      }
      this.queue.push(decoded);
    });
    ws.addEventListener('close', (ev) => {
      const info = { code: ev.code, reason: ev.reason };
      this.closeEvent = info;
      while (this.closeWaiters.length > 0) {
        const w = this.closeWaiters.shift()!;
        clearTimeout(w.timer);
        w.resolve(info);
      }
      while (this.waiters.length > 0) {
        const w = this.waiters.shift()!;
        clearTimeout(w.timer);
        w.reject(new Error(`WebSocket closed (${ev.code} ${ev.reason}) while waiting for frame`));
      }
    });
  }

  static async connect(ctx: TestContext, wsUrl: string): Promise<M2WsClient> {
    const ws = await new Promise<WebSocket>((resolve, reject) => {
      const sock = new WebSocket(wsUrl);
      sock.binaryType = 'arraybuffer';
      const timer = setTimeout(() => {
        try {
          sock.close();
        } catch {
          // ignore
        }
        reject(new Error(`Timed out connecting to ${wsUrl}`));
      }, 5000);
      sock.addEventListener('open', () => {
        clearTimeout(timer);
        resolve(sock);
      });
      sock.addEventListener('error', () => {
        clearTimeout(timer);
        reject(new Error(`WebSocket error connecting to ${wsUrl}`));
      });
    });
    const client = new M2WsClient(ws);
    ctx.onCleanup(() => client.close());
    return client;
  }

  allocReqId(): number {
    return this.nextReqId++;
  }

  sendRaw(bytes: Uint8Array): void {
    this.ws.send(bytes);
  }

  sendJson(
    channelId: number,
    op: string,
    data: unknown,
    opts: { reqId?: number; flags?: number; compress?: boolean } = {},
  ): number {
    const reqId = opts.reqId ?? this.allocReqId();
    const bytes = opts.compress
      ? encodeZstdJsonFrame(channelId, op, data, {
          reqId,
          flags: opts.flags ?? FrameFlags.NONE,
          forceZstd: true,
        })
      : encodeZstdJsonFrame(channelId, op, data, {
          reqId,
          flags: opts.flags ?? FrameFlags.NONE,
        });
    this.ws.send(bytes);
    return reqId;
  }

  async waitFrame(
    predicate: (msg: DecodedWireMessage) => boolean,
    timeoutMs = 5000,
  ): Promise<DecodedWireMessage> {
    if (this.lastDecodeError) {
      throw this.lastDecodeError;
    }
    for (let i = 0; i < this.queue.length; i++) {
      const msg = this.queue[i]!;
      if (predicate(msg)) {
        this.queue.splice(i, 1);
        return msg;
      }
    }
    if (this.closeEvent) {
      throw new Error(`WebSocket already closed (${this.closeEvent.code} ${this.closeEvent.reason})`);
    }
    return new Promise<DecodedWireMessage>((resolve, reject) => {
      const timer = setTimeout(() => {
        const idx = this.waiters.findIndex((w) => w.resolve === resolve);
        if (idx >= 0) this.waiters.splice(idx, 1);
        reject(new Error(`Timed out after ${timeoutMs}ms waiting for WS frame`));
      }, timeoutMs);
      this.waiters.push({ predicate, resolve, reject, timer });
    });
  }

  getLastDecodeError(): Error | null {
    return this.lastDecodeError;
  }

  async waitAck(reqId: number, timeoutMs = 5000): Promise<DecodedWireMessage> {
    return this.waitFrame(
      (m) => m.frame.frameType === FrameType.ACK && m.frame.reqId === reqId,
      timeoutMs,
    );
  }

  async waitOp(op: string, timeoutMs = 5000): Promise<DecodedWireMessage> {
    return this.waitFrame((m) => m.envelope?.op === op, timeoutMs);
  }

  async expectNoFrame(
    predicate: (msg: DecodedWireMessage) => boolean,
    windowMs = 200,
  ): Promise<void> {
    for (let i = 0; i < this.queue.length; i++) {
      if (predicate(this.queue[i]!)) {
        throw new Error(`Unexpected WS frame received: ${JSON.stringify(this.queue[i]!.envelope)}`);
      }
    }
    await new Promise<void>((resolve, reject) => {
      let settled = false;
      const timer = setTimeout(() => {
        if (!settled) {
          settled = true;
          const idx = this.waiters.findIndex((w) => w.resolve === onMatched);
          if (idx >= 0) this.waiters.splice(idx, 1);
          resolve();
        }
      }, windowMs);
      const onMatched = (msg: DecodedWireMessage) => {
        if (!settled) {
          settled = true;
          clearTimeout(timer);
          reject(new Error(`Unexpected WS frame received: ${JSON.stringify(msg.envelope)}`));
        }
      };
      this.waiters.push({
        predicate,
        resolve: onMatched,
        reject: () => {
          // closing socket does not count as unexpected frame
          if (!settled) {
            settled = true;
            clearTimeout(timer);
            resolve();
          }
        },
        timer,
      });
    });
  }

  async waitClose(timeoutMs = 5000): Promise<{ code: number; reason: string }> {
    if (this.closeEvent) return this.closeEvent;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        const idx = this.closeWaiters.findIndex((w) => w.resolve === resolve);
        if (idx >= 0) this.closeWaiters.splice(idx, 1);
        reject(new Error(`Timed out after ${timeoutMs}ms waiting for WS close`));
      }, timeoutMs);
      this.closeWaiters.push({ resolve, reject, timer });
    });
  }

  async hello(opts: {
    token: string;
    deviceId: string;
    deviceRole?: 'worker' | 'viewer';
    clientKind?: 'desktop_aot' | 'pwa_wasm';
    subscriptions?: Array<{ conversation_id: string; after_seq: number }>;
    execCursor?: number;
  }): Promise<{ ack: DecodedWireMessage; payload: Record<string, unknown> }> {
    const reqId = this.sendJson(
      ChannelId.CTRL,
      'ctrl.hello',
      {
        token: opts.token,
        client_kind: opts.clientKind ?? 'desktop_aot',
        device_id: opts.deviceId,
        device_role: opts.deviceRole ?? 'viewer',
        subscriptions: opts.subscriptions ?? [],
        exec_cursor: opts.execCursor ?? 0,
      },
      { flags: FrameFlags.EXPECT_ACK },
    );
    const ack = await this.waitAck(reqId);
    return { ack, payload: ack.envelope?.data ?? {} };
  }

  close(): void {
    try {
      if (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING) {
        this.ws.close(1000, 'test cleanup');
      }
    } catch {
      // ignore
    }
  }
}

export interface M2Target {
  url: string;
  wsUrl: string;
  channelId: string;
  ownerUserId: string;
  generalConversationId: string;
  unauthedClient: HttpTestClient;
  ownerClient: HttpTestClient;
  ownerToken: string;
  mintToken(userId: string, opts?: { aud?: string; expOffsetSec?: number }): string;
  seedMember(
    userId: string,
    baseRole: BaseRole,
    opts?: { handle?: string; displayName?: string; roleTagIds?: string[] },
  ): Promise<{ userId: string; token: string; client: HttpTestClient }>;
  seedWorkerDevice(deviceId: string, ownerUserId: string): Promise<void>;
  mock?: M2MockServer;
}

export async function sendImMessage(
  ctx: TestContext,
  target: M2Target,
  opts: {
    conversationId?: string;
    body: string;
    kind?: string;
    clientMsgId?: string;
    threadRootId?: string | null;
    replyToId?: string | null;
    payloadJson?: Record<string, unknown>;
    mentions?: Array<{ kind: 'user' | 'agent'; id: string }>;
    attachments?: string[];
    token?: string;
    deviceId?: string;
    ws?: M2WsClient;
    expectError?: boolean;
  },
): Promise<{
  ok: boolean;
  messageId: string;
  seq: number;
  createdAt: number;
  deduplicated: boolean;
  errorCode?: string;
  errorMessage?: string;
}> {
  const ownWs = !opts.ws;
  const ws = opts.ws ?? (await M2WsClient.connect(ctx, target.wsUrl));
  try {
    if (ownWs) {
      const helloRes = await ws.hello({
        token: opts.token ?? target.ownerToken,
        deviceId: opts.deviceId ?? genClientId('dev_im_'),
      });
      assertEqual(helloRes.ack.frame.flags & FrameFlags.ERROR, 0, 'sendImMessage ctrl.hello failed');
    }
    const reqId = ws.sendJson(
      ChannelId.IM,
      'im.send',
      {
        client_msg_id: opts.clientMsgId ?? genClientId('cmsg_'),
        conversation_id: opts.conversationId ?? target.generalConversationId,
        kind: opts.kind ?? 'text',
        body: opts.body,
        ...(opts.threadRootId !== undefined ? { thread_root_id: opts.threadRootId } : {}),
        ...(opts.replyToId !== undefined ? { reply_to_id: opts.replyToId } : {}),
        ...(opts.payloadJson !== undefined ? { payload_json: opts.payloadJson } : {}),
        ...(opts.mentions !== undefined ? { mentions: opts.mentions } : {}),
        ...(opts.attachments !== undefined ? { attachments: opts.attachments } : {}),
      },
      { flags: FrameFlags.EXPECT_ACK },
    );
    const ack = await ws.waitAck(reqId);
    const isErr = (ack.frame.flags & FrameFlags.ERROR) !== 0;
    const d = ack.envelope?.data ?? {};
    if (isErr) {
      if (!opts.expectError) {
        throw new Error(
          `im.send failed unexpectedly: code=${String(d.code)} message=${String(d.message)}`,
        );
      }
      return {
        ok: false,
        messageId: '',
        seq: 0,
        createdAt: 0,
        deduplicated: false,
        errorCode: typeof d.code === 'string' ? d.code : 'unknown_error',
        errorMessage: typeof d.message === 'string' ? d.message : '',
      };
    }
    if (opts.expectError) {
      throw new Error(`Expected im.send to fail, but succeeded with message_id=${String(d.message_id)}`);
    }
    return {
      ok: true,
      messageId: String(d.message_id ?? ''),
      seq: Number(d.seq ?? 0),
      createdAt: Number(d.created_at ?? 0),
      deduplicated: Boolean(d.deduplicated),
    };
  } finally {
    if (ownWs) {
      ws.close();
    }
  }
}

function decodeJwtSub(token: string): string | undefined {
  const parts = token.split('.');
  if (parts.length !== 3) return undefined;
  try {
    const json = JSON.parse(Buffer.from(parts[1]!, 'base64url').toString('utf8')) as { sub?: string };
    return typeof json.sub === 'string' ? json.sub : undefined;
  } catch {
    return undefined;
  }
}

export async function resolveM2Target(
  ctx: TestContext,
  opts: M2MockOptions = {},
): Promise<M2Target> {
  if (ctx.mode === 'mock') {
    const mock = await startM2MockServer(opts);
    ctx.onCleanup(() => mock.stop());
    const ownerToken = mock.mintChannelTicket(mock.ownerUserId);
    const unauthedClient = new HttpTestClient(mock.url);
    return {
      url: mock.url,
      wsUrl: mock.wsUrl,
      channelId: mock.channelId,
      ownerUserId: mock.ownerUserId,
      generalConversationId: mock.generalConversationId,
      unauthedClient,
      ownerClient: unauthedClient.withBearer(ownerToken),
      ownerToken,
      mintToken: (userId, tOpts) => mock.mintChannelTicket(userId, tOpts),
      seedMember: async (userId, baseRole, mOpts) => {
        mock.seedMember(userId, baseRole, mOpts);
        const token = mock.mintChannelTicket(userId);
        return { userId, token, client: unauthedClient.withBearer(token) };
      },
      seedWorkerDevice: async (deviceId, ownerUid) => {
        mock.seedWorkerDevice(deviceId, ownerUid);
      },
      mock,
    };
  }

  // Live mode routing: use configured live server/binary + credentials; fail loudly via MissingLiveCapabilityError if missing
  if (opts.hostMode === 'official_free' || opts.hostMode === 'official_cloud') {
    let baseUrl = ctx.config.officialUrl;
    if (!baseUrl && ctx.config.officialBin && fs.existsSync(ctx.config.officialBin)) {
      if (!ctx.config.pgDsn) {
        throw new MissingLiveCapabilityError(
          'postgres',
          'denv-official requires DENV_PG_DSN in live mode',
        );
      }
      const port = await allocateEphemeralPort();
      baseUrl = `http://127.0.0.1:${port}`;
      const proc = spawnManaged({
        cmd: [ctx.config.officialBin],
        cwd: ctx.tempDir,
        env: { DENV_LISTEN_ADDR: `127.0.0.1:${port}`, DENV_PG_DSN: ctx.config.pgDsn },
      });
      ctx.onCleanup(() => proc.killTree());
      await waitForHttpReady(`${baseUrl}/api/v1/health`, { timeoutMs: 15_000 });
    }
    if (!baseUrl) {
      throw new MissingLiveCapabilityError(
        'official',
        'Set DENV_OFFICIAL_URL or build artifacts/server/denv-official for live E2E-M2 official tests',
      );
    }

    const ownerToken = process.env.DENV_OFFICIAL_TOKEN?.trim() || '';
    const channelId = process.env.DENV_OFFICIAL_CHANNEL_ID?.trim() || '';
    if (!ownerToken || !channelId) {
      throw new MissingLiveCapabilityError(
        'official',
        `Live official target ${baseUrl} requires DENV_OFFICIAL_TOKEN and DENV_OFFICIAL_CHANNEL_ID`,
      );
    }

    const unauthedClient = new HttpTestClient(baseUrl);
    const ownerClient = unauthedClient.withBearer(ownerToken);
    const wsUrl = `${baseUrl.replace(/^http/, 'ws')}/ws/v1`;
    let generalConversationId = process.env.DENV_OFFICIAL_CONVERSATION_ID?.trim() || '';
    if (!generalConversationId) {
      const convs = await ownerClient.request<{ items?: Array<{ id: string }> }>('GET', '/api/v1/conversations');
      if (convs.status === 200 && convs.body.items && convs.body.items.length > 0) {
        generalConversationId = convs.body.items[0]!.id;
      }
    }
    if (!generalConversationId) {
      throw new MissingLiveCapabilityError(
        'official',
        `Live official target ${baseUrl} requires an accessible conversation (DENV_OFFICIAL_CONVERSATION_ID)`,
      );
    }
    const ownerUserId =
      process.env.DENV_OFFICIAL_OWNER_USER_ID?.trim() || decodeJwtSub(ownerToken) || 'usr_owner_01';

    return {
      url: baseUrl,
      wsUrl,
      channelId,
      ownerUserId,
      generalConversationId,
      unauthedClient,
      ownerClient,
      ownerToken,
      mintToken: () => {
        throw new MissingLiveCapabilityError(
          'official',
          'Arbitrary ChannelTicket minting is only available in mock mode',
        );
      },
      seedMember: async () => {
        throw new MissingLiveCapabilityError(
          'official',
          'Live member seeding requires pre-provisioned multi-user tokens in official mode',
        );
      },
      seedWorkerDevice: async (deviceId, _ownerUid) => {
        const res = await ownerClient.request('POST', '/api/v1/devices', {
          body: { id: deviceId, display_name: `LiveWorker-${deviceId}`, os_platform: process.platform },
        });
        if (res.status !== 201 && res.status !== 200) {
          throw new Error(`Live seedWorkerDevice failed (${res.status}): ${res.rawText}`);
        }
      },
    };
  }

  let baseUrl = ctx.config.selfhostUrl;
  if (!baseUrl && ctx.config.selfhostBin && fs.existsSync(ctx.config.selfhostBin)) {
    const port = await allocateEphemeralPort();
    baseUrl = `http://127.0.0.1:${port}`;
    const proc = spawnManaged({
      cmd: [ctx.config.selfhostBin],
      cwd: ctx.tempDir,
      env: { DENV_LISTEN_ADDR: `127.0.0.1:${port}`, DENV_DATA_DIR: ctx.tempDir },
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${baseUrl}/api/v1/health`, { timeoutMs: 15_000 });
  }
  if (!baseUrl) {
    throw new MissingLiveCapabilityError(
      'selfhost',
      'Set DENV_SELFHOST_URL or build artifacts/server/denv-selfhost for live E2E-M2 tests',
    );
  }

  const unauthedClient = new HttpTestClient(baseUrl);
  const status = await unauthedClient.request<{ initialized?: boolean; channel_id?: string }>(
    'GET',
    '/api/v1/setup/status',
  );
  if (status.status !== 200) {
    throw new MissingLiveCapabilityError(
      'selfhost',
      `Live selfhost server at ${baseUrl} returned ${status.status} on /api/v1/setup/status`,
    );
  }

  const ownerToken = process.env.DENV_SELFHOST_OWNER_TOKEN?.trim() || '';
  const channelId =
    process.env.DENV_SELFHOST_CHANNEL_ID?.trim() || status.body?.channel_id || '';
  if (!ownerToken || !channelId) {
    throw new MissingLiveCapabilityError(
      'selfhost',
      `Live selfhost server at ${baseUrl} requires DENV_SELFHOST_OWNER_TOKEN and DENV_SELFHOST_CHANNEL_ID`,
    );
  }

  const ownerClient = unauthedClient.withBearer(ownerToken);
  const wsUrl = `${baseUrl.replace(/^http/, 'ws')}/ws/v1`;
  let generalConversationId = process.env.DENV_SELFHOST_CONVERSATION_ID?.trim() || '';
  if (!generalConversationId) {
    const convs = await ownerClient.request<{ items?: Array<{ id: string }> }>('GET', '/api/v1/conversations');
    if (convs.status === 200 && convs.body.items && convs.body.items.length > 0) {
      generalConversationId = convs.body.items[0]!.id;
    }
  }
  if (!generalConversationId) {
    throw new MissingLiveCapabilityError(
      'selfhost',
      `Live selfhost server at ${baseUrl} has no accessible conversation (set DENV_SELFHOST_CONVERSATION_ID)`,
    );
  }

  const ownerUserId =
    process.env.DENV_SELFHOST_OWNER_USER_ID?.trim() || decodeJwtSub(ownerToken) || 'usr_owner_01';

  return {
    url: baseUrl,
    wsUrl,
    channelId,
    ownerUserId,
    generalConversationId,
    unauthedClient,
    ownerClient,
    ownerToken,
    mintToken: () => {
      throw new MissingLiveCapabilityError(
        'selfhost',
        'Arbitrary ChannelTicket minting is only available in mock mode',
      );
    },
    seedMember: async (userId, baseRole, mOpts) => {
      if (baseRole !== 'member' && baseRole !== 'guest') {
        throw new MissingLiveCapabilityError(
          'selfhost',
          `Live seedMember only supports 'member' or 'guest' invites (got '${baseRole}')`,
        );
      }
      const inv = await ownerClient.request<{ invite_code?: string }>('POST', '/api/v1/channel/invites', {
        body: { base_role: baseRole, max_uses: 1 },
      });
      if (inv.status !== 201 && inv.status !== 200 || !inv.body.invite_code) {
        throw new MissingLiveCapabilityError(
          'selfhost',
          `Live invite creation failed (${inv.status}): ${inv.rawText}`,
        );
      }
      const handle = mOpts?.handle ?? `${userId}_${crypto.randomBytes(3).toString('hex')}`;
      const reg = await unauthedClient.request<{ access_token?: string; user?: { id: string } }>(
        'POST',
        '/api/v1/auth/register',
        {
          body: {
            handle,
            email: `${handle}@e2e.local`,
            password: 'E2eTestPassword!123',
            display_name: mOpts?.displayName ?? handle,
          },
        },
      );
      if ((reg.status !== 201 && reg.status !== 200) || !reg.body.access_token || !reg.body.user?.id) {
        throw new MissingLiveCapabilityError(
          'selfhost',
          `Live member auth/register failed (${reg.status}): ${reg.rawText}`,
        );
      }
      const memberClient = unauthedClient.withBearer(reg.body.access_token);
      const join = await memberClient.request('POST', '/api/v1/channel/join', {
        body: { invite_code: inv.body.invite_code, handle, display_name: mOpts?.displayName ?? handle },
      });
      if (join.status !== 200 && join.status !== 201) {
        throw new MissingLiveCapabilityError(
          'selfhost',
          `Live channel/join failed (${join.status}): ${join.rawText}`,
        );
      }
      // Exchange access_token for a ChannelTicket via POST /api/v1/auth/channel-ticket if supported by target
      let memberToken = reg.body.access_token;
      try {
        const ticketRes = await memberClient.request<{ ticket_jwt?: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: channelId } },
        );
        if ((ticketRes.status === 200 || ticketRes.status === 201) && ticketRes.body?.ticket_jwt) {
          memberToken = ticketRes.body.ticket_jwt;
        }
      } catch {
        // Fallback to access_token if target does not expose /api/v1/auth/channel-ticket
      }
      return {
        userId: reg.body.user.id,
        token: memberToken,
        client: unauthedClient.withBearer(memberToken),
      };
    },
    seedWorkerDevice: async (deviceId, _ownerUid) => {
      const res = await ownerClient.request('POST', '/api/v1/devices', {
        body: { id: deviceId, display_name: `LiveWorker-${deviceId}`, os_platform: process.platform },
      });
      if (res.status !== 201 && res.status !== 200) {
        throw new Error(`Live seedWorkerDevice failed (${res.status}): ${res.rawText}`);
      }
    },
  };
}
