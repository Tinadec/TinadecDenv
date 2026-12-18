import { generateEd25519KeyPair, signJwtEdDsa } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, resolveSelfhostTarget } from './_helpers.ts';

async function setupSelfhostWithKey(
  ctx: Parameters<Parameters<typeof defineE2ETest>[0]['run']>[0],
) {
  const jwksKey = generateEd25519KeyPair('official_jwks');
  const chnId = 'chn_01JSELFHOST00001';
  const ownerId = 'usr_owner_01';
  const selfhost = await resolveSelfhostTarget(ctx, { officialJwks: [jwksKey.jwk] });
  const nowSec = Math.floor(Date.now() / 1000);
  const mintTicket = (sub: string) =>
    signJwtEdDsa(
      { sub, aud: chnId, name: sub, iat: nowSec, exp: nowSec + 3600 },
      jwksKey.privateKeyPem,
      jwksKey.kid,
    );
  return { jwksKey, chnId, ownerId, selfhost, mintTicket };
}

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T1-001',
      featureId: 14,
      tier: 1,
      name: 'GET /setup/status -> POST /setup/activate binds single channel with singleton_lock=true',
      tags: ['selfhost', 'setup', 'singleton'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const before = await selfhost.client.request<{ initialized: boolean }>(
          'GET',
          '/api/v1/setup/status',
        );
        assertEqual(before.status, 200, 'setup/status failed');
        assertEqual(before.body.initialized, false, 'Expected initialized=false initially');

        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        const act = await ownerClient.request<{
          channel: { id: string };
          policy: { singleton_lock: boolean; state: string };
        }>('POST', '/api/v1/setup/activate', {
          body: {
            mode: 'official_bind',
            channel_id: chnId,
            channel_secret: 'csec_test',
            name: 'Team One',
          },
        });
        assertEqual(act.status, 200, `Activate failed: ${act.rawText}`);
        assertEqual(act.body.channel.id, chnId, 'channel_id mismatch');
        assertEqual(act.body.policy.singleton_lock, true, 'singleton_lock must be true');

        const after = await selfhost.client.request<{ initialized: boolean; channel_id?: string }>(
          'GET',
          '/api/v1/setup/status',
        );
        assertEqual(after.body.initialized, true, 'Expected initialized=true after activate');
        assertEqual(after.body.channel_id, chnId, 'status channel_id mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T1-002',
      featureId: 14,
      tier: 1,
      name: 'GET/PATCH /api/v1/channel updates name and default_chat_style (bubble <-> compact)',
      tags: ['selfhost', 'channel'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId, name: 'Initial' },
        });

        const patch = await ownerClient.request<{
          channel: { name: string; default_chat_style: string };
        }>('PATCH', '/api/v1/channel', {
          body: { name: 'Renamed Channel', default_chat_style: 'compact' },
        });
        assertEqual(patch.status, 200, `PATCH /channel failed: ${patch.rawText}`);
        assertEqual(patch.body.channel.name, 'Renamed Channel', 'Channel name not updated');
        assertEqual(patch.body.channel.default_chat_style, 'compact', 'Style not switched to compact');

        const getRes = await ownerClient.request<{
          channel: { default_chat_style: string };
        }>('GET', '/api/v1/channel');
        assertEqual(getRes.body.channel.default_chat_style, 'compact', 'Persisted style mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T1-003',
      featureId: 14,
      tier: 1,
      name: 'Invites + join succeed up to exact free-tier boundary of 10 members (owner + 9 joined)',
      tags: ['selfhost', 'quotas', 'members', 'boundary'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        const inv = await ownerClient.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'member' } },
        );
        assertEqual(inv.status, 201, 'Invite creation failed');

        for (let i = 2; i <= 10; i++) {
          const joinRes = await selfhost.client
            .withBearer(mintTicket(`usr_member_${i}`))
            .request<{ member: { user_id: string } }>('POST', '/api/v1/channel/join', {
              body: { invite_code: inv.body.invite_code },
            });
          assertEqual(joinRes.status, 201, `Member #${i} join failed: ${joinRes.rawText}`);
        }
        const chnRes = await ownerClient.request<{ policy: { current_members: number } }>(
          'GET',
          '/api/v1/channel',
        );
        assertEqual(chnRes.body.policy.current_members, 10, 'Expected current_members=10');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T1-004',
      featureId: 14,
      tier: 1,
      name: 'POST /api/v1/devices registers worker devices up to exact free boundary of 3',
      tags: ['selfhost', 'quotas', 'devices', 'boundary'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        for (let i = 1; i <= 3; i++) {
          const devRes = await ownerClient.request<{
            id: string;
            display_name: string;
            os_platform: string;
            is_online: boolean;
          }>(
            'POST',
            '/api/v1/devices',
            { body: { display_name: `worker-${i}`, os_platform: process.platform } },
          );
          assertEqual(devRes.status, 201, `Worker #${i} registration failed: ${devRes.rawText}`);
          assert(devRes.body.id.startsWith('dev_'), 'Device ID must start with dev_');
          assertEqual(devRes.body.display_name, `worker-${i}`, 'display_name mismatch');
          assertEqual(devRes.body.os_platform, process.platform, 'os_platform mismatch');
          assertEqual(devRes.body.is_online, true, 'is_online must be true');
        }
        const listRes = await ownerClient.request<{
          items: Array<{ id: string; display_name: string }>;
          max_worker_devices: number;
        }>('GET', '/api/v1/devices');
        assertEqual(listRes.body.items.length, 3, 'Expected 3 worker devices');
        assertEqual(listRes.body.max_worker_devices, 3, 'Expected max_worker_devices=3');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T1-005',
      featureId: 14,
      tier: 1,
      name: 'DELETE /api/v1/devices/{id} frees slot so a replacement 3rd worker can register',
      tags: ['selfhost', 'quotas', 'devices'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        const ids: string[] = [];
        for (let i = 1; i <= 3; i++) {
          const r = await ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
            body: { display_name: `worker-${i}`, os_platform: process.platform },
          });
          ids.push(r.body.id);
        }

        const del = await ownerClient.request<{ deleted: boolean; id: string }>(
          'DELETE',
          `/api/v1/devices/${ids[1]}`,
        );
        assertEqual(del.status, 200, 'Delete worker failed');
        assertEqual(del.body.deleted, true, 'DeleteResult.deleted must be true');

        const rep = await ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'replacement-worker', os_platform: process.platform },
        });
        assertEqual(rep.status, 201, `Replacement worker failed: ${rep.rawText}`);

        const listRes = await ownerClient.request<{
          items: Array<{ id: string }>;
          max_worker_devices: number;
        }>('GET', '/api/v1/devices');
        assertEqual(listRes.body.items.length, 3, 'Worker count should be 3');
        assertEqual(listRes.body.max_worker_devices, 3, 'Expected max_worker_devices=3');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T2-001',
      featureId: 14,
      tier: 2,
      name: '2nd channel creation or re-activation rejected by singleton_lock=1 (409)',
      tags: ['selfhost', 'singleton', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        const first = await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        assertEqual(first.status, 200, 'First activation failed');

        const reactivate = await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: 'chn_01JSECOND000001' },
        });
        assertProblemDetails(reactivate.status, reactivate.body, 409, 'singleton_channel_locked');

        const create2nd = await selfhost.client.request('POST', '/api/v1/channels', {
          body: { name: 'Second Channel' },
        });
        assertProblemDetails(create2nd.status, create2nd.body, 409, 'singleton_channel_locked');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T2-002',
      featureId: 14,
      tier: 2,
      name: '11th member join rejected (including guest role) with member_quota_exceeded',
      tags: ['selfhost', 'quotas', 'members', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        const invMember = await ownerClient.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'member' } },
        );
        const invGuest = await ownerClient.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'guest' } },
        );

        for (let i = 2; i <= 10; i++) {
          const r = await selfhost.client
            .withBearer(mintTicket(`usr_m_${i}`))
            .request('POST', '/api/v1/channel/join', {
              body: { invite_code: invMember.body.invite_code },
            });
          assertEqual(r.status, 201, `Member ${i} join failed`);
        }

        const eleventh = await selfhost.client
          .withBearer(mintTicket('usr_guest_11'))
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: invGuest.body.invite_code },
          });
        assertProblemDetails(eleventh.status, eleventh.body, [403, 409], 'member_quota_exceeded');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T2-003',
      featureId: 14,
      tier: 2,
      name: '4th worker device registration rejected with worker_quota_exceeded',
      tags: ['selfhost', 'quotas', 'devices', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        for (let i = 1; i <= 3; i++) {
          const r = await ownerClient.request('POST', '/api/v1/devices', {
            body: { display_name: `worker-${i}`, os_platform: process.platform },
          });
          assertEqual(r.status, 201, `Worker ${i} failed`);
        }

        const fourth = await ownerClient.request('POST', '/api/v1/devices', {
          body: { display_name: 'worker-4', os_platform: process.platform },
        });
        assertProblemDetails(fourth.status, fourth.body, [403, 409], 'worker_quota_exceeded');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T2-004',
      featureId: 14,
      tier: 2,
      name: 'Expired or invalid invite code on /channel/join rejected cleanly',
      tags: ['selfhost', 'invites', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        const expInv = await ownerClient.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'member', expires_in_sec: -5 } },
        );

        const joinBad = await selfhost.client
          .withBearer(mintTicket('usr_new_1'))
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: 'inv_nonexistent' },
          });
        assertProblemDetails(joinBad.status, joinBad.body, [400, 404]);

        const joinExp = await selfhost.client
          .withBearer(mintTicket('usr_new_2'))
          .request('POST', '/api/v1/channel/join', {
            body: { invite_code: expInv.body.invite_code },
          });
        assertProblemDetails(joinExp.status, joinExp.body, [400, 410]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F14-T2-005',
      featureId: 14,
      tier: 2,
      name: 'Regular member or guest cannot PATCH /channel or create invites (403 forbidden)',
      tags: ['selfhost', 'authz', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { chnId, ownerId, selfhost, mintTicket } = await setupSelfhostWithKey(ctx);
        const ownerClient = selfhost.client.withBearer(mintTicket(ownerId));
        await ownerClient.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        const inv = await ownerClient.request<{ invite_code: string }>(
          'POST',
          '/api/v1/channel/invites',
          { body: { base_role: 'member' } },
        );

        const memberClient = selfhost.client.withBearer(mintTicket('usr_regular_1'));
        await memberClient.request('POST', '/api/v1/channel/join', {
          body: { invite_code: inv.body.invite_code },
        });

        const patchAttempt = await memberClient.request('PATCH', '/api/v1/channel', {
          body: { name: 'Hijacked' },
        });
        assertProblemDetails(patchAttempt.status, patchAttempt.body, 403);

        const inviteAttempt = await memberClient.request('POST', '/api/v1/channel/invites', {
          body: { base_role: 'member' },
        });
        assertProblemDetails(inviteAttempt.status, inviteAttempt.body, 403);
      },
    }),
  );
}
