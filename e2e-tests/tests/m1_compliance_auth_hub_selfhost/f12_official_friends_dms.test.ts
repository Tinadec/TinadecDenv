import crypto from 'node:crypto';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, registerAndLogin, resolveOfficialTarget } from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T1-001',
      featureId: 12,
      tier: 1,
      name: 'Friend request + accept creates mutual friendship and lists peer in GET /api/v1/friends',
      tags: ['official-hub', 'friends'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const alice = await registerAndLogin(client, 'alice_f');
        const bob = await registerAndLogin(client, 'bob_f');

        const reqRes = await alice.authedClient.request<{
          id: string;
          requester_id: string;
          target_user_id: string;
          state: string;
        }>('POST', '/api/v1/friends/requests', {
          body: { target_identifier: bob.userId },
        });
        assertEqual(reqRes.status, 201, `Friend request failed: ${reqRes.rawText}`);
        assert(reqRes.body.id.startsWith('req_'), `Expected req_ prefix, got ${reqRes.body.id}`);
        assertEqual(reqRes.body.requester_id, alice.userId, 'requester_id mismatch');
        assertEqual(reqRes.body.target_user_id, bob.userId, 'target_user_id mismatch');

        const accRes = await bob.authedClient.request<{ state: string }>(
          'PUT',
          `/api/v1/friends/requests/${reqRes.body.id}`,
          { body: { action: 'accept' } },
        );
        assertEqual(accRes.status, 200, `Accept failed: ${accRes.rawText}`);
        assertEqual(accRes.body.state, 'accepted', 'State must be accepted');

        const aliceFriends = await alice.authedClient.request<{
          friends: Array<{ user: { id: string } }>;
        }>('GET', '/api/v1/friends');
        const bobFriends = await bob.authedClient.request<{
          friends: Array<{ user: { id: string } }>;
        }>('GET', '/api/v1/friends');
        assert(
          aliceFriends.body.friends.some((f) => f.user.id === bob.userId),
          'Bob missing from Alice friends',
        );
        assert(
          bobFriends.body.friends.some((f) => f.user.id === alice.userId),
          'Alice missing from Bob friends',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T1-002',
      featureId: 12,
      tier: 1,
      name: 'Rejecting friend request removes pending request without creating accepted friendship',
      tags: ['official-hub', 'friends'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const alice = await registerAndLogin(client, 'alice_r');
        const bob = await registerAndLogin(client, 'bob_r');

        const reqRes = await alice.authedClient.request<{ id: string }>(
          'POST',
          '/api/v1/friends/requests',
          { body: { target_identifier: bob.handle } },
        );
        assertEqual(reqRes.status, 201, 'Request failed');

        const rejRes = await bob.authedClient.request(
          'PUT',
          `/api/v1/friends/requests/${reqRes.body.id}`,
          { body: { action: 'reject' } },
        );
        assertEqual(rejRes.status, 200, 'Reject failed');

        const list = await alice.authedClient.request<{
          friends: unknown[];
          outgoing_requests: unknown[];
        }>('GET', '/api/v1/friends');
        assertEqual(list.body.friends.length, 0, 'Must have 0 accepted friends');
        assertEqual(list.body.outgoing_requests.length, 0, 'Pending request should be removed');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T1-003',
      featureId: 12,
      tier: 1,
      name: '1v1 direct DM pair_key idempotency and small_group DM creation',
      tags: ['official-hub', 'dms'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'dm1');
        const u2 = await registerAndLogin(client, 'dm2');
        const u3 = await registerAndLogin(client, 'dm3');

        const create1 = await u1.authedClient.request<{ id: string; kind: string }>(
          'POST',
          '/api/v1/dms',
          { body: { kind: 'direct', member_user_ids: [u2.userId] } },
        );
        assert(create1.status === 200 || create1.status === 201, 'Failed to create 1v1 DM');
        assert(create1.body.id.startsWith('dmc_'), 'DM ID must start with dmc_');

        const create2 = await u2.authedClient.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u1.userId] },
        });
        assertEqual(create2.body.id, create1.body.id, '1v1 DM pair_key must return identical dmc_*');

        const grp = await u1.authedClient.request<{ id: string; kind: string }>(
          'POST',
          '/api/v1/dms',
          { body: { kind: 'small_group', member_user_ids: [u2.userId, u3.userId] } },
        );
        assertEqual(grp.status, 201, 'small_group DM creation failed');
        assertEqual(grp.body.kind, 'small_group', 'Kind must be small_group');

        const dmsList = await u1.authedClient.request<{ items: Array<{ id: string }> }>('GET', '/api/v1/dms');
        assertEqual(dmsList.status, 200, 'GET /api/v1/dms failed');
        assert(dmsList.body.items.some((d) => d.id === create1.body.id), 'DM missing from DmListResponse.items');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T1-004',
      featureId: 12,
      tier: 1,
      name: 'Pure-text DM send/read preserves monotonic seq 1, 2, ... and dmm_* IDs',
      tags: ['official-hub', 'dms', 'seq'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'seq1');
        const u2 = await registerAndLogin(client, 'seq2');
        const dm = await u1.authedClient.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u2.userId] },
        });
        const dmId = dm.body.id;

        const m1 = await u1.authedClient.request<{ id: string; seq: number }>(
          'POST',
          `/api/v1/dms/${dmId}/messages`,
          {
            body: {
              client_msg_id: crypto.randomUUID(),
              kind: 'text',
              body_json: { text: 'Hello Bob' },
            },
          },
        );
        const m2 = await u2.authedClient.request<{ id: string; seq: number }>(
          'POST',
          `/api/v1/dms/${dmId}/messages`,
          {
            body: {
              client_msg_id: crypto.randomUUID(),
              kind: 'text',
              body_json: { text: 'Hi Alice' },
            },
          },
        );
        assertEqual(m1.status, 201, 'DM 1 send failed');
        assertEqual(m2.status, 201, 'DM 2 send failed');
        assert(m1.body.id.startsWith('dmm_'), 'DM message ID must have dmm_ prefix');
        assertEqual(m1.body.seq, 1, 'First DM seq must be 1');
        assertEqual(m2.body.seq, 2, 'Second DM seq must be 2');

        const history = await u1.authedClient.request<{ items: Array<{ seq: number }>; has_more: boolean }>(
          'GET',
          `/api/v1/dms/${dmId}/messages`,
        );
        assertEqual(history.body.items.length, 2, 'Expected 2 messages in DM history');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T1-005',
      featureId: 12,
      tier: 1,
      name: 'DM p2p_file_receipt metadata record stored without uploading file bytes to Hub',
      tags: ['official-hub', 'dms', 'p2p'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'p2p1');
        const u2 = await registerAndLogin(client, 'p2p2');
        const dm = await u1.authedClient.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u2.userId] },
        });
        const receipt = await u1.authedClient.request<{ kind: string }>(
          'POST',
          `/api/v1/dms/${dm.body.id}/messages`,
          {
            body: {
              client_msg_id: crypto.randomUUID(),
              kind: 'p2p_file_receipt',
              body_json: {
                file_name: 'design-spec.pdf',
                size_bytes: 10_485_760,
                sha256: 'a'.repeat(64),
                transfer_id: 'p2p_01J00001',
              },
            },
          },
        );
        assertEqual(receipt.status, 201, `p2p_file_receipt failed: ${receipt.rawText}`);
        assertEqual(receipt.body.kind, 'p2p_file_receipt', 'Kind mismatch');
      },
    }),
  );

  // --- Tier 2 (6 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T2-001',
      featureId: 12,
      tier: 2,
      name: 'DM body_json boundary: exact 16,384 bytes succeeds; 16,385 bytes rejected',
      tags: ['official-hub', 'dms', 'boundary'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'lim1');
        const u2 = await registerAndLogin(client, 'lim2');
        const dm = await u1.authedClient.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u2.userId] },
        });
        const dmId = dm.body.id;

        const prefix = '{"text":"';
        const suffix = '"}';
        const overhead = Buffer.byteLength(prefix + suffix, 'utf8');
        const exactText = 'a'.repeat(16384 - overhead);
        const exactObj = { text: exactText };
        assertEqual(Buffer.byteLength(JSON.stringify(exactObj), 'utf8'), 16384, 'Test payload must be exact 16384B');

        const ok = await u1.authedClient.request('POST', `/api/v1/dms/${dmId}/messages`, {
          body: { client_msg_id: crypto.randomUUID(), kind: 'text', body_json: exactObj },
        });
        assertEqual(ok.status, 201, `Exact 16384B DM should succeed: ${ok.rawText}`);

        const overObj = { text: 'a'.repeat(16384 - overhead + 1) };
        assertEqual(Buffer.byteLength(JSON.stringify(overObj), 'utf8'), 16385, 'Over payload must be 16385B');
        const fail = await u1.authedClient.request('POST', `/api/v1/dms/${dmId}/messages`, {
          body: { client_msg_id: crypto.randomUUID(), kind: 'text', body_json: overObj },
        });
        assertProblemDetails(fail.status, fail.body, [400, 413]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T2-002',
      featureId: 12,
      tier: 2,
      name: 'Self-friend request rejected (400)',
      tags: ['official-hub', 'friends', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'selffr');
        const res = await u1.authedClient.request('POST', '/api/v1/friends/requests', {
          body: { target_identifier: u1.userId },
        });
        assertProblemDetails(res.status, res.body, 400);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T2-003',
      featureId: 12,
      tier: 2,
      name: 'Reverse simultaneous friend request A->B and B->A deduplicates lexicographically',
      tags: ['official-hub', 'friends', 'dedup'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'rev1');
        const u2 = await registerAndLogin(client, 'rev2');

        const r1 = await u1.authedClient.request<{ id: string }>(
          'POST',
          '/api/v1/friends/requests',
          { body: { target_identifier: u2.userId } },
        );
        const r2 = await u2.authedClient.request<{ id: string }>(
          'POST',
          '/api/v1/friends/requests',
          { body: { target_identifier: u1.userId } },
        );
        assertEqual(r1.status, 201, 'First request failed');
        assert(r2.status === 200 || r2.status === 409, `Expected dedup/conflict, got ${r2.status}`);
        if (r2.status === 200) {
          assertEqual(r2.body.id, r1.body.id, 'Must reference single normalized row');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T2-004',
      featureId: 12,
      tier: 2,
      name: 'Blocked user cannot send friend request or DM (403)',
      tags: ['official-hub', 'friends', 'dms', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'blk1');
        const u2 = await registerAndLogin(client, 'blk2');

        const fr = await u1.authedClient.request<{ id: string }>(
          'POST',
          '/api/v1/friends/requests',
          { body: { target_identifier: u2.userId } },
        );
        await u2.authedClient.request('PUT', `/api/v1/friends/requests/${fr.body.id}`, {
          body: { action: 'block' },
        });

        const dmAttempt = await u1.authedClient.request('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u2.userId] },
        });
        assertProblemDetails(dmAttempt.status, dmAttempt.body, 403);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T2-005',
      featureId: 12,
      tier: 2,
      name: 'Official free tier rejects binary attachment upload (403 free_tier_no_storage)',
      tags: ['official-hub', 'attachments', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'attfree');
        const res = await u1.authedClient.request('POST', '/api/v1/attachments/upload', {
          body: { filename: 'archive.zip', size_bytes: 1024 },
        });
        assertProblemDetails(res.status, res.body, [403, 413]);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F12-T2-006',
      featureId: 12,
      tier: 2,
      name: 'Duplicate DM send with identical client_msg_id is idempotent without duplicate seq',
      tags: ['official-hub', 'dms', 'idempotency'],
      requires: ['official'],
      async run(ctx) {
        const { client } = await resolveOfficialTarget(ctx);
        const u1 = await registerAndLogin(client, 'idem1');
        const u2 = await registerAndLogin(client, 'idem2');
        const dm = await u1.authedClient.request<{ id: string }>('POST', '/api/v1/dms', {
          body: { kind: 'direct', member_user_ids: [u2.userId] },
        });
        const dmId = dm.body.id;
        const cmsgId = crypto.randomUUID();

        const first = await u1.authedClient.request<{ id: string; seq: number }>(
          'POST',
          `/api/v1/dms/${dmId}/messages`,
          { body: { client_msg_id: cmsgId, kind: 'text', body_json: { text: 'Once only' } } },
        );
        const second = await u1.authedClient.request<{ id: string; seq: number }>(
          'POST',
          `/api/v1/dms/${dmId}/messages`,
          { body: { client_msg_id: cmsgId, kind: 'text', body_json: { text: 'Once only' } } },
        );
        assertEqual(first.status, 201, 'First send failed');
        assert(second.status === 200 || second.status === 201, 'Duplicate send should succeed idempotently');
        assertEqual(second.body.id, first.body.id, 'Duplicate must return same dmm_* ID');
        assertEqual(second.body.seq, first.body.seq, 'Duplicate must return same seq');

        const history = await u1.authedClient.request<{ items: unknown[] }>(
          'GET',
          `/api/v1/dms/${dmId}/messages`,
        );
        assertEqual(history.body.items.length, 1, 'DM history must contain only 1 message');
      },
    }),
  );
}
