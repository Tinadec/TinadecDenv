import crypto from 'node:crypto';
import fs from 'node:fs';
import {
  base64UrlEncode,
  generateEd25519KeyPair,
  type LicensePayload,
  type LicensePlanTier,
} from '../../src/helpers/ed25519.ts';
import { HttpTestClient } from '../../src/helpers/http.ts';
import type {
  MockOfficialServer,
  MockSelfhostServer,
  OidcProviderConfig,
} from '../../src/helpers/mocks.ts';
import {
  allocateEphemeralPort,
  spawnManaged,
  waitForHttpReady,
} from '../../src/helpers/process.ts';
import { MissingLiveCapabilityError, type TestContext } from '../../src/types.ts';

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

export function generatePkcePair(): { codeVerifier: string; codeChallenge: string } {
  const codeVerifier = base64UrlEncode(crypto.randomBytes(32));
  const codeChallenge = base64UrlEncode(crypto.createHash('sha256').update(codeVerifier).digest());
  return { codeVerifier, codeChallenge };
}

export async function resolveOfficialTarget(
  ctx: TestContext,
  opts: { oidcProvider?: OidcProviderConfig } = {},
): Promise<{ client: HttpTestClient; url: string; mock?: MockOfficialServer }> {
  if (ctx.mode === 'mock') {
    const mock = await ctx.mocks.startMockOfficialHub(opts);
    return { client: new HttpTestClient(mock.url), url: mock.url, mock };
  }
  if (ctx.config.officialUrl) {
    return { client: new HttpTestClient(ctx.config.officialUrl), url: ctx.config.officialUrl };
  }
  if (ctx.config.officialBin && fs.existsSync(ctx.config.officialBin)) {
    if (!ctx.config.pgDsn) {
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
        DENV_PG_DSN: ctx.config.pgDsn,
      },
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });
    return { client: new HttpTestClient(url), url };
  }
  throw new MissingLiveCapabilityError(
    'official',
    'Set DENV_OFFICIAL_URL or build artifacts/server/denv-official',
  );
}

export async function resolveSelfhostTarget(
  ctx: TestContext,
  opts: Parameters<TestContext['mocks']['startMockSelfhostServer']>[0] = {},
): Promise<{ client: HttpTestClient; url: string; wsUrl: string; mock?: MockSelfhostServer }> {
  if (ctx.mode === 'mock') {
    const mock = await ctx.mocks.startMockSelfhostServer(opts);
    return {
      client: new HttpTestClient(mock.url),
      url: mock.url,
      wsUrl: mock.wsUrl,
      mock,
    };
  }
  if (ctx.config.selfhostUrl) {
    const wsUrl = ctx.config.selfhostUrl.replace(/^http/, 'ws') + '/ws/v1';
    return { client: new HttpTestClient(ctx.config.selfhostUrl), url: ctx.config.selfhostUrl, wsUrl };
  }
  if (ctx.config.selfhostBin && fs.existsSync(ctx.config.selfhostBin)) {
    const port = await allocateEphemeralPort();
    const url = `http://127.0.0.1:${port}`;
    const env: Record<string, string> = {
      DENV_LISTEN_ADDR: `127.0.0.1:${port}`,
      DENV_DATA_DIR: ctx.tempDir,
      DENV_OFFICIAL_URL: opts.officialUrl || ctx.config.officialUrl || '',
    };
    if (opts.officialJwks && opts.officialJwks.length > 0) {
      env.DENV_OFFICIAL_JWKS = JSON.stringify({ keys: opts.officialJwks });
    }
    if (opts.licensePubKeyPem) {
      env.DENV_LICENSE_PUBKEY_PEM = opts.licensePubKeyPem;
    }
    const proc = spawnManaged({
      cmd: [ctx.config.selfhostBin],
      cwd: ctx.tempDir,
      env,
    });
    ctx.onCleanup(() => proc.killTree());
    await waitForHttpReady(`${url}/api/v1/health`, { timeoutMs: 15_000 });
    return {
      client: new HttpTestClient(url),
      url,
      wsUrl: `ws://127.0.0.1:${port}/ws/v1`,
    };
  }
  throw new MissingLiveCapabilityError(
    'selfhost',
    'Set DENV_SELFHOST_URL or build artifacts/server/denv-selfhost',
  );
}

export async function registerAndLogin(
  client: HttpTestClient,
  tag: string,
): Promise<{
  user: Record<string, unknown>;
  userId: string;
  email: string;
  handle: string;
  password: string;
  accessToken: string;
  refreshToken: string;
  authedClient: HttpTestClient;
}> {
  const nonce = crypto.randomBytes(4).toString('hex');
  const email = `${tag}_${nonce}@tinadec.local`;
  const handle = `${tag}_${nonce}`.slice(0, 30);
  const password = `P@ssw0rd_${nonce}!`;

  const reg = await client.request<{ user: Record<string, unknown> }>('POST', '/api/v1/auth/register', {
    body: { email, handle, password, display_name: `User ${handle}` },
  });
  assert(reg.status === 200 || reg.status === 201, `Register failed (${reg.status}): ${reg.rawText}`);

  const login = await client.request<{
    access_token: string;
    refresh_token: string;
    expires_in: number;
    user: Record<string, unknown>;
  }>('POST', '/api/v1/auth/login', {
    body: {
      identifier: email,
      password,
      device_id: `dev_e2e_${nonce}`,
      device_name: `e2e-${tag}`,
      client_kind: 'desktop_aot',
    },
  });
  assertEqual(login.status, 200, `Login failed: ${login.rawText}`);
  const userId = String(login.body.user.id);
  return {
    user: login.body.user,
    userId,
    email,
    handle,
    password,
    accessToken: login.body.access_token,
    refreshToken: login.body.refresh_token,
    authedClient: client.withBearer(login.body.access_token),
  };
}

export async function fetchSelfhostInstancePubkey(client: HttpTestClient): Promise<string> {
  const status = await client.request<{ instance_pubkey_hex: string }>('GET', '/api/v1/setup/status');
  assertEqual(status.status, 200, `GET /api/v1/setup/status failed: ${status.rawText}`);
  assert(
    typeof status.body.instance_pubkey_hex === 'string' && status.body.instance_pubkey_hex.length >= 32,
    `Missing instance_pubkey_hex in /api/v1/setup/status: ${status.rawText}`,
  );
  return status.body.instance_pubkey_hex;
}

export function resolveLicenseSigner(
  ctx: TestContext,
  mockOfficial?: MockOfficialServer,
): { privateKeyPem: string; publicKeyPem?: string; keyId: string } {
  if (ctx.mode === 'mock') {
    if (mockOfficial) {
      return {
        privateKeyPem: mockOfficial.licenseKeyPair.privateKeyPem,
        publicKeyPem: mockOfficial.licenseKeyPair.publicKeyPem,
        keyId: mockOfficial.licenseKeyPair.kid,
      };
    }
    const kp = generateEd25519KeyPair('official_lic');
    return {
      privateKeyPem: kp.privateKeyPem,
      publicKeyPem: kp.publicKeyPem,
      keyId: kp.kid,
    };
  }
  if (!ctx.config.licensePrivkeyPem) {
    throw new MissingLiveCapabilityError(
      'selfhost',
      'Set DENV_LICENSE_PRIVKEY_PEM to sign .denv-license fixtures in live mode',
    );
  }
  return {
    privateKeyPem: ctx.config.licensePrivkeyPem,
    publicKeyPem: undefined,
    keyId: 'official_license_1',
  };
}

export function advanceSimulatedClock(
  ctx: TestContext,
  targetMs: number,
  targets: { official?: MockOfficialServer; selfhost?: MockSelfhostServer },
): void {
  if (ctx.mode === 'live') {
    throw new MissingLiveCapabilityError(
      'selfhost',
      'Simulated clock advance is unavailable in live mode',
    );
  }
  targets.official?.setSimulatedNowMs(targetMs);
  targets.selfhost?.setSimulatedNowMs(targetMs);
}

export function setSimulatedGraceUntil(
  ctx: TestContext,
  graceUntilMs: number,
  selfhost?: MockSelfhostServer,
): void {
  if (ctx.mode === 'live') {
    throw new MissingLiveCapabilityError(
      'selfhost',
      'Simulated grace_until override is unavailable in live mode',
    );
  }
  selfhost?.setGraceUntilMs(graceUntilMs);
}

export function entitleChannelOrThrow(
  ctx: TestContext,
  channelId: string,
  mockOfficial?: MockOfficialServer,
): void {
  if (ctx.mode === 'mock') {
    if (!mockOfficial) {
      throw new Error('MockOfficialServer missing in mock mode');
    }
    mockOfficial.setChannelEntitled(channelId, true);
    return;
  }
  throw new MissingLiveCapabilityError(
    'official',
    'Live channel entitlement provisioning hook/config is unavailable for newly registered test channels',
  );
}

export function makeLicensePayload(opts: {
  channelId: string;
  instancePubkeyHex: string;
  planTier?: LicensePlanTier;
  maxMembers: number;
  maxWorkerDevices: number;
  relayEnabled?: boolean;
  allowLocalAuth: boolean;
  graceDays?: number;
  issuedAt?: number;
  expiresAt: number;
}): LicensePayload {
  return {
    channel_id: opts.channelId,
    instance_pubkey_hex: opts.instancePubkeyHex,
    plan_tier: opts.planTier ?? (opts.allowLocalAuth ? 'enterprise_custom' : 'pro_expanded'),
    max_members: opts.maxMembers,
    max_worker_devices: opts.maxWorkerDevices,
    relay_enabled: opts.relayEnabled ?? true,
    allow_local_auth: opts.allowLocalAuth,
    grace_days: opts.graceDays ?? 30,
    issued_at: opts.issuedAt ?? Date.now(),
    expires_at: opts.expiresAt,
  };
}
