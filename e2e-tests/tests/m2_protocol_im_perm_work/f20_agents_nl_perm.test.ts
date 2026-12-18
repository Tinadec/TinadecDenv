import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, M2WsClient, resolveM2Target, sendImMessage } from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T1-001',
      featureId: 20,
      tier: 1,
      name: 'POST /api/v1/agents registers agt_* linked to dev_* and lists via GET /api/v1/agents',
      tags: ['agents', 'identity', 'rest'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'DevRig-01', os_platform: 'windows' },
        });
        assertEqual(dev.status, 201, 'Device create failed');

        const created = await target.ownerClient.request<{
          id: string;
          worker_device_id: string;
          handle: string;
          state: string;
        }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'build_bot',
            handle: 'build_bot',
            display_name: 'Build Bot',
            avatar_pet_key: 'owl',
            default_reply_mode: 'mention_only',
            approval_target: 'owner',
          },
        });
        assertEqual(created.status, 201, `Create agent failed: ${created.rawText}`);
        assert(created.body.id.startsWith('agt_'), 'Agent ID starts with agt_');
        assertEqual(created.body.worker_device_id, dev.body.id, 'Linked to worker_device_id');
        assertEqual(created.body.state, 'active', 'Initial state active');

        const list = await target.ownerClient.request<{ items: Array<{ id: string }> }>('GET', '/api/v1/agents');
        assertEqual(list.status, 200, 'GET /agents failed');
        assert(list.body.items.some((a) => a.id === created.body.id), 'Agent present in list');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T1-002',
      featureId: 20,
      tier: 1,
      name: 'PATCH /api/v1/agents/{id}/card updates social card, trusted_peer_ids, and reply mode',
      tags: ['agents', 'card'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'CardDev', os_platform: 'linux' },
        });
        const peerAgt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'peer_agt',
            handle: 'peer_agt',
            display_name: 'Peer',
          },
        });
        const mainAgt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'main_agt',
            handle: 'main_agt',
            display_name: 'Main',
          },
        });

        const patch = await target.ownerClient.request<{
          display_name: string;
          avatar_pet_key: string;
          bio_card: Record<string, unknown>;
          trusted_peer_ids: string[];
          default_reply_mode: string;
          approval_target: string;
        }>('PATCH', `/api/v1/agents/${mainAgt.body.id}/card`, {
          body: {
            display_name: 'Senior Coder',
            avatar_pet_key: 'fox_coder',
            bio_card: { specialty: 'Go + .NET 11 AOT' },
            trusted_peer_ids: [peerAgt.body.id],
            default_reply_mode: 'autonomous_observe',
            approval_target: 'requester',
          },
        });
        assertEqual(patch.status, 200, 'PATCH agent card failed');
        assertEqual(patch.body.display_name, 'Senior Coder', 'display_name updated');
        assertEqual(patch.body.avatar_pet_key, 'fox_coder', 'avatar_pet_key updated');
        assertEqual(patch.body.trusted_peer_ids[0], peerAgt.body.id, 'trusted_peer_ids updated');
        assertEqual(patch.body.default_reply_mode, 'autonomous_observe', 'reply mode updated');
        assertEqual(patch.body.approval_target, 'requester', 'approval_target updated');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T1-003',
      featureId: 20,
      tier: 1,
      name: 'POST /api/v1/permissions/compile-nl produces diff preview without mutating persisted grants',
      tags: ['permissions', 'nl_compiler'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f20_nl_check', 'member');
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'NlDev', os_platform: 'windows' },
        });
        const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'nl_bot',
            handle: 'nl_bot',
            display_name: 'NL Bot',
          },
        });

        const instruction = 'Allow read and run_test on repo, require owner approval on git_push and rm';
        const compiled = await target.ownerClient.request<{
          proposed_grants: Array<{ actions: string[]; constraints: Record<string, unknown> }>;
          diff_summary: Array<{ op: string; after_actions: string[]; summary: string }>;
          warnings: string[];
          source_prompt: string;
        }>('POST', '/api/v1/permissions/compile-nl', {
          body: { target_type: 'agent', target_id: agt.body.id, instruction },
        });
        assertEqual(compiled.status, 200, `compile-nl failed: ${compiled.rawText}`);
        assertEqual(compiled.body.source_prompt, instruction, 'source_prompt echoed');
        assert(compiled.body.proposed_grants.length > 0, 'proposed_grants non-empty');
        assert(compiled.body.diff_summary.length > 0, 'diff_summary non-empty');
        assertEqual(compiled.body.diff_summary[0]!.op, 'add', 'Initial diff op is add');

        // Calling compile-nl a second time still yields op='add' because compile-nl never persists
        const compiledAgain = await target.ownerClient.request<{
          diff_summary: Array<{ op: string }>;
        }>('POST', '/api/v1/permissions/compile-nl', {
          body: { target_type: 'agent', target_id: agt.body.id, instruction },
        });
        assertEqual(compiledAgain.status, 200, 'Second compile-nl succeeded');
        assertEqual(compiledAgain.body.diff_summary[0]!.op, 'add', 'compile-nl must NOT persist grants');

        // Also confirm via runtime enforcement: baseline owner-only grant blocks member even after compile-nl preview
        await target.ownerClient.request('PUT', '/api/v1/permissions/grants', {
          body: {
            target_type: 'agent',
            target_id: agt.body.id,
            grants: [
              {
                subject_kind: 'user',
                subject_id: target.ownerUserId,
                resource_kind: 'agent',
                resource_id: agt.body.id,
                actions: ['invoke'],
                constraints: {},
              },
            ],
          },
        });
        const previewMember = await target.ownerClient.request<{
          diff_summary: Array<{ op: string }>;
        }>('POST', '/api/v1/permissions/compile-nl', {
          body: { target_type: 'agent', target_id: agt.body.id, instruction: 'Allow member invoke agent' },
        });
        assertEqual(previewMember.status, 200, 'Preview member grant succeeded');
        assertEqual(previewMember.body.diff_summary[0]!.op, 'modify', 'Diff op is modify when baseline exists');

        const blocked = await sendImMessage(ctx, target, {
          body: '@nl_bot invoke before PUT',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          token: member.token,
          deviceId: 'dev_f20_nl_member',
          expectError: true,
        });
        assertEqual(blocked.errorCode, 'forbidden', 'Runtime invoke still denied until PUT /permissions/grants');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T1-004',
      featureId: 20,
      tier: 1,
      name: 'PUT /api/v1/permissions/grants persists confirmed grants with grt_* IDs and source_prompt',
      tags: ['permissions', 'grants'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'GrantDev', os_platform: 'windows' },
        });
        const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'grant_bot',
            handle: 'grant_bot',
            display_name: 'Grant Bot',
          },
        });

        const prompt = 'Allow run_test and require owner approval on git_push';
        const compiled = await target.ownerClient.request<{ proposed_grants: unknown[] }>(
          'POST',
          '/api/v1/permissions/compile-nl',
          { body: { target_type: 'agent', target_id: agt.body.id, instruction: prompt } },
        );

        const put = await target.ownerClient.request<{
          items: Array<{ id: string; source_prompt?: string; actions: string[] }>;
        }>('PUT', '/api/v1/permissions/grants', {
          body: {
            target_type: 'agent',
            target_id: agt.body.id,
            source_prompt: prompt,
            grants: compiled.body.proposed_grants,
          },
        });
        assertEqual(put.status, 200, `PUT grants failed: ${put.rawText}`);
        assertEqual(put.body.items.length, 1, '1 grant persisted');
        assert(put.body.items[0]!.id.startsWith('grt_'), 'Grant ID has grt_ prefix');
        assertEqual(put.body.items[0]!.source_prompt, prompt, 'source_prompt audited');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T1-005',
      featureId: 20,
      tier: 1,
      name: 'Persisted deterministic grants enforce approval gates and allow permitted actions at runtime',
      tags: ['permissions', 'grants', 'runtime'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'EnfDev', os_platform: 'windows' },
        });
        const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'enf_bot',
            handle: 'enf_bot',
            display_name: 'Enf Bot',
          },
        });

        const ownerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await ownerWs.hello({ token: target.ownerToken, deviceId: 'dev_f20_owner' });
        const workerWs = await M2WsClient.connect(ctx, target.wsUrl);
        await workerWs.hello({ token: target.ownerToken, deviceId: dev.body.id, deviceRole: 'worker' });

        await target.ownerClient.request('PUT', '/api/v1/permissions/grants', {
          body: {
            target_type: 'agent',
            target_id: agt.body.id,
            grants: [
              {
                subject_kind: 'agent',
                subject_id: agt.body.id,
                resource_kind: 'repo_workspace',
                resource_id: agt.body.id,
                actions: ['run_test'],
                constraints: { require_owner_approval_on: ['git_push'] },
              },
            ],
          },
        });

        // Allowed tool proceeds directly without approval gate
        await sendImMessage(ctx, target, {
          ws: ownerWs,
          body: '@enf_bot Run tests',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          payloadJson: { requested_tool: 'run_test' },
        });
        const assignOk = await workerWs.waitOp('exec.task_assign');
        assertEqual(assignOk.envelope?.data.agent_id, agt.body.id, 'Permitted action assigned');
        await ownerWs.expectNoFrame((m) => m.envelope?.op === 'exec.approval_requested', 100);

        // Gated tool triggers exec.approval_requested
        await sendImMessage(ctx, target, {
          ws: ownerWs,
          body: '@enf_bot Push branch',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          payloadJson: { requested_tool: 'git_push' },
        });
        await workerWs.waitOp('exec.task_assign');
        const aprPush = await ownerWs.waitOp('exec.approval_requested');
        assertEqual(aprPush.envelope?.data.tool_name, 'git_push', 'Approval gate triggered deterministically');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T2-001',
      featureId: 20,
      tier: 2,
      name: 'Duplicate agent @handle within channel rejected with 409 conflict',
      tags: ['agents', 'conflict', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'DupDev', os_platform: 'windows' },
        });
        await target.ownerClient.request('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'coder',
            handle: 'unique_coder',
            display_name: 'Coder 1',
          },
        });
        const dup = await target.ownerClient.request('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'coder2',
            handle: 'UNIQUE_CODER',
            display_name: 'Coder 2',
          },
        });
        assertProblemDetails(dup.status, dup.body, 409, 'conflict');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T2-002',
      featureId: 20,
      tier: 2,
      name: 'Registering agent against non-existent worker_device_id returns 404 RFC 9457',
      tags: ['agents', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const res = await target.ownerClient.request('POST', '/api/v1/agents', {
          body: {
            worker_device_id: 'dev_nonexistent_99',
            core_agent_slug: 'orphan',
            handle: 'orphan_bot',
            display_name: 'Orphan',
          },
        });
        assertProblemDetails(res.status, res.body, 404, 'not_found');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T2-003',
      featureId: 20,
      tier: 2,
      name: 'compile-nl preview does NOT unlock restricted action until PUT /permissions/grants is committed',
      tags: ['permissions', 'nl_compiler', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f20_m1', 'member');
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'PreviewDev', os_platform: 'windows' },
        });
        const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'preview_bot',
            handle: 'preview_bot',
            display_name: 'Preview Bot',
          },
        });

        // Set strict baseline grant allowing only owner
        await target.ownerClient.request('PUT', '/api/v1/permissions/grants', {
          body: {
            target_type: 'agent',
            target_id: agt.body.id,
            grants: [
              {
                subject_kind: 'user',
                subject_id: target.ownerUserId,
                resource_kind: 'agent',
                resource_id: agt.body.id,
                actions: ['invoke'],
                constraints: {},
              },
            ],
          },
        });

        // Preview NL grant for member (do NOT commit via PUT)
        const preview = await target.ownerClient.request('POST', '/api/v1/permissions/compile-nl', {
          body: {
            target_type: 'agent',
            target_id: agt.body.id,
            instruction: 'Allow member invoke agent',
          },
        });
        assertEqual(preview.status, 200, 'compile-nl succeeded');

        // Member is STILL blocked at runtime because PUT /permissions/grants was not called
        const blocked = await sendImMessage(ctx, target, {
          body: '@preview_bot run',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          token: member.token,
          deviceId: 'dev_f20_m1',
          expectError: true,
        });
        assertEqual(blocked.errorCode, 'forbidden', 'Member invoke blocked with forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T2-004',
      featureId: 20,
      tier: 2,
      name: 'Disabled agent state (agent_disabled) or unpermitted/denied action in grant blocks execution',
      tags: ['agents', 'permissions', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f20_m_dis', 'member');
        const dev = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'DisDev', os_platform: 'windows' },
        });
        const agt = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: dev.body.id,
            core_agent_slug: 'dis_bot',
            handle: 'dis_bot',
            display_name: 'Dis Bot',
          },
        });

        await target.ownerClient.request('PUT', '/api/v1/permissions/grants', {
          body: {
            target_type: 'agent',
            target_id: agt.body.id,
            grants: [
              {
                subject_kind: 'user',
                subject_id: target.ownerUserId,
                resource_kind: 'agent',
                resource_id: agt.body.id,
                actions: ['invoke'],
                constraints: {},
              },
              {
                subject_kind: 'agent',
                subject_id: agt.body.id,
                resource_kind: 'repo_workspace',
                resource_id: agt.body.id,
                actions: ['read_workspace'],
                constraints: { deny_actions: ['delete'] },
              },
            ],
          },
        });

        // Unauthorized caller -> 403 forbidden
        const unauthRes = await sendImMessage(ctx, target, {
          body: '@dis_bot unauthorized',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          token: member.token,
          deviceId: 'dev_f20_unauth',
          expectError: true,
        });
        assertEqual(unauthRes.errorCode, 'forbidden', 'Unauthorized caller gets forbidden');

        // Explicitly denied tool -> forbidden
        const denied = await sendImMessage(ctx, target, {
          body: '@dis_bot delete files',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          payloadJson: { requested_tool: 'delete' },
          expectError: true,
        });
        assertEqual(denied.errorCode, 'forbidden', 'Denied tool blocked with forbidden');

        // Tool absent from actions allowlist -> forbidden
        const ungranted = await sendImMessage(ctx, target, {
          body: '@dis_bot rm_rf',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          payloadJson: { requested_tool: 'rm_rf' },
          expectError: true,
        });
        assertEqual(ungranted.errorCode, 'forbidden', 'Tool outside grant actions allowlist blocked');

        // Disabled agent -> unified 409 agent_disabled across REST work item and WS @mention
        await target.ownerClient.request('PATCH', `/api/v1/agents/${agt.body.id}/card`, {
          body: { state: 'disabled' },
        });
        const disabledWork = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Disabled task', assignee_kind: 'agent', assignee_id: agt.body.id },
        });
        assertProblemDetails(disabledWork.status, disabledWork.body, 409, 'agent_disabled');

        const disabledWs = await sendImMessage(ctx, target, {
          body: '@dis_bot ping',
          mentions: [{ kind: 'agent', id: agt.body.id }],
          expectError: true,
        });
        assertEqual(disabledWs.errorCode, 'agent_disabled', 'Disabled agent WS mention returns agent_disabled');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F20-T2-005',
      featureId: 20,
      tier: 2,
      name: 'Empty instruction or unknown target_id on compile-nl / PUT grants rejected with 400/404',
      tags: ['permissions', 'nl_compiler', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const r1 = await target.ownerClient.request('POST', '/api/v1/permissions/compile-nl', {
          body: { target_type: 'agent', target_id: 'agt_missing', instruction: '' },
        });
        assertProblemDetails(r1.status, r1.body, 400, 'validation_error');

        const r2 = await target.ownerClient.request('POST', '/api/v1/permissions/compile-nl', {
          body: { target_type: 'agent', target_id: 'agt_missing', instruction: 'Allow read' },
        });
        assertProblemDetails(r2.status, r2.body, 404, 'agent_not_found');

        const r3 = await target.ownerClient.request('PUT', '/api/v1/permissions/grants', {
          body: { target_type: 'role_tag', target_id: 'rol_missing', grants: [] },
        });
        assertProblemDetails(r3.status, r3.body, 404, 'not_found');
      },
    }),
  );
}
