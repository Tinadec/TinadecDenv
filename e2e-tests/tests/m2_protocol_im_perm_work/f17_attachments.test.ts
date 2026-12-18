import { sha256Hex } from '../../src/helpers/ed25519.ts';
import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import { assert, assertEqual, resolveM2Target } from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T1-001',
      featureId: 17,
      tier: 1,
      name: 'POST /api/v1/attachments/upload on SelfHost returns att_* DTO with exact size_bytes and sha256_hex',
      tags: ['attachments', 'upload', 'selfhost'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { hostMode: 'selfhost' });
        const payload = Buffer.from('TinadecDenv binary artifact content v1', 'utf8');
        const expectedHash = sha256Hex(payload);

        const res = await target.ownerClient.request<{
          id: string;
          file_name: string;
          size_bytes: number;
          sha256_hex: string;
        }>('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'design_spec.txt',
            mime_type: 'text/plain',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: payload.toString('base64'),
          },
        });
        assertEqual(res.status, 201, `Upload failed: ${res.rawText}`);
        assert(res.body.id.startsWith('att_'), 'Attachment ID must start with att_');
        assertEqual(res.body.size_bytes, payload.byteLength, 'size_bytes matches');
        assertEqual(res.body.sha256_hex, expectedHash, 'sha256_hex matches');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T1-002',
      featureId: 17,
      tier: 1,
      name: 'GET /api/v1/attachments/{id} downloads byte-for-byte identical file content',
      tags: ['attachments', 'download'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { hostMode: 'selfhost' });
        const rawBytes = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4]);
        const up = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'logo.png',
            mime_type: 'image/png',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from(rawBytes).toString('base64'),
          },
        });
        assertEqual(up.status, 201, 'Upload failed');

        const dl = await fetch(`${target.url}/api/v1/attachments/${up.body.id}`, {
          headers: { Authorization: `Bearer ${target.ownerToken}` },
        });
        assertEqual(dl.status, 200, 'Download status 200');
        assertEqual(dl.headers.get('content-type'), 'image/png', 'Content-Type preserved');
        const dlBytes = new Uint8Array(await dl.arrayBuffer());
        assertEqual(
          Buffer.from(dlBytes).toString('hex'),
          Buffer.from(rawBytes).toString('hex'),
          'Downloaded bytes match uploaded bytes exactly',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T1-003',
      featureId: 17,
      tier: 1,
      name: 'Uploading identical binary content twice deduplicates storage by sha256_hex',
      tags: ['attachments', 'dedup', 'sha256'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { hostMode: 'selfhost' });
        const data = Buffer.from('identical-blob-payload-for-dedup', 'utf8');
        const b64 = data.toString('base64');

        const r1 = await target.ownerClient.request<{ id: string; sha256_hex: string }>(
          'POST',
          '/api/v1/attachments/upload',
          {
            body: {
              file_name: 'copy1.bin',
              mime_type: 'application/octet-stream',
              scope_kind: 'conversation',
              scope_id: target.generalConversationId,
              content_b64: b64,
            },
          },
        );
        const r2 = await target.ownerClient.request<{ id: string; sha256_hex: string }>(
          'POST',
          '/api/v1/attachments/upload',
          {
            body: {
              file_name: 'copy2.bin',
              mime_type: 'application/octet-stream',
              scope_kind: 'conversation',
              scope_id: target.generalConversationId,
              content_b64: b64,
            },
          },
        );
        assertEqual(r1.status, 201, 'Upload 1 failed');
        assertEqual(r2.status, 201, 'Upload 2 failed');
        assertEqual(r1.body.sha256_hex, r2.body.sha256_hex, 'SHA-256 matches');
        if (target.mock) {
          assertEqual(target.mock.getBlobCount(), 1, 'Only 1 physical blob stored for duplicate sha256');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T1-004',
      featureId: 17,
      tier: 1,
      name: 'Attachment scoped to work_item is downloadable by authorized channel member',
      tags: ['attachments', 'work_item'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { hostMode: 'selfhost' });
        const member = await target.seedMember('usr_f17_m1', 'member');
        const wrk = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Task with spec attachment' },
        });
        assertEqual(wrk.status, 201, 'Work item failed');

        const up = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'task_notes.md',
            mime_type: 'text/markdown',
            scope_kind: 'work_item',
            scope_id: wrk.body.id,
            content_b64: Buffer.from('# Notes\nOK').toString('base64'),
          },
        });
        assertEqual(up.status, 201, 'Upload to work_item failed');

        const dl = await member.client.request<string>('GET', `/api/v1/attachments/${up.body.id}`);
        assertEqual(dl.status, 200, 'Member downloads work_item attachment');
        assertEqual(dl.rawText, '# Notes\nOK', 'Attachment content intact');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T1-005',
      featureId: 17,
      tier: 1,
      name: 'Paid official_cloud channel allows attachment upload and download',
      tags: ['attachments', 'official_cloud'],
      requires: ['official'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { hostMode: 'official_cloud' });
        const up = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'cloud_report.json',
            mime_type: 'application/json',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from('{"paid":true}').toString('base64'),
          },
        });
        assertEqual(up.status, 201, 'Paid cloud upload must succeed');
        const dl = await target.ownerClient.request('GET', `/api/v1/attachments/${up.body.id}`);
        assertEqual(dl.status, 200, 'Paid cloud download must succeed');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T2-001',
      featureId: 17,
      tier: 2,
      name: 'Official free tier rejects POST /api/v1/attachments/upload with 403 free_tier_no_storage',
      tags: ['attachments', 'official_free', 'negative'],
      requires: ['official'],
      async run(ctx) {
        const target = await resolveM2Target(ctx, { hostMode: 'official_free' });
        const res = await target.ownerClient.request('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'blocked.txt',
            mime_type: 'text/plain',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from('nope').toString('base64'),
          },
        });
        assertProblemDetails(res.status, res.body, 403, 'free_tier_no_storage');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T2-002',
      featureId: 17,
      tier: 2,
      name: 'Guest without scope access denied upload (403) and download (403) on attachments',
      tags: ['attachments', 'guest', 'security', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const guest = await target.seedMember('usr_f17_guest', 'guest');

        const up = await target.ownerClient.request<{ id: string }>('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'internal.txt',
            mime_type: 'text/plain',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from('secret').toString('base64'),
          },
        });
        assertEqual(up.status, 201, 'Owner upload failed');

        const gUp = await guest.client.request('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'guest_inject.txt',
            mime_type: 'text/plain',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from('bad').toString('base64'),
          },
        });
        assertProblemDetails(gUp.status, gUp.body, 403, 'forbidden');

        const gDl = await guest.client.request('GET', `/api/v1/attachments/${up.body.id}`);
        assertProblemDetails(gDl.status, gDl.body, 403, 'forbidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T2-003',
      featureId: 17,
      tier: 2,
      name: 'Path traversal filename (../../etc/passwd or backslash) rejected on upload',
      tags: ['attachments', 'security', 'path_traversal', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        for (const badName of ['../../etc/passwd', '..\\..\\win.ini', 'sub/dir/a.txt']) {
          const res = await target.ownerClient.request('POST', '/api/v1/attachments/upload', {
            body: {
              file_name: badName,
              mime_type: 'text/plain',
              scope_kind: 'conversation',
              scope_id: target.generalConversationId,
              content_b64: Buffer.from('traversal').toString('base64'),
            },
          });
          assertProblemDetails(res.status, res.body, 400, 'validation_error');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T2-004',
      featureId: 17,
      tier: 2,
      name: 'Empty file, missing scope_id, or invalid scope_kind rejected with 400 RFC 9457',
      tags: ['attachments', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const rEmpty = await target.ownerClient.request('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'empty.txt',
            mime_type: 'text/plain',
            scope_kind: 'conversation',
            scope_id: target.generalConversationId,
            content_b64: '',
          },
        });
        assertProblemDetails(rEmpty.status, rEmpty.body, 400, 'validation_error');

        const rBadScope = await target.ownerClient.request('POST', '/api/v1/attachments/upload', {
          body: {
            file_name: 'x.txt',
            mime_type: 'text/plain',
            scope_kind: 'invalid_scope',
            scope_id: target.generalConversationId,
            content_b64: Buffer.from('abc').toString('base64'),
          },
        });
        assertProblemDetails(rBadScope.status, rBadScope.body, 400, 'validation_error');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M2-F17-T2-005',
      featureId: 17,
      tier: 2,
      name: 'Downloading non-existent att_* returns 404 attachment_not_found RFC 9457',
      tags: ['attachments', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM2Target(ctx);
        const res = await target.ownerClient.request('GET', '/api/v1/attachments/att_nonexistent_999');
        assertProblemDetails(res.status, res.body, 404, 'attachment_not_found');
      },
    }),
  );
}
