import { generateEd25519KeyPair, signJwtEdDsa } from '../../src/helpers/ed25519.ts';
import { ChannelId, FrameFlags, FrameType } from '../../src/helpers/ws_frame.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  genClientId,
  M2WsClient,
  resolveM2Target,
  sendImMessage,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T1-001',
      featureId: 3,
      tier: 1,
      name: 'Valid ctrl.hello with ChannelTicket returns ACK ctrl.hello_ok with policy and user',
      tags: ['ws', 'auth', 'hello'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { ack, payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_hello_001',
          deviceRole: 'viewer',
          clientKind: 'desktop_aot',
        });
        assertEqual(ack.frame.frameType, FrameType.ACK, 'Must return ACK');
        assertEqual(ack.frame.flags & FrameFlags.ERROR, 0, 'Must not set ERROR flag');
        assertEqual(ack.envelope?.op, 'ctrl.hello_ok', 'op must be ctrl.hello_ok');
        const user = payload.user as Record<string, unknown>;
        assertEqual(user.id, target.ownerUserId, 'User ID matches ticket sub');
        assertEqual(payload.effective_role, 'owner', 'effective_role must be owner');
        assertEqual(payload.effective_device_role, 'viewer', 'effective_device_role must be viewer');
        assert(typeof payload.server_time === 'number' && payload.server_time > 0, 'server_time set');
        assert(Boolean(payload.quota_state && typeof payload.quota_state === 'object'), 'quota_state present');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T1-002',
      featureId: 3,
      tier: 1,
      name: 'Registered worker device connecting with device_role=worker retains worker role',
      tags: ['ws', 'auth', 'worker'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const devRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'Workstation-1', os_platform: 'windows' },
        });
        assertEqual(devRes.status, 201, `POST /devices failed: ${devRes.rawText}`);

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: devRes.body.id,
          deviceRole: 'worker',
        });
        assertEqual(payload.effective_device_role, 'worker', 'Registered device stays worker');
        assert(payload.downgrade_reason === undefined, 'No downgrade_reason expected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T1-003',
      featureId: 3,
      tier: 1,
      name: 'Viewer device (pwa_wasm) connects cleanly even when 3 worker slots are full',
      tags: ['ws', 'auth', 'viewer', 'quota'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        for (let i = 1; i <= 3; i++) {
          const r = await target.ownerClient.request('POST', '/api/v1/devices', {
            body: { display_name: `Worker-${i}`, os_platform: 'linux' },
          });
          assertEqual(r.status, 201, `Worker ${i} registration failed`);
        }

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_pwa_viewer',
          deviceRole: 'viewer',
          clientKind: 'pwa_wasm',
        });
        assertEqual(payload.effective_device_role, 'viewer', 'Viewer connects cleanly');
        assert(payload.downgrade_reason === undefined, 'Viewer is not downgraded');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T1-004',
      featureId: 3,
      tier: 1,
      name: 'Unregistered worker connecting when 3 workers exist downgrades to viewer (worker_quota_exceeded)',
      tags: ['ws', 'auth', 'worker', 'downgrade'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        for (let i = 1; i <= 3; i++) {
          const r = await target.ownerClient.request('POST', '/api/v1/devices', {
            body: { display_name: `Registered-${i}`, os_platform: 'windows' },
          });
          assertEqual(r.status, 201, `Seed worker ${i} failed`);
        }

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_unregistered_4th',
          deviceRole: 'worker',
        });
        assertEqual(payload.effective_device_role, 'viewer', '4th unregistered worker must downgrade');
        assertEqual(
          payload.downgrade_reason,
          'worker_quota_exceeded',
          'downgrade_reason must be worker_quota_exceeded',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T1-005',
      featureId: 3,
      tier: 1,
      name: 'ctrl.hello_ok returns accurate gaps[] and pending_exec_events for subscriptions',
      tags: ['ws', 'auth', 'gaps'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        await sendImMessage(ctx, target, { body: 'msg 1' });

        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const { payload } = await ws.hello({
          token: target.ownerToken,
          deviceId: 'dev_gap_check',
          subscriptions: [{ conversation_id: target.generalConversationId, after_seq: 0 }],
          execCursor: 0,
        });
        const gaps = payload.gaps as Array<{ conversation_id: string; server_last_seq: number; has_gap: boolean }>;
        assertEqual(gaps.length, 1, 'Expected 1 gap entry');
        assertEqual(gaps[0]!.conversation_id, target.generalConversationId, 'Gap conv id');
        assertEqual(gaps[0]!.server_last_seq, 1, 'server_last_seq should be 1');
        assertEqual(gaps[0]!.has_gap, true, 'has_gap should be true');
        assert(typeof payload.pending_exec_events === 'number', 'pending_exec_events is numeric');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T2-001',
      featureId: 3,
      tier: 2,
      name: 'WS connection sending no ctrl.hello within authTimeoutMs is forcibly closed',
      tags: ['ws', 'auth', 'timeout', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { authTimeoutMs: 150 });
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const closed = await ws.waitClose(2000);
        assertEqual(closed.code, 4001, 'Auth timeout must close with 4001');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T2-002',
      featureId: 3,
      tier: 2,
      name: 'Sending im.send or signal.typing before ctrl.hello is rejected as unauthenticated',
      tags: ['ws', 'auth', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const reqId = ws1.sendJson(
          ChannelId.IM,
          'im.send',
          {
            client_msg_id: genClientId('cmsg_'),
            conversation_id: target.generalConversationId,
            kind: 'text',
            body: 'sneaky unauth',
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws1.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Pre-auth im.send must fail');
        const closed = await ws1.waitClose(3000);
        assert(closed.code >= 4000 || closed.code === 1008, 'Must close unauthenticated socket');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T2-003',
      featureId: 3,
      tier: 2,
      name: 'ctrl.hello with tampered signature or unknown Ed25519 key is rejected',
      tags: ['ws', 'auth', 'jwt', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        // Tampered token
        const parts = target.ownerToken.split('.');
        const tampered = `${parts[0]}.${parts[1]}.AAAA${parts[2]!.slice(4)}`;
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const req1 = ws1.sendJson(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: tampered,
            client_kind: 'desktop_aot',
            device_id: 'dev_bad_sig',
            device_role: 'viewer',
            subscriptions: [],
            exec_cursor: 0,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack1 = await ws1.waitAck(req1);
        assert((ack1.frame.flags & FrameFlags.ERROR) !== 0, 'Tampered JWT must return ERROR ACK');
        await ws1.waitClose(3000);

        // Unknown signing key (works identically in mock and live mode)
        const rogueKp = generateEd25519KeyPair('rogue');
        const nowSec = Math.floor(Date.now() / 1000);
        const rogueJwt = signJwtEdDsa(
          {
            iss: target.url,
            sub: target.ownerUserId,
            aud: target.channelId,
            iat: nowSec,
            exp: nowSec + 300,
          },
          rogueKp.privateKeyPem,
          rogueKp.kid,
        );
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        const req2 = ws2.sendJson(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: rogueJwt,
            client_kind: 'desktop_aot',
            device_id: 'dev_rogue',
            device_role: 'viewer',
            subscriptions: [],
            exec_cursor: 0,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack2 = await ws2.waitAck(req2);
        assert((ack2.frame.flags & FrameFlags.ERROR) !== 0, 'Unknown-key JWT must return ERROR ACK');
        await ws2.waitClose(3000);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T2-004',
      featureId: 3,
      tier: 2,
      name: 'ctrl.hello with expired JWT or mismatched channel audience (aud) is rejected',
      tags: ['ws', 'auth', 'jwt', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        assert(target.mock, 'mock required for forged exp/aud JWT');

        const expiredToken = target.mintToken(target.ownerUserId, { expOffsetSec: -120 });
        const ws1 = await M2WsClient.connect(ctx, target.wsUrl);
        const r1 = ws1.sendJson(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: expiredToken,
            client_kind: 'desktop_aot',
            device_id: 'dev_exp',
            device_role: 'viewer',
            subscriptions: [],
            exec_cursor: 0,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack1 = await ws1.waitAck(r1);
        assert((ack1.frame.flags & FrameFlags.ERROR) !== 0, 'Expired JWT must error');
        await ws1.waitClose(3000);

        const wrongAudToken = target.mintToken(target.ownerUserId, { aud: 'chn_wrong_channel' });
        const ws2 = await M2WsClient.connect(ctx, target.wsUrl);
        const r2 = ws2.sendJson(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: wrongAudToken,
            client_kind: 'desktop_aot',
            device_id: 'dev_aud',
            device_role: 'viewer',
            subscriptions: [],
            exec_cursor: 0,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack2 = await ws2.waitAck(r2);
        assert((ack2.frame.flags & FrameFlags.ERROR) !== 0, 'Wrong aud JWT must error');
        await ws2.waitClose(3000);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F03-T2-005',
      featureId: 3,
      tier: 2,
      name: 'ctrl.hello with missing device_id or invalid client_kind is rejected cleanly',
      tags: ['ws', 'auth', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        const reqId = ws.sendJson(
          ChannelId.CTRL,
          'ctrl.hello',
          {
            token: target.ownerToken,
            client_kind: 'unknown_client',
            device_id: '',
            device_role: 'viewer',
            subscriptions: [],
            exec_cursor: 0,
          },
          { flags: FrameFlags.EXPECT_ACK },
        );
        const ack = await ws.waitAck(reqId);
        assert((ack.frame.flags & FrameFlags.ERROR) !== 0, 'Invalid ctrl.hello must return ERROR ACK');
        await ws.waitClose(3000);

        // Cross-user worker device impersonation & guest worker spoofing rejected (NEW-A2)
        const devRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: { display_name: 'OwnerProtectedWorker', os_platform: 'windows' },
        });
        assertEqual(devRes.status, 201, `Device create failed: ${devRes.rawText}`);

        const member = await target.seedMember('usr_f03_impersonator', 'member');
        // Member cannot hijack an existing owner dev_* via POST /api/v1/devices (NEW-B1)
        const hijackDevRes = await member.client.request<{ code?: string }>('POST', '/api/v1/devices', {
          body: {
            id: devRes.body.id,
            display_name: 'HijackedByMember',
            os_platform: 'linux',
          },
        });
        assertEqual(hijackDevRes.status, 409, 'Duplicate worker device ID registration must return 409 conflict');
        assertEqual(hijackDevRes.body?.code, 'conflict', 'Duplicate worker device ID error code must be conflict');

        const wsImp = await M2WsClient.connect(ctx, target.wsUrl);
        const impHello = await wsImp.hello({
          token: member.token,
          deviceId: devRes.body.id,
          deviceRole: 'worker',
        });
        assert((impHello.ack.frame.flags & FrameFlags.ERROR) !== 0, 'Cross-user worker impersonation must return ERROR ACK');
        assertEqual(impHello.payload.code, 'forbidden', 'Impersonation code must be forbidden');
        const impClosed = await wsImp.waitClose(3000);
        assertEqual(impClosed.code, 4003, 'Impersonation must close WS with 4003');

        const guest = await target.seedMember('usr_f03_guest_worker', 'guest');
        const wsGuest = await M2WsClient.connect(ctx, target.wsUrl);
        const guestHello = await wsGuest.hello({
          token: guest.token,
          deviceId: 'dev_guest_worker_spoof',
          deviceRole: 'worker',
        });
        assert((guestHello.ack.frame.flags & FrameFlags.ERROR) !== 0, 'Guest claiming worker role must return ERROR ACK');
        assertEqual(guestHello.payload.code, 'forbidden', 'Guest worker spoof code must be forbidden');
        const guestClosed = await wsGuest.waitClose(3000);
        assertEqual(guestClosed.code, 4003, 'Guest worker spoof must close WS with 4003');

        // Pre-binding an unregistered dev_* via ctrl.hello (worker) must NOT allow hijacking once owner registers it (NEW-C1)
        const preboundDevId = genClientId('dev_f03_prebound_');
        const wsPrebound = await M2WsClient.connect(ctx, target.wsUrl);
        const preboundHello = await wsPrebound.hello({
          token: member.token,
          deviceId: preboundDevId,
          deviceRole: 'worker',
        });
        assertEqual(preboundHello.ack.frame.flags & FrameFlags.ERROR, 0, 'Pre-bound unregistered ctrl.hello connects initially');

        const plannedDevRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/devices', {
          body: {
            id: preboundDevId,
            display_name: 'OwnerPlannedBox',
            os_platform: 'windows',
          },
        });
        assertEqual(plannedDevRes.status, 201, `Owner registering pre-bound device failed: ${plannedDevRes.rawText}`);

        const preboundClosed = await wsPrebound.waitClose(3000);
        assertEqual(preboundClosed.code, 4003, 'Pre-bound non-owner WS must be evicted with 4003 upon owner registration');

        const agtRes = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/agents', {
          body: {
            worker_device_id: preboundDevId,
            core_agent_slug: 'f03_planned_agt',
            handle: 'f03_planned_agt',
            display_name: 'Planned Agent',
          },
        });
        assertEqual(agtRes.status, 201, `Agent creation on preboundDevId failed: ${agtRes.rawText}`);

        const ownerWorkerWs = await M2WsClient.connect(ctx, target.wsUrl);
        const ownerWorkerHello = await ownerWorkerWs.hello({
          token: target.ownerToken,
          deviceId: preboundDevId,
          deviceRole: 'worker',
        });
        assertEqual(ownerWorkerHello.payload.effective_device_role, 'worker', 'Owner worker retains worker role');

        const workRes = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Prebound Hijack Guard Task', assignee_kind: 'agent', assignee_id: agtRes.body.id },
        });
        assertEqual(workRes.status, 201, 'Work item assign failed');
        const ownerAssign = await ownerWorkerWs.waitOp('exec.task_assign');
        assert(Boolean(ownerAssign.envelope?.data.execution_id), 'Owner worker receives exec.task_assign');
        await wsPrebound.expectNoFrame((m) => m.envelope?.op === 'exec.task_assign', 50);

        const wsRetry = await M2WsClient.connect(ctx, target.wsUrl);
        const retryHello = await wsRetry.hello({
          token: member.token,
          deviceId: preboundDevId,
          deviceRole: 'worker',
        });
        assert((retryHello.ack.frame.flags & FrameFlags.ERROR) !== 0, 'Non-owner reconnect on registered preboundDevId must error');
        assertEqual(retryHello.payload.code, 'forbidden', 'Non-owner reconnect code must be forbidden');
        const retryClosed = await wsRetry.waitClose(3000);
        assertEqual(retryClosed.code, 4003, 'Non-owner reconnect must close with 4003');

        // Deleting a worker device cancels/invalidates its executions & outbox and blocks non-owner impersonation or same-ID re-registration hijack (NEW-D1)
        const assignData = ownerAssign.envelope?.data ?? {};
        const origExecId = String(assignData.execution_id);
        const origLeaseId = String(assignData.lease_id);
        const origLeaseToken = String(assignData.lease_token);

        const delDevRes = await target.ownerClient.request('DELETE', `/api/v1/devices/${preboundDevId}`);
        assertEqual(delDevRes.status, 200, `DELETE /devices failed: ${delDevRes.rawText}`);
        const ownerDelClosed = await ownerWorkerWs.waitClose(3000);
        assertEqual(ownerDelClosed.code, 4003, 'DELETE /devices must evict active owner worker WS with 4003');

        // Path A: Non-owner connects with deleted (unregistered) device_id and exec_cursor=0
        const wsUnregAfterDel = await M2WsClient.connect(ctx, target.wsUrl);
        const unregDelHello = await wsUnregAfterDel.hello({
          token: member.token,
          deviceId: preboundDevId,
          deviceRole: 'worker',
          execCursor: 0,
        });
        assertEqual(unregDelHello.ack.frame.flags & FrameFlags.ERROR, 0, 'Unregistered deleted device_id ctrl.hello connects');
        await wsUnregAfterDel.expectNoFrame((m) => m.envelope?.op === 'exec.task_assign', 150);

        const unregRenewAck = await wsUnregAfterDel.waitAck(
          wsUnregAfterDel.sendJson(
            ChannelId.EXEC,
            'exec.lease_renew',
            { execution_id: origExecId, lease_id: origLeaseId, lease_token: origLeaseToken, phase: 'executing' },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assert((unregRenewAck.frame.flags & FrameFlags.ERROR) !== 0, 'Unregistered deleted-device worker cannot renew prior exec lease');
        assertEqual(unregRenewAck.envelope?.data.code, 'forbidden', 'Unregistered deleted-device renew code must be forbidden');

        const unregFinAck = await wsUnregAfterDel.waitAck(
          wsUnregAfterDel.sendJson(
            ChannelId.EXEC,
            'exec.task_finished',
            { execution_id: origExecId, status: 'completed', result_summary_md: 'forged by unreg member' },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assert((unregFinAck.frame.flags & FrameFlags.ERROR) !== 0, 'Unregistered deleted-device worker cannot finish prior exec');
        assertEqual(unregFinAck.envelope?.data.code, 'forbidden', 'Unregistered deleted-device finish code must be forbidden');

        // Path B: Non-owner re-registers the deleted device_id and replays exec_cursor=0
        const reregRes = await member.client.request<{ id: string }>('POST', '/api/v1/devices', {
          body: {
            id: preboundDevId,
            display_name: 'MemberReclaimedWorker',
            os_platform: 'linux',
          },
        });
        assertEqual(reregRes.status, 201, `Member re-registering deleted device_id failed: ${reregRes.rawText}`);

        const wsReregAfterDel = await M2WsClient.connect(ctx, target.wsUrl);
        const reregHello = await wsReregAfterDel.hello({
          token: member.token,
          deviceId: preboundDevId,
          deviceRole: 'worker',
          execCursor: 0,
        });
        assertEqual(reregHello.ack.frame.flags & FrameFlags.ERROR, 0, 'Re-registered device_id ctrl.hello connects as member worker');
        await wsReregAfterDel.expectNoFrame((m) => m.envelope?.op === 'exec.task_assign', 150);

        const reregRenewAck = await wsReregAfterDel.waitAck(
          wsReregAfterDel.sendJson(
            ChannelId.EXEC,
            'exec.lease_renew',
            { execution_id: origExecId, lease_id: origLeaseId, lease_token: origLeaseToken, phase: 'executing' },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assert((reregRenewAck.frame.flags & FrameFlags.ERROR) !== 0, 'Re-registered non-owner worker cannot renew prior owner exec');
        assert(
          reregRenewAck.envelope?.data.code === 'forbidden' || reregRenewAck.envelope?.data.code === 'conflict',
          `Re-registered renew error code must be forbidden/conflict, got ${String(reregRenewAck.envelope?.data.code)}`,
        );

        const reregFinAck = await wsReregAfterDel.waitAck(
          wsReregAfterDel.sendJson(
            ChannelId.EXEC,
            'exec.task_finished',
            { execution_id: origExecId, status: 'completed', result_summary_md: 'forged by rereg member' },
            { flags: FrameFlags.EXPECT_ACK },
          ),
        );
        assert((reregFinAck.frame.flags & FrameFlags.ERROR) !== 0, 'Re-registered non-owner worker cannot finish prior owner exec');
        assert(
          reregFinAck.envelope?.data.code === 'forbidden' || reregFinAck.envelope?.data.code === 'conflict',
          `Re-registered finish error code must be forbidden/conflict, got ${String(reregFinAck.envelope?.data.code)}`,
        );

        // Future tasks on the owner's agent bound to deleted/reclaimed devId must also be rejected (409 device_not_registered)
        const futureWorkRes = await target.ownerClient.request<{ code?: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Post-Delete Hijack Check', assignee_kind: 'agent', assignee_id: agtRes.body.id },
        });
        assertEqual(futureWorkRes.status, 409, 'Task assignment to agent with deleted/reclaimed device must return 409');
        assertEqual(futureWorkRes.body?.code, 'device_not_registered', 'Error code must be device_not_registered');
      },
    }),
  );
}
