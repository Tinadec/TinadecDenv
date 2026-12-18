import crypto from 'node:crypto';
import fs from 'node:fs';
import { HttpTestClient } from '../../src/helpers/http.ts';
import {
  probeWslPostgres,
  startEphemeralWslPgCluster,
  type WslPgCluster,
} from '../../src/helpers/pg_wsl.ts';
import {
  allocateEphemeralPort,
  spawnManaged,
  waitForHttpReady,
} from '../../src/helpers/process.ts';
import {
  ChannelId,
  decodeFrame,
  decodeJsonPayload,
  encodeJsonFrame,
  FrameFlags,
  FrameType,
  type WireFrame,
} from '../../src/helpers/ws_frame.ts';
import { MissingLiveCapabilityError, type CapabilityFlag, type TestContext } from '../../src/types.ts';
import {
  startM3MockHarness,
  type BaseRole,
  type HostMode,
  type M3HarnessOptions,
  type M3MockHarness,
} from './_mock_harness.ts';

export function assert(condition: unknown, message: string): asserts condition {
  if (!condition) {
    throw new Error(`Assertion failed: ${message}`);
  }
}

export function assertEqual<T>(actual: T, expected: T, message: string): void {
  if (actual !== expected) {
    throw new Error(`${message}: expected ${JSON.stringify(expected)}, got ${JSON.stringify(actual)}`);
  }
}

export type M3Target =
  | {
      mode: 'mock';
      targetKind: HostMode;
      url: string;
      wsUrl: string;
      client: HttpTestClient;
      harness: M3MockHarness;
    }
  | {
      mode: 'live';
      targetKind: HostMode;
      url: string;
      wsUrl: string;
      client: HttpTestClient;
    };

export async function resolveM3ChannelTarget(
  ctx: TestContext,
  opts: M3HarnessOptions & { target?: 'selfhost' | 'official'; pgDsn?: string } = {},
): Promise<M3Target> {
  const targetKind: HostMode =
    opts.target === 'official' ? 'official_cloud' : opts.hostMode ?? 'selfhost';

  if (ctx.mode === 'mock') {
    const harness = await startM3MockHarness(ctx, { ...opts, hostMode: targetKind });
    return {
      mode: 'mock',
      targetKind,
      url: harness.url,
      wsUrl: harness.wsUrl,
      client: new HttpTestClient(harness.url),
      harness,
    };
  }

  if (targetKind === 'official_cloud') {
    if (ctx.config.officialUrl) {
      const wsUrl = ctx.config.officialUrl.replace(/^http/, 'ws').replace(/\/+$/, '') + '/ws/v1';
      return {
        mode: 'live',
        targetKind,
        url: ctx.config.officialUrl,
        wsUrl,
        client: new HttpTestClient(ctx.config.officialUrl),
      };
    }
    if (ctx.config.officialBin && fs.existsSync(ctx.config.officialBin)) {
      const pgDsn = opts.pgDsn || ctx.config.pgDsn || '';
      if (!pgDsn) {
        throw new MissingLiveCapabilityError(
          'postgres',
          'denv-official requires DENV_PG_DSN in live mode',
        );
      }
      const port = await allocateEphemeralPort();
      const url = `http://127.0.0.1:${port}`;
      const proc = spawnManaged({
        cmd: [ctx.config.officialBin],
        cwd: ctx.tempDir,
        env: {
          DENV_LISTEN_ADDR: `127.0.0.1:${port}`,
          DENV_PG_DSN: pgDsn,
        },
      });
      ctx.onCleanup(() => proc.killTree());
      await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });
      return {
        mode: 'live',
        targetKind,
        url,
        wsUrl: `ws://127.0.0.1:${port}/ws/v1`,
        client: new HttpTestClient(url),
      };
    }
    throw new MissingLiveCapabilityError(
      'official',
      'Set DENV_OFFICIAL_URL or build artifacts/server/denv-official',
    );
  }

  if (ctx.config.selfhostUrl) {
    const wsUrl = ctx.config.selfhostUrl.replace(/^http/, 'ws').replace(/\/+$/, '') + '/ws/v1';
    return {
      mode: 'live',
      targetKind,
      url: ctx.config.selfhostUrl,
      wsUrl,
      client: new HttpTestClient(ctx.config.selfhostUrl),
    };
  }
  if (ctx.config.selfhostBin && fs.existsSync(ctx.config.selfhostBin)) {
    const port = await allocateEphemeralPort();
    const url = `http://127.0.0.1:${port}`;
    const proc = spawnManaged({
      cmd: [ctx.config.selfhostBin],
      cwd: ctx.tempDir,
      env: {
        DENV_LISTEN_ADDR: `127.0.0.1:${port}`,
        DENV_DATA_DIR: ctx.tempDir,
        DENV_OFFICIAL_URL: ctx.config.officialUrl || '',
      },
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });
    return {
      mode: 'live',
      targetKind,
      url,
      wsUrl: `ws://127.0.0.1:${port}/ws/v1`,
      client: new HttpTestClient(url),
    };
  }
  throw new MissingLiveCapabilityError(
    'selfhost',
    'Set DENV_SELFHOST_URL or build artifacts/server/denv-selfhost',
  );
}

export async function resolveLivePgCluster(
  ctx: TestContext,
): Promise<{ dsn: string; cluster?: WslPgCluster }> {
  if (ctx.config.pgDsn) {
    return { dsn: ctx.config.pgDsn };
  }
  const probe = await probeWslPostgres(ctx.config.pgWslDistro);
  if (!probe.available) {
    throw new MissingLiveCapabilityError(
      'postgres',
      probe.reason ?? `WSL2 Postgres unavailable in ${ctx.config.pgWslDistro}`,
    );
  }
  const cluster = await startEphemeralWslPgCluster({
    distro: ctx.config.pgWslDistro,
    port: ctx.config.pgWslPort || undefined,
  });
  ctx.onCleanup(() => cluster.stopAndCleanup());
  return { dsn: cluster.dsn, cluster };
}

export function requireMockHarness(
  target: M3Target,
  capability: CapabilityFlag,
  detail: string,
): M3MockHarness {
  if (target.mode !== 'mock') {
    throw new MissingLiveCapabilityError(capability, detail);
  }
  return target.harness;
}

export interface BootstrappedChannel {
  channelId: string;
  conversationId: string;
  ownerId: string;
  ownerToken: string;
  ownerClient: HttpTestClient;
  memberId: string;
  memberToken: string;
  memberClient: HttpTestClient;
  guestId: string;
  guestToken: string;
  guestClient: HttpTestClient;
  hiddenConversationId: string;
}

export async function bootstrapM3Channel(
  ctx: TestContext,
  target: M3Target,
  opts: {
    channelId?: string;
    ownerEmail?: string;
    memberEmail?: string;
    turnEntitled?: boolean;
  } = {},
): Promise<BootstrappedChannel> {
  const channelId = opts.channelId ?? `chn_${crypto.randomBytes(6).toString('hex')}`;
  const ownerId = `usr_owner_${crypto.randomBytes(4).toString('hex')}`;
  const memberId = `usr_member_${crypto.randomBytes(4).toString('hex')}`;
  const guestId = `usr_guest_${crypto.randomBytes(4).toString('hex')}`;

  if (target.mode === 'mock') {
    target.harness.seedChannel({
      channelId,
      name: 'M3 E2E Channel',
      ownerUserId: ownerId,
      ownerEmail: opts.ownerEmail ?? 'owner@tinadec.local',
      ownerName: 'Owner',
      turnEntitled: opts.turnEntitled,
    });
    const mainConv = target.harness.seedConversation({
      channelId,
      title: 'general',
    });
    const hiddenConv = target.harness.seedConversation({
      channelId,
      title: 'internal-secret',
    });
    target.harness.seedMember({
      channelId,
      userId: memberId,
      email: opts.memberEmail ?? 'member@tinadec.local',
      displayName: 'Member',
      baseRole: 'member',
    });
    target.harness.seedMember({
      channelId,
      userId: guestId,
      email: 'guest@tinadec.local',
      displayName: 'Guest',
      baseRole: 'guest',
      guestVisibleConversations: [mainConv.id],
    });
    const ownerToken = target.harness.mintToken({ userId: ownerId, channelId, baseRole: 'owner' });
    const memberToken = target.harness.mintToken({
      userId: memberId,
      channelId,
      baseRole: 'member',
    });
    const guestToken = target.harness.mintToken({ userId: guestId, channelId, baseRole: 'guest' });
    return {
      channelId,
      conversationId: mainConv.id,
      ownerId,
      ownerToken,
      ownerClient: target.client.withBearer(ownerToken),
      memberId,
      memberToken,
      memberClient: target.client.withBearer(memberToken),
      guestId,
      guestToken,
      guestClient: target.client.withBearer(guestToken),
      hiddenConversationId: hiddenConv.id,
    };
  }

  // Live mode flow via public REST API
  throw new MissingLiveCapabilityError(
    target.targetKind === 'official_cloud' ? 'official' : 'selfhost',
    `Live M3 server bootstrap for ${ctx.mode} requires live channel activation & auth tickets`,
  );
}

export function signGithubWebhook(secret: string, rawBody: string): string {
  return 'sha256=' + crypto.createHmac('sha256', secret).update(rawBody, 'utf8').digest('hex');
}

export function signGiteeWebhookHmac(secret: string, timestampMs: number): string {
  return crypto
    .createHmac('sha256', secret)
    .update(`${timestampMs}\n${secret}`, 'utf8')
    .digest('base64');
}

export function signSlackWebhook(secret: string, timestampSec: number, rawBody: string): string {
  return (
    'v0=' +
    crypto
      .createHmac('sha256', secret)
      .update(`v0:${timestampSec}:${rawBody}`, 'utf8')
      .digest('hex')
  );
}

export function signLarkWebhook(
  encryptKey: string,
  timestamp: string,
  nonce: string,
  rawBody: string,
): string {
  return crypto
    .createHash('sha256')
    .update(`${timestamp}${nonce}${encryptKey}${rawBody}`, 'utf8')
    .digest('hex');
}

export function signWecomSha1(
  token: string,
  timestamp: string,
  nonce: string,
  encryptPayload: string,
): string {
  return crypto
    .createHash('sha1')
    .update([token, timestamp, nonce, encryptPayload].sort().join(''), 'utf8')
    .digest('hex');
}

export function signOneBotSha1(secret: string, rawBody: string): string {
  return 'sha1=' + crypto.createHmac('sha1', secret).update(rawBody, 'utf8').digest('hex');
}

export function signQqHmac(secret: string, timestamp: string, rawBody: string): string {
  return crypto
    .createHmac('sha256', secret)
    .update(`${timestamp}${rawBody}`, 'utf8')
    .digest('hex');
}

export function signQqEd25519(privateKeyPem: string, timestamp: string, rawBody: string): string {
  return crypto.sign(null, Buffer.from(`${timestamp}${rawBody}`, 'utf8'), privateKeyPem).toString('hex');
}

export interface DecodedWireMessage {
  frame: WireFrame;
  envelope?: { op: string; data: Record<string, unknown> };
}

export class M3WsClient {
  readonly ws: WebSocket;
  readonly received: DecodedWireMessage[] = [];
  private waiters: Array<{
    predicate: (msg: DecodedWireMessage) => boolean;
    resolve: (msg: DecodedWireMessage) => void;
    reject: (err: Error) => void;
    timer: ReturnType<typeof setTimeout>;
  }> = [];
  private closedResolve?: (ev: { code: number; reason: string }) => void;
  private closedEvent?: { code: number; reason: string };

  private constructor(ws: WebSocket) {
    this.ws = ws;
    ws.binaryType = 'arraybuffer';
    ws.addEventListener('message', (ev) => {
      const buf =
        ev.data instanceof ArrayBuffer
          ? new Uint8Array(ev.data)
          : new Uint8Array(Buffer.from(String(ev.data)));
      const { frame } = decodeFrame(buf);
      let envelope: { op: string; data: Record<string, unknown> } | undefined;
      if (frame.frameType === FrameType.JSON_EVENT || frame.frameType === FrameType.ACK) {
        envelope = decodeJsonPayload<{ op: string; data: Record<string, unknown> }>(frame);
      }
      const item: DecodedWireMessage = { frame, envelope };
      this.received.push(item);
      for (let i = this.waiters.length - 1; i >= 0; i--) {
        const w = this.waiters[i]!;
        if (w.predicate(item)) {
          clearTimeout(w.timer);
          this.waiters.splice(i, 1);
          w.resolve(item);
        }
      }
    });
    ws.addEventListener('close', (ev) => {
      const info = { code: ev.code, reason: ev.reason };
      this.closedEvent = info;
      if (this.closedResolve) this.closedResolve(info);
      for (const w of this.waiters) {
        clearTimeout(w.timer);
        w.reject(new Error(`WebSocket closed (${ev.code}: ${ev.reason}) while waiting for frame`));
      }
      this.waiters = [];
    });
  }

  static async connect(ctx: TestContext, wsUrl: string): Promise<M3WsClient> {
    const ws = new WebSocket(wsUrl);
    await new Promise<void>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`WS connect timeout: ${wsUrl}`)), 5000);
      ws.addEventListener('open', () => {
        clearTimeout(timer);
        resolve();
      });
      ws.addEventListener('error', () => {
        clearTimeout(timer);
        reject(new Error(`WS connect error: ${wsUrl}`));
      });
    });
    const client = new M3WsClient(ws);
    ctx.onCleanup(() => client.close());
    return client;
  }

  sendRaw(bytes: Uint8Array): void {
    this.ws.send(bytes);
  }

  sendJson(
    channelId: number,
    op: string,
    data: unknown,
    opts: { reqId?: number; flags?: number; frameType?: number } = {},
  ): void {
    this.ws.send(encodeJsonFrame(channelId, op, data, opts));
  }

  async hello(opts: {
    token: string;
    deviceId: string;
    deviceRole?: 'worker' | 'viewer';
    clientKind?: 'desktop_aot' | 'pwa_wasm';
  }): Promise<DecodedWireMessage> {
    this.sendJson(
      ChannelId.CTRL,
      'ctrl.hello',
      {
        token: opts.token,
        client_kind: opts.clientKind ?? 'desktop_aot',
        device_id: opts.deviceId,
        device_role: opts.deviceRole ?? 'viewer',
        subscriptions: [],
        exec_cursor: 0,
      },
      { reqId: 1, flags: FrameFlags.EXPECT_ACK },
    );
    return this.waitFor((m) => m.envelope?.op === 'ctrl.hello_ok');
  }

  async waitFor(
    predicate: (msg: DecodedWireMessage) => boolean,
    timeoutMs = 5000,
  ): Promise<DecodedWireMessage> {
    const hit = this.received.find(predicate);
    if (hit) return hit;
    return new Promise<DecodedWireMessage>((resolve, reject) => {
      const timer = setTimeout(() => {
        const idx = this.waiters.findIndex((w) => w.resolve === resolve);
        if (idx >= 0) this.waiters.splice(idx, 1);
        reject(new Error(`Timed out after ${timeoutMs}ms waiting for WS frame`));
      }, timeoutMs);
      this.waiters.push({ predicate, resolve, reject, timer });
    });
  }

  async waitForClose(timeoutMs = 6000): Promise<{ code: number; reason: string }> {
    if (this.closedEvent) return this.closedEvent;
    return new Promise<{ code: number; reason: string }>((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('Timed out waiting for WS close')), timeoutMs);
      this.closedResolve = (ev) => {
        clearTimeout(timer);
        resolve(ev);
      };
    });
  }

  close(): void {
    try {
      if (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING) {
        this.ws.close(1000, 'test_cleanup');
      }
    } catch {
      // ignore
    }
  }
}

export async function openM3WsClient(ctx: TestContext, wsUrl: string): Promise<M3WsClient> {
  return M3WsClient.connect(ctx, wsUrl);
}
