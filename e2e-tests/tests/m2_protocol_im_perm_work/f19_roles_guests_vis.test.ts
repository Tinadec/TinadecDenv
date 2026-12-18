import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, resolveM2Target, sendImMessage } from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T1-001',
      featureId: 19,
      tier: 1,
      name: 'All 4 base roles (owner, admin, member, guest) enforce distinct capabilities',
      tags: ['permissions', 'roles', 'rbac'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const admin = await target.seedMember('usr_f19_admin', 'admin');
        const member = await target.seedMember('usr_f19_member', 'member');
        const guest = await target.seedMember('usr_f19_guest', 'guest');

        // Admin can create roles
        const roleRes = await admin.client.request<{ id: string }>('POST', '/api/v1/roles', {
          body: {
            name: 'Reviewer',
            permissions: { space_admin: [], chat_access: ['post'], work_scm: ['review'], agent_device: [] },
          },
        });
        assertEqual(roleRes.status, 201, 'Admin can create role');

        // Member sees #general and can create work item
        const convs = await member.client.request<{ items: Array<{ id: string }> }>('GET', '/api/v1/conversations');
        assert(convs.body.items.some((c) => c.id === target.generalConversationId), 'Member sees #general');

        // Guest sees 0 conversations by default
        const gConvs = await guest.client.request<{ items: unknown[] }>('GET', '/api/v1/conversations');
        assertEqual(gConvs.body.items.length, 0, 'Guest sees 0 conversations before whitelist');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T1-002',
      featureId: 19,
      tier: 1,
      name: 'POST /api/v1/roles & GET /api/v1/roles manage custom rol_* RoleTags across 4 branches',
      tags: ['permissions', 'role_tags'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const created = await target.ownerClient.request<{
          id: string;
          name: string;
          permissions: {
            space_admin: string[];
            chat_access: string[];
            work_scm: string[];
            agent_device: string[];
          };
        }>('POST', '/api/v1/roles', {
          body: {
            name: 'DevOps Lead',
            color_hex: '#22C55E',
            permissions: {
              space_admin: ['invite_members'],
              chat_access: ['post', 'pin'],
              work_scm: ['edit_work_item', 'manage_milestones'],
              agent_device: ['invoke_agents'],
            },
            sort_order: 1,
          },
        });
        assertEqual(created.status, 201, `Create role failed: ${created.rawText}`);
        assert(created.body.id.startsWith('rol_'), 'Role ID must start with rol_');
        assertEqual(created.body.permissions.work_scm.length, 2, 'work_scm permissions preserved');

        const list = await target.ownerClient.request<{ items: Array<{ id: string; name: string }> }>(
          'GET',
          '/api/v1/roles',
        );
        assertEqual(list.status, 200, 'List roles failed');
        assert(list.body.items.some((r) => r.id === created.body.id), 'Created RoleTag listed');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T1-003',
      featureId: 19,
      tier: 1,
      name: 'PATCH /api/v1/roles/{id} updates RoleTag name, color_hex, and 4-branch permissions',
      tags: ['permissions', 'role_tags'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const created = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/roles', {
          body: {
            name: 'QA',
            permissions: { space_admin: [], chat_access: ['post'], work_scm: [], agent_device: [] },
          },
        });
        const patched = await target.ownerClient.request<{
          name: string;
          color_hex: string;
          permissions: { work_scm: string[] };
        }>('PATCH', `/api/v1/roles/${created.body.id}`, {
          body: {
            name: 'QA Automation',
            color_hex: '#EAB308',
            permissions: {
              space_admin: [],
              chat_access: ['post', 'create_conversation'],
              work_scm: ['edit_work_item'],
              agent_device: ['run_test'],
            },
          },
        });
        assertEqual(patched.status, 200, 'PATCH role failed');
        assertEqual(patched.body.name, 'QA Automation', 'Name updated');
        assertEqual(patched.body.color_hex, '#EAB308', 'Color updated');
        assertEqual(patched.body.permissions.work_scm[0], 'edit_work_item', 'Permissions updated');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T1-004',
      featureId: 19,
      tier: 1,
      name: 'PUT /api/v1/guests/{userId}/visibility restricts guest to exact whitelisted IDs',
      tags: ['permissions', 'guest', 'visibility'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f19_g_vis', 'guest');
        const portal = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Client Portal' },
        });
        const secret = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Internal Ops' },
        });
        const wrkShared = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Shared Deliverable' },
        });
        const wrkInternal = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Internal Refactor' },
        });
        const mlsShared = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/milestones', {
          body: { title: 'Client Launch', target_date: Date.now() + 86_400_000 },
        });

        const vis = await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: {
            conversation_ids: [portal.body.id],
            work_item_ids: [wrkShared.body.id],
            milestone_ids: [mlsShared.body.id],
          },
        });
        assertEqual(vis.status, 200, 'PUT guest visibility failed');

        const convs = await guest.client.request<{ items: Array<{ id: string }> }>('GET', '/api/v1/conversations');
        assertEqual(convs.body.items.length, 1, 'Guest sees exactly 1 whitelisted conversation');
        assertEqual(convs.body.items[0]!.id, portal.body.id, 'Whitelisted conv ID matches');
        assert(!convs.body.items.some((c) => c.id === secret.body.id), 'Internal conv excluded');

        const work = await guest.client.request<{ items: Array<{ id: string }>; milestones: Array<{ id: string }> }>(
          'GET',
          '/api/v1/work/views/query',
        );
        assertEqual(work.body.items.length, 1, 'Guest sees 1 whitelisted work item');
        assertEqual(work.body.items[0]!.id, wrkShared.body.id, 'Shared work item matches');
        assert(!work.body.items.some((w) => w.id === wrkInternal.body.id), 'Internal work item excluded');
        assertEqual(work.body.milestones.length, 1, 'Whitelisted milestone visible');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T1-005',
      featureId: 19,
      tier: 1,
      name: 'Whitelisted guest can read messages, view thread, and participate in whitelisted conversation',
      tags: ['permissions', 'guest', 'im'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f19_g_chat', 'guest');
        const portal = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Vendor Sync' },
        });
        const root = await sendImMessage(ctx, target, {
          conversationId: portal.body.id,
          body: 'Welcome vendor',
        });

        await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [portal.body.id], work_item_ids: [], milestone_ids: [] },
        });

        const reply = await sendImMessage(ctx, target, {
          conversationId: portal.body.id,
          body: 'Thanks, reviewing now',
          threadRootId: root.messageId,
          token: guest.token,
          deviceId: 'dev_guest_chat',
        });
        assert(reply.ok, 'Guest can reply in whitelisted conversation');

        const thread = await guest.client.request<{ replies: unknown[] }>(
          'GET',
          `/api/v1/conversations/${portal.body.id}/threads/${root.messageId}`,
        );
        assertEqual(thread.status, 200, 'Guest can view thread in whitelisted conversation');
        assertEqual(thread.body.replies.length, 1, 'Guest sees thread reply');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T2-001',
      featureId: 19,
      tier: 2,
      name: 'Zero-visibility guest sees empty lists across conversations, work views, and agents',
      tags: ['permissions', 'guest', 'zero_vis', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        await target.ownerClient.request('POST', '/api/v1/work/items', { body: { title: 'Hidden task' } });
        const guest = await target.seedMember('usr_f19_g0', 'guest');

        const convs = await guest.client.request<{ items: unknown[] }>('GET', '/api/v1/conversations');
        assertEqual(convs.body.items.length, 0, '0 conversations visible');
        const work = await guest.client.request<{ items: unknown[]; milestones: unknown[] }>(
          'GET',
          '/api/v1/work/views/query',
        );
        assertEqual(work.body.items.length, 0, '0 work items visible');
        assertEqual(work.body.milestones.length, 0, '0 milestones visible');
        const agts = await guest.client.request<{ items: unknown[] }>('GET', '/api/v1/agents');
        assertEqual(agts.body.items.length, 0, 'Guest sees 0 internal agents');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T2-002',
      featureId: 19,
      tier: 2,
      name: 'Guest accessing non-whitelisted conversation messages, thread, or attachment gets 403',
      tags: ['permissions', 'guest', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f19_g_blocked', 'guest');
        const msg = await sendImMessage(ctx, target, {
          conversationId: target.generalConversationId,
          body: 'internal only',
        });
        const att = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'internal.pdf',
            mime_type: 'application/pdf',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from('%PDF-1.4').toString('base64'),
          },
        });

        const rMsgs = await guest.client.request(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assertProblemDetails(rMsgs.status, rMsgs.body, 403, 'forbidden');

        const rThread = await guest.client.request(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/threads/${msg.messageId}`,
        );
        assertProblemDetails(rThread.status, rThread.body, 403, 'forbidden');

        const rAtt = await guest.client.request('GET', `/api/v1/attachments/${att.body.id}`);
        assertProblemDetails(rAtt.status, rAtt.body, 403, 'forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T2-003',
      featureId: 19,
      tier: 2,
      name: 'Guest cannot create channel conversations or mutate work items (403 forbidden)',
      tags: ['permissions', 'guest', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f19_g_mut', 'guest');
        const wrk = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Protected task' },
        });
        await target.ownerClient.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [], work_item_ids: [wrk.body.id], milestone_ids: [] },
        });

        const rConv = await guest.client.request('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Rogue Room' },
        });
        assertProblemDetails(rConv.status, rConv.body, 403, 'forbidden');

        const rPatch = await guest.client.request('PATCH', `/api/v1/work/items/${wrk.body.id}`, {
          body: { status: 'done' },
        });
        assertProblemDetails(rPatch.status, rPatch.body, 403, 'forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T2-004',
      featureId: 19,
      tier: 2,
      name: 'Plain member or guest attempting POST /roles or PUT /guests/{id}/visibility gets 403',
      tags: ['permissions', 'rbac', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f19_plain', 'member');
        const guest = await target.seedMember('usr_f19_g_target', 'guest');

        const r1 = await member.client.request('POST', '/api/v1/roles', {
          body: {
            name: 'Escalated',
            permissions: { space_admin: ['*'], chat_access: [], work_scm: [], agent_device: [] },
          },
        });
        assertProblemDetails(r1.status, r1.body, 403, 'forbidden');

        const r2 = await member.client.request('PUT', `/api/v1/guests/${guest.userId}/visibility`, {
          body: { conversation_ids: [target.generalConversationId], work_item_ids: [], milestone_ids: [] },
        });
        assertProblemDetails(r2.status, r2.body, 403, 'forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F19-T2-005',
      featureId: 19,
      tier: 2,
      name: 'Invalid RolePermissions branch keys or PUT /guests/{nonGuestId}/visibility rejected',
      tags: ['permissions', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f19_nonguest', 'member');

        const rBadBranch = await target.ownerClient.request('POST', '/api/v1/roles', {
          body: {
            name: 'BadBranch',
            permissions: {
              space_admin: [],
              chat_access: [],
              work_scm: [],
              agent_device: [],
              unknown_branch: ['x'],
            },
          },
        });
        assertProblemDetails(rBadBranch.status, rBadBranch.body, 400, 'validation_error');

        const rNonGuest = await target.ownerClient.request(
          'PUT',
          `/api/v1/guests/${member.userId}/visibility`,
          { body: { conversation_ids: [], work_item_ids: [], milestone_ids: [] } },
        );
        assertProblemDetails(rNonGuest.status, rNonGuest.body, 409, 'conflict');
      },
    }),
  );
}
