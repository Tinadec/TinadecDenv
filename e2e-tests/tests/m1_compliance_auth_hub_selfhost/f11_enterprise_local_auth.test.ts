import {
  corruptLicenseSignature,
  generateEd25519KeyPair,
  publicKeyPemFromJwk,
  signLicenseFile,
  verifyJwtEdDsa,
} from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestContext, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  fetchSelfhostInstancePubkey,
  makeLicensePayload,
  registerAndLogin,
  resolveLicenseSigner,
  resolveSelfhostTarget,
} from './_helpers.ts';

async function setupEnterpriseSelfhost(ctx: TestContext) {
  const signer = resolveLicenseSigner(ctx);
  const selfhost = await resolveSelfhostTarget(ctx, {
    licensePubKeyPem: signer.publicKeyPem,
  });
  return { signer, selfhost };
}

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T1-001',
      featureId: 11,
      tier: 1,
      name: 'Default free denv-selfhost rejects local /api/v1/auth/register (allow_local_auth=false)',
      tags: ['enterprise', 'local-auth', 'selfhost'],
      requires: ['selfhost'],
      async run(ctx) {
        const { client } = await resolveSelfhostTarget(ctx);
        const res = await client.request('POST', '/api/v1/auth/register', {
          body: { email: 'local@corp.local', handle: 'local1', password: 'Password123!' },
        });
        assertProblemDetails(res.status, res.body, [403, 404]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T1-002',
      featureId: 11,
      tier: 1,
      name: 'Importing Ed25519 .denv-license with allow_local_auth=true unlocks standalone auth',
      tags: ['enterprise', 'license', 'local-auth'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JENTERPRISE00001';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId, name: 'Enterprise Channel' },
        });

        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 100,
            maxWorkerDevices: 20,
            allowLocalAuth: true,
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const imp = await selfhost.client.request<{
          policy: { allow_local_auth: boolean; source: string; state: string };
        }>('POST', '/api/v1/channel/license', { body: { offline_license: lic } });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);
        assertEqual(imp.body.policy.allow_local_auth, true, 'allow_local_auth must be unlocked');
        assertEqual(imp.body.policy.source, 'offline_license', 'source must be offline_license');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T1-003',
      featureId: 11,
      tier: 1,
      name: 'Local registration and login succeed offline after enterprise license unlock',
      tags: ['enterprise', 'local-auth', 'airgap'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JAIRGAP0000001';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId, name: 'Airgap Corp' },
        });
        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: true,
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);

        const auth = await registerAndLogin(selfhost.client, 'airgap_usr');
        assert(auth.userId.startsWith('usr_'), 'Local user must have usr_ prefix');
        assert(auth.accessToken.length > 20, 'Local login must issue access_token');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T1-004',
      featureId: 11,
      tier: 1,
      name: 'Enterprise selfhost exposes local /.well-known/jwks.json verifying local tokens',
      tags: ['enterprise', 'jwks', 'local-auth'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JLOCALJWKS0001';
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
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);

        const auth = await registerAndLogin(selfhost.client, 'locjwks');
        const jwks = await selfhost.client.request<{ keys: Array<Record<string, unknown>> }>(
          'GET',
          '/.well-known/jwks.json',
        );
        assertEqual(jwks.status, 200, `Local JWKS failed: ${jwks.rawText}`);
        const pem = publicKeyPemFromJwk(jwks.body.keys[0]!);
        const verified = verifyJwtEdDsa(auth.accessToken, pem, { expectedAud: chnId });
        assert(verified.valid, `Local JWT verification failed: ${verified.reason}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T1-005',
      featureId: 11,
      tier: 1,
      name: 'Enterprise local user accesses channel conversations and posts messages without Official Hub',
      tags: ['enterprise', 'local-auth', 'im'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JLOCALCONV0001';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 20,
            maxWorkerDevices: 5,
            allowLocalAuth: true,
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertEqual(imp.status, 200, `License import failed: ${imp.rawText}`);

        const auth = await registerAndLogin(selfhost.client, 'locmsg');
        const convs = await auth.authedClient.request<{ items: Array<{ id: string }> }>(
          'GET',
          '/api/v1/conversations',
        );
        assertEqual(convs.status, 200, 'Local user failed to read conversations');
        const convId = convs.body.items[0]!.id;
        const postMsg = await auth.authedClient.request(
          'POST',
          `/api/v1/conversations/${convId}/messages`,
          { body: { body_text: 'Hello from air-gapped enterprise user' } },
        );
        assertEqual(postMsg.status, 201, `Local user failed to post message: ${postMsg.rawText}`);
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T2-001',
      featureId: 11,
      tier: 2,
      name: 'Paid license with allow_local_auth=false keeps local auth endpoints blocked (403)',
      tags: ['enterprise', 'local-auth', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JPROONLY00001';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });
        const proLic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            planTier: 'pro_expanded',
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: false,
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: proLic },
        });
        assertEqual(imp.status, 200, 'Pro license import failed');

        const reg = await selfhost.client.request('POST', '/api/v1/auth/register', {
          body: { email: 'blocked@corp.local', handle: 'blocked', password: 'Password123!' },
        });
        assertProblemDetails(reg.status, reg.body, 403, 'local_auth_disabled');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T2-002',
      featureId: 11,
      tier: 2,
      name: 'Tampering allow_local_auth false -> true in .denv-license fails Ed25519 signature check',
      tags: ['enterprise', 'license', 'tamper', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JTAMPERAUTH01';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        const lic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            planTier: 'pro_expanded',
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: false,
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        lic.payload.allow_local_auth = true;

        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: lic },
        });
        assertProblemDetails(imp.status, imp.body, [400, 403], 'invalid_license_signature');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T2-003',
      featureId: 11,
      tier: 2,
      name: 'Expired enterprise .denv-license denies unlocking local auth mode',
      tags: ['enterprise', 'license', 'expiry', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JEXPIREDLIC01';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        const expiredLic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: true,
            expiresAt: Date.now() - 10_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: expiredLic },
        });
        assertProblemDetails(imp.status, imp.body, 403, 'license_expired');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T2-004',
      featureId: 11,
      tier: 2,
      name: 'Enterprise .denv-license bound to wrong instance_pubkey_hex rejected (403)',
      tags: ['enterprise', 'license', 'binding', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const otherInstanceKey = generateEd25519KeyPair('other_inst');
        const chnId = 'chn_01JWRONGINST001';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        const wrongInstLic = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: otherInstanceKey.publicKeyRawHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: true,
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const imp = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: wrongInstLic },
        });
        assertProblemDetails(imp.status, imp.body, 403, 'license_binding_mismatch');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F11-T2-005',
      featureId: 11,
      tier: 2,
      name: 'Corrupt signature or malformed .denv-license rejected with RFC 9457 error',
      tags: ['enterprise', 'license', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const { signer, selfhost } = await setupEnterpriseSelfhost(ctx);
        const instPubHex = await fetchSelfhostInstancePubkey(selfhost.client);
        const chnId = 'chn_01JCORRUPTLIC01';
        await selfhost.client.request('POST', '/api/v1/setup/activate', {
          body: { mode: 'official_bind', channel_id: chnId },
        });

        const valid = signLicenseFile(
          makeLicensePayload({
            channelId: chnId,
            instancePubkeyHex: instPubHex,
            maxMembers: 50,
            maxWorkerDevices: 10,
            allowLocalAuth: true,
            expiresAt: Date.now() + 30 * 86400_000,
          }),
          signer.privateKeyPem,
          signer.keyId,
        );
        const corrupted = corruptLicenseSignature(valid);
        const res1 = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: corrupted },
        });
        assertProblemDetails(res1.status, res1.body, [400, 403]);

        const res2 = await selfhost.client.request('POST', '/api/v1/channel/license', {
          body: { offline_license: { garbage: true } },
        });
        assertProblemDetails(res2.status, res2.body, [400, 403]);
      },
    }),
  );
}
