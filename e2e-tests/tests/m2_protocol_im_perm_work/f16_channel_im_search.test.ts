import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  resolveM2Target,
  sendImMessage,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T1-001',
      featureId: 16,
      tier: 1,
      name: 'Create group, announcement, agent_dm, and member_dm conversations (cnv_*) and list sorted',
      tags: ['im', 'conversations', 'rest'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const kinds = ['group', 'announcement', 'agent_dm', 'member_dm'] as const;
        const createdIds: string[] = [];

        for (const k of kinds) {
          const res = await target.ownerClient.request<{ id: string; kind: string }>(
            'POST',
            '/api/v1/conversations',
            { body: { kind: k, title: `conv-${k}` } },
          );
          assertEqual(res.status, 201, `Create ${k} failed: ${res.rawText}`);
          assert(res.body.id.startsWith('cnv_'), 'Conversation ID must start with cnv_');
          assertEqual(res.body.kind, k, 'Kind preserved');
          createdIds.push(res.body.id);
        }

        // Post message in the first created conversation to bump its activity to top
        await sendImMessage(ctx, target, { conversationId: createdIds[0], body: 'latest activity' });

        const list = await target.ownerClient.request<{ items: Array<{ id: string }> }>(
          'GET',
          '/api/v1/conversations',
        );
        assertEqual(list.status, 200, 'List conversations failed');
        assert(list.body.items.length >= 5, 'Should include #general + 4 created conversations');
        assertEqual(list.body.items[0]!.id, createdIds[0], 'Most recently active conversation sorted first');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T1-002',
      featureId: 16,
      tier: 1,
      name: 'Thread replies and linked work items returned by GET /conversations/{id}/threads/{rootMsgId}',
      tags: ['im', 'threads', 'rest'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;

        const root = await sendImMessage(ctx, target, {
          conversationId: convId,
          body: 'Root discussion topic',
        });

        for (let i = 1; i <= 2; i++) {
          await sendImMessage(ctx, target, {
            conversationId: convId,
            body: `Thread reply ${i}`,
            threadRootId: root.messageId,
            replyToId: root.messageId,
          });
        }

        const wrk = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: {
            title: 'Follow-up thread task',
            source_conversation_id: convId,
            source_message_ids: [root.messageId],
          },
        });
        assertEqual(wrk.status, 201, 'Linked work item failed');

        const thread = await target.ownerClient.request<{
          root_message: { id: string };
          replies: Array<{ body_text: string }>;
          linked_work_items: Array<{ id: string }>;
          has_more: boolean;
        }>('GET', `/api/v1/conversations/${convId}/threads/${root.messageId}`);
        assertEqual(thread.status, 200, 'GET thread failed');
        assertEqual(thread.body.root_message.id, root.messageId, 'root_message matches');
        assert(thread.body.replies.length >= 2, 'Replies present');
        assert(
          thread.body.linked_work_items.some((w) => w.id === wrk.body.id),
          'Linked work item included in ThreadResponse',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T1-003',
      featureId: 16,
      tier: 1,
      name: 'GET /api/v1/search?q=...&scope=messages finds matching messages (FTS semantics)',
      tags: ['im', 'search', 'fts'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const convId = target.generalConversationId;
        await sendImMessage(ctx, target, {
          conversationId: convId,
          body: 'Deploy kubernetes ingress controller',
        });
        await sendImMessage(ctx, target, {
          conversationId: convId,
          body: 'Lunch menu tacos',
        });

        const search = await target.ownerClient.request<{ messages?: Array<{ body_text: string }> }>(
          'GET',
          '/api/v1/search',
          { query: { q: 'kubernetes', scope: 'messages' } },
        );
        assertEqual(search.status, 200, 'Search messages failed');
        assertEqual(search.body.messages?.length, 1, 'Exactly 1 message matches');
        assert(search.body.messages![0]!.body_text.includes('kubernetes'), 'Matched body contains keyword');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T1-004',
      featureId: 16,
      tier: 1,
      name: 'GET /api/v1/search supports scope=work and scope=files',
      tags: ['search', 'work', 'files'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Refactor telemetry pipeline', description_md: 'Otel trace exporter' },
        });
        await target.ownerClient.request('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'telemetry_diagram.svg',
            mime_type: 'image/svg+xml',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from('<svg/>').toString('base64'),
          },
        });

        const workHit = await target.ownerClient.request<{ work_items?: Array<{ title: string }> }>(
          'GET',
          '/api/v1/search',
          { query: { q: 'telemetry', scope: 'work' } },
        );
        assertEqual(workHit.status, 200, 'Search work failed');
        assertEqual(workHit.body.work_items?.length, 1, '1 work item hit');

        const fileHit = await target.ownerClient.request<{ files?: Array<{ file_name: string }> }>(
          'GET',
          '/api/v1/search',
          { query: { q: 'telemetry', scope: 'files' } },
        );
        assertEqual(fileHit.status, 200, 'Search files failed');
        assertEqual(fileHit.body.files?.length, 1, '1 file hit');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T1-005',
      featureId: 16,
      tier: 1,
      name: 'GET /conversations exposes accurate last_seq, read_seq, mention_unread, and last_preview_text',
      tags: ['im', 'conversations', 'unread'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f16_m1', 'member');
        const convId = target.generalConversationId;

        await sendImMessage(ctx, target, {
          conversationId: convId,
          body: 'Hey @m1 check this PR',
          mentions: [{ kind: 'user', id: member.userId }],
        });

        const list = await member.client.request<{
          items: Array<{
            id: string;
            last_seq: number;
            read_seq: number;
            mention_unread: number;
            last_preview_text?: string;
          }>;
        }>('GET', '/api/v1/conversations');
        assertEqual(list.status, 200, 'List conversations failed');
        const gen = list.body.items.find((c) => c.id === convId);
        assert(gen !== undefined, 'General conversation visible to member');
        assertEqual(gen.last_seq, 1, 'last_seq=1');
        assertEqual(gen.read_seq, 0, 'read_seq=0 before read_ack');
        assertEqual(gen.mention_unread, 1, 'mention_unread=1');
        assertEqual(gen.last_preview_text, 'Hey @m1 check this PR', 'last_preview_text matches');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T2-001',
      featureId: 16,
      tier: 2,
      name: 'POST /conversations with empty title or invalid kind returns 400 RFC 9457',
      tags: ['im', 'conversations', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const r1 = await target.ownerClient.request('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: '   ' },
        });
        assertProblemDetails(r1.status, r1.body, 400, 'validation_error');

        const r2 = await target.ownerClient.request('POST', '/api/v1/conversations', {
          body: { kind: 'invalid_kind', title: 'Valid' },
        });
        assertProblemDetails(r2.status, r2.body, 400, 'validation_error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T2-002',
      featureId: 16,
      tier: 2,
      name: 'GET /threads/{rootMsgId} for missing root or wrong conversation returns 404 RFC 9457',
      tags: ['im', 'threads', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const r1 = await target.ownerClient.request(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/threads/msg_nonexistent`,
        );
        assertProblemDetails(r1.status, r1.body, 404, 'message_not_found');

        const conv2 = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Other Conv' },
        });
        const msgInGen = await sendImMessage(ctx, target, {
          conversationId: target.generalConversationId,
          body: 'wrong conv root',
        });
        const r2 = await target.ownerClient.request(
          'GET',
          `/api/v1/conversations/${conv2.body.id}/threads/${msgInGen.messageId}`,
        );
        assertProblemDetails(r2.status, r2.body, 404, 'message_not_found');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T2-003',
      featureId: 16,
      tier: 2,
      name: 'GET /api/v1/search with empty q or invalid scope returns 400 RFC 9457',
      tags: ['search', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const r1 = await target.ownerClient.request('GET', '/api/v1/search', {
          query: { q: '', scope: 'messages' },
        });
        assertProblemDetails(r1.status, r1.body, 400, 'validation_error');

        const r2 = await target.ownerClient.request('GET', '/api/v1/search', {
          query: { q: 'hello', scope: 'users_invalid' },
        });
        assertProblemDetails(r2.status, r2.body, 400, 'validation_error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T2-004',
      featureId: 16,
      tier: 2,
      name: 'GET /search filters out unwhitelisted messages/work/files for zero-vis guest',
      tags: ['search', 'guest', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f16_guest', 'guest');
        const secretConv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Internal Secret' },
        });
        await sendImMessage(ctx, target, {
          conversationId: secretConv.body.id,
          body: 'Project Phoenix launch code',
        });
        await target.ownerClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Project Phoenix secret task' },
        });

        const sMsg = await guest.client.request<{ messages?: unknown[] }>('GET', '/api/v1/search', {
          query: { q: 'Phoenix', scope: 'messages' },
        });
        assertEqual(sMsg.status, 200, 'Search returns 200');
        assertEqual(sMsg.body.messages?.length ?? 0, 0, 'Guest sees 0 unwhitelisted messages');

        const sWork = await guest.client.request<{ work_items?: unknown[] }>('GET', '/api/v1/search', {
          query: { q: 'Phoenix', scope: 'work' },
        });
        assertEqual(sWork.body.work_items?.length ?? 0, 0, 'Guest sees 0 unwhitelisted work items');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F16-T2-005',
      featureId: 16,
      tier: 2,
      name: 'Non-member or guest reading members/private conversation gets 403 RFC 9457',
      tags: ['im', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const member = await target.seedMember('usr_f16_m2', 'member');
        const guest = await target.seedMember('usr_f16_g2', 'guest');

        const priv = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/conversations', {
          body: { kind: 'group', title: 'Exec Private', visibility: 'private' },
        });
        assertEqual(priv.status, 201, 'Create private conv failed');

        const rMem = await member.client.request('GET', `/api/v1/conversations/${priv.body.id}/messages`);
        assertProblemDetails(rMem.status, rMem.body, 403, 'forbidden');

        const rGuest = await guest.client.request(
          'GET',
          `/api/v1/conversations/${target.generalConversationId}/messages`,
        );
        assertProblemDetails(rGuest.status, rGuest.body, 403, 'forbidden');
      },
    }),
  );
}
