import { verifyLicenseFile, type LicensePolicy } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  entitleChannelOrThrow,
  registerAndLogin,
  resolveOfficialTarget,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T1-001',
      featureId: 13,
      tier: 1,
      name: 'POST /api/v1/registry/channels registers chn_* with channel_secret and quota_token_jwt',
      tags: ['registry', 'official-hub'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'regchn');
        const res = await owner.authedClient.request<{
          channel: { id: string; host_mode: string; plan_tier: string; is_public_listed: boolean };
          channel_secret: string;
          quota_token_jwt: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'Alpha Engineering', host_mode: 'selfhost', is_public_listed: true },
        });
        assertEqual(res.status, 201, `Channel registration failed: ${res.rawText}`);
        assert(res.body.channel.id.startsWith('chn_'), 'channel.id must start with chn_');
        assertEqual(res.body.channel.host_mode, 'selfhost', 'host_mode must be selfhost');
        assertEqual(res.body.channel.plan_tier, 'free', 'Default plan_tier must be free');
        assert(res.body.channel_secret.length >= 16, 'channel_secret must be non-empty');
        assert(res.body.quota_token_jwt.split('.').length === 3, 'quota_token_jwt must be JWT');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T1-002',
      featureId: 13,
      tier: 1,
      name: 'POST /api/v1/registry/channels/{id}/heartbeat refreshes 7-day SignedQuotaToken and EffectivePolicy',
      tags: ['registry', 'heartbeat'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'hbowner');
        const reg = await owner.authedClient.request<{
          channel: { id: string };
          channel_secret: string;
        }>('POST', '/api/v1/registry/channels', {
          body: { name: 'HB Channel', host_mode: 'selfhost' },
        });

        const hb = await client.request<{
          quota_token_jwt: string;
          policy: {
            max_members: number;
            max_worker_devices: number;
            grace_until: number | null;
          };
        }>('POST', `/api/v1/registry/channels/${reg.body.channel.id}/heartbeat`, {
          body: {
            channel_secret: reg.body.channel_secret,
            instance_pubkey_hex: 'ab'.repeat(32),
            instance_version: '1.0.0',
            reported_members: 4,
            reported_workers: 2,
          },
        });
        assertEqual(hb.status, 200, `Heartbeat failed: ${hb.rawText}`);
        assert(hb.body.quota_token_jwt.split('.').length === 3, 'Heartbeat must return quota_token_jwt');
        assertEqual(hb.body.policy.max_members, 10, 'Default free max_members must be 10');
        assertEqual(hb.body.policy.max_worker_devices, 3, 'Default free max_worker_devices must be 3');
        assert(
          typeof hb.body.policy.grace_until === 'number' &&
            hb.body.policy.grace_until > Date.now() + 6 * 86400_000,
          'grace_until must be ~7 days ahead',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T1-003',
      featureId: 13,
      tier: 1,
      name: 'GET /api/v1/directory/public returns public-listed channels and public Agent cards',
      tags: ['directory', 'public'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'dirowner');
        const reg = await owner.authedClient.request<{ channel: { id: string } }>(
          'POST',
          '/api/v1/registry/channels',
          {
            body: {
              name: 'Quantum Robotics Lab',
              description: 'Public AI hardware channel',
              host_mode: 'selfhost',
              is_public_listed: true,
            },
          },
        );
        assertEqual(reg.status, 201, 'Register failed');

        const dir = await client.request<{
          channels: Array<{ id: string; name: string }>;
          agents: Array<{ id: string; display_name: string }>;
        }>('GET', '/api/v1/directory/public', { query: { q: 'Quantum' } });
        assertEqual(dir.status, 200, `Directory search failed: ${dir.rawText}`);
        assert(
          dir.body.channels.some((c) => c.id === reg.body.channel.id),
          'Public channel missing from directory search',
        );

        const allDir = await client.request<{ agents: Array<{ id: string }> }>(
          'GET',
          '/api/v1/directory/public',
        );
        assert(allDir.body.agents.length > 0, 'Expected public Agent cards in directory');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T1-004',
      featureId: 13,
      tier: 1,
      name: 'Unlisted channel (is_public_listed=false) is excluded from /directory/public',
      tags: ['directory', 'privacy'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'privowner');
        const reg = await owner.authedClient.request<{ channel: { id: string } }>(
          'POST',
          '/api/v1/registry/channels',
          {
            body: {
              name: 'SecretStealthProject99',
              host_mode: 'selfhost',
              is_public_listed: false,
            },
          },
        );
        assertEqual(reg.status, 201, 'Register failed');

        const dir = await client.request<{ channels: Array<{ id: string }> }>(
          'GET',
          '/api/v1/directory/public',
          { query: { q: 'SecretStealthProject99' } },
        );
        assertEqual(dir.status, 200, 'Directory failed');
        assert(
          !dir.body.channels.some((c) => c.id === reg.body.channel.id),
          'Private unlisted channel leaked into public directory',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T1-005',
      featureId: 13,
      tier: 1,
      name: 'Entitled owner downloads valid Ed25519-signed .denv-license from /license-file',
      tags: ['registry', 'license'],
      requires: ['official'],
      async run(ctx) {
        const { client, mock } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'licowner');
        const instHex = 'ab'.repeat(32);
        const reg = await owner.authedClient.request<{ channel: { id: string } }>(
          'POST',
          '/api/v1/registry/channels',
          {
            body: {
              name: 'Entitled Enterprise',
              host_mode: 'selfhost',
            },
          },
        );
        assertEqual(reg.status, 201, 'Channel register failed');
        entitleChannelOrThrow(ctx, reg.body.channel.id, mock);

        const licRes = await owner.authedClient.request<LicensePolicy>(
          'GET',
          `/api/v1/registry/channels/${reg.body.channel.id}/license-file`,
          { query: { instance_pubkey_hex: instHex } },
        );
        assertEqual(licRes.status, 200, `License download failed: ${licRes.rawText}`);

        if (mock) {
          const check = verifyLicenseFile(licRes.body, mock.licenseKeyPair.publicKeyPem, {
            expectedChannelId: reg.body.channel.id,
            expectedInstancePubkeyHex: instHex,
          });
          assert(check.valid, `Downloaded .denv-license invalid: ${check.reason}`);
        }
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T2-001',
      featureId: 13,
      tier: 2,
      name: 'Heartbeat with wrong channel_secret returns 401/403 RFC 9457 error',
      tags: ['registry', 'heartbeat', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'badsec');
        const reg = await owner.authedClient.request<{ channel: { id: string } }>(
          'POST',
          '/api/v1/registry/channels',
          { body: { name: 'Secret Guard', host_mode: 'selfhost' } },
        );
        const hb = await client.request(
          'POST',
          `/api/v1/registry/channels/${reg.body.channel.id}/heartbeat`,
          {
            body: {
              channel_secret: 'wrong_secret_000',
              instance_pubkey_hex: '0'.repeat(64),
              instance_version: '1.0.0',
              reported_members: 1,
              reported_workers: 0,
            },
          },
        );
        assertProblemDetails(hb.status, hb.body, [401, 403]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T2-002',
      featureId: 13,
      tier: 2,
      name: 'Non-owner requesting /license-file returns 403 forbidden',
      tags: ['registry', 'license', 'authz', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client, mock } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'realown');
        const stranger = await registerAndLogin(client, 'stranger');
        const reg = await owner.authedClient.request<{ channel: { id: string } }>(
          'POST',
          '/api/v1/registry/channels',
          { body: { name: 'Owned Channel', host_mode: 'selfhost' } },
        );
        entitleChannelOrThrow(ctx, reg.body.channel.id, mock);

        const res = await stranger.authedClient.request(
          'GET',
          `/api/v1/registry/channels/${reg.body.channel.id}/license-file`,
        );
        assertProblemDetails(res.status, res.body, 403);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T2-003',
      featureId: 13,
      tier: 2,
      name: 'Free-tier channel without entitlement requesting /license-file rejected (403/404)',
      tags: ['registry', 'license', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const owner = await registerAndLogin(client, 'freeown');
        const reg = await owner.authedClient.request<{ channel: { id: string } }>(
          'POST',
          '/api/v1/registry/channels',
          { body: { name: 'Free Tier Only', host_mode: 'selfhost' } },
        );
        const res = await owner.authedClient.request(
          'GET',
          `/api/v1/registry/channels/${reg.body.channel.id}/license-file`,
        );
        assertProblemDetails(res.status, res.body, [403, 404]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T2-004',
      featureId: 13,
      tier: 2,
      name: 'Heartbeat for unknown chn_* returns 404 RFC 9457 error',
      tags: ['registry', 'heartbeat', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const hb = await client.request(
          'POST',
          '/api/v1/registry/channels/chn_01JUNKNOWN999999/heartbeat',
          {
            body: {
              channel_secret: 'any',
              instance_pubkey_hex: '0'.repeat(64),
              instance_version: '1.0.0',
              reported_members: 1,
              reported_workers: 0,
            },
          },
        );
        assertProblemDetails(hb.status, hb.body, 404);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F13-T2-005',
      featureId: 13,
      tier: 2,
      name: 'Directory search safely handles empty query and SQLi-like special strings',
      tags: ['directory', 'security', 'sqli'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const empty = await client.request('GET', '/api/v1/directory/public', { query: { q: '' } });
        assertEqual(empty.status, 200, 'Empty search failed');

        const sqli = await client.request<{ channels: unknown[] }>(
          'GET',
          '/api/v1/directory/public',
          { query: { q: "' OR 1=1 --; DROP TABLE channels;" } },
        );
        assertEqual(sqli.status, 200, 'SQLi payload search should safely return 200');
        assertEqual(sqli.body.channels.length, 0, 'SQLi payload must not match unlisted or all rows');
      },
    }),
  );
}
