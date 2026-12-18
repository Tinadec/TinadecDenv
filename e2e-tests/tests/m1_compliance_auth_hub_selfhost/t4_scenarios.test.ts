import crypto from 'node:crypto';
import fs from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import { scanClosedSourceCompliance } from '../../src/helpers/compliance.ts';
import { signLicenseFile, type LicensePolicy } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  advanceSimulatedClock,
  assert,
  assertEqual,
  entitleChannelOrThrow,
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
  device_id: 'dev_e2e_t4_oidc',
  device_name: 'e2e-t4-oidc',
  client_kind: 'desktop_aot' as const,
};

export function registerTests(registry: TestRegistry): void {
  // Scenario 1: Day-1 Team Onboarding & Quota Lifecycle
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T4-001',
      featureId: 14,
      tier: 4,
      name: 'Scenario: Day-1 Team Onboarding, 10-Member/3-Worker Quotas, Friends & P2P DM Receipt',
      tags: ['scenario', 'onboarding', 'quotas', 'official-hub', 'selfhost'],
      requires: ['official', 'selfhost'],
      async run(ctx) {
        const official = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(official.client, 'sc1_owner');
        const peer = await registerAndLogin(official.client, 'sc1_peer');

        // 1. Register public channel on Official Hub
        const reg = await owner.authedClient.request<{
          channel: { id: string };
          channel_secret: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'Day-1 Product Team', host_mode: 'selfhost', is_public_listed: true },
        });
        assertEqual(reg.status, 201, 'Channel registration failed');
        const chnId = reg.body.channel.id;

        // 2. Activate SelfHost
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
        const act = await ownerSh.request('POST', '/api/v1/setup/activate', {
          body: {
            mode: 'official_bind',
            channel_id: chnId,
            channel_secret: reg.body.channel_secret,
            name: 'Day-1 Product Team',
          },
        });
        assertEqual(act.status, 200, 'SelfHost activation failed');

        // 3. Verify 2nd channel creation blocked
        const ch2 = await selfhost.client.request('POST', '/api/v1/channels', {
          body: { name: 'Rogue 2nd Channel' },
        });
        assertProblemDetails(ch2.status, ch2.body, 409, 'singleton_channel_locked');

        // 4. Add 9 members (10 total) & verify 11th rejected
        const inv = await ownerSh.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'member' } },
        );

        const peerTicket = await peer.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: chnId } },
        );
        await selfhost.client
          .withBearer(peerTicket.body.ticket_jwt)
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: inv.body.invite_code },
          });

        for (let i = 3; i <= 10; i++) {
          const u = await registerAndLogin(official.client, `sc1_m${i}`);
          const t = await u.authedClient.request<{ ticket_jwt: string }>(
            'POST',
            '/api/v1/auth/channel-ticket',
            { body: { channel_id: chnId } },
          );
          const j = await selfhost.client
            .withBearer(t.body.ticket_jwt)
            .request('POST', '/api/v1/channel/join', {
              body: { invite_code: inv.body.invite_code },
            });
          assertEqual(j.status, 201, `Member ${i} join failed`);
        }

        const u11 = await registerAndLogin(official.client, 'sc1_m11');
        const t11 = await u11.authedClient.request<{ ticket_jwt: string }>(
          'POST',
          '/api/v1/auth/channel-ticket',
          { body: { channel_id: chnId } },
        );
        const j11 = await selfhost.client
          .withBearer(t11.body.ticket_jwt)
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: inv.body.invite_code },
          });
        assertProblemDetails(j11.status, j11.body, [403, 409], 'member_quota_exceeded');

        // 5. Register 3 workers, reject 4th, delete 1 and replace
        const devIds: string[] = [];
        for (const name of ['dev-box', 'test-runner', 'laptop']) {
          const d = await ownerSh.request<{ id: string }>('POST', '/api/v1/devices', {
            body: { display_name: name, os_platform: process.platform },
          });
          assertEqual(d.status, 201, `Worker ${name} failed`);
          devIds.push(d.body.id);
        }
        const d4 = await ownerSh.request('POST', '/api/v1/devices', {
          body: { display_name: 'extra-box', os_platform: process.platform },
        });
        assertProblemDetails(d4.status, d4.body, [403, 409], 'worker_quota_exceeded');

        await ownerSh.request('DELETE', `/api/v1/devices/${devIds[1]}`);
        const dRep = await ownerSh.request('POST', '/api/v1/devices', {
          body: { display_name: 'new-runner', os_platform: process.platform },
        });
        assertEqual(dRep.status, 201, 'Replacement worker failed');

        // 6. Add friend on Official Hub & send 1v1 DM + p2p_file_receipt
        const fr = await owner.authedClient.request<{ id: string }>(
          'POST',
          '/api/v1/friends/requests',
          { body: { target_identifier: peer.userId } },
        );
        await peer.authedClient.request('PUT', `/api/v1/friends/requests/${fr.body.id}`, {
          body: { action: 'accept' },
        });
        const dm = await owner.authedClient.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [peer.userId] },
        });
        const dmMsg = await owner.authedClient.request('POST', `/api/v1/dms/${dm.body.id}/messages`, {
          body: {
            client_msg_id: crypto.randomUUID(),
            kind: 'p2p_file_receipt',
            body_json: { file_name: 'onboarding-kit.tar.zst', size_bytes: 2_097_152 },
          },
        });
        assertEqual(dmMsg.status, 201, 'P2P DM receipt failed');
      },
    }),
  );

  // Scenario 2: 7-Day Network Outage, Read-Only Protection & License Recovery
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T4-002',
      featureId: 15,
      tier: 4,
      name: 'Scenario: 7-Day Network Outage, readonly_expired Protection & Heartbeat / .denv-license Recovery',
      tags: ['scenario', 'grace', 'readonly', 'license'],
      requires: ['official', 'selfhost'],
      async run(ctx) {
        const t0 = Date.now();
        const official = await resolveOfficialTarget(ctx);
        if (ctx.mode === 'mock') {
          advanceSimulatedClock(ctx, t0, { official: official.mock });
        }
        const owner = await registerAndLogin(official.client, 'sc2_owner');
        const reg = await owner.authedClient.request<{
          channel: { id: string };
          channel_secret: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'Resilient Channel', host_mode: 'selfhost' },
        });
        const chnId = reg.body.channel.id;
        entitleChannelOrThrow(ctx, chnId, official.mock);

        const jwks = await official.client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        const licSigner = resolveLicenseSigner(ctx, official.mock);
        const selfhost = await resolveSelfhostTarget(ctx, {
          officialUrl: official.url,
          officialJwks: jwks.body.keys,
          licensePubKeyPem: licSigner.publicKeyPem,
        });
        if (ctx.mode === 'mock') {
          advanceSimulatedClock(ctx, t0, { official: official.mock, selfhost: selfhost.mock });
        }

        const issueChannelClient = async () => {
          const login = await official.client.request<{ access_token: string }>(
            'POST',
            '/api/v1/auth/login',
            {
              body: {
                identifier: owner.email,
                password: owner.password,
                device_id: 'dev_sc2_own',
                device_name: 'sc2-own',
                client_kind: 'desktop_aot',
              },
            },
          );
          assertEqual(login.status, 200, `Login failed: ${login.rawText}`);
          const ticket = await official.client
            .withBearer(login.body.access_token)
            .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
              body: { channel_id: chnId },
            });
          assertEqual(ticket.status, 200, `ChannelTicket failed: ${ticket.rawText}`);
          return {
            officialAuthed: official.client.withBearer(login.body.access_token),
            selfhostAuthed: selfhost.client.withBearer(ticket.body.ticket_jwt),
          };
        };

        const c0 = await issueChannelClient();
        await c0.selfhostAuthed.request('POST', '/api/v1/setup/activate', {
          body: {
            mode: 'official_bind',
            channel_id: chnId,
            channel_secret: reg.body.channel_secret,
          },
        });

        // Baseline write
        assertEqual(
          (
            await c0.selfhostAuthed.request('POST', '/api/v1/conversations/cnv_general/messages', {
              body: { body_text: 'Day 0 message' },
            })
          ).status,
          201,
          'Day 0 write failed',
        );

        // Day 6: still active/grace
        const day6 = t0 + 6 * DAY_MS;
        advanceSimulatedClock(ctx, day6, { official: official.mock, selfhost: selfhost.mock });
        const c6 = await issueChannelClient();
        assertEqual(
          (
            await c6.selfhostAuthed.request('POST', '/api/v1/conversations/cnv_general/messages', {
              body: { body_text: 'Day 6 message' },
            })
          ).status,
          201,
          'Day 6 write failed',
        );

        // Day 7 + 1 min: readonly_expired
        const expiredTs = t0 + 7 * DAY_MS + 60_000;
        advanceSimulatedClock(ctx, expiredTs, { official: official.mock, selfhost: selfhost.mock });
        const cExp = await issueChannelClient();

        const readOk = await cExp.selfhostAuthed.request<{ items: unknown[] }>(
          'GET',
          '/api/v1/conversations/cnv_general/messages',
        );
        assertEqual(readOk.status, 200, 'Reads must succeed in readonly_expired');
        assertEqual(readOk.body.items.length, 2, 'Expected 2 baseline messages');

        const writeFail = await cExp.selfhostAuthed.request(
          'POST',
          '/api/v1/conversations/cnv_general/messages',
          { body: { body_text: 'Blocked on day 7+' } },
        );
        assertProblemDetails(writeFail.status, writeFail.body, 403, 'readonly_expired');

        // Recover via Official heartbeat first
        const sync = await selfhost.client.request('POST', '/api/v1/license/heartbeat-sync');
        assertEqual(sync.status, 200, 'Heartbeat recovery failed');
        assertEqual(
          (
            await cExp.selfhostAuthed.request('POST', '/api/v1/conversations/cnv_general/messages', {
              body: { body_text: 'Recovered via heartbeat' },
            })
          ).status,
          201,
          'Write after heartbeat failed',
        );

        // Download & import .denv-license using instance_pubkey_hex from GET /api/v1/setup/status
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const licFile = await cExp.officialAuthed.request<LicensePolicy>(
          'GET',
          `/api/v1/registry/channels/${chnId}/license-file`,
          { query: { instance_pubkey_hex: instPubHex } },
        );
        assertEqual(licFile.status, 200, `License download failed: ${licFile.rawText}`);
        const imp = await selfhost.client.request<{
          policy: { max_members: number; source: string };
        }>('POST', '/api/v1/channel/license', { body: { offline_license: licFile.body } });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);
        assert(
          imp.body.policy.max_members > 10 && imp.body.policy.source === 'offline_license',
          'License must expand quotas',
        );
      },
    }),
  );

  // Scenario 3: Monaca OIDC/PKCE Login & Refresh Token Replay Incident
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T4-003',
      featureId: 9,
      tier: 4,
      name: 'Scenario: Monaca OIDC/PKCE Login, Refresh Replay Incident & Family Revocation Recovery',
      tags: ['scenario', 'oidc', 'security', 'refresh-replay'],
      requires: ['official'],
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

        const pkce1 = generatePkcePair();
        const state1 = `st_${crypto.randomBytes(6).toString('hex')}`;
        await official.client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state: state1, code_challenge: pkce1.codeChallenge, code_challenge_method: 'S256' },
        });
        const code1 = idp.issueAuthCode({
          subject: 'monaca_incident_user',
          codeChallenge: pkce1.codeChallenge,
        });
        const login1 = await official.client.request<{
          refresh_token: string;
          user: { id: string };
        }>('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code: code1, state: state1, code_verifier: pkce1.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertEqual(login1.status, 200, 'Initial OIDC login failed');
        const r1 = login1.body.refresh_token;

        // Legitimate rotation R1 -> R2
        const rot = await official.client.request<{ refresh_token: string }>(
          'POST',
          '/api/v1/auth/refresh',
          { body: { refresh_token: r1, device_id: SSO_CALLBACK_META.device_id } },
        );
        assertEqual(rot.status, 200, 'Refresh R1->R2 failed');
        const r2 = rot.body.refresh_token;

        // Attacker replays R1 -> family revoked -> R2 also fails
        const replay = await official.client.request('POST', '/api/v1/auth/refresh', {
          body: { refresh_token: r1, device_id: SSO_CALLBACK_META.device_id },
        });
        assertProblemDetails(replay.status, replay.body, 401);

        const r2Blocked = await official.client.request('POST', '/api/v1/auth/refresh', {
          body: { refresh_token: r2, device_id: SSO_CALLBACK_META.device_id },
        });
        assertProblemDetails(r2Blocked.status, r2Blocked.body, 401);

        // User re-authenticates via OIDC+PKCE -> resolves same user ID & mints ChannelTicket
        const pkce2 = generatePkcePair();
        const state2 = `st_${crypto.randomBytes(6).toString('hex')}`;
        await official.client.request('GET', '/api/v1/auth/sso/monaca/authorize', {
          query: { state: state2, code_challenge: pkce2.codeChallenge, code_challenge_method: 'S256' },
        });
        const code2 = idp.issueAuthCode({
          subject: 'monaca_incident_user',
          codeChallenge: pkce2.codeChallenge,
        });
        const login2 = await official.client.request<{
          access_token: string;
          user: { id: string };
        }>('POST', '/api/v1/auth/sso/monaca/callback', {
          body: { code: code2, state: state2, code_verifier: pkce2.codeVerifier, ...SSO_CALLBACK_META },
        });
        assertEqual(login2.status, 200, 'Recovery OIDC login failed');
        assertEqual(login2.body.user.id, login1.body.user.id, 'Must resolve same user ID');

        const ticket = await official.client
          .withBearer(login2.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: 'chn_01JRECOVERY0001' },
          });
        assertEqual(ticket.status, 200, 'Recovered session must mint ChannelTicket');
      },
    }),
  );

  // Scenario 4: Air-Gapped Enterprise SelfHost Deployment
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T4-004',
      featureId: 11,
      tier: 4,
      name: 'Scenario: Air-Gapped Enterprise SelfHost with 12 Local Users, 4 Workers & Local JWKS',
      tags: ['scenario', 'enterprise', 'airgap', 'local-auth'],
      requires: ['selfhost'],
      async run(ctx) {
        const licSigner = resolveLicenseSigner(ctx);
        const selfhost = await resolveSelfhostTarget(ctx, {
          licensePubKeyPem: licSigner.publicKeyPem,
        });
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JAIRGAPENT0001';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId, name: 'Air-Gapped Defense Org' },
        });
        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: true,
            expiresAt: Date.now() + 365 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertEqual(imp.status, 200, 'Enterprise license import failed');

        let adminClient = selfhost.client;
        for (let i = 1; i <= 12; i++) {
          const u = await registerAndLogin(selfhost.client, `ag_u${i}`);
          if (i === 1) adminClient = u.authedClient;
          const convs = await u.authedClient.request('GET', '/api/v1/conversations');
          assertEqual(convs.status, 200, `Local user ${i} failed conversation access`);
        }

        for (let w = 1; w <= 4; w++) {
          const dev = await adminClient.request('POST', '/api/v1/devices', {
            body: { display_name: `airgap-node-${w}`, os_platform: process.platform },
          });
          assertEqual(dev.status, 201, `Air-gapped worker ${w} failed`);
        }

        const jwks = await selfhost.client.request<{ keys: unknown[] }>('GET', '/.well-known/jwks.json');
        assertEqual(jwks.status, 200, 'Local JWKS unavailable');
        assert(jwks.body.keys.length > 0, 'Local JWKS must expose signing key');
      },
    }),
  );

  // Scenario 5: Release Gate — Contracts, 6-Platform Artifacts, Embedded PWA & Closed-Source Compliance
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-T4-005',
      featureId: 35,
      tier: 4,
      name: 'Scenario: Release Gate (Compliance, Contracts, 6-Platform Artifacts & Embedded PWA)',
      tags: ['scenario', 'release-gate', 'compliance', 'pwa'],
      requires: ['selfhost', 'build_artifacts'],
      async run(ctx) {
        const compliance = await scanClosedSourceCompliance({
          repoRoot: ctx.config.repoRoot,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: true,
        });
        assert(compliance.passed, `Compliance gate failed: ${JSON.stringify(compliance.violations)}`);
        assert(compliance.officeGitClean, 'TinadecOffice must remain clean');

        if (ctx.mode === 'live') {
          const required = [
            'artifacts/server/denv-official.exe',
            'artifacts/server/denv-selfhost-win-amd64.exe',
            'artifacts/server/denv-selfhost-win-arm64.exe',
            'artifacts/server/denv-selfhost-linux-amd64',
            'artifacts/server/denv-selfhost-linux-arm64',
            'artifacts/server/denv-selfhost-darwin-amd64',
            'artifacts/server/denv-selfhost-darwin-arm64',
            'apps/client-desktop/resources/daemon/denv-clientd.exe',
            'apps/client-web/public/_framework/dotnet.js',
            'apps/client-web/public/_framework/denv-wasm-worker.mjs',
          ];
          for (const rel of required) {
            assert(
              fs.existsSync(path.join(ctx.config.repoRoot, rel)),
              `Missing release artifact: ${rel}`,
            );
          }
        }

        const selfhost = await resolveSelfhostTarget(ctx);
        const pwaHtml = await selfhost.client.request<string>('GET', '/');
        assertEqual(pwaHtml.status, 200, 'Embedded PWA GET / failed');
        assert(pwaHtml.rawText.includes('TinadecDenv'), 'Embedded PWA missing title/app');

        const parsedUrl = new URL(selfhost.url);
        const traversal = await new Promise<{ status: number; body: string }>((resolve, reject) => {
          const sock = net.createConnection({
            host: parsedUrl.hostname,
            port: Number(parsedUrl.port),
          });
          const chunks: Buffer[] = [];
          sock.on('data', (c) => chunks.push(c));
          sock.on('error', reject);
          sock.on('end', () => {
            const raw = Buffer.concat(chunks).toString('utf8');
            const m = raw.match(/HTTP\/1\.[01] (\d{3})\b/);
            const status = m ? Number.parseInt(m[1]!, 10) : 0;
            const sepIdx = raw.indexOf('\r\n\r\n');
            const body = sepIdx >= 0 ? raw.slice(sepIdx + 4) : raw;
            resolve({ status, body });
          });
          sock.on('connect', () => {
            sock.write(
              `GET /../../etc/passwd HTTP/1.1\r\nHost: ${parsedUrl.host}\r\nConnection: close\r\n\r\n`,
            );
          });
        });
        assert(
          traversal.status === 400 || traversal.status === 403 || traversal.status === 404,
          `Path traversal must be denied, got ${traversal.status}`,
        );
        assert(!traversal.body.includes('root:'), 'Path traversal leaked /etc/passwd');
      },
    }),
  );
}
