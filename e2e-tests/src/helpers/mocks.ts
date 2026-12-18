import crypto from 'node:crypto';
import fs from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import type { MockHubController } from '../types.ts';
import {
  base64UrlEncode,
  generateEd25519KeyPair,
  publicKeyPemFromJwk,
  sha256Hex,
  signJwtEdDsa,
  signLicenseFile,
  verifyJwtEdDsa,
  verifyLicenseFile,
  type Ed25519KeyPair,
  type LicensePolicy,
} from './ed25519.ts';
import {
  ChannelId,
  decodeFrame,
  decodeJsonPayload,
  encodeJsonFrame,
  FrameFlags,
  FrameType,
} from './ws_frame.ts';

function genPrefixedId(prefix: string): string {
  return `${prefix}${crypto.randomBytes(12).toString('hex')}`;
}

function problemResponse(
  status: number,
  code: string,
  message: string,
  details?: Record<string, unknown>,
): Response {
  const body = {
    type: `https://tinadec.dev/errors/${code}`,
    title: code,
    status,
    code,
    message,
    details,
    request_id: genPrefixedId('req_'),
  };
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/problem+json; charset=utf-8' },
  });
}

function jsonResponse(status: number, data: unknown): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json; charset=utf-8' },
  });
}

async function readJsonBody(req: Request): Promise<Record<string, unknown> | null> {
  try {
    const text = await req.text();
    if (!text) return {};
    const parsed = JSON.parse(text);
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

function hashPassword(password: string): string {
  const salt = crypto.randomBytes(16).toString('hex');
  const derived = crypto.scryptSync(password, salt, 32).toString('hex');
  return `scrypt$${salt}$${derived}`;
}

function verifyPassword(password: string, stored: string): boolean {
  const parts = stored.split('$');
  if (parts.length !== 3 || parts[0] !== 'scrypt') return false;
  const [, salt, expectedHex] = parts as [string, string, string];
  const derived = crypto.scryptSync(password, salt, 32);
  const expected = Buffer.from(expectedHex, 'hex');
  return derived.length === expected.length && crypto.timingSafeEqual(derived, expected);
}

interface StoredUser {
  id: string;
  email: string;
  handle: string;
  display_name: string;
  password_hash: string;
  avatar_url: string;
  created_at: number;
}

interface StoredSession {
  id: string;
  user_id: string;
  token_family_id: string;
  refresh_token_hash: string;
  rotated: boolean;
  revoked_at: number | null;
  created_at: number;
}

export interface OidcProviderConfig {
  name?: string;
  issuer: string;
  authorizeUrl: string;
  tokenUrl: string;
  jwksUrl: string;
  clientId?: string;
  publicKeyPem: string;
}

export interface MockOfficialServer {
  url: string;
  jwksKeyPair: Ed25519KeyPair;
  licenseKeyPair: Ed25519KeyPair;
  setChannelEntitled(channelId: string, entitled: boolean): void;
  setSimulatedNowMs(ms: number | null): void;
  stop(): Promise<void>;
}

export interface MockSelfhostServer {
  url: string;
  wsUrl: string;
  instanceKeyPair: Ed25519KeyPair;
  setSimulatedNowMs(ms: number | null): void;
  setGraceUntilMs(ms: number): void;
  getStateSnapshot(): {
    activated: boolean;
    channelId: string | null;
    memberCount: number;
    workerCount: number;
    allowLocalAuth: boolean;
    licensed: boolean;
    graceUntil: number;
    readonlyExpired: boolean;
  };
  stop(): Promise<void>;
}

export type OidcFaultMode =
  | 'none'
  | 'expired_id_token'
  | 'wrong_audience'
  | 'wrong_issuer'
  | 'bad_signature';

export interface MockOidcServer {
  url: string;
  issuer: string;
  clientId: string;
  keyPair: Ed25519KeyPair;
  setFaultMode(mode: OidcFaultMode): void;
  issueAuthCode(opts: {
    subject: string;
    email?: string;
    name?: string;
    codeChallenge?: string;
    codeChallengeMethod?: string;
    nonce?: string;
  }): string;
  stop(): Promise<void>;
}

export interface MockCoreServer {
  url: string;
  stop(): Promise<void>;
}

export interface MockSmtpImapServer {
  url: string;
  sentEmails: Array<{ to: string; subject: string; body: string; at: number }>;
  stop(): Promise<void>;
}

export interface MockScmWebhookServer {
  url: string;
  receivedEvents: Array<{ provider: string; event: string; payload: unknown; signature?: string }>;
  signHmacSha256(secret: string, body: string): string;
  stop(): Promise<void>;
}

export async function startMockOidcIdp(
  opts: { issuer?: string; clientId?: string } = {},
): Promise<MockOidcServer> {
  const keyPair = generateEd25519KeyPair('oidc_kid_1');
  const clientId = opts.clientId ?? 'tinadec-denv-official';
  let faultMode: OidcFaultMode = 'none';
  const authCodes = new Map<
    string,
    {
      subject: string;
      email: string;
      name: string;
      codeChallenge?: string;
      codeChallengeMethod?: string;
      nonce?: string;
      used: boolean;
    }
  >();

  let baseUrl = '';
  const server = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req) {
      const url = new URL(req.url);
      const iss = opts.issuer ?? baseUrl;

      if (req.method === 'GET' && url.pathname === '/.well-known/openid-configuration') {
        return jsonResponse(200, {
          issuer: iss,
          authorization_endpoint: `${baseUrl}/authorize`,
          token_endpoint: `${baseUrl}/token`,
          jwks_uri: `${baseUrl}/jwks`,
          response_types_supported: ['code'],
          code_challenge_methods_supported: ['S256'],
        });
      }

      if (req.method === 'GET' && url.pathname === '/jwks') {
        return jsonResponse(200, { keys: [keyPair.jwk] });
      }

      if (req.method === 'GET' && url.pathname === '/authorize') {
        const subject = url.searchParams.get('subject') || 'monaca_usr_1001';
        const email = url.searchParams.get('email') || 'monaca.user@example.com';
        const name = url.searchParams.get('name') || 'Monaca User';
        const codeChallenge = url.searchParams.get('code_challenge') || undefined;
        const codeChallengeMethod = url.searchParams.get('code_challenge_method') || undefined;
        const state = url.searchParams.get('state') || '';
        const redirectUri = url.searchParams.get('redirect_uri') || '';
        const code = genPrefixedId('oidc_code_');
        authCodes.set(code, {
          subject,
          email,
          name,
          codeChallenge,
          codeChallengeMethod,
          used: false,
        });
        return jsonResponse(200, {
          code,
          state,
          redirect_uri: redirectUri,
        });
      }

      if (req.method === 'POST' && url.pathname === '/token') {
        const body = (await readJsonBody(req)) ?? {};
        const code = typeof body.code === 'string' ? body.code : '';
        const codeVerifier = typeof body.code_verifier === 'string' ? body.code_verifier : '';
        const record = authCodes.get(code);
        if (!record || record.used) {
          return problemResponse(401, 'invalid_grant', 'Authorization code missing, invalid, or already used');
        }
        record.used = true;

        if (record.codeChallenge) {
          if (!codeVerifier) {
            return problemResponse(401, 'invalid_pkce_verifier', 'Missing PKCE code_verifier');
          }
          const digest = crypto.createHash('sha256').update(codeVerifier).digest();
          const computed = base64UrlEncode(digest);
          if (computed !== record.codeChallenge) {
            return problemResponse(401, 'invalid_pkce_verifier', 'PKCE code_verifier mismatch');
          }
        }

        const nowSec = Math.floor(Date.now() / 1000);
        let idTokenAud = clientId;
        let idTokenIss = iss;
        let exp = nowSec + 3600;
        let signingKey = keyPair.privateKeyPem;

        if (faultMode === 'expired_id_token') {
          exp = nowSec - 600;
        } else if (faultMode === 'wrong_audience') {
          idTokenAud = 'wrong-client-id';
        } else if (faultMode === 'wrong_issuer') {
          idTokenIss = 'https://evil-idp.invalid';
        } else if (faultMode === 'bad_signature') {
          signingKey = generateEd25519KeyPair('evil').privateKeyPem;
        }

        const idToken = signJwtEdDsa(
          {
            iss: idTokenIss,
            sub: record.subject,
            aud: idTokenAud,
            email: record.email,
            name: record.name,
            iat: nowSec,
            exp,
          },
          signingKey,
          keyPair.kid,
        );

        return jsonResponse(200, {
          access_token: genPrefixedId('oidc_at_'),
          token_type: 'Bearer',
          expires_in: 3600,
          id_token: idToken,
        });
      }

      return problemResponse(404, 'not_found', `Unknown OIDC endpoint ${url.pathname}`);
    },
  });

  baseUrl = `http://127.0.0.1:${server.port}`;

  return {
    url: baseUrl,
    issuer: opts.issuer ?? baseUrl,
    clientId,
    keyPair,
    setFaultMode(mode: OidcFaultMode) {
      faultMode = mode;
    },
    issueAuthCode(params) {
      const code = genPrefixedId('oidc_code_');
      authCodes.set(code, {
        subject: params.subject,
        email: params.email ?? `${params.subject}@example.com`,
        name: params.name ?? params.subject,
        codeChallenge: params.codeChallenge,
        codeChallengeMethod: params.codeChallengeMethod ?? 'S256',
        nonce: params.nonce,
        used: false,
      });
      return code;
    },
    async stop() {
      server.stop(true);
    },
  };
}

export async function startMockOfficialHub(
  opts: { oidcProvider?: OidcProviderConfig } = {},
): Promise<MockOfficialServer> {
  const jwksKeyPair = generateEd25519KeyPair('official_jwks_1');
  const licenseKeyPair = generateEd25519KeyPair('official_license_1');
  let simulatedNowMs: number | null = null;
  const nowMs = () => simulatedNowMs ?? Date.now();

  const users = new Map<string, StoredUser>();
  const usersByEmail = new Map<string, string>();
  const usersByHandle = new Map<string, string>();
  const sessionsById = new Map<string, StoredSession>();
  const sessionsByRefreshHash = new Map<string, string>();
  const ssoLinks = new Map<string, string>(); // `${provider}:${subject}` -> userId
  const ssoStates = new Map<
    string,
    { provider: string; codeChallenge: string; codeChallengeMethod: string; createdAt: number; used: boolean }
  >();

  const friendships = new Map<
    string,
    {
      id: string;
      user_a_id: string;
      user_b_id: string;
      requester_id: string;
      target_user_id: string;
      state: 'pending' | 'accepted' | 'blocked';
      created_at: number;
      updated_at: number;
    }
  >();
  const dmConversations = new Map<
    string,
    {
      id: string;
      kind: 'direct' | 'small_group';
      pair_key: string | null;
      member_ids: string[];
      last_seq: number;
      created_at: number;
      updated_at: number;
    }
  >();
  const dmMessages = new Map<
    string,
    Array<{
      id: string;
      dm_id: string;
      sender_id: string;
      client_msg_id: string;
      kind: string;
      body_json: Record<string, unknown>;
      seq: number;
      created_at: number;
      edited_at: number | null;
      recalled_at: number | null;
    }>
  >();

  const channels = new Map<
    string,
    {
      id: string;
      name: string;
      description: string;
      host_mode: 'selfhost' | 'official_cloud';
      endpoint_url?: string;
      owner_id: string;
      channel_secret_hash: string;
      is_public_listed: boolean;
      entitled: boolean;
      reported_members: number;
      reported_workers: number;
      instance_pubkey_hex: string;
      created_at: number;
      updated_at: number;
    }
  >();

  const publicAgents = [
    {
      id: 'agt_01JPUBLICCODER0001',
      channel_id: 'chn_01JPUBLICHUB00001',
      channel_name: 'Tinadec Official Agents',
      handle: 'tinadec_coder',
      display_name: 'Tinadec Coder',
      avatar_pet_key: 'coder_cat',
      bio_card: { description: 'Public autonomous engineering agent' },
    },
  ];

  const oidcConfig = opts.oidcProvider
    ? {
        name: opts.oidcProvider.name ?? 'monaca',
        issuer: opts.oidcProvider.issuer,
        authorizeUrl: opts.oidcProvider.authorizeUrl,
        tokenUrl: opts.oidcProvider.tokenUrl,
        jwksUrl: opts.oidcProvider.jwksUrl,
        clientId: opts.oidcProvider.clientId ?? 'tinadec-denv-official',
        publicKeyPem: opts.oidcProvider.publicKeyPem,
      }
    : null;

  let baseUrl = '';

  function sanitizeUser(u: StoredUser) {
    return {
      id: u.id,
      handle: u.handle,
      email: u.email,
      email_verified: true,
      display_name: u.display_name,
      avatar_url: u.avatar_url,
      status_text: '',
      state: 'active' as const,
      created_at: u.created_at,
      updated_at: u.created_at,
    };
  }

  function userSummary(u: StoredUser | undefined, fallbackId = '') {
    return {
      id: u?.id ?? fallbackId,
      handle: u?.handle ?? '',
      display_name: u?.display_name ?? '',
      avatar_url: u?.avatar_url ?? '',
      status_text: '',
    };
  }

  function issueAuthTokens(user: StoredUser, familyId?: string) {
    const t = nowMs();
    const nowSec = Math.floor(t / 1000);
    const sid = genPrefixedId('ses_');
    const tokenFamilyId = familyId ?? genPrefixedId('fam_');
    const refreshToken = `rt_${crypto.randomBytes(24).toString('hex')}`;
    const refreshHash = sha256Hex(refreshToken);

    const session: StoredSession = {
      id: sid,
      user_id: user.id,
      token_family_id: tokenFamilyId,
      refresh_token_hash: refreshHash,
      rotated: false,
      revoked_at: null,
      created_at: t,
    };
    sessionsById.set(sid, session);
    sessionsByRefreshHash.set(refreshHash, sid);

    const accessToken = signJwtEdDsa(
      {
        iss: baseUrl,
        sub: user.id,
        sid,
        handle: user.handle,
        name: user.display_name,
        iat: nowSec,
        exp: nowSec + 3600,
      },
      jwksKeyPair.privateKeyPem,
      jwksKeyPair.kid,
    );

    return {
      access_token: accessToken,
      refresh_token: refreshToken,
      expires_in: 3600,
      user: sanitizeUser(user),
    };
  }

  function authenticateBearer(req: Request): { user: StoredUser; session: StoredSession } | null {
    const auth = req.headers.get('authorization') || '';
    if (!auth.startsWith('Bearer ')) return null;
    const token = auth.slice(7).trim();
    const verified = verifyJwtEdDsa(token, jwksKeyPair.publicKeyPem, {
      nowSec: Math.floor(nowMs() / 1000),
    });
    if (!verified.valid) return null;
    const sid = String(verified.payload.sid || '');
    const sub = String(verified.payload.sub || '');
    const session = sessionsById.get(sid);
    if (!session || session.revoked_at !== null || session.user_id !== sub) {
      return null;
    }
    const user = users.get(sub);
    if (!user) return null;
    return { user, session };
  }

  function pairTuple(a: string, b: string): [string, string] {
    return a < b ? [a, b] : [b, a];
  }

  function pairKeyFor(a: string, b: string): string {
    const [u1, u2] = pairTuple(a, b);
    return `${u1}:${u2}`;
  }

  const server = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req) {
      const url = new URL(req.url);
      const p = url.pathname;

      if (req.method === 'GET' && p === '/api/v1/health') {
        return jsonResponse(200, { status: 'ok', service: 'denv-official-mock', time: nowMs() });
      }

      if (req.method === 'GET' && p === '/.well-known/jwks.json') {
        return jsonResponse(200, { keys: [jwksKeyPair.jwk] });
      }

      // --- BuiltInAuthProvider ---
      if (req.method === 'POST' && p === '/api/v1/auth/register') {
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const email = typeof body.email === 'string' ? body.email.trim().toLowerCase() : '';
        const handle = typeof body.handle === 'string' ? body.handle.trim() : '';
        const password = typeof body.password === 'string' ? body.password : '';
        const displayName =
          typeof body.display_name === 'string' && body.display_name.trim()
            ? body.display_name.trim()
            : handle;

        if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) {
          return problemResponse(400, 'validation_error', 'Invalid email address');
        }
        if (!/^[a-zA-Z0-9_.-]{2,32}$/.test(handle)) {
          return problemResponse(400, 'validation_error', 'Invalid handle format');
        }
        if (password.length < 8) {
          return problemResponse(400, 'validation_error', 'Password must be at least 8 characters');
        }
        if (usersByEmail.has(email) || usersByHandle.has(handle.toLowerCase())) {
          return problemResponse(409, 'conflict', 'Email or handle already registered');
        }

        const user: StoredUser = {
          id: genPrefixedId('usr_'),
          email,
          handle,
          display_name: displayName,
          password_hash: hashPassword(password),
          avatar_url: `https://official.tinadec.local/avatars/${handle}.png`,
          created_at: nowMs(),
        };
        users.set(user.id, user);
        usersByEmail.set(email, user.id);
        usersByHandle.set(handle.toLowerCase(), user.id);
        return jsonResponse(201, issueAuthTokens(user));
      }

      if (req.method === 'POST' && p === '/api/v1/auth/login') {
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const identifier = typeof body.identifier === 'string' ? body.identifier.trim().toLowerCase() : '';
        const password = typeof body.password === 'string' ? body.password : '';
        const deviceId = typeof body.device_id === 'string' ? body.device_id.trim() : '';
        const deviceName = typeof body.device_name === 'string' ? body.device_name.trim() : '';
        const clientKind = body.client_kind;
        if (!identifier || !deviceId || !deviceName || (clientKind !== 'desktop_aot' && clientKind !== 'pwa_wasm')) {
          return problemResponse(
            400,
            'validation_error',
            'identifier, device_id, device_name, and valid client_kind are required',
          );
        }
        const uid = usersByEmail.get(identifier) ?? usersByHandle.get(identifier);
        const user = uid ? users.get(uid) : undefined;
        if (!user || !verifyPassword(password, user.password_hash)) {
          return problemResponse(401, 'invalid_credentials', 'Invalid identifier or password');
        }
        return jsonResponse(200, issueAuthTokens(user));
      }

      if (req.method === 'POST' && p === '/api/v1/auth/refresh') {
        const body = await readJsonBody(req);
        if (
          !body ||
          typeof body.refresh_token !== 'string' ||
          !body.refresh_token ||
          typeof body.device_id !== 'string' ||
          !body.device_id
        ) {
          return problemResponse(400, 'validation_error', 'Missing refresh_token or device_id');
        }
        const hash = sha256Hex(body.refresh_token);
        const sid = sessionsByRefreshHash.get(hash);
        const session = sid ? sessionsById.get(sid) : undefined;
        if (!session) {
          return problemResponse(401, 'invalid_refresh_token', 'Unknown refresh token');
        }
        if (session.rotated || session.revoked_at !== null) {
          // Replay / family revocation
          const revokeTime = nowMs();
          for (const s of sessionsById.values()) {
            if (s.token_family_id === session.token_family_id && s.revoked_at === null) {
              s.revoked_at = revokeTime;
            }
          }
          return problemResponse(
            401,
            'refresh_token_reused',
            'Refresh token reuse detected; entire token family revoked',
          );
        }
        session.rotated = true;
        const user = users.get(session.user_id);
        if (!user) {
          return problemResponse(401, 'invalid_refresh_token', 'User not found');
        }
        return jsonResponse(200, issueAuthTokens(user, session.token_family_id));
      }

      if (req.method === 'POST' && p === '/api/v1/auth/logout') {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        auth.session.revoked_at = nowMs();
        return jsonResponse(200, { revoked: true });
      }

      if (req.method === 'POST' && p === '/api/v1/auth/channel-ticket') {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const body = await readJsonBody(req);
        const channelId = typeof body?.channel_id === 'string' ? body.channel_id : '';
        if (!channelId.startsWith('chn_')) {
          return problemResponse(400, 'validation_error', 'Invalid channel_id prefix');
        }
        const nowSec = Math.floor(nowMs() / 1000);
        const expSec = nowSec + 300;
        const ticket = signJwtEdDsa(
          {
            iss: baseUrl,
            sub: auth.user.id,
            aud: channelId,
            name: auth.user.display_name,
            avatar_url: auth.user.avatar_url,
            iat: nowSec,
            exp: expSec,
          },
          jwksKeyPair.privateKeyPem,
          jwksKeyPair.kid,
        );
        return jsonResponse(200, {
          ticket_jwt: ticket,
          expires_at: expSec * 1000,
          channel_id: channelId,
        });
      }

      // --- ExternalOIDCProvider ---
      if (req.method === 'GET' && p === '/api/v1/auth/sso/providers') {
        const providers = oidcConfig
          ? [
              {
                provider: oidcConfig.name,
                display_name: 'Monaca OIDC',
                authorize_url: `/api/v1/auth/sso/${oidcConfig.name}/authorize`,
              },
            ]
          : [];
        return jsonResponse(200, { providers });
      }

      const ssoAuthMatch = p.match(/^\/api\/v1\/auth\/sso\/([^/]+)\/authorize$/);
      if (req.method === 'GET' && ssoAuthMatch) {
        const providerName = ssoAuthMatch[1]!;
        if (!oidcConfig || providerName !== oidcConfig.name) {
          return problemResponse(404, 'sso_provider_not_found', `Unknown SSO provider '${providerName}'`);
        }
        const state = url.searchParams.get('state') || genPrefixedId('st_');
        const codeChallenge = url.searchParams.get('code_challenge') || '';
        const method = url.searchParams.get('code_challenge_method') || 'S256';
        if (method !== 'S256') {
          return problemResponse(400, 'validation_error', 'code_challenge_method must be S256');
        }
        ssoStates.set(state, {
          provider: providerName,
          codeChallenge,
          codeChallengeMethod: method,
          createdAt: nowMs(),
          used: false,
        });
        const authorizeUrl = `${oidcConfig.authorizeUrl}?client_id=${encodeURIComponent(oidcConfig.clientId)}&state=${encodeURIComponent(state)}&code_challenge=${encodeURIComponent(codeChallenge)}&code_challenge_method=S256`;
        return jsonResponse(200, {
          authorize_url: authorizeUrl,
          state,
        });
      }

      const ssoCbMatch = p.match(/^\/api\/v1\/auth\/sso\/([^/]+)\/callback$/);
      if (req.method === 'POST' && ssoCbMatch) {
        const providerName = ssoCbMatch[1]!;
        if (!oidcConfig || providerName !== oidcConfig.name) {
          return problemResponse(404, 'sso_provider_not_found', `Unknown SSO provider '${providerName}'`);
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const code = typeof body.code === 'string' ? body.code : '';
        const state = typeof body.state === 'string' ? body.state : '';
        const codeVerifier = typeof body.code_verifier === 'string' ? body.code_verifier : '';
        const redirectUri = typeof body.redirect_uri === 'string' ? body.redirect_uri : '';
        const deviceId = typeof body.device_id === 'string' ? body.device_id : '';
        const deviceName = typeof body.device_name === 'string' ? body.device_name : '';
        const clientKind = body.client_kind;

        if (
          !code ||
          !state ||
          !redirectUri ||
          !deviceId ||
          !deviceName ||
          (clientKind !== 'desktop_aot' && clientKind !== 'pwa_wasm')
        ) {
          return problemResponse(
            400,
            'validation_error',
            'code, state, redirect_uri, device_id, device_name, and client_kind are required',
          );
        }
        const stateRec = ssoStates.get(state);
        if (!stateRec || stateRec.used || stateRec.provider !== providerName) {
          return problemResponse(401, 'invalid_state', 'OAuth state is invalid or already consumed');
        }
        stateRec.used = true;

        if (stateRec.codeChallenge) {
          const computed = base64UrlEncode(crypto.createHash('sha256').update(codeVerifier).digest());
          if (!codeVerifier || computed !== stateRec.codeChallenge) {
            return problemResponse(401, 'invalid_pkce_verifier', 'PKCE code_verifier mismatch');
          }
        }

        const tokenRes = await fetch(oidcConfig.tokenUrl, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            grant_type: 'authorization_code',
            code,
            client_id: oidcConfig.clientId,
            code_verifier: codeVerifier,
          }),
        });
        if (!tokenRes.ok) {
          return problemResponse(401, 'oidc_token_exchange_failed', 'IdP rejected authorization code');
        }
        const tokenJson = (await tokenRes.json()) as Record<string, unknown>;
        const idToken = typeof tokenJson.id_token === 'string' ? tokenJson.id_token : '';
        const verifiedId = verifyJwtEdDsa(idToken, oidcConfig.publicKeyPem, {
          expectedAud: oidcConfig.clientId,
          expectedIss: oidcConfig.issuer,
          nowSec: Math.floor(nowMs() / 1000),
        });
        if (!verifiedId.valid) {
          return problemResponse(
            401,
            'invalid_id_token',
            `OIDC id_token verification failed: ${verifiedId.reason}`,
          );
        }

        const sub = String(verifiedId.payload.sub || '');
        const email = String(verifiedId.payload.email || `${sub}@sso.local`).toLowerCase();
        const name = String(verifiedId.payload.name || sub);
        const linkKey = `${providerName}:${sub}`;
        let userId = ssoLinks.get(linkKey);
        let user = userId ? users.get(userId) : undefined;
        if (!user) {
          const handleBase = sub.replace(/[^a-zA-Z0-9_.-]/g, '_').slice(0, 20) || 'sso_user';
          const handle = `${handleBase}_${crypto.randomBytes(3).toString('hex')}`;
          user = {
            id: genPrefixedId('usr_'),
            email,
            handle,
            display_name: name,
            password_hash: '',
            avatar_url: `https://official.tinadec.local/avatars/${handle}.png`,
            created_at: nowMs(),
          };
          users.set(user.id, user);
          usersByEmail.set(email, user.id);
          usersByHandle.set(handle.toLowerCase(), user.id);
          ssoLinks.set(linkKey, user.id);
        }
        return jsonResponse(200, issueAuthTokens(user));
      }

      // --- Friends & DMs ---
      if (req.method === 'GET' && p === '/api/v1/friends') {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const uid = auth.user.id;
        const friends: Array<Record<string, unknown>> = [];
        const incoming_requests: Array<Record<string, unknown>> = [];
        const outgoing_requests: Array<Record<string, unknown>> = [];
        const blocked: Array<Record<string, unknown>> = [];

        for (const f of friendships.values()) {
          if (f.user_a_id !== uid && f.user_b_id !== uid) continue;
          const peerId = f.user_a_id === uid ? f.user_b_id : f.user_a_id;
          const peer = users.get(peerId);
          const peerSummary = userSummary(peer, peerId);
          if (f.state === 'accepted') {
            friends.push({
              user: peerSummary,
              since_at: f.updated_at,
            });
          } else if (f.state === 'blocked') {
            blocked.push(peerSummary);
          } else {
            const reqDto = {
              id: f.id,
              requester_id: f.requester_id,
              target_user_id: f.target_user_id,
              state: f.state,
              user: peerSummary,
              created_at: f.created_at,
              updated_at: f.updated_at,
            };
            if (f.requester_id === uid) outgoing_requests.push(reqDto);
            else incoming_requests.push(reqDto);
          }
        }
        return jsonResponse(200, { friends, incoming_requests, outgoing_requests, blocked });
      }

      if (req.method === 'POST' && p === '/api/v1/friends/requests') {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');

        const targetIdentifier =
          typeof body.target_identifier === 'string' ? body.target_identifier.trim() : '';
        let targetId = '';
        if (targetIdentifier) {
          if (users.has(targetIdentifier)) {
            targetId = targetIdentifier;
          } else {
            targetId =
              usersByHandle.get(targetIdentifier.toLowerCase()) ??
              usersByEmail.get(targetIdentifier.toLowerCase()) ??
              '';
          }
        }
        if (!targetId || !users.has(targetId)) {
          return problemResponse(404, 'user_not_found', 'Target user does not exist');
        }
        if (targetId === auth.user.id) {
          return problemResponse(400, 'cannot_friend_self', 'Cannot send friend request to self');
        }

        const [ua, ub] = pairTuple(auth.user.id, targetId);
        const pk = `${ua}:${ub}`;
        const existing = friendships.get(pk);
        const targetUser = users.get(targetId);
        if (existing) {
          if (existing.state === 'blocked') {
            return problemResponse(403, 'user_blocked', 'Cannot send friend request to blocked pair');
          }
          return jsonResponse(200, {
            id: existing.id,
            requester_id: existing.requester_id,
            target_user_id: existing.target_user_id,
            state: existing.state,
            user: userSummary(targetUser, targetId),
            created_at: existing.created_at,
            updated_at: existing.updated_at,
          });
        }

        const t = nowMs();
        const record = {
          id: genPrefixedId('req_'),
          user_a_id: ua,
          user_b_id: ub,
          requester_id: auth.user.id,
          target_user_id: targetId,
          state: 'pending' as const,
          created_at: t,
          updated_at: t,
        };
        friendships.set(pk, record);
        return jsonResponse(201, {
          id: record.id,
          requester_id: record.requester_id,
          target_user_id: record.target_user_id,
          state: record.state,
          user: userSummary(targetUser, targetId),
          created_at: record.created_at,
          updated_at: record.updated_at,
        });
      }

      const friendPutMatch = p.match(/^\/api\/v1\/friends\/requests\/([^/]+)$/);
      if (req.method === 'PUT' && friendPutMatch) {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const reqId = friendPutMatch[1]!;
        const body = await readJsonBody(req);
        const action = typeof body?.action === 'string' ? body.action : '';

        let foundKey: string | null = null;
        for (const [k, f] of friendships.entries()) {
          if (f.id === reqId && (f.user_a_id === auth.user.id || f.user_b_id === auth.user.id)) {
            foundKey = k;
            break;
          }
        }
        if (!foundKey) {
          return problemResponse(404, 'friend_request_not_found', 'Friend request not found');
        }
        const f = friendships.get(foundKey)!;
        const peerId = f.user_a_id === auth.user.id ? f.user_b_id : f.user_a_id;
        const peerSummary = userSummary(users.get(peerId), peerId);
        if (action === 'accept') {
          f.state = 'accepted';
          f.updated_at = nowMs();
          return jsonResponse(200, {
            id: f.id,
            requester_id: f.requester_id,
            target_user_id: f.target_user_id,
            state: f.state,
            user: peerSummary,
            created_at: f.created_at,
            updated_at: f.updated_at,
          });
        }
        if (action === 'reject') {
          friendships.delete(foundKey);
          return jsonResponse(200, {
            id: f.id,
            requester_id: f.requester_id,
            target_user_id: f.target_user_id,
            state: 'pending',
            user: peerSummary,
            created_at: f.created_at,
            updated_at: nowMs(),
          });
        }
        if (action === 'block') {
          f.state = 'blocked';
          f.updated_at = nowMs();
          return jsonResponse(200, {
            id: f.id,
            requester_id: f.requester_id,
            target_user_id: f.target_user_id,
            state: f.state,
            user: peerSummary,
            created_at: f.created_at,
            updated_at: f.updated_at,
          });
        }
        return problemResponse(400, 'validation_error', `Invalid action '${action}'`);
      }

      const serializeDm = (d: {
        id: string;
        kind: 'direct' | 'small_group';
        pair_key: string | null;
        member_ids: string[];
        last_seq: number;
        created_at: number;
        updated_at: number;
      }) => {
        const msgs = dmMessages.get(d.id) ?? [];
        const lastMsg = msgs.length > 0 ? msgs[msgs.length - 1] : undefined;
        return {
          id: d.id,
          kind: d.kind,
          ...(d.pair_key ? { pair_key: d.pair_key } : {}),
          last_seq: d.last_seq,
          updated_at: d.updated_at,
          created_at: d.created_at,
          members: d.member_ids.map((uid) => ({
            user_id: uid,
            user: userSummary(users.get(uid), uid),
            joined_at: d.created_at,
            read_seq: 0,
          })),
          ...(lastMsg ? { last_message: lastMsg } : {}),
        };
      };

      if (req.method === 'GET' && p === '/api/v1/dms') {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const items = [...dmConversations.values()]
          .filter((d) => d.member_ids.includes(auth.user.id))
          .map(serializeDm);
        return jsonResponse(200, { items });
      }

      if (req.method === 'POST' && p === '/api/v1/dms') {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        const kind = body.kind === 'small_group' ? 'small_group' : 'direct';
        const peerIdsRaw = Array.isArray(body.member_user_ids)
          ? body.member_user_ids.filter((x): x is string => typeof x === 'string')
          : [];
        const memberSet = new Set([auth.user.id, ...peerIdsRaw]);
        const memberIds = [...memberSet].sort();

        if (kind === 'direct') {
          if (memberIds.length !== 2) {
            return problemResponse(400, 'validation_error', 'Direct DM requires exactly 2 unique users');
          }
          const pk = pairKeyFor(memberIds[0]!, memberIds[1]!);
          const f = friendships.get(pk);
          if (f?.state === 'blocked') {
            return problemResponse(403, 'user_blocked', 'Blocked user cannot start DM');
          }
          for (const existing of dmConversations.values()) {
            if (existing.kind === 'direct' && existing.pair_key === pk) {
              return jsonResponse(200, serializeDm(existing));
            }
          }
          const t = nowMs();
          const created = {
            id: genPrefixedId('dmc_'),
            kind: 'direct' as const,
            pair_key: pk,
            member_ids: memberIds,
            last_seq: 0,
            created_at: t,
            updated_at: t,
          };
          dmConversations.set(created.id, created);
          dmMessages.set(created.id, []);
          return jsonResponse(201, serializeDm(created));
        }

        const t = nowMs();
        const created = {
          id: genPrefixedId('dmc_'),
          kind: 'small_group' as const,
          pair_key: null,
          member_ids: memberIds,
          last_seq: 0,
          created_at: t,
          updated_at: t,
        };
        dmConversations.set(created.id, created);
        dmMessages.set(created.id, []);
        return jsonResponse(201, serializeDm(created));
      }

      const dmMsgMatch = p.match(/^\/api\/v1\/dms\/([^/]+)\/messages$/);
      if (dmMsgMatch) {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const dmId = dmMsgMatch[1]!;
        const dm = dmConversations.get(dmId);
        if (!dm || !dm.member_ids.includes(auth.user.id)) {
          return problemResponse(404, 'dm_not_found', 'DM conversation not found');
        }
        if (dm.kind === 'direct' && dm.pair_key) {
          const f = friendships.get(dm.pair_key);
          if (f?.state === 'blocked') {
            return problemResponse(403, 'user_blocked', 'Cannot send DM to blocked user');
          }
        }

        if (req.method === 'GET') {
          return jsonResponse(200, { items: dmMessages.get(dmId) ?? [], has_more: false });
        }
        if (req.method === 'POST') {
          const body = await readJsonBody(req);
          if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
          const clientMsgId = typeof body.client_msg_id === 'string' ? body.client_msg_id : '';
          if (!clientMsgId) {
            return problemResponse(400, 'validation_error', 'client_msg_id is required');
          }
          const kind = typeof body.kind === 'string' ? body.kind : 'text';
          if (!['text', 'p2p_file_receipt', 'call_record', 'system'].includes(kind)) {
            return problemResponse(400, 'validation_error', `Unsupported DM kind '${kind}'`);
          }
          const bodyJson =
            body.body_json && typeof body.body_json === 'object' && !Array.isArray(body.body_json)
              ? (body.body_json as Record<string, unknown>)
              : { text: typeof body.text === 'string' ? body.text : '' };

          const encodedLen = Buffer.byteLength(JSON.stringify(bodyJson), 'utf8');
          if (encodedLen > 16384) {
            return problemResponse(
              413,
              'payload_too_large',
              `DM body_json (${encodedLen} bytes) exceeds 16384 byte limit`,
            );
          }

          const list = dmMessages.get(dmId) ?? [];
          const dup = list.find(
            (m) => m.sender_id === auth.user.id && m.client_msg_id === clientMsgId,
          );
          if (dup) {
            return jsonResponse(200, dup);
          }

          dm.last_seq += 1;
          dm.updated_at = nowMs();
          const msg = {
            id: genPrefixedId('dmm_'),
            dm_id: dmId,
            seq: dm.last_seq,
            sender_id: auth.user.id,
            client_msg_id: clientMsgId,
            kind,
            body_json: bodyJson,
            created_at: dm.updated_at,
            edited_at: null,
            recalled_at: null,
          };
          list.push(msg);
          dmMessages.set(dmId, list);
          return jsonResponse(201, msg);
        }
      }

      if (req.method === 'POST' && p === '/api/v1/attachments/upload') {
        return problemResponse(
          403,
          'free_tier_no_storage',
          'Official free tier does not host attachments; use P2P transfer',
        );
      }

      // --- Channel Registry & Directory ---
      if (req.method === 'POST' && p === '/api/v1/registry/channels') {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const body = await readJsonBody(req);
        if (!body || typeof body.name !== 'string' || !body.name.trim()) {
          return problemResponse(400, 'validation_error', 'Channel name is required');
        }
        const hostMode = body.host_mode;
        if (hostMode !== 'selfhost' && hostMode !== 'official_cloud') {
          return problemResponse(
            400,
            'validation_error',
            "host_mode is required and must be 'selfhost' or 'official_cloud'",
          );
        }
        const channelId = genPrefixedId('chn_');
        const channelSecret = `csec_${crypto.randomBytes(20).toString('hex')}`;
        const instancePubkeyHex =
          typeof body.instance_pubkey_hex === 'string' && body.instance_pubkey_hex
            ? body.instance_pubkey_hex
            : '0'.repeat(64);
        const t = nowMs();

        const rec = {
          id: channelId,
          name: body.name.trim(),
          description: typeof body.description === 'string' ? body.description : '',
          host_mode: hostMode as 'selfhost' | 'official_cloud',
          endpoint_url: typeof body.endpoint_url === 'string' ? body.endpoint_url : undefined,
          owner_id: auth.user.id,
          channel_secret_hash: sha256Hex(channelSecret),
          is_public_listed: Boolean(body.is_public_listed),
          entitled: Boolean(body.entitled),
          reported_members: 1,
          reported_workers: 0,
          instance_pubkey_hex: instancePubkeyHex,
          created_at: t,
          updated_at: t,
        };
        channels.set(channelId, rec);

        const nowSec = Math.floor(t / 1000);
        const graceUntilMs = t + 7 * 86400 * 1000;
        const quotaToken = signJwtEdDsa(
          {
            sub: channelId,
            iss: baseUrl,
            instance_pubkey_hex: instancePubkeyHex,
            plan_tier: 'free',
            max_members: 10,
            max_worker_devices: 3,
            relay_enabled: false,
            allow_local_auth: false,
            grace_days: 7,
            issued_at: t,
            grace_until: graceUntilMs,
            exp: nowSec + 7 * 86400,
          },
          licenseKeyPair.privateKeyPem,
          licenseKeyPair.kid,
        );

        return jsonResponse(201, {
          channel: {
            id: rec.id,
            owner_user_id: rec.owner_id,
            name: rec.name,
            description: rec.description,
            host_mode: rec.host_mode,
            ...(rec.endpoint_url ? { endpoint_url: rec.endpoint_url } : {}),
            is_public_listed: rec.is_public_listed,
            plan_tier: 'free',
            created_at: rec.created_at,
            updated_at: rec.updated_at,
          },
          channel_secret: channelSecret,
          quota_token_jwt: quotaToken,
        });
      }

      const hbMatch = p.match(/^\/api\/v1\/registry\/channels\/([^/]+)\/heartbeat$/);
      if (req.method === 'POST' && hbMatch) {
        const channelId = hbMatch[1]!;
        const rec = channels.get(channelId);
        if (!rec) return problemResponse(404, 'channel_not_found', 'Channel not registered');
        const body = await readJsonBody(req);
        const secret =
          (typeof body?.channel_secret === 'string' ? body.channel_secret : '') ||
          req.headers.get('x-channel-secret') ||
          '';
        if (!secret || sha256Hex(secret) !== rec.channel_secret_hash) {
          return problemResponse(401, 'invalid_channel_secret', 'Invalid channel_secret');
        }
        if (typeof body?.reported_members === 'number') rec.reported_members = body.reported_members;
        if (typeof body?.reported_workers === 'number') rec.reported_workers = body.reported_workers;
        if (typeof body?.instance_pubkey_hex === 'string' && body.instance_pubkey_hex) {
          rec.instance_pubkey_hex = body.instance_pubkey_hex;
        }
        rec.updated_at = nowMs();

        const t = nowMs();
        const nowSec = Math.floor(t / 1000);
        const graceUntilMs = t + 7 * 86400 * 1000;
        const quotaToken = signJwtEdDsa(
          {
            sub: channelId,
            iss: baseUrl,
            instance_pubkey_hex: rec.instance_pubkey_hex,
            plan_tier: 'free',
            max_members: 10,
            max_worker_devices: 3,
            relay_enabled: false,
            allow_local_auth: false,
            grace_days: 7,
            issued_at: t,
            grace_until: graceUntilMs,
            exp: nowSec + 7 * 86400,
          },
          licenseKeyPair.privateKeyPem,
          licenseKeyPair.kid,
        );

        return jsonResponse(200, {
          quota_token_jwt: quotaToken,
          policy: {
            channel_id: channelId,
            state: 'active',
            source: 'official_quota_token',
            plan_tier: 'free',
            singleton_lock: true,
            max_members: 10,
            max_worker_devices: 3,
            current_members: rec.reported_members,
            current_workers: rec.reported_workers,
            relay_enabled: false,
            allow_local_auth: false,
            grace_until: graceUntilMs,
            expires_at: null,
          },
        });
      }

      const licMatch = p.match(/^\/api\/v1\/registry\/channels\/([^/]+)\/license-file$/);
      if (req.method === 'GET' && licMatch) {
        const auth = authenticateBearer(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const channelId = licMatch[1]!;
        const rec = channels.get(channelId);
        if (!rec) return problemResponse(404, 'channel_not_found', 'Channel not found');
        if (rec.owner_id !== auth.user.id) {
          return problemResponse(403, 'forbidden', 'Only channel owner can download license file');
        }
        if (!rec.entitled) {
          return problemResponse(
            403,
            'license_not_entitled',
            'Channel has no paid/enterprise license entitlement',
          );
        }
        const instancePub = url.searchParams.get('instance_pubkey_hex') || rec.instance_pubkey_hex;
        const t = nowMs();
        const license = signLicenseFile(
          {
            channel_id: channelId,
            instance_pubkey_hex: instancePub,
            plan_tier: 'enterprise_custom',
            max_members: 100,
            max_worker_devices: 25,
            relay_enabled: true,
            allow_local_auth: true,
            grace_days: 30,
            issued_at: t,
            expires_at: t + 365 * 86400 * 1000,
          },
          licenseKeyPair.privateKeyPem,
          licenseKeyPair.kid,
        );
        return jsonResponse(200, license);
      }

      if (req.method === 'GET' && p === '/api/v1/directory/public') {
        const q = (url.searchParams.get('q') || '').trim().toLowerCase();
        const matchedChannels = [...channels.values()]
          .filter((c) => c.is_public_listed)
          .filter(
            (c) =>
              !q ||
              c.name.toLowerCase().includes(q) ||
              c.description.toLowerCase().includes(q),
          )
          .map((c) => ({
            id: c.id,
            name: c.name,
            description: c.description,
            host_mode: c.host_mode,
            ...(c.endpoint_url ? { endpoint_url: c.endpoint_url } : {}),
            member_count: c.reported_members,
            agent_count: 0,
          }));
        const matchedAgents = publicAgents.filter(
          (a) =>
            !q ||
            a.display_name.toLowerCase().includes(q) ||
            a.handle.toLowerCase().includes(q),
        );
        return jsonResponse(200, { channels: matchedChannels, agents: matchedAgents });
      }

      return problemResponse(404, 'not_found', `Unknown Official Hub endpoint ${p}`);
    },
  });

  baseUrl = `http://127.0.0.1:${server.port}`;

  return {
    url: baseUrl,
    jwksKeyPair,
    licenseKeyPair,
    setChannelEntitled(channelId: string, entitled: boolean) {
      const rec = channels.get(channelId);
      if (rec) rec.entitled = entitled;
    },
    setSimulatedNowMs(ms: number | null) {
      simulatedNowMs = ms;
    },
    async stop() {
      server.stop(true);
    },
  };
}

export async function startMockSelfhostServer(
  opts: {
    officialUrl?: string;
    officialJwks?: Array<Record<string, unknown>>;
    licensePubKeyPem?: string;
    nowProvider?: () => number;
    enterpriseLicense?: LicensePolicy;
    embedPwaDir?: string;
    instancePubKeyHex?: string;
    oidcProvider?: OidcProviderConfig;
  } = {},
): Promise<MockSelfhostServer> {
  const instanceKeyPair = generateEd25519KeyPair('selfhost_inst_1');
  const localAuthKeyPair = generateEd25519KeyPair('selfhost_local_1');
  let simulatedNowMs: number | null = null;
  const nowMs = () => simulatedNowMs ?? opts.nowProvider?.() ?? Date.now();

  let activated = false;
  let singletonLock: number | null = null;
  let channelId: string | null = null;
  let channelSecret: string | null = null;
  let channelName = 'My SelfHost Channel';
  let channelDescription = '';
  let ownerUserId = 'usr_owner_1';
  let lastOfficialSyncAt: number | null = null;
  let channelCreatedAt = nowMs();
  let channelUpdatedAt = channelCreatedAt;
  let defaultChatStyle: 'bubble' | 'compact' = 'bubble';
  let planTier: 'free' | 'pro_expanded' | 'enterprise_custom' = 'free';
  let relayEnabled = false;
  let maxMembers = 10;
  let maxWorkerDevices = 3;
  let allowLocalAuth = false;
  let licensed = false;
  let licenseExpiresAt: number | null = null;
  let graceUntil = nowMs() + 7 * 86400 * 1000;

  const members = new Map<
    string,
    {
      user_id: string;
      base_role: 'owner' | 'admin' | 'member' | 'guest';
      role_tag_ids: string[];
      display_name: string;
      avatar_url: string;
      joined_at: number;
    }
  >();
  const invites = new Map<
    string,
    { id: string; code: string; base_role: 'member' | 'guest'; expires_at: number | null; created_at: number }
  >();
  const devices = new Map<
    string,
    {
      id: string;
      channel_id: string;
      owner_user_id: string;
      display_name: string;
      os_platform: string;
      role_labels: string[];
      capabilities: Record<string, unknown>;
      buddy_agent_id?: string;
      last_seen_at: number | null;
      is_online: boolean;
      created_at: number;
    }
  >();

  const localUsers = new Map<string, StoredUser>();
  const localUsersByEmail = new Map<string, string>();
  const localUsersByHandle = new Map<string, string>();
  const localSessions = new Map<string, StoredSession>();
  const localSessionsByRefresh = new Map<string, string>();

  const conversations = new Map<
    string,
    {
      id: string;
      channel_id: string;
      kind: 'group' | 'announcement' | 'agent_dm' | 'member_dm';
      title: string;
      visibility: 'members' | 'private';
      last_seq: number;
      read_seq: number;
      mention_unread: number;
      pinned: boolean;
      muted: boolean;
      created_at: number;
      updated_at: number;
    }
  >();
  conversations.set('cnv_general', {
    id: 'cnv_general',
    channel_id: 'chn_uninitialized',
    kind: 'group',
    title: 'general',
    visibility: 'members',
    last_seq: 0,
    read_seq: 0,
    mention_unread: 0,
    pinned: false,
    muted: false,
    created_at: channelCreatedAt,
    updated_at: channelCreatedAt,
  });
  const messagesByConv = new Map<
    string,
    Array<{
      id: string;
      channel_id: string;
      conversation_id: string;
      seq: number;
      sender_kind: 'user' | 'agent' | 'connector_external' | 'system';
      sender_id: string;
      client_msg_id: string;
      thread_root_id: string | null;
      reply_to_id: string | null;
      kind: string;
      body_text: string;
      payload_json: Record<string, unknown>;
      created_at: number;
      edited_at: number | null;
      recalled_at: number | null;
    }>
  >();
  messagesByConv.set('cnv_general', []);

  const officialJwksPems = (opts.officialJwks ?? []).map((j) => publicKeyPemFromJwk(j));
  let baseUrl = '';

  function isReadonlyExpired(): boolean {
    return activated && !licensed && nowMs() > graceUntil;
  }

  function buildEffectivePolicy() {
    return {
      channel_id: channelId ?? '',
      state: isReadonlyExpired() ? ('readonly_expired' as const) : ('active' as const),
      source: licensed
        ? ('offline_license' as const)
        : opts.officialUrl
          ? ('official_quota_token' as const)
          : ('free_default' as const),
      plan_tier: planTier,
      singleton_lock: singletonLock === 1,
      max_members: maxMembers,
      max_worker_devices: maxWorkerDevices,
      current_members: members.size,
      current_workers: devices.size,
      relay_enabled: relayEnabled,
      allow_local_auth: allowLocalAuth,
      grace_until: graceUntil,
      expires_at: licenseExpiresAt,
    };
  }

  function buildChannelDto() {
    return {
      id: channelId ?? '',
      name: channelName,
      description: channelDescription,
      default_chat_style: defaultChatStyle,
      owner_user_id: ownerUserId,
      last_official_sync_at: lastOfficialSyncAt,
      created_at: channelCreatedAt,
      updated_at: channelUpdatedAt,
    };
  }

  function applyLicense(lic: LicensePolicy): { ok: true } | { ok: false; status: number; code: string; msg: string } {
    if (!opts.licensePubKeyPem) {
      return { ok: false, status: 500, code: 'no_license_pubkey', msg: 'License public key not configured' };
    }
    const expectedPub = opts.instancePubKeyHex ?? instanceKeyPair.publicKeyRawHex;
    const check = verifyLicenseFile(lic, opts.licensePubKeyPem, {
      expectedChannelId: channelId ?? undefined,
      expectedInstancePubkeyHex: expectedPub,
      nowMs: nowMs(),
    });
    if (!check.valid) {
      const code = check.reason || 'invalid_license_signature';
      const status = code === 'invalid_license_signature' || code === 'malformed_license_envelope' ? 400 : 403;
      return { ok: false, status, code, msg: `License rejected: ${code}` };
    }
    maxMembers = lic.payload.max_members;
    maxWorkerDevices = lic.payload.max_worker_devices;
    allowLocalAuth = lic.payload.allow_local_auth;
    relayEnabled = Boolean(lic.payload.relay_enabled);
    if (
      lic.payload.plan_tier === 'free' ||
      lic.payload.plan_tier === 'pro_expanded' ||
      lic.payload.plan_tier === 'enterprise_custom'
    ) {
      planTier = lic.payload.plan_tier;
    }
    licenseExpiresAt = lic.payload.expires_at;
    licensed = true;
    return { ok: true };
  }

  if (opts.enterpriseLicense) {
    channelId = opts.enterpriseLicense.payload.channel_id;
    activated = true;
    singletonLock = 1;
    const applied = applyLicense(opts.enterpriseLicense);
    if (!applied.ok) {
      throw new Error(`Invalid initial enterpriseLicense: ${applied.msg}`);
    }
  }

  function verifyChannelAuth(req: Request): { userId: string; role: string } | null {
    const auth = req.headers.get('authorization') || '';
    if (!auth.startsWith('Bearer ')) return null;
    const token = auth.slice(7).trim();

    // Try local auth key first
    const localRes = verifyJwtEdDsa(token, localAuthKeyPair.publicKeyPem, {
      nowSec: Math.floor(nowMs() / 1000),
    });
    if (localRes.valid) {
      const sub = String(localRes.payload.sub || '');
      const m = members.get(sub);
      return { userId: sub, role: m?.base_role ?? 'member' };
    }

    // Try official JWKS ChannelTickets
    for (const pem of officialJwksPems) {
      const res = verifyJwtEdDsa(token, pem, {
        expectedAud: channelId ?? undefined,
        nowSec: Math.floor(nowMs() / 1000),
      });
      if (res.valid) {
        const sub = String(res.payload.sub || '');
        const m = members.get(sub);
        return { userId: sub, role: m?.base_role ?? 'member' };
      }
    }
    return null;
  }

  const server = Bun.serve<{ authenticated: boolean; deviceRole: string; authTimer?: ReturnType<typeof setTimeout> }>({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req, srv) {
      const url = new URL(req.url);
      const p = url.pathname;

      if (p === '/ws/v1') {
        const upgraded = srv.upgrade(req, {
          data: { authenticated: false, deviceRole: 'viewer' },
        });
        if (upgraded) return undefined;
        return problemResponse(400, 'ws_upgrade_failed', 'WebSocket upgrade failed');
      }

      if (req.method === 'GET' && p === '/api/v1/health') {
        return jsonResponse(200, { status: 'ok', service: 'denv-selfhost-mock', time: nowMs() });
      }

      // Embedded Self-Host Admin Console (/admin and /admin/*) isolated from /
      if (req.method === 'GET' && (p === '/admin' || p.startsWith('/admin/'))) {
        let decodedPath = p;
        try {
          decodedPath = decodeURIComponent(p);
        } catch {
          return problemResponse(400, 'invalid_uri', 'Malformed percent-encoding in request path');
        }
        if (decodedPath.includes('..') || p.includes('..') || decodedPath.includes('\\')) {
          return problemResponse(403, 'path_traversal_denied', 'Path traversal is not allowed');
        }
        if (p === '/admin') {
          return new Response(null, { status: 301, headers: { Location: '/admin/' } });
        }
        const subPath = p.slice('/admin'.length);
        if (subPath.startsWith('/assets/') || /\.[a-z0-9]+$/i.test(subPath) && subPath !== '/index.html') {
          return problemResponse(404, 'not_found', 'Admin asset not found');
        }
        return new Response(
          '<!doctype html><html><head><meta charset="utf-8"><title>TinadecDenv Admin Console</title></head><body><div id="app" data-tinadec-admin="true">TinadecDenv Self-Host Admin Console</div></body></html>',
          { status: 200, headers: { 'Content-Type': 'text/html; charset=utf-8' } },
        );
      }

      if (p.startsWith('/api/v1/admin/')) {
        const authHdr = req.headers.get('authorization') ?? '';
        if (!authHdr.startsWith('Bearer ')) {
          return problemResponse(401, 'unauthorized', 'Admin Bearer token required');
        }
        return problemResponse(403, 'forbidden', 'Admin or owner role required');
      }

      // Embedded PWA routes with path traversal & malformed URI protection
      if (req.method === 'GET' && (p === '/' || p === '/manifest.webmanifest' || p.startsWith('/_framework/') || p.includes('..'))) {
        let decodedPath = p;
        try {
          decodedPath = decodeURIComponent(p);
        } catch {
          return problemResponse(400, 'invalid_uri', 'Malformed percent-encoding in request path');
        }
        if (decodedPath.includes('..') || p.includes('..') || decodedPath.includes('\\')) {
          return problemResponse(403, 'path_traversal_denied', 'Path traversal is not allowed');
        }
        if (opts.embedPwaDir) {
          const rel = p === '/' ? 'index.html' : p.replace(/^\/+/, '');
          const resolved = path.resolve(opts.embedPwaDir, rel);
          const rootResolved = path.resolve(opts.embedPwaDir);
          if (!resolved.startsWith(rootResolved + path.sep) && resolved !== rootResolved) {
            return problemResponse(403, 'path_traversal_denied', 'Path escapes PWA root');
          }
          if (fs.existsSync(resolved) && fs.statSync(resolved).isFile()) {
            return new Response(fs.readFileSync(resolved));
          }
        }
        if (p === '/') {
          return new Response(
            '<!doctype html><html><head><meta charset="utf-8"><title>TinadecDenv PWA</title><link rel="manifest" href="/manifest.webmanifest"></head><body><div id="app" data-tinadec-pwa="true">TinadecDenv Embedded PWA</div></body></html>',
            { status: 200, headers: { 'Content-Type': 'text/html; charset=utf-8' } },
          );
        }
        if (p === '/manifest.webmanifest') {
          return jsonResponse(200, {
            name: 'TinadecDenv',
            short_name: 'Denv',
            start_url: '/',
            display: 'standalone',
          });
        }
        if (p === '/_framework/blazor.boot.json') {
          return jsonResponse(200, { entryAssembly: 'TinadecDenv.WasmWorker', assets: {} });
        }
        return problemResponse(404, 'not_found', 'Asset not found');
      }

      // Setup & single-channel lock
      if (req.method === 'GET' && p === '/api/v1/setup/status') {
        return jsonResponse(200, {
          initialized: activated,
          host_mode: 'selfhost',
          ...(channelId ? { channel_id: channelId } : {}),
          instance_pubkey_hex: opts.instancePubKeyHex ?? instanceKeyPair.publicKeyRawHex,
          ...(activated ? { policy: buildEffectivePolicy() } : {}),
        });
      }

      if (req.method === 'POST' && p === '/api/v1/setup/activate') {
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
        if (activated || singletonLock === 1) {
          return problemResponse(
            409,
            'singleton_channel_locked',
            'SelfHost instance is hard-locked to a single channel (singleton_lock=1)',
          );
        }
        const mode = body.mode;
        if (mode !== 'official_bind' && mode !== 'offline_license') {
          return problemResponse(
            400,
            'validation_error',
            "mode is required and must be 'official_bind' or 'offline_license'",
          );
        }
        const bearerAuth = verifyChannelAuth(req);
        channelId = typeof body.channel_id === 'string' && body.channel_id ? body.channel_id : genPrefixedId('chn_');
        channelSecret = typeof body.channel_secret === 'string' ? body.channel_secret : null;
        if (typeof body.name === 'string' && body.name.trim()) channelName = body.name.trim();
        if (typeof body.description === 'string') channelDescription = body.description;
        ownerUserId =
          bearerAuth?.userId ||
          (typeof body.owner_user_id === 'string' && body.owner_user_id ? body.owner_user_id : 'usr_owner_1');
        activated = true;
        singletonLock = 1;
        channelCreatedAt = nowMs();
        channelUpdatedAt = channelCreatedAt;
        graceUntil = channelCreatedAt + 7 * 86400 * 1000;
        const cnvGen = conversations.get('cnv_general');
        if (cnvGen) cnvGen.channel_id = channelId;

        if (mode === 'offline_license' && body.offline_license) {
          const applied = applyLicense(body.offline_license as LicensePolicy);
          if (!applied.ok) {
            activated = false;
            singletonLock = null;
            return problemResponse(applied.status, applied.code, applied.msg);
          }
        }

        if (mode === 'official_bind' || bearerAuth) {
          members.set(ownerUserId, {
            user_id: ownerUserId,
            base_role: 'owner',
            role_tag_ids: [],
            display_name: 'Channel Owner',
            avatar_url: '',
            joined_at: channelCreatedAt,
          });
        }

        return jsonResponse(200, {
          channel: buildChannelDto(),
          policy: buildEffectivePolicy(),
        });
      }

      if (req.method === 'POST' && p === '/api/v1/channels') {
        return problemResponse(
          409,
          'singleton_channel_locked',
          'denv-selfhost strictly prohibits creating more than 1 channel',
        );
      }

      if (p === '/api/v1/channel') {
        if (!activated) return problemResponse(409, 'not_activated', 'Instance not activated');
        if (req.method === 'GET') {
          return jsonResponse(200, {
            channel: buildChannelDto(),
            policy: buildEffectivePolicy(),
          });
        }
        if (req.method === 'PATCH') {
          if (isReadonlyExpired()) {
            return problemResponse(403, 'readonly_expired', '7-day offline grace expired; channel is read-only');
          }
          const auth = verifyChannelAuth(req);
          if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
          if (auth.role !== 'owner' && auth.role !== 'admin') {
            return problemResponse(403, 'forbidden', 'Admin or owner role required');
          }
          const body = await readJsonBody(req);
          if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
          if (typeof body.name === 'string' && body.name.trim()) channelName = body.name.trim();
          if (typeof body.description === 'string') channelDescription = body.description;
          if (body.default_chat_style === 'bubble' || body.default_chat_style === 'compact') {
            defaultChatStyle = body.default_chat_style;
          }
          channelUpdatedAt = nowMs();
          return jsonResponse(200, {
            channel: buildChannelDto(),
          });
        }
      }

      if (req.method === 'POST' && p === '/api/v1/channel/invites') {
        if (isReadonlyExpired()) {
          return problemResponse(403, 'readonly_expired', '7-day offline grace expired; channel is read-only');
        }
        const auth = verifyChannelAuth(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        if (auth.role !== 'owner' && auth.role !== 'admin') {
          return problemResponse(403, 'forbidden', 'Admin or owner role required');
        }
        const body = (await readJsonBody(req)) ?? {};
        const role = body.base_role === 'guest' ? 'guest' : 'member';
        const t = nowMs();
        const expiresAt =
          typeof body.expires_in_sec === 'number' ? t + body.expires_in_sec * 1000 : null;
        const id = genPrefixedId('inv_');
        const code = `inv_${crypto.randomBytes(6).toString('hex')}`;
        const invite = { id, code, base_role: role as 'member' | 'guest', expires_at: expiresAt, created_at: t };
        invites.set(code, invite);
        return jsonResponse(201, {
          invite_id: id,
          invite_code: code,
          invite_url: `${baseUrl}/invite/${code}`,
          base_role: invite.base_role,
          expires_at: expiresAt,
        });
      }

      if (req.method === 'POST' && p === '/api/v1/channel/join') {
        if (isReadonlyExpired()) {
          return problemResponse(403, 'readonly_expired', '7-day offline grace expired; cannot join new members');
        }
        const auth = verifyChannelAuth(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const body = await readJsonBody(req);
        const code = typeof body?.invite_code === 'string' ? body.invite_code : '';
        const invite = invites.get(code);
        if (!invite) {
          return problemResponse(404, 'invalid_invite', 'Invite code not found');
        }
        if (invite.expires_at !== null && nowMs() > invite.expires_at) {
          return problemResponse(410, 'invite_expired', 'Invite code has expired');
        }
        if (!members.has(auth.userId) && members.size >= maxMembers) {
          return problemResponse(
            403,
            'member_quota_exceeded',
            `Channel member limit (${maxMembers}) reached`,
          );
        }
        const member = {
          channel_id: channelId ?? '',
          user_id: auth.userId,
          base_role: invite.base_role,
          role_tag_ids: [] as string[],
          display_name: typeof body?.display_name === 'string' ? body.display_name : auth.userId,
          avatar_url: typeof body?.avatar_url === 'string' ? body.avatar_url : '',
          joined_at: nowMs(),
        };
        members.set(auth.userId, member);
        return jsonResponse(201, {
          member,
          channel: buildChannelDto(),
        });
      }

      if (p === '/api/v1/devices') {
        const auth = verifyChannelAuth(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        if (req.method === 'GET') {
          return jsonResponse(200, {
            items: [...devices.values()],
            max_worker_devices: maxWorkerDevices,
          });
        }
        if (req.method === 'POST') {
          // Read body BEFORE quota/readonly check so check-and-insert is atomic in a single JS turn
          const body = await readJsonBody(req);
          if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON body');
          if (isReadonlyExpired()) {
            return problemResponse(403, 'readonly_expired', '7-day offline grace expired; cannot register device');
          }
          if (devices.size >= maxWorkerDevices) {
            return problemResponse(
              403,
              'worker_quota_exceeded',
              `Worker device limit (${maxWorkerDevices}) reached`,
            );
          }
          const t = nowMs();
          const requestedId =
            typeof body.id === 'string' && body.id.startsWith('dev_')
              ? body.id
              : typeof body.device_id === 'string' && body.device_id.startsWith('dev_')
                ? body.device_id
                : genPrefixedId('dev_');
          const displayName =
            typeof body.display_name === 'string' && body.display_name.trim()
              ? body.display_name.trim()
              : typeof body.name === 'string' && body.name.trim()
                ? body.name.trim()
                : `worker-${devices.size + 1}`;
          const osPlatform =
            typeof body.os_platform === 'string' && body.os_platform.trim()
              ? body.os_platform.trim()
              : typeof body.os === 'string' && body.os.trim()
                ? body.os.trim()
                : process.platform;
          const roleLabels = Array.isArray(body.role_labels)
            ? body.role_labels.filter((x): x is string => typeof x === 'string')
            : Array.isArray(body.labels)
              ? body.labels.filter((x): x is string => typeof x === 'string')
              : [];
          const capabilities =
            body.capabilities && typeof body.capabilities === 'object' && !Array.isArray(body.capabilities)
              ? (body.capabilities as Record<string, unknown>)
              : {};
          const buddyAgentId =
            typeof body.buddy_agent_id === 'string' && body.buddy_agent_id.trim()
              ? body.buddy_agent_id.trim()
              : undefined;
          const dev = {
            id: requestedId,
            channel_id: channelId ?? '',
            owner_user_id: auth.userId,
            display_name: displayName,
            os_platform: osPlatform,
            role_labels: roleLabels,
            capabilities,
            ...(buddyAgentId ? { buddy_agent_id: buddyAgentId } : {}),
            last_seen_at: t,
            is_online: true,
            created_at: t,
          };
          devices.set(dev.id, dev);
          return jsonResponse(201, dev);
        }
      }

      const devDelMatch = p.match(/^\/api\/v1\/devices\/([^/]+)$/);
      if (req.method === 'DELETE' && devDelMatch) {
        const auth = verifyChannelAuth(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        if (isReadonlyExpired()) {
          return problemResponse(403, 'readonly_expired', '7-day offline grace expired');
        }
        const devId = devDelMatch[1]!;
        if (!devices.delete(devId)) {
          return problemResponse(404, 'device_not_found', 'Worker device not found');
        }
        return jsonResponse(200, { deleted: true, id: devId });
      }

      if (req.method === 'POST' && p === '/api/v1/channel/license') {
        const body = await readJsonBody(req);
        if (!body || !body.offline_license || typeof body.offline_license !== 'object') {
          return problemResponse(400, 'malformed_license_envelope', 'Malformed ImportLicenseRequest');
        }
        const lic = body.offline_license as unknown as LicensePolicy;
        const applied = applyLicense(lic);
        if (!applied.ok) {
          return problemResponse(applied.status, applied.code, applied.msg);
        }
        return jsonResponse(200, {
          policy: buildEffectivePolicy(),
        });
      }

      if (req.method === 'POST' && p === '/api/v1/license/heartbeat-sync') {
        if (!opts.officialUrl || !channelId || !channelSecret) {
          return problemResponse(400, 'official_sync_unavailable', 'Official Hub URL or channel_secret missing');
        }
        const res = await fetch(`${opts.officialUrl}/api/v1/registry/channels/${channelId}/heartbeat`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            channel_secret: channelSecret,
            instance_pubkey_hex: opts.instancePubKeyHex ?? instanceKeyPair.publicKeyRawHex,
            instance_version: '1.0.0',
            reported_members: members.size,
            reported_workers: devices.size,
          }),
        });
        if (!res.ok) {
          return problemResponse(502, 'official_heartbeat_failed', `Official heartbeat returned ${res.status}`);
        }
        const hbJson = (await res.json()) as { policy?: { grace_until?: number | null } };
        const newGrace = hbJson.policy?.grace_until;
        graceUntil = typeof newGrace === 'number' ? newGrace : nowMs() + 7 * 86400 * 1000;
        lastOfficialSyncAt = nowMs();
        return jsonResponse(200, {
          synced: true,
          policy: buildEffectivePolicy(),
        });
      }

      // --- Local Auth (Enterprise allow_local_auth) ---
      if (p === '/.well-known/jwks.json' && req.method === 'GET') {
        if (!allowLocalAuth) {
          return problemResponse(403, 'local_auth_disabled', 'Local auth is disabled without enterprise license');
        }
        return jsonResponse(200, { keys: [localAuthKeyPair.jwk] });
      }

      if (p === '/api/v1/auth/register' && req.method === 'POST') {
        if (!allowLocalAuth) {
          return problemResponse(403, 'local_auth_disabled', 'Local auth is disabled; authenticate via Official Hub');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON');
        const email = typeof body.email === 'string' ? body.email.trim().toLowerCase() : '';
        const handle = typeof body.handle === 'string' ? body.handle.trim() : '';
        const password = typeof body.password === 'string' ? body.password : '';
        if (!email || !handle || password.length < 8) {
          return problemResponse(400, 'validation_error', 'email, handle, and password (>=8 chars) required');
        }
        if (localUsersByEmail.has(email) || localUsersByHandle.has(handle.toLowerCase())) {
          return problemResponse(409, 'conflict', 'User already exists');
        }
        if (members.size >= maxMembers) {
          return problemResponse(403, 'member_quota_exceeded', `Member limit (${maxMembers}) reached`);
        }
        const t = nowMs();
        const user: StoredUser = {
          id: genPrefixedId('usr_'),
          email,
          handle,
          display_name: typeof body.display_name === 'string' && body.display_name ? body.display_name : handle,
          password_hash: hashPassword(password),
          avatar_url: '',
          created_at: t,
        };
        localUsers.set(user.id, user);
        localUsersByEmail.set(email, user.id);
        localUsersByHandle.set(handle.toLowerCase(), user.id);
        members.set(user.id, {
          user_id: user.id,
          base_role: members.size === 0 ? 'owner' : 'member',
          role_tag_ids: [],
          display_name: user.display_name,
          avatar_url: '',
          joined_at: t,
        });

        const nowSec = Math.floor(t / 1000);
        const sid = genPrefixedId('ses_');
        const refreshToken = `rt_loc_${crypto.randomBytes(16).toString('hex')}`;
        const refreshHash = sha256Hex(refreshToken);
        localSessions.set(sid, {
          id: sid,
          user_id: user.id,
          token_family_id: genPrefixedId('fam_'),
          refresh_token_hash: refreshHash,
          rotated: false,
          revoked_at: null,
          created_at: t,
        });
        localSessionsByRefresh.set(refreshHash, sid);
        const accessToken = signJwtEdDsa(
          {
            iss: baseUrl,
            sub: user.id,
            aud: channelId ?? 'chn_local',
            sid,
            handle: user.handle,
            name: user.display_name,
            iat: nowSec,
            exp: nowSec + 3600,
          },
          localAuthKeyPair.privateKeyPem,
          localAuthKeyPair.kid,
        );
        return jsonResponse(201, {
          access_token: accessToken,
          refresh_token: refreshToken,
          expires_in: 3600,
          user: {
            id: user.id,
            handle: user.handle,
            email: user.email,
            email_verified: true,
            display_name: user.display_name,
            avatar_url: user.avatar_url,
            status_text: '',
            state: 'active',
            created_at: user.created_at,
            updated_at: user.created_at,
          },
        });
      }

      if (p === '/api/v1/auth/login' && req.method === 'POST') {
        if (!allowLocalAuth) {
          return problemResponse(403, 'local_auth_disabled', 'Local auth is disabled; authenticate via Official Hub');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON');
        const identifier = typeof body.identifier === 'string' ? body.identifier.trim().toLowerCase() : '';
        const password = typeof body.password === 'string' ? body.password : '';
        const deviceId = typeof body.device_id === 'string' ? body.device_id.trim() : '';
        const deviceName = typeof body.device_name === 'string' ? body.device_name.trim() : '';
        const clientKind = body.client_kind;
        if (!identifier || !deviceId || !deviceName || (clientKind !== 'desktop_aot' && clientKind !== 'pwa_wasm')) {
          return problemResponse(
            400,
            'validation_error',
            'identifier, device_id, device_name, and valid client_kind are required',
          );
        }
        const uid = localUsersByEmail.get(identifier) ?? localUsersByHandle.get(identifier);
        const user = uid ? localUsers.get(uid) : undefined;
        if (!user || !verifyPassword(password, user.password_hash)) {
          return problemResponse(401, 'invalid_credentials', 'Invalid credentials');
        }
        const t = nowMs();
        const nowSec = Math.floor(t / 1000);
        const sid = genPrefixedId('ses_');
        const refreshToken = `rt_loc_${crypto.randomBytes(16).toString('hex')}`;
        const refreshHash = sha256Hex(refreshToken);
        const session: StoredSession = {
          id: sid,
          user_id: user.id,
          token_family_id: genPrefixedId('fam_'),
          refresh_token_hash: refreshHash,
          rotated: false,
          revoked_at: null,
          created_at: t,
        };
        localSessions.set(sid, session);
        localSessionsByRefresh.set(refreshHash, sid);
        const accessToken = signJwtEdDsa(
          {
            iss: baseUrl,
            sub: user.id,
            aud: channelId ?? 'chn_local',
            sid,
            handle: user.handle,
            name: user.display_name,
            iat: nowSec,
            exp: nowSec + 3600,
          },
          localAuthKeyPair.privateKeyPem,
          localAuthKeyPair.kid,
        );
        return jsonResponse(200, {
          access_token: accessToken,
          refresh_token: refreshToken,
          expires_in: 3600,
          user: {
            id: user.id,
            handle: user.handle,
            email: user.email,
            email_verified: true,
            display_name: user.display_name,
            avatar_url: user.avatar_url,
            status_text: '',
            state: 'active',
            created_at: user.created_at,
            updated_at: user.created_at,
          },
        });
      }

      // --- Channel Conversations & Work Reads/Writes (READONLY_EXPIRED gate) ---
      if (req.method === 'GET' && p === '/api/v1/conversations') {
        const auth = verifyChannelAuth(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        return jsonResponse(200, { items: [...conversations.values()] });
      }

      const convMsgMatch = p.match(/^\/api\/v1\/conversations\/([^/]+)\/messages$/);
      if (convMsgMatch) {
        const auth = verifyChannelAuth(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        const convId = convMsgMatch[1]!;
        const conv = conversations.get(convId);
        if (!conv) return problemResponse(404, 'conversation_not_found', 'Conversation not found');
        if (req.method === 'GET') {
          return jsonResponse(200, { items: messagesByConv.get(convId) ?? [], has_more: false });
        }
        if (req.method === 'POST') {
          if (isReadonlyExpired()) {
            return problemResponse(
              403,
              'readonly_expired',
              'Instance exceeded 7-day offline grace period and is read-only',
            );
          }
          const body = await readJsonBody(req);
          const bodyText =
            typeof body?.body_text === 'string'
              ? body.body_text
              : typeof body?.content === 'string'
                ? body.content
                : '';
          if (!bodyText) return problemResponse(400, 'validation_error', 'body_text is required');
          const t = nowMs();
          conv.last_seq += 1;
          conv.updated_at = t;
          const msg = {
            id: genPrefixedId('msg_'),
            channel_id: channelId ?? conv.channel_id,
            conversation_id: convId,
            seq: conv.last_seq,
            sender_kind: 'user' as const,
            sender_id: auth.userId,
            client_msg_id:
              typeof body?.client_msg_id === 'string' && body.client_msg_id
                ? body.client_msg_id
                : crypto.randomUUID(),
            thread_root_id: null,
            reply_to_id: null,
            kind: 'text',
            body_text: bodyText,
            payload_json: {},
            created_at: t,
            edited_at: null,
            recalled_at: null,
          };
          const list = messagesByConv.get(convId) ?? [];
          list.push(msg);
          messagesByConv.set(convId, list);
          return jsonResponse(201, msg);
        }
      }

      if (req.method === 'GET' && p === '/api/v1/work/views/query') {
        const auth = verifyChannelAuth(req);
        if (!auth) return problemResponse(401, 'unauthorized', 'Authentication required');
        return jsonResponse(200, { items: [], milestones: [], dependencies: [], scm_links: [] });
      }

      return problemResponse(404, 'not_found', `Unknown SelfHost endpoint ${p}`);
    },
    websocket: {
      open(ws) {
        ws.data.authTimer = setTimeout(() => {
          if (!ws.data.authenticated) {
            ws.close(4001, 'ctrl.hello timeout');
          }
        }, 5000);
      },
      message(ws, raw) {
        const buf = raw instanceof Uint8Array ? raw : new Uint8Array(Buffer.from(raw));
        let frame;
        try {
          frame = decodeFrame(buf).frame;
        } catch {
          ws.close(4002, 'invalid binary frame');
          return;
        }
        if (frame.frameType === FrameType.PING) {
          ws.send(
            encodeJsonFrame(ChannelId.CTRL, 'ctrl.pong', { ts: nowMs() }, {
              reqId: frame.reqId,
              frameType: FrameType.PONG,
            }),
          );
          return;
        }
        if (frame.channelId === ChannelId.CTRL && frame.frameType === FrameType.JSON_EVENT) {
          const payload = decodeJsonPayload<{ op: string; data?: Record<string, unknown> }>(frame);
          if (payload.op === 'ctrl.hello') {
            ws.data.authenticated = true;
            if (ws.data.authTimer) clearTimeout(ws.data.authTimer);
            const requestedRole = payload.data?.device_role === 'worker' ? 'worker' : 'viewer';
            const downgraded = requestedRole === 'worker' && devices.size >= maxWorkerDevices;
            ws.data.deviceRole = downgraded ? 'viewer' : requestedRole;
            ws.send(
              encodeJsonFrame(
                ChannelId.CTRL,
                'ctrl.hello_ok',
                {
                  user: {
                    id: ownerUserId,
                    handle: 'owner',
                    display_name: 'Channel Owner',
                    avatar_url: '',
                  },
                  channel_id: channelId ?? undefined,
                  effective_role: 'owner',
                  effective_device_role: ws.data.deviceRole,
                  ...(downgraded ? { downgrade_reason: 'worker_quota_exceeded' } : {}),
                  quota_state: buildEffectivePolicy(),
                  server_time: nowMs(),
                  gaps: [],
                  pending_exec_events: 0,
                },
                { reqId: frame.reqId, frameType: FrameType.ACK, flags: FrameFlags.NONE },
              ),
            );
          }
        }
      },
      close(ws) {
        if (ws.data.authTimer) clearTimeout(ws.data.authTimer);
      },
    },
  });

  const serverPort = server.port;
  if (typeof serverPort !== 'number') {
    throw new Error('Failed to bind internal SelfHost Bun.serve port');
  }

  // Raw TCP front-gate preserves exact request-target bytes before Bun's WHATWG URL dot-segment normalization
  const activeSockets = new Set<net.Socket>();
  const writeRawProblem = (sock: net.Socket, status: number, statusText: string, code: string, message: string) => {
    const body = JSON.stringify({
      type: `https://tinadec.dev/errors/${code}`,
      title: code,
      status,
      code,
      message,
      request_id: genPrefixedId('req_'),
    });
    sock.end(
      `HTTP/1.1 ${status} ${statusText}\r\nContent-Type: application/problem+json; charset=utf-8\r\nContent-Length: ${Buffer.byteLength(body, 'utf8')}\r\nConnection: close\r\n\r\n${body}`,
    );
  };

  const tcpGate = net.createServer((clientSock) => {
    activeSockets.add(clientSock);

    type ReqGateState = 'HEAD' | 'FIXED_BODY' | 'CHUNKED_BODY' | 'WAIT_UPGRADE' | 'TUNNEL' | 'BLOCKED';
    type ChunkPhase = 'SIZE_LINE' | 'DATA' | 'DATA_CRLF' | 'TRAILERS';
    type RespState = 'HEAD' | 'FIXED_BODY' | 'CHUNKED_BODY' | 'EOF_BODY' | 'TUNNEL';
    type InFlightReq = { method: string; upgradeRequested: boolean };
    type ValidateResult =
      | { ok: true }
      | { ok: false; status: number; statusText: string; code: string; message: string };

    let buf: Buffer<ArrayBufferLike> = Buffer.alloc(0);
    let state: ReqGateState = 'HEAD';
    let afterBodyState: 'HEAD' | 'WAIT_UPGRADE' = 'HEAD';
    let bodyRemaining = 0;
    let chunkPhase: ChunkPhase = 'SIZE_LINE';
    let chunkRemaining = 0;
    let clientEnded = false;

    let upstream: net.Socket | null = null;
    let upstreamConnected = false;
    let pendingUpstreamWrites: Buffer[] = [];
    const inFlightMethods: InFlightReq[] = [];
    let activeRespWasUpgrade = false;
    let blockedProblem: { status: number; statusText: string; code: string; message: string } | null = null;
    let blockFlushTimer: ReturnType<typeof setTimeout> | null = null;

    let respBuf: Buffer<ArrayBufferLike> = Buffer.alloc(0);
    let respState: RespState = 'HEAD';
    let respBodyRemaining = 0;
    let respChunkPhase: ChunkPhase = 'SIZE_LINE';
    let respChunkRemaining = 0;

    clientSock.on('close', () => {
      activeSockets.delete(clientSock);
      if (blockFlushTimer) {
        clearTimeout(blockFlushTimer);
        blockFlushTimer = null;
      }
      if (upstream && !upstream.destroyed) {
        upstream.destroy();
      }
    });

    const validateReqLine = (reqLine: string): ValidateResult => {
      const m = reqLine.match(/^(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+(\S+)\s+HTTP\/1\.[01]$/);
      if (!m) return { ok: true };
      const rawTarget = m[1] ?? '/';
      const qIdx = rawTarget.indexOf('?');
      const rawPath = qIdx >= 0 ? rawTarget.slice(0, qIdx) : rawTarget;

      let decodedRawPath = rawPath;
      try {
        decodedRawPath = decodeURIComponent(rawPath);
      } catch {
        return {
          ok: false,
          status: 400,
          statusText: 'Bad Request',
          code: 'invalid_uri',
          message: 'Malformed percent-encoding in request path',
        };
      }

      if (
        rawPath.includes('..') ||
        decodedRawPath.includes('..') ||
        /%2e%2e/i.test(rawPath) ||
        rawPath.includes('\\') ||
        decodedRawPath.includes('\\')
      ) {
        return {
          ok: false,
          status: 403,
          statusText: 'Forbidden',
          code: 'path_traversal_denied',
          message: 'Path traversal is not allowed',
        };
      }
      return { ok: true };
    };

    const flushBlockedProblem = () => {
      if (!blockedProblem) return;
      const err = blockedProblem;
      blockedProblem = null;
      if (blockFlushTimer) {
        clearTimeout(blockFlushTimer);
        blockFlushTimer = null;
      }
      if (!clientSock.destroyed && clientSock.writable) {
        writeRawProblem(clientSock, err.status, err.statusText, err.code, err.message);
      }
      if (upstream && !upstream.destroyed) {
        upstream.destroy();
      }
    };

    const rejectWithProblem = (status: number, statusText: string, code: string, message: string) => {
      state = 'BLOCKED';
      buf = Buffer.alloc(0);
      blockedProblem = { status, statusText, code, message };
      if (inFlightMethods.length === 0 && respState === 'HEAD') {
        flushBlockedProblem();
        return;
      }
      blockFlushTimer = setTimeout(() => {
        flushBlockedProblem();
      }, 2000);
    };

    function resumeAfterRejectedUpgrade(): void {
      activeRespWasUpgrade = false;
      if (state === 'WAIT_UPGRADE') {
        state = 'HEAD';
        processClientBuffer();
        if (
          clientEnded &&
          !blockedProblem &&
          (state as ReqGateState) !== 'BLOCKED' &&
          buf.length === 0 &&
          upstreamConnected &&
          upstream &&
          !upstream.destroyed
        ) {
          upstream.end();
        }
      } else if (afterBodyState === 'WAIT_UPGRADE') {
        afterBodyState = 'HEAD';
      }
    }

    function advanceRespTracker(): void {
      while (true) {
        if (respState === 'TUNNEL' || respState === 'EOF_BODY') {
          respBuf = Buffer.alloc(0);
          return;
        }
        if (respState === 'HEAD') {
          const headEnd = respBuf.indexOf('\r\n\r\n');
          if (headEnd < 0) return;
          const headText = respBuf.subarray(0, headEnd).toString('latin1');
          respBuf = respBuf.subarray(headEnd + 4);
          const lines = headText.split('\r\n');
          const statusMatch = (lines[0] ?? '').match(/^HTTP\/1\.[01]\s+(\d{3})\b/);
          const statusCode = statusMatch ? Number.parseInt(statusMatch[1]!, 10) : 200;

          if (statusCode >= 100 && statusCode < 200) {
            if (statusCode === 101) {
              respState = 'TUNNEL';
              inFlightMethods.length = 0;
              respBuf = Buffer.alloc(0);
              activeRespWasUpgrade = false;
              afterBodyState = 'HEAD';
              state = 'TUNNEL';
              if (buf.length > 0) {
                writeToUpstream(buf);
                buf = Buffer.alloc(0);
              }
              if (clientEnded && upstreamConnected && upstream && !upstream.destroyed) {
                upstream.end();
              }
              return;
            }
            continue;
          }

          const inflight = inFlightMethods.shift() ?? { method: 'GET', upgradeRequested: false };
          activeRespWasUpgrade = inflight.upgradeRequested;
          let isChunked = false;
          let contentLength: number | null = null;
          for (let i = 1; i < lines.length; i++) {
            const colon = lines[i]!.indexOf(':');
            if (colon < 0) continue;
            const k = lines[i]!.slice(0, colon).trim().toLowerCase();
            const v = lines[i]!.slice(colon + 1).trim();
            if (k === 'transfer-encoding' && v.toLowerCase().includes('chunked')) {
              isChunked = true;
            } else if (k === 'content-length') {
              const parsed = Number.parseInt(v, 10);
              if (Number.isFinite(parsed) && parsed >= 0) {
                contentLength = parsed;
              }
            }
          }

          if (inflight.method === 'HEAD' || statusCode === 204 || statusCode === 304) {
            if (activeRespWasUpgrade) {
              resumeAfterRejectedUpgrade();
            }
            continue;
          }
          if (isChunked) {
            respState = 'CHUNKED_BODY';
            respChunkPhase = 'SIZE_LINE';
            respChunkRemaining = 0;
            continue;
          }
          if (contentLength !== null) {
            if (contentLength > 0) {
              respState = 'FIXED_BODY';
              respBodyRemaining = contentLength;
            } else if (activeRespWasUpgrade) {
              resumeAfterRejectedUpgrade();
            }
            continue;
          }
          respState = 'EOF_BODY';
          if (activeRespWasUpgrade) {
            resumeAfterRejectedUpgrade();
          }
          return;
        }
        if (respState === 'FIXED_BODY') {
          if (respBuf.length === 0) return;
          const take = Math.min(respBodyRemaining, respBuf.length);
          respBuf = respBuf.subarray(take);
          respBodyRemaining -= take;
          if (respBodyRemaining === 0) {
            respState = 'HEAD';
            if (activeRespWasUpgrade) {
              resumeAfterRejectedUpgrade();
            }
            continue;
          }
          return;
        }
        if (respState === 'CHUNKED_BODY') {
          if (respChunkPhase === 'SIZE_LINE') {
            const lineEnd = respBuf.indexOf('\r\n');
            if (lineEnd < 0) return;
            const sizeLine = respBuf.subarray(0, lineEnd).toString('latin1');
            respBuf = respBuf.subarray(lineEnd + 2);
            const sz = Number.parseInt(sizeLine.split(';')[0]!.trim(), 16);
            if (!Number.isFinite(sz) || sz < 0) {
              respState = 'EOF_BODY';
              if (activeRespWasUpgrade) {
                resumeAfterRejectedUpgrade();
              }
              return;
            }
            if (sz === 0) {
              respChunkPhase = 'TRAILERS';
            } else {
              respChunkRemaining = sz;
              respChunkPhase = 'DATA';
            }
            continue;
          }
          if (respChunkPhase === 'DATA') {
            if (respChunkRemaining > 0) {
              if (respBuf.length === 0) return;
              const take = Math.min(respChunkRemaining, respBuf.length);
              respBuf = respBuf.subarray(take);
              respChunkRemaining -= take;
            }
            if (respChunkRemaining === 0) {
              respChunkPhase = 'DATA_CRLF';
            } else {
              return;
            }
          }
          if (respChunkPhase === 'DATA_CRLF') {
            if (respBuf.length < 2) return;
            respBuf = respBuf.subarray(2);
            respChunkPhase = 'SIZE_LINE';
            continue;
          }
          if (respChunkPhase === 'TRAILERS') {
            const lineEnd = respBuf.indexOf('\r\n');
            if (lineEnd < 0) return;
            const empty = lineEnd === 0;
            respBuf = respBuf.subarray(lineEnd + 2);
            if (empty) {
              respState = 'HEAD';
              if (activeRespWasUpgrade) {
                resumeAfterRejectedUpgrade();
              }
              continue;
            }
          }
        }
      }
    }

    const onUpstreamData = (chunk: Buffer) => {
      if (!clientSock.destroyed && clientSock.writable) {
        clientSock.write(chunk);
      }
      if (respState === 'TUNNEL') return;
      respBuf = respBuf.length === 0 ? Buffer.from(chunk) : Buffer.concat([respBuf, chunk]);
      advanceRespTracker();
      if (blockedProblem && inFlightMethods.length === 0 && respState === 'HEAD') {
        flushBlockedProblem();
      }
    };

    const writeToUpstream = (data: Buffer) => {
      if (data.length === 0) return;
      if (upstreamConnected && upstream && !upstream.destroyed) {
        upstream.write(data);
        return;
      }
      pendingUpstreamWrites.push(Buffer.from(data));
      if (!upstream) {
        upstream = net.createConnection({ host: '127.0.0.1', port: serverPort }, () => {
          upstreamConnected = true;
          for (const part of pendingUpstreamWrites) {
            if (!upstream!.destroyed) upstream!.write(part);
          }
          pendingUpstreamWrites = [];
          if (clientEnded && state !== 'BLOCKED' && buf.length === 0 && !upstream!.destroyed) {
            upstream!.end();
          }
        });
        activeSockets.add(upstream);
        upstream.on('close', () => activeSockets.delete(upstream!));
        upstream.on('error', () => {
          if (blockedProblem) {
            flushBlockedProblem();
          } else {
            clientSock.destroy();
          }
        });
        upstream.on('data', onUpstreamData);
        upstream.on('end', () => {
          if (blockedProblem) {
            flushBlockedProblem();
          } else if (!clientSock.destroyed) {
            clientSock.end();
          }
        });
      }
    };

    function processClientBuffer(): void {
      while (state !== 'BLOCKED') {
        if (state === 'WAIT_UPGRADE') {
          return;
        }
        if (state === 'TUNNEL') {
          if (buf.length > 0) {
            writeToUpstream(buf);
            buf = Buffer.alloc(0);
          }
          return;
        }

        if (state === 'HEAD') {
          while (buf.length >= 2 && buf[0] === 0x0d && buf[1] === 0x0a) {
            buf = buf.subarray(2);
          }
          if (buf.length === 0) return;
          if (buf.length === 1 && buf[0] === 0x0d) return;

          const headEnd = buf.indexOf('\r\n\r\n');
          if (headEnd < 0) {
            const firstLineEnd = buf.indexOf('\r\n');
            if (firstLineEnd >= 0) {
              const firstLine = buf.subarray(0, firstLineEnd).toString('latin1');
              const check = validateReqLine(firstLine);
              if (!check.ok) {
                rejectWithProblem(check.status, check.statusText, check.code, check.message);
                return;
              }
            }
            if (buf.length > 131072) {
              rejectWithProblem(400, 'Bad Request', 'invalid_uri', 'Request headers exceed maximum size');
              return;
            }
            return;
          }

          const headBlock = buf.subarray(0, headEnd + 4);
          buf = buf.subarray(headEnd + 4);

          const headText = headBlock.subarray(0, headEnd).toString('latin1');
          const lines = headText.split('\r\n');
          const reqLine = lines[0] ?? '';
          const check = validateReqLine(reqLine);
          if (!check.ok) {
            rejectWithProblem(check.status, check.statusText, check.code, check.message);
            return;
          }

          let upgradeHeader = '';
          let connectionHeader = '';
          let transferEncodingHeader = '';
          let contentLengthHeader = '';
          for (let i = 1; i < lines.length; i++) {
            const colon = lines[i]!.indexOf(':');
            if (colon < 0) continue;
            const name = lines[i]!.slice(0, colon).trim().toLowerCase();
            const val = lines[i]!.slice(colon + 1).trim();
            if (name === 'upgrade') {
              upgradeHeader = val.toLowerCase();
            } else if (name === 'connection') {
              connectionHeader = connectionHeader
                ? `${connectionHeader},${val.toLowerCase()}`
                : val.toLowerCase();
            } else if (name === 'transfer-encoding') {
              transferEncodingHeader = transferEncodingHeader
                ? `${transferEncodingHeader},${val.toLowerCase()}`
                : val.toLowerCase();
            } else if (name === 'content-length') {
              contentLengthHeader = val;
            }
          }

          writeToUpstream(headBlock);

          const reqMethod = (reqLine.split(/\s+/)[0] ?? 'GET').toUpperCase();
          const isUpgrade =
            upgradeHeader === 'websocket' ||
            (connectionHeader.split(',').some((t) => t.trim() === 'upgrade') && upgradeHeader.length > 0);
          inFlightMethods.push({ method: reqMethod, upgradeRequested: isUpgrade });

          if (transferEncodingHeader.includes('chunked')) {
            afterBodyState = isUpgrade ? 'WAIT_UPGRADE' : 'HEAD';
            state = 'CHUNKED_BODY';
            chunkPhase = 'SIZE_LINE';
            chunkRemaining = 0;
            continue;
          }

          if (contentLengthHeader) {
            const cl = Number.parseInt(contentLengthHeader, 10);
            if (Number.isFinite(cl) && cl > 0) {
              afterBodyState = isUpgrade ? 'WAIT_UPGRADE' : 'HEAD';
              state = 'FIXED_BODY';
              bodyRemaining = cl;
              continue;
            }
          }

          if (isUpgrade) {
            afterBodyState = 'HEAD';
            state = 'WAIT_UPGRADE';
            return;
          }

          continue;
        }

        if (state === 'FIXED_BODY') {
          if (buf.length === 0) return;
          const take = Math.min(bodyRemaining, buf.length);
          writeToUpstream(buf.subarray(0, take));
          buf = buf.subarray(take);
          bodyRemaining -= take;
          if (bodyRemaining === 0) {
            state = afterBodyState;
            afterBodyState = 'HEAD';
            continue;
          }
          return;
        }

        if (state === 'CHUNKED_BODY') {
          if (chunkPhase === 'SIZE_LINE') {
            const lineEnd = buf.indexOf('\r\n');
            if (lineEnd < 0) return;
            const sizeLine = buf.subarray(0, lineEnd).toString('latin1');
            writeToUpstream(buf.subarray(0, lineEnd + 2));
            buf = buf.subarray(lineEnd + 2);
            const sz = Number.parseInt(sizeLine.split(';')[0]!.trim(), 16);
            if (!Number.isFinite(sz) || sz < 0) {
              state = 'TUNNEL';
              continue;
            }
            if (sz === 0) {
              chunkPhase = 'TRAILERS';
            } else {
              chunkRemaining = sz;
              chunkPhase = 'DATA';
            }
            continue;
          }
          if (chunkPhase === 'DATA') {
            if (chunkRemaining > 0) {
              if (buf.length === 0) return;
              const take = Math.min(chunkRemaining, buf.length);
              writeToUpstream(buf.subarray(0, take));
              buf = buf.subarray(take);
              chunkRemaining -= take;
            }
            if (chunkRemaining === 0) {
              chunkPhase = 'DATA_CRLF';
            } else {
              return;
            }
          }
          if (chunkPhase === 'DATA_CRLF') {
            if (buf.length < 2) return;
            writeToUpstream(buf.subarray(0, 2));
            buf = buf.subarray(2);
            chunkPhase = 'SIZE_LINE';
            continue;
          }
          if (chunkPhase === 'TRAILERS') {
            const lineEnd = buf.indexOf('\r\n');
            if (lineEnd < 0) return;
            const isEmptyLine = lineEnd === 0;
            writeToUpstream(buf.subarray(0, lineEnd + 2));
            buf = buf.subarray(lineEnd + 2);
            if (isEmptyLine) {
              state = afterBodyState;
              afterBodyState = 'HEAD';
              continue;
            }
          }
        }
      }
    }

    const onClientData = (chunk: Buffer) => {
      if (state === 'BLOCKED') return;
      if (state === 'TUNNEL') {
        writeToUpstream(chunk);
        return;
      }
      buf = buf.length === 0 ? Buffer.from(chunk) : Buffer.concat([buf, chunk]);
      processClientBuffer();
    };

    clientSock.on('data', onClientData);
    clientSock.on('end', () => {
      clientEnded = true;
      if (state !== 'BLOCKED' && buf.length === 0 && upstreamConnected && upstream && !upstream.destroyed) {
        upstream.end();
      }
    });
    clientSock.on('error', () => {
      if (upstream && !upstream.destroyed) upstream.destroy();
    });
  });

  await new Promise<void>((resolve) => {
    tcpGate.listen(0, '127.0.0.1', () => resolve());
  });
  const gatePort = (tcpGate.address() as net.AddressInfo).port;
  baseUrl = `http://127.0.0.1:${gatePort}`;

  return {
    url: baseUrl,
    wsUrl: `ws://127.0.0.1:${gatePort}/ws/v1`,
    instanceKeyPair,
    setSimulatedNowMs(ms: number | null) {
      simulatedNowMs = ms;
    },
    setGraceUntilMs(ms: number) {
      graceUntil = ms;
    },
    getStateSnapshot() {
      return {
        activated,
        channelId,
        memberCount: members.size,
        workerCount: devices.size,
        allowLocalAuth,
        licensed,
        graceUntil,
        readonlyExpired: isReadonlyExpired(),
      };
    },
    async stop() {
      for (const s of activeSockets) {
        try {
          s.destroy();
        } catch {
          // ignore
        }
      }
      server.stop(true);
      await new Promise<void>((resolve) => tcpGate.close(() => resolve()));
    },
  };
}

export async function startMockTinadecCore(): Promise<MockCoreServer> {
  const sessions = new Map<string, { id: string; view_mode: string; settings_revision: number; context_revision: number }>();
  const permRequests = new Map<string, { id: string; status: string; capability: string; action: string; resource: string }>();
  const approvals = new Map<
    string,
    {
      id: string;
      kind: string;
      tool_id: string;
      risk: string;
      status: string;
      decision?: string;
      decision_reason?: string;
      decided_by_device_id?: string;
      decided_by_device_name?: string;
      decided_at?: string;
      created_at: string;
      updated_at: string;
    }
  >();

  const defaultPermId = '11111111-1111-4111-8111-111111111111';
  permRequests.set(defaultPermId, {
    id: defaultPermId,
    status: 'pending',
    capability: 'fs.write',
    action: 'write',
    resource: 'src/index.ts',
  });
  const defaultApprovalId = '22222222-2222-4222-8222-222222222222';
  const nowIso = new Date().toISOString();
  approvals.set(defaultApprovalId, {
    id: defaultApprovalId,
    kind: 'tool',
    tool_id: 'fs.write',
    risk: 'high',
    status: 'pending',
    created_at: nowIso,
    updated_at: nowIso,
  });

  const ALLOWED_INTERACTION_KEYS = new Set([
    'content',
    'client_message_id',
    'client_request_id',
    'mode_version_id',
    'permission_mode',
    'dispatch_mode',
    'target_run_id',
    'expected_context_revision',
    'expected_settings_revision',
    'interrupt',
    'interface_locale',
  ]);

  const server = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req) {
      const url = new URL(req.url);
      const p = url.pathname;

      if (req.method === 'GET' && p === '/api/v1/health') {
        return jsonResponse(200, {
          name: 'tinadec-core',
          status: 'ok',
          version: '0.1.0',
          time: new Date().toISOString(),
        });
      }

      if (req.method === 'GET' && p === '/api/v1/readiness') {
        return jsonResponse(200, {
          status: 'ready',
          checked_at: new Date().toISOString(),
          items: [
            {
              id: 'storage',
              status: 'ready',
              reason_code: 'ok',
              reason: 'SQLite storage ready',
              action: 'none',
              checked_at: new Date().toISOString(),
              data: {},
            },
          ],
        });
      }

      if (req.method === 'GET' && p === '/api/v1/agents') {
        return jsonResponse(200, [
          {
            id: '33333333-3333-4333-8333-333333333333',
            slug: 'default-coder',
            display_name: 'Default Coder',
            layer: 'builtin',
            role: 'coder',
            source_kind: 'builtin',
            source_key: 'default-coder',
            managed: true,
            writable: false,
            enabled: true,
            status: 'active',
            revision: 1,
            version: '1.0.0',
            updated_at: new Date().toISOString(),
          },
        ]);
      }

      if (req.method === 'GET' && p === '/api/v1/agent-packs') {
        return jsonResponse(200, []);
      }

      if (req.method === 'POST' && p === '/api/v1/sessions') {
        const body = (await readJsonBody(req)) ?? {};
        const id = crypto.randomUUID();
        const session = {
          id,
          project_id: typeof body.project_id === 'string' ? body.project_id : null,
          title: typeof body.title === 'string' ? body.title : 'Denv Task Session',
          status: 'active',
          view_mode: typeof body.view_mode === 'string' ? body.view_mode : 'flat',
          mode_version_id: typeof body.mode_version_id === 'string' ? body.mode_version_id : crypto.randomUUID(),
          permission_mode: typeof body.permission_mode === 'string' ? body.permission_mode : 'default',
          settings_revision: 1,
          context_revision: 1,
          created_at: new Date().toISOString(),
          updated_at: new Date().toISOString(),
          lifecycle_status: 'active',
        };
        sessions.set(id, session);
        return jsonResponse(201, session);
      }

      const interMatch = p.match(/^\/api\/v1\/sessions\/([^/]+)\/interactions$/);
      if (req.method === 'POST' && interMatch) {
        const sid = interMatch[1]!;
        const session = sessions.get(sid);
        if (!session) {
          return problemResponse(404, 'session_not_found', 'Session not found');
        }
        const body = await readJsonBody(req);
        if (!body) return problemResponse(400, 'validation_error', 'Invalid JSON');
        for (const key of Object.keys(body)) {
          if (!ALLOWED_INTERACTION_KEYS.has(key)) {
            return problemResponse(400, 'unknown_field', `Unknown interaction field '${key}'`);
          }
        }
        const runId = crypto.randomUUID();
        session.context_revision += 1;
        return jsonResponse(201, {
          interaction_id: crypto.randomUUID(),
          session_id: sid,
          run_id: runId,
          turn_id: crypto.randomUUID(),
          message_id: crypto.randomUUID(),
          dispatch_mode: typeof body.dispatch_mode === 'string' ? body.dispatch_mode : 'queued',
          status: 'queued',
          client_message_id: typeof body.client_message_id === 'string' ? body.client_message_id : null,
          context_revision: session.context_revision,
          stream_cursor: 0,
          correlation_id: crypto.randomUUID(),
        });
      }

      const runStreamMatch = p.match(/^\/api\/v1\/runs\/([^/]+)\/stream$/);
      if (req.method === 'GET' && runStreamMatch) {
        const runId = runStreamMatch[1]!;
        const chunkPayload = JSON.stringify({
          run_id: runId,
          turn_id: crypto.randomUUID(),
          seq: 1,
          purpose: 'dual_layer',
          kind: 'text.delta',
          occurred_at: new Date().toISOString(),
          delta: 'Executing task...',
        });
        const sse = `: heartbeat\n\nid: 1\nevent: text.delta\ndata: ${chunkPayload}\n\n`;
        return new Response(sse, {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream; charset=utf-8' },
        });
      }

      if (req.method === 'GET' && p === '/api/v1/events') {
        const sessionId = url.searchParams.get('session_id');
        if (!sessionId) {
          return problemResponse(400, 'SESSION_REQUIRED', 'Query parameter session_id is required');
        }
        const cursor = url.searchParams.get('cursor') ?? req.headers.get('last-event-id');
        if (cursor !== null && cursor !== '' && !/^[a-zA-Z0-9_-]+:\d+$/.test(cursor) && !/^\d+$/.test(cursor)) {
          return problemResponse(400, 'INVALID_EVENT_CURSOR', `Invalid event cursor '${cursor}'`);
        }
        const afterSeq = url.searchParams.get('after_seq');
        if (afterSeq !== null && afterSeq !== '' && !/^\d+$/.test(afterSeq)) {
          return problemResponse(400, 'INVALID_EVENT_CURSOR', `Invalid after_seq cursor '${afterSeq}'`);
        }
        const evt = JSON.stringify({
          version: '1.0',
          event_id: crypto.randomUUID(),
          event_type: 'approval.requested',
          timestamp: new Date().toISOString(),
          session_id: sessionId,
          run_id: crypto.randomUUID(),
          payload: { sequence: 1, summary: 'Write file approval requested', severity: 'warning', payload: {} },
        });
        const sse = `id: run1:1\nevent: approval.requested\ndata: ${evt}\n\nevent: heartbeat\ndata: {"after_seq":1,"cursor":"run1:1"}\n\n`;
        return new Response(sse, {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream; charset=utf-8' },
        });
      }

      if (req.method === 'GET' && p === '/api/v1/governance/permission-requests') {
        return jsonResponse(200, [...permRequests.values()]);
      }

      const permDecMatch = p.match(/^\/api\/v1\/governance\/permission-requests\/([^/]+)\/decision$/);
      if (req.method === 'POST' && permDecMatch) {
        const id = permDecMatch[1]!;
        const rec = permRequests.get(id) ?? {
          id,
          status: 'pending',
          capability: 'fs.write',
          action: 'write',
          resource: 'file.txt',
        };
        const body = (await readJsonBody(req)) ?? {};
        const approve = Boolean(body.approve);
        rec.status = approve ? 'approved' : 'denied';
        permRequests.set(id, rec);
        return jsonResponse(200, {
          request: rec,
          decision: {
            id: crypto.randomUUID(),
            outcome: approve ? 'approved' : 'denied',
            reason_code: approve ? 'user_approved' : 'user_denied',
            reason: typeof body.reason === 'string' ? body.reason : '',
          },
        });
      }

      if (req.method === 'GET' && p === '/api/v1/approvals') {
        return jsonResponse(200, [...approvals.values()]);
      }

      const aprGetMatch = p.match(/^\/api\/v1\/approvals\/([^/]+)$/);
      if (req.method === 'GET' && aprGetMatch) {
        const id = aprGetMatch[1]!;
        const rec = approvals.get(id);
        if (!rec) {
          return problemResponse(404, 'approval_not_found', `Approval '${id}' not found`);
        }
        return jsonResponse(200, rec);
      }

      const aprDecMatch = p.match(/^\/api\/v1\/approvals\/([^/]+)\/decision$/);
      if (req.method === 'POST' && aprDecMatch) {
        const id = aprDecMatch[1]!;
        const body = (await readJsonBody(req)) ?? {};
        const decision = body.decision === 'rejected' ? 'rejected' : 'approved';
        const decidedAt = new Date().toISOString();
        const reason = typeof body.reason === 'string' ? body.reason : '';
        const existing = approvals.get(id);
        approvals.set(id, {
          id,
          kind: existing?.kind ?? 'tool',
          tool_id: existing?.tool_id ?? 'fs.write',
          risk: existing?.risk ?? 'high',
          status: decision,
          decision,
          decision_reason: reason,
          decided_by_device_id: 'local',
          decided_by_device_name: 'TinadecDenv',
          decided_at: decidedAt,
          created_at: existing?.created_at ?? decidedAt,
          updated_at: decidedAt,
        });
        return jsonResponse(200, {
          id,
          status: decision,
          decided_at: decidedAt,
          scope: typeof body.scope === 'string' ? body.scope : 'once',
          run_scope_released: decision === 'approved',
          decision_reason: reason,
          decided_by_device_id: 'local',
          decided_by_device_name: 'TinadecDenv',
        });
      }

      return problemResponse(404, 'not_found', `Unknown TinadecCore route ${p}`);
    },
  });

  return {
    url: `http://127.0.0.1:${server.port}`,
    async stop() {
      server.stop(true);
    },
  };
}

export async function startMockSmtpImap(): Promise<MockSmtpImapServer> {
  const sentEmails: Array<{ to: string; subject: string; body: string; at: number }> = [];
  const server = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req) {
      const url = new URL(req.url);
      if (req.method === 'POST' && url.pathname === '/send') {
        const body = (await readJsonBody(req)) ?? {};
        sentEmails.push({
          to: String(body.to || ''),
          subject: String(body.subject || ''),
          body: String(body.body || ''),
          at: Date.now(),
        });
        return jsonResponse(200, { accepted: true, count: sentEmails.length });
      }
      if (req.method === 'GET' && url.pathname === '/outbox') {
        return jsonResponse(200, { emails: sentEmails });
      }
      return problemResponse(404, 'not_found', 'Unknown mock SMTP route');
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
    sentEmails,
    async stop() {
      server.stop(true);
    },
  };
}

export async function startMockScmWebhook(): Promise<MockScmWebhookServer> {
  const receivedEvents: Array<{ provider: string; event: string; payload: unknown; signature?: string }> = [];
  const server = Bun.serve({
    port: 0,
    hostname: '127.0.0.1',
    async fetch(req) {
      const url = new URL(req.url);
      if (req.method === 'POST' && url.pathname.startsWith('/webhook/')) {
        const provider = url.pathname.split('/')[2] || 'github';
        const raw = await req.text();
        const sig = req.headers.get('x-hub-signature-256') || undefined;
        let payload: unknown = raw;
        try {
          payload = JSON.parse(raw);
        } catch {
          // keep text
        }
        receivedEvents.push({
          provider,
          event: req.headers.get('x-github-event') || 'push',
          payload,
          signature: sig,
        });
        return jsonResponse(200, { ok: true, count: receivedEvents.length });
      }
      return problemResponse(404, 'not_found', 'Unknown mock SCM route');
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
    receivedEvents,
    signHmacSha256(secret: string, body: string): string {
      return `sha256=${crypto.createHmac('sha256', secret).update(body).digest('hex')}`;
    },
    async stop() {
      server.stop(true);
    },
  };
}

export function createMockHubController(): MockHubController {
  const stopFns: Array<() => Promise<void>> = [];

  return {
    async startMockOfficialHub(opts) {
      const srv = await startMockOfficialHub(opts);
      stopFns.push(() => srv.stop());
      return srv;
    },
    async startMockSelfhostServer(opts) {
      const srv = await startMockSelfhostServer(opts);
      stopFns.push(() => srv.stop());
      return srv;
    },
    async startMockOidcIdp(opts) {
      const srv = await startMockOidcIdp(opts);
      stopFns.push(() => srv.stop());
      return srv;
    },
    async startMockTinadecCore() {
      const srv = await startMockTinadecCore();
      stopFns.push(() => srv.stop());
      return srv;
    },
    async startMockSmtpImap() {
      const srv = await startMockSmtpImap();
      stopFns.push(() => srv.stop());
      return srv;
    },
    async startMockScmWebhook() {
      const srv = await startMockScmWebhook();
      stopFns.push(() => srv.stop());
      return srv;
    },
    async stopAll() {
      while (stopFns.length > 0) {
        const fn = stopFns.pop()!;
        try {
          await fn();
        } catch {
          // ignore stop errors
        }
      }
    },
  };
}
