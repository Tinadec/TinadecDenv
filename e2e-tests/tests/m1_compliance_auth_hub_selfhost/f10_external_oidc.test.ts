import crypto from 'node:crypto';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, generatePkcePair, resolveOfficialTarget } from './_helpers.ts';

const SSO_CALLBACK_META = {
  redirect_uri: 'http://127.0.0.1/sso/callback',
  device_id: 'dev_e2e_oidc_1',
  device_name: 'e2e-oidc-device',
  client_kind: 'desktop_aot' as const,
};

async function setupOfficialWithMockOidc(ctx: Parameters<Parameters<typeof defineE2ETest>[0]['run']>[0]) {
  const idp = await ctx.mocks.startMockOidcIdp();
  const official = await resolveOfficialTarget(ctx, {
    oidcProvider: {
      name: 'monaca',
      issuer: idp.issuer,
      authorizeUrl: `${idp.url}/authorize`,
      tokenUrl: `${idp.url}/token`,
      jwksUrl: `${idp.url}/jwks`,
      clientId: idp.clientId,
      publicKeyPem: idp.keyPair.publicKeyPem,
    },
  });
  return { idp, ...official };
}

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T1-001',
      featureId: 10,
      tier: 1,
      name: 'GET /api/v1/auth/sso/providers lists configured Monaca OIDC provider',
      tags: ['oidc', 'sso', 'monaca'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await setupOfficialWithMockOidc(ctx);
        const res = await client.request<{ providers: Array<Record<string, unknown>> }>(
          'GET',
          '/api/v1/auth/sso/providers',
        );
        assertEqual(res.status, 200, `Failed to list SSO providers: ${res.rawText}`);
        const monaca = res.body.providers.find((p) => p.provider === 'monaca');
        assert(Boolean(monaca), `Expected monaca in providers: ${res.rawText}`);
        assert(
          typeof monaca?.authorize_url === 'string' && monaca.authorize_url.includes('/authorize'),
          `Expected authorize_url on SsoProviderDto: ${JSON.stringify(monaca)}`,
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T1-002',
      featureId: 10,
      tier: 1,
      name: 'GET /api/v1/auth/sso/monaca/authorize returns state and PKCE S256 challenge URL',
      tags: ['oidc', 'pkce', 'authorize'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await setupOfficialWithMockOidc(ctx);
        const pkce = generatePkcePair();
        const state = `st_${crypto.randomBytes(8).toString('hex')}`;
        const res = await client.request<{
          state: string;
          authorize_url: string;
        }>('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: {
            state,
            code_challenge: pkce.codeChallenge,
            code_challenge_method: 'S256',
          },
        });
        assertEqual(res.status, 200, `Authorize failed: ${res.rawText}`);
        assertEqual(res.body.state, state, 'Returned state mismatch');
        assert(res.body.authorize_url.includes('code_challenge_method=S256'), 'authorize_url missing S256');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T1-003',
      featureId: 10,
      tier: 1,
      name: 'POST /api/v1/auth/sso/monaca/callback verifies PKCE and creates usr_* + user_sso_identities link',
      tags: ['oidc', 'pkce', 'callback'],
      requires: ['official'],
      async run(ctx) {
        const { idp, client } = await setupOfficialWithMockOidc(ctx);
        const pkce = generatePkcePair();
        const state = `st_${crypto.randomBytes(8).toString('hex')}`;

        const authz = await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        assertEqual(authz.status, 200, 'Authorize endpoint failed');

        const code = idp.issueAuthCode({
          subject: 'monaca_sub_001',
          email: 'monaca001@example.com',
          name: 'Monaca One',
          codeChallenge: pkce.codeChallenge,
        });

        const cb = await client.request<{
          access_token: string;
          refresh_token: string;
          expires_in: number;
          user: { id: string };
        }>('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code, state, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertEqual(cb.status, 200, `SSO callback failed: ${cb.rawText}`);
        assert(cb.body.user.id.startsWith('usr_'), 'Issued user ID must start with usr_');
        assert(cb.body.access_token.split('.').length === 3, 'Expected JWT access_token');
        assert(cb.body.refresh_token.length > 10, 'Expected non-empty refresh_token');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T1-004',
      featureId: 10,
      tier: 1,
      name: 'Repeat SSO login with same (provider, subject) resolves to identical usr_* ID',
      tags: ['oidc', 'idempotency'],
      requires: ['official'],
      async run(ctx) {
        const { idp, client } = await setupOfficialWithMockOidc(ctx);

        const loginOnce = async () => {
          const pkce = generatePkcePair();
          const state = `st_${crypto.randomBytes(8).toString('hex')}`;
          await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
            query: { state, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
          });
          const code = idp.issueAuthCode({
            subject: 'monaca_repeat_sub',
            email: 'repeat@example.com',
            codeChallenge: pkce.codeChallenge,
          });
          const cb = await client.request<{ user: { id: string } }>(
            'POST',
            '/api/v1/auth/sso/monaca/callback',
            { body: { code, state, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META } },
          );
          assertEqual(cb.status, 200, `SSO callback failed: ${cb.rawText}`);
          return cb.body.user.id;
        };

        const firstUserId = await loginOnce();
        const secondUserId = await loginOnce();
        assertEqual(secondUserId, firstUserId, 'Repeat SSO login must not create duplicate user');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T1-005',
      featureId: 10,
      tier: 1,
      name: 'OIDC-issued Denv access_token mints valid ChannelTicket',
      tags: ['oidc', 'channel-ticket'],
      requires: ['official'],
      async run(ctx) {
        const { idp, client } = await setupOfficialWithMockOidc(ctx);
        const pkce = generatePkcePair();
        const state = `st_${crypto.randomBytes(8).toString('hex')}`;
        await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        const code = idp.issueAuthCode({
          subject: 'monaca_ticket_sub',
          codeChallenge: pkce.codeChallenge,
        });
        const cb = await client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/sso/monaca/callback',
          { body: { code, state, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META } },
        );
        assertEqual(cb.status, 200, 'Callback failed');

        const ticket = await client
          .withBearer(cb.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: 'chn_01JOIDCTICKET00001' },
          });
        assertEqual(ticket.status, 200, `ChannelTicket mint failed: ${ticket.rawText}`);
        assert(ticket.body.ticket_jwt.split('.').length === 3, 'Expected JWT ChannelTicket');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T2-001',
      featureId: 10,
      tier: 2,
      name: 'Mismatched or replayed OAuth state rejected (CSRF protection)',
      tags: ['oidc', 'csrf', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { idp, client } = await setupOfficialWithMockOidc(ctx);
        const pkce = generatePkcePair();
        const validState = `st_${crypto.randomBytes(8).toString('hex')}`;
        await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state: validState, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        const code = idp.issueAuthCode({
          subject: 'monaca_csrf_sub',
          codeChallenge: pkce.codeChallenge,
        });

        const wrongState = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code, state: 'forged_state_xyz', code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertProblemDetails(wrongState.status, wrongState.body, [400, 401]);

        // Use valid state once
        const ok = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code, state: validState, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertEqual(ok.status, 200, 'First valid callback should pass');

        // Replay same state
        const replay = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code, state: validState, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertProblemDetails(replay.status, replay.body, [400, 401]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T2-002',
      featureId: 10,
      tier: 2,
      name: 'Invalid PKCE code_verifier rejected on SSO callback',
      tags: ['oidc', 'pkce', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { idp, client } = await setupOfficialWithMockOidc(ctx);
        const pkce = generatePkcePair();
        const state = `st_${crypto.randomBytes(8).toString('hex')}`;
        await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        const code = idp.issueAuthCode({
          subject: 'monaca_pkce_fail',
          codeChallenge: pkce.codeChallenge,
        });
        const res = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
          body: {
            code,
            state,
            code_verifier: 'wrong_verifier_value_00000000000',
            ...SSO_CALLBACK_META,
          },
        });
        assertProblemDetails(res.status, res.body, 401);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T2-003',
      featureId: 10,
      tier: 2,
      name: 'Unknown SSO provider returns 404 RFC 9457 error',
      tags: ['oidc', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await setupOfficialWithMockOidc(ctx);
        const resAuth = await client.request('GET', '/api/v1/auth/sso/nonexistent_idp/authorize');
        assertProblemDetails(resAuth.status, resAuth.body, 404);

        const resCb = await client.request('POST', '/api/v1/auth/sso/nonexistent_idp/callback', {
          body: { code: 'x', state: 'y', code_verifier: 'z', ...SSO_CALLBACK_META },
        });
        assertProblemDetails(resCb.status, resCb.body, 404);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T2-004',
      featureId: 10,
      tier: 2,
      name: 'Expired, wrong-audience, wrong-issuer, or bad-signature id_token rejected (401)',
      tags: ['oidc', 'id_token', 'security', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { idp, client } = await setupOfficialWithMockOidc(ctx);
        for (const fault of ['expired_id_token', 'wrong_audience', 'wrong_issuer', 'bad_signature'] as const) {
          idp.setFaultMode(fault);
          const pkce = generatePkcePair();
          const state = `st_${crypto.randomBytes(8).toString('hex')}`;
          await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
            query: { state, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
          });
          const code = idp.issueAuthCode({
            subject: `fault_${fault}`,
            codeChallenge: pkce.codeChallenge,
          });
          const res = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
            body: { code, state, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
          });
          assertProblemDetails(res.status, res.body, 401);
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F10-T2-005',
      featureId: 10,
      tier: 2,
      name: 'Missing or reused one-time OIDC authorization code rejected',
      tags: ['oidc', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { idp, client } = await setupOfficialWithMockOidc(ctx);
        const pkce = generatePkcePair();
        const state1 = `st_${crypto.randomBytes(8).toString('hex')}`;
        await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state: state1, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        const missingRes = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { state: state1, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertProblemDetails(missingRes.status, missingRes.body, [400, 401]);

        const code = idp.issueAuthCode({
          subject: 'one_time_code_user',
          codeChallenge: pkce.codeChallenge,
        });
        const ok = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code, state: state1, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertEqual(ok.status, 200, 'First code exchange should succeed');

        const state2 = `st_${crypto.randomBytes(8).toString('hex')}`;
        await client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state: state2, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        const reused = await client.request('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code, state: state2, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertProblemDetails(reused.status, reused.body, 401);
      },
    }),
  );
}
