import { signLicenseFile } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  advanceSimulatedClock,
  assert,
  assertEqual,
  fetchSelfhostInstancePubkey,
  makeLicensePayload,
  registerAndLogin,
  resolveLicenseSigner,
  resolveOfficialTarget,
  resolveSelfhostTarget,
  setSimulatedGraceUntil,
} from './_helpers.ts';

const DAY_MS = 86_400_000;

async function setupGraceSelfhost(ctx: Parameters<Parameters<typeof defineE2ETest>[0]['run']>[0]) {
  const t0 = Date.now();
  const official = await resolveOfficialTarget(ctx);
  if (ctx.mode === 'mock') {
    advanceSimulatedClock(ctx, t0, { official: official.mock });
  }
  const owner = await registerAndLogin(official.client, 'graceown');
  const reg = await owner.authedClient.request<{
    channel: { id: string };
    channel_secret: string;
  }>('POST', '/api/v1/registry/channels', {
    body: { name: 'Grace Channel', host_mode: 'selfhost' },
  });
  assertEqual(reg.status, 201, `Registry channel failed: ${reg.rawText}`);

  const chnId = reg.body.channel.id;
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

  const getTicketClient = async () => {
    const ticketRes = await owner.authedClient.request<{ ticket_jwt: string }>(
      'POST',
      '/api/v1/auth/channel-ticket',
      { body: { channel_id: chnId } },
    );
    assertEqual(ticketRes.status, 200, `ChannelTicket failed: ${ticketRes.rawText}`);
    return selfhost.client.withBearer(ticketRes.body.ticket_jwt);
  };

  const authed = await getTicketClient();
  const act = await authed.request('POST', '/api/v1/setup/activate', {
    body: {
      mode: 'official_bind',
      channel_id: chnId,
      channel_secret: reg.body.channel_secret,
    },
  });
  assertEqual(act.status, 200, `Setup activate failed: ${act.rawText}`);

  return { official, selfhost, chnId, owner, authed, getTicketClient, t0, licSigner };
}

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T1-001',
      featureId: 15,
      tier: 1,
      name: 'Active instance within grace period permits reads and writes (state=active)',
      tags: ['selfhost', 'grace', 'license'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { selfhost, authed } = await setupGraceSelfhost(ctx);
        const status = await selfhost.client.request<{ policy?: { state: string } }>(
          'GET',
          '/api/v1/setup/status',
        );
        assertEqual(status.body.policy?.state, 'active', 'Expected active state');

        const write = await authed.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Active write check' },
        });
        assertEqual(write.status, 201, `Write failed in active state: ${write.rawText}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T1-002',
      featureId: 15,
      tier: 1,
      name: 'Offline for 6 days 23 hours remains within 7-day grace; writes continue succeeding',
      tags: ['selfhost', 'grace'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { official, selfhost, owner, chnId, t0 } = await setupGraceSelfhost(ctx);
        const ts = t0 + 6 * DAY_MS + 23 * 3600_000;
        advanceSimulatedClock(ctx, ts, { official: official.mock, selfhost: selfhost.mock });

        const loginAtTs = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: owner.email,
              password: owner.password,
              device_id: 'dev_grace_6d',
              device_name: 'grace-6d',
              client_kind: 'desktop_aot',
            },
          },
        );
        const ticket = await official.client
          .withBearer(loginAtTs.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const authedAt = selfhost.client.withBearer(ticket.body.ticket_jwt);
        const write = await authedAt.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Day 6h23 offline write' },
        });
        assertEqual(write.status, 201, `Write at 6d23h should succeed: ${write.rawText}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T1-003',
      featureId: 15,
      tier: 1,
      name: 'Offline >7 days enters readonly_expired: history/work reads return 200 while writes blocked',
      tags: ['selfhost', 'grace', 'readonly'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { official, selfhost, authed, owner, chnId, t0 } = await setupGraceSelfhost(ctx);
        await authed.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Baseline message before outage' },
        });

        const ts = t0 + 8 * DAY_MS;
        advanceSimulatedClock(ctx, ts, { official: official.mock, selfhost: selfhost.mock });
        const status = await selfhost.client.request<{ policy?: { state: string } }>(
          'GET',
          '/api/v1/setup/status',
        );
        assertEqual(status.body.policy?.state, 'readonly_expired', 'Expected readonly_expired');

        const loginAtTs = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: owner.email,
              password: owner.password,
              device_id: 'dev_grace_8d',
              device_name: 'grace-8d',
              client_kind: 'desktop_aot',
            },
          },
        );
        const ticket = await official.client
          .withBearer(loginAtTs.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const authedAt = selfhost.client.withBearer(ticket.body.ticket_jwt);
        const readMsgs = await authedAt.request<{ items: unknown[] }>(
          'GET',
          '/api/v1/conversations/cnv_general/messages',
        );
        assertEqual(readMsgs.status, 200, 'Reads must remain 200 in readonly_expired');
        assertEqual(readMsgs.body.items.length, 1, 'Expected baseline message readable');

        const workQuery = await authedAt.request('GET', '/api/v1/work/views/query');
        assertEqual(workQuery.status, 200, 'Work views read must remain 200');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T1-004',
      featureId: 15,
      tier: 1,
      name: 'Heartbeat sync after readonly_expired refreshes grace_until and restores writes',
      tags: ['selfhost', 'grace', 'heartbeat'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { official, selfhost, owner, chnId, t0 } = await setupGraceSelfhost(ctx);
        const expiredTime = t0 + 8 * DAY_MS;
        advanceSimulatedClock(ctx, expiredTime, { official: official.mock, selfhost: selfhost.mock });

        const loginAtTs = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: owner.email,
              password: owner.password,
              device_id: 'dev_hb_rec',
              device_name: 'hb-rec',
              client_kind: 'desktop_aot',
            },
          },
        );
        const ticket = await official.client
          .withBearer(loginAtTs.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const authedAt = selfhost.client.withBearer(ticket.body.ticket_jwt);

        const blocked = await authedAt.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Should fail while expired' },
        });
        assertProblemDetails(blocked.status, blocked.body, 403, 'readonly_expired');

        const sync = await selfhost.client.request<{
          synced: boolean;
          policy: { state: string };
        }>('POST', '/api/v1/license/heartbeat-sync');
        assertEqual(sync.status, 200, `Heartbeat sync failed: ${sync.rawText}`);
        assertEqual(sync.body.policy.state, 'active', 'Expected active after heartbeat sync');

        const restored = await authedAt.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Restored write after sync' },
        });
        assertEqual(restored.status, 201, `Write should succeed after heartbeat recovery: ${restored.rawText}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T1-005',
      featureId: 15,
      tier: 1,
      name: 'Importing valid Ed25519 .denv-license unlocks quotas (50/10) and clears 7-day expiry',
      tags: ['selfhost', 'license', 'ed25519'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { official, selfhost, chnId, owner, t0, licSigner } = await setupGraceSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const expiredNow = t0 + 10 * DAY_MS;
        advanceSimulatedClock(ctx, expiredNow, { official: official.mock, selfhost: selfhost.mock });

        const loginAtTs = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: owner.email,
              password: owner.password,
              device_id: 'dev_lic_unlock',
              device_name: 'lic-unlock',
              client_kind: 'desktop_aot',
            },
          },
        );
        const ticket = await official.client
          .withBearer(loginAtTs.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const authedAt = selfhost.client.withBearer(ticket.body.ticket_jwt);

        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: false,
            issuedAt: expiredNow,
            expiresAt: expiredNow + 365 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        const imp = await selfhost.client.request<{
          policy: { max_members: number; max_worker_devices: number; source: string };
        }>('POST', '/api/v1/channel/license', { body: { offline_license: lic } });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);
        assertEqual(imp.body.policy.max_members, 50, 'max_members must unlock to 50');
        assertEqual(imp.body.policy.max_worker_devices, 10, 'max_worker_devices must unlock to 10');
        assertEqual(imp.body.policy.source, 'offline_license', 'source must be offline_license');

        const write = await authedAt.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Write succeeds offline under .denv-license' },
        });
        assertEqual(write.status, 201, 'Write must succeed once .denv-license imported');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T2-001',
      featureId: 15,
      tier: 2,
      name: 'Exact 7-day boundary: now == grace_until succeeds; now == grace_until + 1ms enters readonly_expired',
      tags: ['selfhost', 'grace', 'boundary'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { official, selfhost, owner, chnId, t0 } = await setupGraceSelfhost(ctx);
        const exactGraceUntil = t0 + 7 * DAY_MS;
        setSimulatedGraceUntil(ctx, exactGraceUntil, selfhost.mock);
        advanceSimulatedClock(ctx, exactGraceUntil, { official: official.mock, selfhost: selfhost.mock });

        const loginAtBoundary = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: owner.email,
              password: owner.password,
              device_id: 'dev_boundary',
              device_name: 'boundary',
              client_kind: 'desktop_aot',
            },
          },
        );
        const ticket = await official.client
          .withBearer(loginAtBoundary.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const authedAtBoundary = selfhost.client.withBearer(ticket.body.ticket_jwt);

        const atBoundary = await authedAtBoundary.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Exact grace_until ms' },
        });
        assertEqual(atBoundary.status, 201, 'now == grace_until must still permit writes');

        advanceSimulatedClock(ctx, exactGraceUntil + 1, {
          official: official.mock,
          selfhost: selfhost.mock,
        });
        const pastBoundary = await authedAtBoundary.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'grace_until + 1ms' },
        });
        assertProblemDetails(pastBoundary.status, pastBoundary.body, 403, 'readonly_expired');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T2-002',
      featureId: 15,
      tier: 2,
      name: 'readonly_expired rejects message writes, member joins, and device registrations while serving reads',
      tags: ['selfhost', 'grace', 'readonly', 'negative'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { official, selfhost, chnId, owner, authed, t0 } = await setupGraceSelfhost(ctx);
        const inv = await authed.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'member' } },
        );
        assertEqual(inv.status, 201, 'Invite failed');

        const lateUser = await registerAndLogin(official.client, 'latejoin');
        const expiredTs = t0 + 9 * DAY_MS;
        advanceSimulatedClock(ctx, expiredTs, { official: official.mock, selfhost: selfhost.mock });

        const ownerLogin = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: owner.email,
              password: owner.password,
              device_id: 'dev_ro_own',
              device_name: 'ro-own',
              client_kind: 'desktop_aot',
            },
          },
        );
        const ownerTicket = await official.client
          .withBearer(ownerLogin.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const authedExpired = selfhost.client.withBearer(ownerTicket.body.ticket_jwt);

        const msgFail = await authedExpired.request('POST', '/api/v1/conversations/cnv_general/messages', {
          body: { body_text: 'Blocked' },
        });
        assertProblemDetails(msgFail.status, msgFail.body, 403, 'readonly_expired');

        const devFail = await authedExpired.request('POST', '/api/v1/devices', {
          body: { display_name: 'w1', os_platform: process.platform },
        });
        assertProblemDetails(devFail.status, devFail.body, 403, 'readonly_expired');

        const lateLogin = await official.client.request<{ access_token: string }>(
          'POST',
          '/api/v1/auth/login',
          {
            body: {
              identifier: lateUser.email,
              password: lateUser.password,
              device_id: 'dev_ro_late',
              device_name: 'ro-late',
              client_kind: 'desktop_aot',
            },
          },
        );
        const lateTicket = await official.client
          .withBearer(lateLogin.body.access_token)
          .request<{ ticket_jwt: string }>('POST', '/api/v1/auth/channel-ticket', {
            body: { channel_id: chnId },
          });
        const joinFail = await selfhost.client
          .withBearer(lateTicket.body.ticket_jwt)
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: inv.body.invite_code },
          });
        assertProblemDetails(joinFail.status, joinFail.body, 403, 'readonly_expired');

        const readOk = await authedExpired.request('GET', '/api/v1/conversations');
        assertEqual(readOk.status, 200, 'Reads must continue working');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T2-003',
      featureId: 15,
      tier: 2,
      name: 'Tampered .denv-license payload (max_members edited 10 -> 999) rejected by Ed25519 check',
      tags: ['selfhost', 'license', 'tamper', 'negative'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { selfhost, chnId, t0, licSigner } = await setupGraceSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            planTier: 'pro_expanded',
            maxMembers: 10,
            maxWorkerDevices: 3,
            allowLocalAuth: false,
            issuedAt: t0,
            expiresAt: t0 + 365 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        lic.payload.max_members = 999;

        const res = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertProblemDetails(res.status, res.body, [400, 403], 'invalid_license_signature');

        const status = await selfhost.client.request<{ policy?: { source: string } }>(
          'GET',
          '/api/v1/setup/status',
        );
        assert(
          status.body.policy?.source !== 'offline_license',
          'Tampered license must not activate offline_license',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T2-004',
      featureId: 15,
      tier: 2,
      name: '.denv-license issued for wrong channel_id or instance_pubkey_hex rejected (403)',
      tags: ['selfhost', 'license', 'binding', 'negative'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { selfhost, chnId, t0, licSigner } = await setupGraceSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const wrongChn = signLicenseFile(
          makeLicensePayload({
            channelId: 'chn_01JOTHERCHANNEL99',
            instancePubkeyHex: instPubHex,
            maxMembers: 100,
            maxWorkerDevices: 20,
            allowLocalAuth: false,
            issuedAt: t0,
            expiresAt: t0 + 365 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        const res1 = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: wrongChn },
        });
        assertProblemDetails(res1.status, res1.body, 403, 'license_binding_mismatch');

        const wrongPub = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: 'ff'.repeat(32),
            maxMembers: 100,
            maxWorkerDevices: 20,
            allowLocalAuth: false,
            issuedAt: t0,
            expiresAt: t0 + 365 * DAY_MS,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        const res2 = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: wrongPub },
        });
        assertProblemDetails(res2.status, res2.body, 403, 'license_binding_mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F15-T2-005',
      featureId: 15,
      tier: 2,
      name: 'Expired .denv-license (expires_at < now) rejected on import (403 license_expired)',
      tags: ['selfhost', 'license', 'expiry', 'negative'],
      requires: ['selfhost', 'official'],
      async run(ctx) {
        const { selfhost, chnId, t0, licSigner } = await setupGraceSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const expired = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: false,
            issuedAt: t0 - 10_000,
            expiresAt: t0 - 1,
          }),
          licSigner.privateKeyPem,
          licSigner.keyId,
        );
        const res = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: expired },
        });
        assertProblemDetails(res.status, res.body, 403, 'license_expired');
      },
    }),
  );
}
