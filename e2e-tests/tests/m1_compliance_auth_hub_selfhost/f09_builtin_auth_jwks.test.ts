import crypto from 'node:crypto';
import {
  generateEd25519KeyPair,
  publicKeyPemFromJwk,
  signJwtEdDsa,
  verifyJwtEdDsa,
} from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, registerAndLogin, resolveOfficialTarget } from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T1-001',
      featureId: 9,
      tier: 1,
      name: 'POST /api/v1/auth/register creates usr_* without leaking password_hash',
      tags: ['auth', 'builtin', 'register'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const nonce = crypto.randomBytes(4).toString('hex');
        const res = await client.request<{ user: Record<string, unknown> }>('POST', '/api/v1/auth/register', {
          body: {
            email: `reg_${nonce}@tinadec.local`,
            handle: `reg_${nonce}`,
            password: `StrongPass_${nonce}!`,
            display_name: 'Alice Dev',
          },
        });
        assert(res.status === 200 || res.status === 201, `Unexpected status ${res.status}: ${res.rawText}`);
        assert(String(res.body.user.id).startsWith('usr_'), 'Created user ID must have usr_ prefix');
        assert(!('password_hash' in res.body.user), 'password_hash must never be returned');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T1-002',
      featureId: 9,
      tier: 1,
      name: 'POST /api/v1/auth/login returns tokens verifiable via /.well-known/jwks.json',
      tags: ['auth', 'builtin', 'login', 'jwks'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const auth = await registerAndLogin(client, 'loginjwks');
        const jwksRes = await client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        assertEqual(jwksRes.status, 200, 'JWKS endpoint failed');
        assert(jwksRes.body.keys.length > 0, 'JWKS keys[] must be non-empty');
        const pubPem = publicKeyPemFromJwk(jwksRes.body.keys[0]!);
        const verified = verifyJwtEdDsa(auth.accessToken, pubPem);
        assert(verified.valid, `Access token verification failed: ${verified.reason}`);
        assertEqual(verified.payload.sub, auth.userId, 'Token sub must match userId');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T1-003',
      featureId: 9,
      tier: 1,
      name: 'GET /.well-known/jwks.json exposes valid OKP/EC signature JWK',
      tags: ['auth', 'jwks'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const jwks = await client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        assertEqual(jwks.status, 200, 'JWKS should return 200');
        const key = jwks.body.keys[0]!;
        assert(key.kty === 'OKP' || key.kty === 'EC', `Unexpected kty ${String(key.kty)}`);
        assertEqual(key.use, 'sig', 'JWK use must be sig');
        assert(typeof key.kid === 'string' && key.kid.length > 0, 'JWK must expose non-empty kid');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T1-004',
      featureId: 9,
      tier: 1,
      name: 'POST /api/v1/auth/refresh rotates refresh_token and issues fresh access_token',
      tags: ['auth', 'refresh'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const auth = await registerAndLogin(client, 'rot');
        const ref = await client.request<{ access_token: string; refresh_token: string }>(
          'POST',
          '/api/v1/auth/refresh',
          { body: { refresh_token: auth.refreshToken, device_id: 'dev_e2e_rot' } },
        );
        assertEqual(ref.status, 200, `Refresh failed: ${ref.rawText}`);
        assert(ref.body.refresh_token !== auth.refreshToken, 'Refresh token must rotate');
        assert(ref.body.access_token.length > 20, 'New access token must be returned');

        const ticket = await client
          .withBearer(ref.body.access_token)
          .request('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: 'chn_01J0000000000000000001' },
          });
        assertEqual(ticket.status, 200, 'Rotated access_token must authorize protected calls');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T1-005',
      featureId: 9,
      tier: 1,
      name: 'ChannelTicket minting (sub=usr_*, aud=chn_*) and logout session revocation',
      tags: ['auth', 'channel-ticket', 'logout'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const auth = await registerAndLogin(client, 'ticket');
        const chnId = 'chn_01JTESTCHANNEL000001';
        const ticketRes = await auth.authedClient.request<{
          ticket_jwt: string;
          expires_at: number;
          channel_id: string;
        }>('POST', '/api/v1/auth/channel-ticket', { body: { channel_id: chnId } });
        assertEqual(ticketRes.status, 200, `Ticket exchange failed: ${ticketRes.rawText}`);
        assertEqual(ticketRes.body.channel_id, chnId, 'ChannelTicket channel_id mismatch');

        const jwks = await client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const pubPem = publicKeyPemFromJwk(jwks.body.keys[0]!);
        const verified = verifyJwtEdDsa(ticketRes.body.ticket_jwt, pubPem, {
          expectedAud: chnId,
        });
        assert(verified.valid, `ChannelTicket invalid: ${verified.reason}`);
        assertEqual(verified.payload.sub, auth.userId, 'ChannelTicket sub mismatch');

        const logoutRes = await auth.authedClient.request<{ revoked: boolean }>('POST', '/api/v1/auth/logout');
        assert(logoutRes.status === 200 || logoutRes.status === 204, 'Logout failed');
        if (logoutRes.status === 200) {
          assertEqual(logoutRes.body.revoked, true, 'LogoutResponse.revoked must be true');
        }

        const afterLogout = await auth.authedClient.request('POST', '/api/v1/auth/channel-ticket', {
          body: { channel_id: chnId },
        });
        assertProblemDetails(afterLogout.status, afterLogout.body, 401);
      },
    }),
  );

  // --- Tier 2 (6 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T2-001',
      featureId: 9,
      tier: 2,
      name: 'Duplicate email or handle on /auth/register returns 409 RFC 9457 conflict',
      tags: ['auth', 'register', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const first = await registerAndLogin(client, 'dupuser');
        const dupEmail = await client.request('POST', '/api/v1/auth/register', {
          body: { email: first.email, handle: 'other_handle_99', password: 'Password123!' },
        });
        assertProblemDetails(dupEmail.status, dupEmail.body, 409);

        const dupHandle = await client.request('POST', '/api/v1/auth/register', {
          body: { email: 'other_email_99@tinadec.local', handle: first.handle, password: 'Password123!' },
        });
        assertProblemDetails(dupHandle.status, dupHandle.body, 409);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T2-002',
      featureId: 9,
      tier: 2,
      name: 'Wrong password or unknown email returns 401 without user enumeration leak',
      tags: ['auth', 'login', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const auth = await registerAndLogin(client, 'wrongpw');
        const badPw = await client.request('POST', '/api/v1/auth/login', {
          body: {
            identifier: auth.email,
            password: 'DefinitelyWrongPassword!',
            device_id: 'dev_e2e_badpw',
            device_name: 'e2e-badpw',
            client_kind: 'desktop_aot',
          },
        });
        assertProblemDetails(badPw.status, badPw.body, 401);

        const unknownEmail = await client.request('POST', '/api/v1/auth/login', {
          body: {
            identifier: 'no_such_user@tinadec.local',
            password: 'DefinitelyWrongPassword!',
            device_id: 'dev_e2e_badpw',
            device_name: 'e2e-badpw',
            client_kind: 'desktop_aot',
          },
        });
        assertProblemDetails(unknownEmail.status, unknownEmail.body, 401);
        assertEqual(badPw.body.code, unknownEmail.body.code, 'Error code must not leak account existence');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T2-003',
      featureId: 9,
      tier: 2,
      name: 'Refresh token replay detection revokes entire token_family_id',
      tags: ['auth', 'refresh', 'security', 'replay'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const auth = await registerAndLogin(client, 'replay');
        const r1 = auth.refreshToken;

        const rot1 = await client.request<{ refresh_token: string }>('POST', '/api/v1/auth/refresh', {
          body: { refresh_token: r1, device_id: 'dev_e2e_replay' },
        });
        assertEqual(rot1.status, 200, 'First refresh should succeed');
        const r2 = rot1.body.refresh_token;

        // Attacker replays rotated r1
        const replayRes = await client.request('POST', '/api/v1/auth/refresh', {
          body: { refresh_token: r1, device_id: 'dev_e2e_replay' },
        });
        assertProblemDetails(replayRes.status, replayRes.body, 401);

        // Legitimate r2 must now also be revoked as part of the compromised family
        const r2After = await client.request('POST', '/api/v1/auth/refresh', {
          body: { refresh_token: r2, device_id: 'dev_e2e_replay' },
        });
        assertProblemDetails(r2After.status, r2After.body, 401);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T2-004',
      featureId: 9,
      tier: 2,
      name: 'ChannelTicket bound to aud=chn_A rejected when presented to chn_B',
      tags: ['auth', 'channel-ticket', 'audience', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const auth = await registerAndLogin(client, 'audchk');
        const chnA = 'chn_01JCHANNELAAAAAAA001';
        const chnB = 'chn_01JCHANNELBBBBBBB002';

        const ticketRes = await auth.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: chnA } },
        );
        assertEqual(ticketRes.status, 200, 'Ticket issuance failed');

        const jwks = await client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const selfhostB = await ctx.mocks.startMockSelfhostServer({
          officialJwks: jwks.body.keys,
        });
        const act = await new (await import('../../src/helpers/http.ts')).HttpTestClient(
          selfhostB.url,
        ).request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnB, name: 'Channel B' },
        });
        assertEqual(act.status, 200, 'Selfhost B activation failed');

        const convRes = await new (await import('../../src/helpers/http.ts')).HttpTestClient(
          selfhostB.url,
        )
          .withBearer(ticketRes.body.ticket_jwt)
          .request('GET', '/api/v1/conversations');
        assertProblemDetails(convRes.status, convRes.body, [401, 403]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T2-005',
      featureId: 9,
      tier: 2,
      name: 'Weak password, malformed email, and invalid handle rejected on /auth/register',
      tags: ['auth', 'validation', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const badEmail = await client.request('POST', '/api/v1/auth/register', {
          body: { email: 'not-an-email', handle: 'valid_handle', password: 'StrongPassword123!' },
        });
        assertProblemDetails(badEmail.status, badEmail.body, [400, 422]);

        const weakPw = await client.request('POST', '/api/v1/auth/register', {
          body: { email: 'good@tinadec.local', handle: 'valid_handle', password: '123' },
        });
        assertProblemDetails(weakPw.status, weakPw.body, [400, 422]);

        const badHandle = await client.request('POST', '/api/v1/auth/register', {
          body: { email: 'good2@tinadec.local', handle: 'bad handle!@#', password: 'StrongPassword123!' },
        });
        assertProblemDetails(badHandle.status, badHandle.body, [400, 422]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F09-T2-006',
      featureId: 9,
      tier: 2,
      name: 'Tampered JWT or token signed by unknown kid rejected by JWKS verifier and API',
      tags: ['auth', 'jwks', 'tamper', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const auth = await registerAndLogin(client, 'tamperjwt');
        const parts = auth.accessToken.split('.');
        assertEqual(parts.length, 3, 'JWT must have 3 segments');
        const tampered = `${parts[0]}.${parts[1]}X.${parts[2]}`;

        const res1 = await client.withBearer(tampered).request('POST', '/api/v1/auth/channel-ticket', {
          body: { channel_id: 'chn_01J0000000000000000001' },
        });
        assertProblemDetails(res1.status, res1.body, 401);

        const rogue = generateEd25519KeyPair('rogue_kid');
        const rogueJwt = signJwtEdDsa(
          { sub: auth.userId, exp: Math.floor(Date.now() / 1000) + 300 },
          rogue.privateKeyPem,
          rogue.kid,
        );
        const res2 = await client.withBearer(rogueJwt).request('POST', '/api/v1/auth/channel-ticket', {
          body: { channel_id: 'chn_01J0000000000000000001' },
        });
        assertProblemDetails(res2.status, res2.body, 401);
      },
    }),
  );
}
