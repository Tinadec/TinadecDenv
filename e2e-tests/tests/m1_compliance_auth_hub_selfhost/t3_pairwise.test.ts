import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { scanClosedSourceCompliance } from '../../src/helpers/compliance.ts';
import { generateEd25519KeyPair, signJwtEdDsa, signLicenseFile } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { sanitizeDotnetEnv } from '../../src/helpers/process.ts';
import {
  defineE2ETest,
  MissingLiveCapabilityError,
  type TestRegistry,
} from '../../src/types.ts';
import {
  advanceSimulatedClock,
  assert,
  assertEqual,
  fetchSelfhostInstancePubkey,
  generatePkcePair,
  makeLicensePayload,
  registerAndLogin,
  resolveLicenseSigner,
  resolveOfficialTarget,
  resolveSelfhostTarget,
} from './_helpers.ts';

const DAY_MS = 86_400_000;
const SSO_CALLBACK_META = {
  redirect_uri: 'http://127.0.0.1/sso/callback',
  device_id: 'dev_e2e_pw_oidc',
  device_name: 'e2e-pw-oidc',
  client_kind: 'desktop_aot' as const,
};

export function registerTests(registry: TestRegistry): void {
  // 1. #9 + #13 + #14
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-001',
      featureId: 9,
      tier: 3,
      name: 'Pairwise (#9+#13+#14): BuiltIn register/login -> register channel -> ChannelTicket -> activate & join SelfHost',
      tags: ['pairwise', 'auth', 'registry', 'selfhost'],
      requires: ['official', 'selfhost'],
      async run(ctx) {
        const official = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(official.client, 'pw1own');
        const member = await registerAndLogin(official.client, 'pw1mem');

        const reg = await owner.authedClient.request<{
          channel: { id: string };
          channel_secret: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'Pairwise Team', host_mode: 'selfhost' },
        });
        const chnId = reg.body.channel.id;
        const jwks = await official.client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const selfhost = await resolveSelfhostTarget(ctx, {
          officialUrl: official.url,
          officialJwks: jwks.body.keys,
        });

        const ownerTicket = await owner.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: chnId } },
        );
        const ownerSh = selfhost.client.withBearer(ownerTicket.body.ticket_jwt);

        await ownerSh.request('POST', '/api/v1/setup/activate', {
          body: {
            mode: 'official_bind',
            channel_id: chnId,
            channel_secret: reg.body.channel_secret,
          },
        });

        const inv = await ownerSh.request<{ invite_code: string }>('POST', '/api/v1/channel/invites', {
          body: { base_role: 'member' },
        });

        const memTicket = await member.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: chnId } },
        );
        const join = await selfhost.client
          .withBearer(memTicket.body.ticket_jwt)
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: inv.body.invite_code },
          });
        assertEqual(join.status, 201, 'Member join via Official ChannelTicket failed');

        const chnState = await ownerSh.request<{ policy: { current_members: number } }>(
          'GET',
          '/api/v1/channel',
        );
        assertEqual(chnState.body.policy.current_members, 2, 'Expected 2 members');
      },
    }),
  );

  // 2. #10 + #13 + #14
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-002',
      featureId: 10,
      tier: 3,
      name: 'Pairwise (#10+#13+#14): OIDC/PKCE Monaca login -> ChannelTicket -> join SelfHost channel',
      tags: ['pairwise', 'oidc', 'registry', 'selfhost'],
      requires: ['official', 'selfhost'],
      async run(ctx) {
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
        const owner = await registerAndLogin(official.client, 'pw2own');
        const reg = await owner.authedClient.request<{
          channel: { id: string };
          channel_secret: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'OIDC Team', host_mode: 'selfhost' },
        });
        const chnId = reg.body.channel.id;
        const jwks = await official.client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const selfhost = await resolveSelfhostTarget(ctx, {
          officialUrl: official.url,
          officialJwks: jwks.body.keys,
        });
        const ownerTicket = await owner.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: chnId } },
        );
        const ownerSh = selfhost.client.withBearer(ownerTicket.body.ticket_jwt);
        await ownerSh.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId, channel_secret: reg.body.channel_secret },
        });
        const inv = await ownerSh.request<{ invite_code: string }>('POST', '/api/v1/channel/invites', {
          body: { base_role: 'member' },
        });

        const pkce = generatePkcePair();
        const state = `st_${crypto.randomBytes(6).toString('hex')}`;
        await official.client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        const code = idp.issueAuthCode({
          subject: 'monaca_pw2_user',
          codeChallenge: pkce.codeChallenge,
        });
        const cb = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/sso/monaca/callback',
          { body: { code, state, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META } },
        );
        assertEqual(cb.status, 200, 'OIDC login failed');

        const ssoTicket = await official.client
          .withBearer(cb.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const join = await selfhost.client
          .withBearer(ssoTicket.body.ticket_jwt)
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: inv.body.invite_code },
          });
        assertEqual(join.status, 201, 'OIDC user failed to join SelfHost channel');
      },
    }),
  );

  // 3. #9 + #12
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-003',
      featureId: 9,
      tier: 3,
      name: 'Pairwise (#9+#12): Mutual friendship + 1v1 DM + logout revokes subsequent DM access',
      tags: ['pairwise', 'auth', 'friends', 'dms'],
      requires: ['official'],
      async run(ctx) {
        const official = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(official.client, 'pw3a');
        const u2 = await registerAndLogin(official.client, 'pw3b');

        const fr = await u1.authedClient.request<{ id: string }>(
          'POST',
          '/api/v1/friends/requests',
          { body: { target_identifier: u2.userId } },
        );
        await u2.authedClient.request('PUT', `/api/v1/friends/requests/${fr.body.id}`, {
          body: { action: 'accept' },
        });

        const dm = await u1.authedClient.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u2.userId] },
        });
        await u1.authedClient.request('POST', `/api/v1/dms/${dm.body.id}/messages`, {
          body: {
            client_msg_id: crypto.randomUUID(),
            kind: 'p2p_file_receipt',
            body_json: { file_name: 'notes.md', size_bytes: 512 },
          },
        });

        await u1.authedClient.request('POST', '/api/v1/auth/logout');
        const afterLogout = await u1.authedClient.request('GET', `/api/v1/dms/${dm.body.id}/messages`);
        assertProblemDetails(afterLogout.status, afterLogout.body, 401);
      },
    }),
  );

  // 4. #11 + #14 + #15
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-004',
      featureId: 11,
      tier: 3,
      name: 'Pairwise (#11+#14+#15): Enterprise .denv-license unlocks local auth AND expands quotas (25/8) offline',
      tags: ['pairwise', 'enterprise', 'license', 'quotas'],
      requires: ['selfhost'],
      async run(ctx) {
        const licSigner = resolveLicenseSigner(ctx);
        const selfhost = await resolveSelfhostTarget(ctx, {
          licensePubKeyPem: licSigner.publicKeyPem,
        });
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JPW4ENTERPRISE';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId, name: 'Enterprise Unlocked' },
        });
        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 25,
            maxWorkerDevices: 8,
            allowLocalAuth: true,
            expiresAt: Date.now() + 90 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);

        let firstClient = selfhost.client;
        for (let i = 1; i <= 11; i++) {
          const auth = await registerAndLogin(selfhost.client, `ent_m${i}`);
          if (i === 1) firstClient = auth.authedClient;
        }
        for (let w = 1; w <= 4; w++) {
          const dev = await firstClient.request('POST', '/api/v1/devices', {
            body: { display_name: `ent-worker-${w}`, os_platform: process.platform },
          });
          assertEqual(dev.status, 201, `4th+ worker ${w} should succeed under enterprise license`);
        }
      },
    }),
  );

  // 5. #13 + #15
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-005',
      featureId: 15,
      tier: 3,
      name: 'Pairwise (#13+#15): Official heartbeat refreshes grace -> >7d offline readonly_expired -> heartbeat recovers',
      tags: ['pairwise', 'registry', 'grace', 'heartbeat'],
      requires: ['official', 'selfhost'],
      async run(ctx) {
        const t0 = Date.now();
        const official = await resolveOfficialTarget(ctx);
        if (ctx.mode === 'mock') {
          advanceSimulatedClock(ctx, t0, { official: official.mock });
        }
        const owner = await registerAndLogin(official.client, 'pw5own');
        const reg = await owner.authedClient.request<{
          channel: { id: string };
          channel_secret: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'Recovery Test', host_mode: 'selfhost' },
        });
        const jwks = await official.client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const selfhost = await resolveSelfhostTarget(ctx, {
          officialUrl: official.url,
          officialJwks: jwks.body.keys,
        });
        if (ctx.mode === 'mock') {
          advanceSimulatedClock(ctx, t0, { official: official.mock, selfhost: selfhost.mock });
        }

        const t0Ticket = await owner.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: reg.body.channel.id } },
        );
        await selfhost.client.withBearer(t0Ticket.body.ticket_jwt).request('POST', '/api/v1/setup/activate', {
          body: {
            mode: 'official_bind',
            channel_id: reg.body.channel.id,
            channel_secret: reg.body.channel_secret,
          },
        });

        const tExpired = t0 + 8 * DAY_MS;
        advanceSimulatedClock(ctx, tExpired, { official: official.mock, selfhost: selfhost.mock });
        const loginAt8d = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: owner.email,
              password: owner.password,
              device_id: 'dev_pw5_8d',
              device_name: 'pw5-8d',
              client_kind: 'desktop_aot',
            },
          },
        );
        const ticket = await official.client
          .withBearer(loginAt8d.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: reg.body.channel.id },
          });
        const authed = selfhost.client.withBearer(ticket.body.ticket_jwt);

        const blocked = await authed.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Blocked' },
        });
        assertProblemDetails(blocked.status, blocked.body, 403, 'readonly_expired');

        await selfhost.client.request('POST', '/api/v1/license/heartbeat-sync');
        const recovered = await authed.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Recovered' },
        });
        assertEqual(recovered.status, 201, 'Write must succeed after heartbeat recovery');
      },
    }),
  );

  // 6. #14 + #15
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-006',
      featureId: 14,
      tier: 3,
      name: 'Pairwise (#14+#15): SelfHost hits 10-member & 3-worker caps -> .denv-license unlocks 11th member & 4th worker',
      tags: ['pairwise', 'quotas', 'license'],
      requires: ['selfhost'],
      async run(ctx) {
        const jwksKey = generateEd25519KeyPair('jwks_pw6');
        const licSigner = resolveLicenseSigner(ctx);
        const selfhost = await resolveSelfhostTarget(ctx, {
          officialJwks: [jwksKey.jwk],
          licensePubKeyPem: licSigner.publicKeyPem,
        });
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JPW6QUOTAEXP';
        const ownerId = 'usr_pw6_owner';
        const nowSec = Math.floor(Date.now() / 1000);
        const mint = (sub: string) =>
          signJwtEdDsa(
            { sub, aud: chnId, exp: nowSec + 3600 },
            jwksKey.privateKeyPem,
            jwksKey.kid,
          );

        const ownerClient = selfhost.client.withBearer(mint(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        const inv = await ownerClient.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'member' } },
        );
        for (let i = 2; i <= 10; i++) {
          await selfhost.client
            .withBearer(mint(`usr_pw6_${i}`))
            .request('POST', '/api/v1/channel/join', {
              body: { invite_code: inv.body.invite_code },
            });
        }
        for (let w = 1; w <= 3; w++) {
          await ownerClient.request('POST', '/api/v1/devices', {
            body: { display_name: `w${w}`, os_platform: process.platform },
          });
        }

        const capMember = await selfhost.client
          .withBearer(mint('usr_pw6_11'))
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: inv.body.invite_code },
          });
        assertProblemDetails(capMember.status, capMember.body, [403, 409], 'member_quota_exceeded');
        const capWorker = await ownerClient.request('POST', '/api/v1/devices', {
          body: { display_name: 'w4', os_platform: process.platform },
        });
        assertProblemDetails(capWorker.status, capWorker.body, [403, 409], 'worker_quota_exceeded');

        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: false,
            expiresAt: Date.now() + 90 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);

        const okMember = await selfhost.client
          .withBearer(mint('usr_pw6_11'))
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: inv.body.invite_code },
          });
        assertEqual(okMember.status, 201, '11th member should succeed after license import');
        const okWorker = await ownerClient.request('POST', '/api/v1/devices', {
          body: { display_name: 'w4', os_platform: process.platform },
        });
        assertEqual(okWorker.status, 201, '4th worker should succeed after license import');
      },
    }),
  );

  // 7. #1 + #9 + #12
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-007',
      featureId: 12,
      tier: 3,
      name: 'Pairwise (#1+#9+#12): Contract parity (snake_case, prefixes, int64 ms) verified on live/mock DM responses',
      tags: ['pairwise', 'contracts', 'dms'],
      requires: ['official'],
      async run(ctx) {
        const official = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(official.client, 'pw7a');
        const u2 = await registerAndLogin(official.client, 'pw7b');
        const dm = await u1.authedClient.request<Record<string, unknown>>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u2.userId] },
        });
        assert(String(dm.body.id).startsWith('dmc_'), 'Expected dmc_ prefix');
        assert(
          Object.keys(dm.body).every((k) => /^[a-z][a-z0-9_]*$/.test(k)),
          'DM keys must be snake_case',
        );
        assert(Number.isInteger(dm.body.created_at), 'DM created_at must be int64 ms');

        const msg = await u1.authedClient.request<Record<string, unknown>>(
          'POST',
          `/api/v1/dms/${String(dm.body.id)}/messages`,
          { body: { client_msg_id: crypto.randomUUID(), kind: 'text', body_json: { text: 'Parity' } } },
        );
        assert(String(msg.body.id).startsWith('dmm_'), 'Expected dmm_ prefix');
        assert(Number.isInteger(msg.body.created_at), 'Message created_at must be int64 ms');
      },
    }),
  );

  // 8. #1 + #35
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-008',
      featureId: 1,
      tier: 3,
      name: 'Pairwise (#1+#35): Pre-flight build gate (env sanitization + closed-source scan + contract check)',
      tags: ['pairwise', 'contracts', 'compliance', 'build'],
      requires: ['build_artifacts'],
      async run(ctx) {
        const cleanEnv = sanitizeDotnetEnv({
          PATH: process.env.PATH || '',
          Version: '9.9.9',
          'Ice-Version': '1.2.3',
        });
        assert(!('Version' in cleanEnv) && !('Ice-Version' in cleanEnv), 'Env vars not stripped');

        const report = await scanClosedSourceCompliance({
          repoRoot: ctx.config.repoRoot,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: true,
        });
        assert(report.passed, `Compliance preflight failed: ${JSON.stringify(report.violations)}`);

        if (ctx.mode === 'live') {
          const genScript = path.join(ctx.config.repoRoot, 'scripts', 'gen-contracts.mjs');
          if (!fs.existsSync(genScript)) {
            throw new MissingLiveCapabilityError('build_artifacts', 'scripts/gen-contracts.mjs missing');
          }
          const proc = Bun.spawn(['bun', genScript, '--check'], {
            cwd: ctx.config.repoRoot,
            stdout: 'pipe',
            stderr: 'pipe',
          });
          const [stdout, stderr, code] = await Promise.all([
            new Response(proc.stdout).text(),
            new Response(proc.stderr).text(),
            proc.exited,
          ]);
          assertEqual(code, 0, `gen-contracts --check failed: ${stderr || stdout}`);
        }
      },
    }),
  );

  // 9. #10 + #11
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-009',
      featureId: 10,
      tier: 3,
      name: 'Pairwise (#10+#11): Enterprise SelfHost local user and OIDC user coexist with distinct usr_* IDs',
      tags: ['pairwise', 'oidc', 'enterprise', 'local-auth'],
      requires: ['official', 'selfhost'],
      async run(ctx) {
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
        const jwks = await official.client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const licSigner = resolveLicenseSigner(ctx);
        const selfhost = await resolveSelfhostTarget(ctx, {
          officialUrl: official.url,
          officialJwks: jwks.body.keys,
          licensePubKeyPem: licSigner.publicKeyPem,
        });
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JPW9HYBRID001';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: true,
            expiresAt: Date.now() + 90 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });

        const localAuth = await registerAndLogin(selfhost.client, 'pw9_local');
        const pkce = generatePkcePair();
        const state = `st_${crypto.randomBytes(6).toString('hex')}`;
        await official.client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state, code_challenge: pkce.codeChallenge, code_challenge_method: 'S256' },
        });
        const code = idp.issueAuthCode({
          subject: 'monaca_pw9_user',
          codeChallenge: pkce.codeChallenge,
        });
        const cb = await official.client.request<{ user: { id: string } }>(
          'POST',
          '/api/v1/auth/sso/monaca/callback',
          { body: { code, state, code_verifier: pkce.codeVerifier, ...SSO_CALLBACK_META } },
        );
        assert(localAuth.userId !== cb.body.user.id, 'Local and OIDC users must have distinct usr_* IDs');
      },
    }),
  );

  // 10. #13 + #14 + #35
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T3-010',
      featureId: 35,
      tier: 3,
      name: 'Pairwise (#13+#14+#35): Activated SelfHost enforces singleton_lock=1 while serving embedded PWA',
      tags: ['pairwise', 'selfhost', 'pwa', 'compliance'],
      requires: ['official', 'selfhost', 'build_artifacts'],
      async run(ctx) {
        const official = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(official.client, 'pw10own');
        const reg = await owner.authedClient.request<{
          channel: { id: string };
          channel_secret: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'PWA + Singleton', host_mode: 'selfhost' },
        });
        const jwks = await official.client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const selfhost = await resolveSelfhostTarget(ctx, {
          officialUrl: official.url,
          officialJwks: jwks.body.keys,
        });
        const ownerTicket = await owner.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: reg.body.channel.id } },
        );
        await selfhost.client
          .withBearer(ownerTicket.body.ticket_jwt)
          .request('POST', '/api/v1/setup/activate', {
            body: {
              mode: 'official_bind',
              channel_id: reg.body.channel.id,
              channel_secret: reg.body.channel_secret,
            },
          });

        const second = await selfhost.client.request('POST', '/api/v1/channels', {
          body: { name: 'Illegal 2nd Channel' },
        });
        assertProblemDetails(second.status, second.body, 409, 'singleton_channel_locked');

        const pwa = await selfhost.client.request<string>('GET', '/');
        assertEqual(pwa.status, 200, 'Embedded PWA failed');
        assert(pwa.rawText.includes('TinadecDenv'), 'Embedded PWA shell missing');

        const pwaDistDir = path.join(ctx.tempDir, 'fake_dist');
        fs.mkdirSync(pwaDistDir, { recursive: true });
        assert(fs.existsSync(pwaDistDir), 'Temp check');
      },
    }),
  );
}
