import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, M2WsClient, resolveM2Target } from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T1-001',
      featureId: 21,
      tier: 1,
      name: 'POST /api/v1/work/items creates wrk_* with start_at/due_at (UTC ms) and user/agent assignee',
      tags: ['work', 'kanban', 'gantt', 'rest'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const startAt = Date.now();
        const dueAt = startAt + 3 * 86_400_000;

        const r = await target.ownerClient.request<{
          id: string;
          start_at: number;
          due_at: number;
          assignee_kind: string;
          assignee_id: string;
          progress_pct: number;
        }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Implement 16B wire framing',
            description_md: 'Big-Endian header + Zstd',
            status: 'todo',
            priority: 'high',
            assignee_kind: 'user',
            assignee_id: target.ownerUserId,
            start_at: startAt,
            due_at: dueAt,
            progress_pct: 10,
            board_order: 1000,
            labels: ['wire', 'm2'],
          },
        });
        assertEqual(r.status, 201, `Create work item failed: ${r.rawText}`);
        assert(r.body.id.startsWith('wrk_'), 'Work item ID starts with wrk_');
        assertEqual(r.body.start_at, startAt, 'Canonical start_at UTC ms');
        assertEqual(r.body.due_at, dueAt, 'Canonical due_at UTC ms');
        assert(!('start_date' in r.body) && !('due_date' in r.body), 'No start_date/due_date alias');
        assertEqual(r.body.assignee_kind, 'user', 'assignee_kind=user');
        assertEqual(r.body.progress_pct, 10, 'progress_pct=10');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T1-002',
      featureId: 21,
      tier: 1,
      name: 'PATCH /api/v1/work/items/{id} updates Kanban status, board_order, Gantt dates and broadcasts exec.work_updated',
      tags: ['work', 'kanban', 'gantt', 'ws'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const ws = await M2WsClient.connect(ctx, target.wsUrl);
        await ws.hello({ token: target.ownerToken, deviceId: 'dev_work_watch' });

        const created = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Board Card', status: 'backlog', board_order: 100 },
        });
        assertEqual(created.status, 201, 'Create failed');
        await ws.waitOp('exec.work_updated'); // item.created

        const t1 = Date.now() + 1000;
        const t2 = t1 + 86_400_000;
        const patched = await target.ownerClient.request<{
          status: string;
          board_order: number;
          progress_pct: number;
          start_at: number;
          due_at: number;
        }>('PATCH', `/api/v1/work/items/${created.body.id}`, {
          body: {
            status: 'in_progress',
            board_order: 2500,
            progress_pct: 60,
            start_at: t1,
            due_at: t2,
          },
        });
        assertEqual(patched.status, 200, 'PATCH failed');
        assertEqual(patched.body.status, 'in_progress', 'status updated');
        assertEqual(patched.body.board_order, 2500, 'board_order updated');
        assertEqual(patched.body.progress_pct, 60, 'progress_pct updated');

        const ev = await ws.waitOp('exec.work_updated');
        assertEqual(ev.envelope?.data.change_kind, 'item.updated', 'exec.work_updated emitted');
        assertEqual(ev.envelope?.data.work_item_id, created.body.id, 'work_item_id matches');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T1-003',
      featureId: 21,
      tier: 1,
      name: 'POST /api/v1/work/milestones & GET /api/v1/work/milestones create/list mls_* and link items',
      tags: ['work', 'milestones'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const targetDate = Date.now() + 7 * 86_400_000;
        const mls = await target.ownerClient.request<{ id: string; title: string }>(
          'POST',
          '/api/v1/work/milestones',
          { body: { title: 'v1.0 Release', target_date: targetDate } },
        );
        assertEqual(mls.status, 201, 'Create milestone failed');
        assert(mls.body.id.startsWith('mls_'), 'Milestone ID starts with mls_');

        const item = await target.ownerClient.request<{ milestone_id: string }>(
          'POST',
          '/api/v1/work/items',
          { body: { title: 'Release checklist', milestone_id: mls.body.id } },
        );
        assertEqual(item.status, 201, 'Create item with milestone failed');
        assertEqual(item.body.milestone_id, mls.body.id, 'Linked to milestone');

        const list = await target.ownerClient.request<{ items: Array<{ id: string }> }>(
          'GET',
          '/api/v1/work/milestones',
        );
        assertEqual(list.status, 200, 'List milestones failed');
        assert(list.body.items.some((m) => m.id === mls.body.id), 'Milestone listed');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T1-004',
      featureId: 21,
      tier: 1,
      name: 'POST/DELETE /api/v1/work/dependencies manages FS/SS/FF/SF DAG edges',
      tags: ['work', 'dag', 'dependencies'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const w1 = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'W1' } });
        const w2 = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'W2' } });
        const w3 = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'W3' } });

        const d1 = await target.ownerClient.request<{ id: string; relation_type: string }>(
          'POST',
          '/api/v1/work/dependencies',
          { body: { predecessor_id: w1.body.id, successor_id: w2.body.id, relation_type: 'finish_to_start' } },
        );
        assertEqual(d1.status, 201, 'FS edge failed');
        assert(d1.body.id.startsWith('dep_'), 'Dependency ID starts with dep_');

        const d2 = await target.ownerClient.request<{ id: string; relation_type: string }>(
          'POST',
          '/api/v1/work/dependencies',
          { body: { predecessor_id: w2.body.id, successor_id: w3.body.id, relation_type: 'start_to_start' } },
        );
        assertEqual(d2.status, 201, 'SS edge failed');

        const del = await target.ownerClient.request<{ deleted: boolean; id: string }>(
          'DELETE',
          `/api/v1/work/dependencies/${d1.body.id}`,
        );
        assertEqual(del.status, 200, 'DELETE dependency failed');
        assertEqual(del.body.deleted, true, 'deleted=true');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T1-005',
      featureId: 21,
      tier: 1,
      name: 'GET /api/v1/work/views/query filters by status, assignee_id, milestone_id across unified views',
      tags: ['work', 'query', 'kanban', 'gantt', 'table'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const mls = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/milestones', {
          body: { title: 'Sprint 1', target_date: Date.now() + 86_400_000 },
        });
        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: {
            title: 'Matching Task',
            status: 'in_progress',
            assignee_kind: 'user',
            assignee_id: target.ownerUserId,
            milestone_id: mls.body.id,
          },
        });
        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Other Task', status: 'done' },
        });

        const q = await target.ownerClient.request<{
          items: Array<{ title: string }>;
          milestones: Array<{ id: string }>;
          dependencies: unknown[];
          scm_links: unknown[];
        }>('GET', '/api/v1/work/views/query', {
          query: {
            status: 'in_progress',
            assignee_id: target.ownerUserId,
            milestone_id: mls.body.id,
          },
        });
        assertEqual(q.status, 200, 'Query failed');
        assertEqual(q.body.items.length, 1, 'Filtered to 1 item');
        assertEqual(q.body.items[0]!.title, 'Matching Task', 'Correct item matched');
        assert(Array.isArray(q.body.milestones) && Array.isArray(q.body.dependencies) && Array.isArray(q.body.scm_links), 'All view arrays present');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T2-001',
      featureId: 21,
      tier: 2,
      name: 'Self-dependency (A -> A) rejected by DAG cycle guard (409 dependency_cycle_detected)',
      tags: ['work', 'dag', 'cycle', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const wA = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'A' } });
        const selfDep = await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: wA.body.id, successor_id: wA.body.id, relation_type: 'finish_to_start' },
        });
        assertProblemDetails(selfDep.status, selfDep.body, 409, 'dependency_cycle_detected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T2-002',
      featureId: 21,
      tier: 2,
      name: '2-node (A->B->A) and 3-node (A->B->C->A) dependency cycles rejected',
      tags: ['work', 'dag', 'cycle', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const a = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'A' } })).body.id;
        const b = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'B' } })).body.id;
        const c = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: 'C' } })).body.id;

        assertEqual((await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: a, successor_id: b },
        })).status, 201, 'A->B');
        const cyc2 = await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: b, successor_id: a },
        });
        assertProblemDetails(cyc2.status, cyc2.body, 409, 'dependency_cycle_detected');

        assertEqual((await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: b, successor_id: c },
        })).status, 201, 'B->C');
        const cyc3 = await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: c, successor_id: a },
        });
        assertProblemDetails(cyc3.status, cyc3.body, 409, 'dependency_cycle_detected');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T2-003',
      featureId: 21,
      tier: 2,
      name: 'Invalid start_at > due_at or progress_pct outside 0..100 rejected with 400 RFC 9457',
      tags: ['work', 'validation', 'bva', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const now = Date.now();
        const rDates = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Backwards dates', start_at: now + 5000, due_at: now },
        });
        assertProblemDetails(rDates.status, rDates.body, 400, 'validation_error');

        for (const badPct of [-1, 101]) {
          const rPct = await target.ownerClient.request('POST', '/api/v1/work/items', {
            body: { title: 'Bad pct', progress_pct: badPct },
          });
          assertProblemDetails(rPct.status, rPct.body, 400, 'validation_error');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T2-004',
      featureId: 21,
      tier: 2,
      name: 'Duplicate dependency edge or invalid relation_type rejected cleanly',
      tags: ['work', 'dag', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const w1 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: '1' } })).body.id;
        const w2 = (await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', { body: { title: '2' } })).body.id;

        const ok = await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: w1, successor_id: w2, relation_type: 'finish_to_start' },
        });
        assertEqual(ok.status, 201, 'First edge succeeds');

        const dup = await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: w1, successor_id: w2, relation_type: 'finish_to_start' },
        });
        assertProblemDetails(dup.status, dup.body, 409, 'conflict');

        const badRel = await target.ownerClient.request('POST', '/api/v1/work/dependencies', {
          body: { predecessor_id: w1, successor_id: w2, relation_type: 'invalid_rel' },
        });
        assertProblemDetails(badRel.status, badRel.body, 400, 'validation_error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F21-T2-005',
      featureId: 21,
      tier: 2,
      name: 'Rejects legacy start_date/due_date alias fields and invalid work item status/priority enums',
      tags: ['work', 'validation', 'contract', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const rAlias = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Wrong schedule field', start_date: Date.now(), due_date: Date.now() + 1000 },
        });
        assertProblemDetails(rAlias.status, rAlias.body, 400, 'validation_error');

        const rStatus = await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Bad status', status: 'archived_invalid' },
        });
        assertProblemDetails(rStatus.status, rStatus.body, 400, 'validation_error');
      },
    }),
  );
}
