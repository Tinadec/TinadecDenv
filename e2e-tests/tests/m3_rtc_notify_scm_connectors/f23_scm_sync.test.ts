import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  bootstrapM3Channel,
  requireMockHarness,
  resolveM3ChannelTarget,
  signGiteeWebhookHmac,
  signGithubWebhook,
} from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T1-001',
      featureId: 23,
      tier: 1,
      name: 'POST /api/v1/scm/connections seals access_token via AES-256-GCM and redacts secrets',
      tags: ['scm', 'aes-gcm', 'github', 'gitee', 'gitlab'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const rawPat = 'ghp_super_secret_token_value_12345';

        const createRes = await boot.ownerClient.request<{
          connection: Record<string, unknown>;
          webhook_url: string;
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: `${target.url}/mock-ext/scm/github`,
            repo_full_name: 'Tinadec/TinadecOffice',
            access_token: rawPat,
            sync_issues: true,
            sync_prs: true,
          },
        });
        assertEqual(createRes.status, 201, `Create SCM connection failed: ${createRes.rawText}`);
        const conn = createRes.body.connection;
        assert(String(conn.id).startsWith('scm_'), `Expected scm_ prefix, got ${String(conn.id)}`);
        assertEqual(conn.channel_id, boot.channelId, 'channel_id mismatch');
        assertEqual(conn.provider, 'github', 'provider mismatch');
        assert(
          createRes.body.webhook_url.includes(`/api/v1/webhooks/scm/github/${String(conn.id)}`),
          `Unexpected webhook_url: ${createRes.body.webhook_url}`,
        );
        assert(createRes.body.webhook_secret.length >= 16, 'Expected generated webhook_secret');
        assert(!('access_token' in conn), 'access_token must never appear in ScmConnectionDto');
        assert(!('access_token_enc' in conn), 'access_token_enc must never appear in DTO');
        assert(!('webhook_secret' in conn), 'webhook_secret must not appear inside connection DTO');
        assert(!createRes.rawText.includes(rawPat), 'Plaintext access_token leaked in HTTP response');

        const harness = requireMockHarness(
          target,
          'selfhost',
          'Live DB inspection for access_token_enc requires direct DB access',
        );
        const audit = harness.inspectEncryptedSecrets(boot.channelId);
        assertEqual(audit.scm_connections.length, 1, 'Expected 1 stored scm_connection');
        const sealed = audit.scm_connections[0]!.access_token_enc;
        assert(sealed.startsWith('enc_v1:'), `Expected enc_v1 AES-GCM format, got ${sealed}`);
        assert(!sealed.includes(rawPat), 'Ciphertext must not contain plaintext token');
        assertEqual(harness.openSecretForTest(sealed), rawPat, 'AES-GCM roundtrip decryption failed');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T1-002',
      featureId: 23,
      tier: 1,
      name: 'POST /api/v1/work/items with create_scm_issue=true creates remote issue and scm_work_links',
      tags: ['scm', 'work', 'outbound'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const pat = 'ghp_outbound_create_999';

        const connRes = await boot.ownerClient.request<{
          connection: { id: string };
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: `${target.url}/mock-ext/scm/github`,
            repo_full_name: 'Tinadec/TinadecDenv',
            access_token: pat,
          },
        });
        assertEqual(connRes.status, 201, 'SCM connection failed');
        const scmId = connRes.body.connection.id;

        const wiRes = await boot.ownerClient.request<{ id: string; status: string }>(
          'POST',
          '/api/v1/work/items',
          {
            body: {
              title: 'Implement binary framing',
              description_md: 'Sync with GitHub issue',
              create_scm_issue: true,
              scm_connection_id: scmId,
              source_conversation_id: boot.conversationId,
            },
          },
        );
        assertEqual(wiRes.status, 201, `Work item create failed: ${wiRes.rawText}`);
        assert(wiRes.body.id.startsWith('wrk_'), 'Expected wrk_ ID');

        const viewsRes = await boot.ownerClient.request<{
          items: Array<{ id: string }>;
          scm_links: Array<{
            id: string;
            work_item_id: string;
            scm_connection_id: string;
            link_kind: string;
            external_state: string;
            external_number: number;
          }>;
        }>('GET', '/api/v1/work/views/query');
        assertEqual(viewsRes.status, 200, 'work/views/query failed');
        assertEqual(viewsRes.body.scm_links.length, 1, 'Expected 1 scm_work_link');
        const link = viewsRes.body.scm_links[0]!;
        assert(link.id.startsWith('swl_'), 'Expected swl_ prefix');
        assertEqual(link.work_item_id, wiRes.body.id, 'work_item_id mismatch');
        assertEqual(link.scm_connection_id, scmId, 'scm_connection_id mismatch');
        assertEqual(link.link_kind, 'issue', 'link_kind mismatch');
        assertEqual(link.external_state, 'open', 'external_state mismatch');

        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound SCM mock trace');
        assertEqual(harness.outboundScmCalls.length, 1, 'Expected 1 outbound SCM call');
        assertEqual(
          harness.outboundScmCalls[0]!.authHeader,
          `Bearer ${pat}`,
          'Expected decrypted Bearer token on outbound SCM API call',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T1-003',
      featureId: 23,
      tier: 1,
      name: 'Signed GitHub pull_request webhook transitions opened -> in_review and merged -> done',
      tags: ['scm', 'github', 'webhook', 'hmac'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const connRes = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/TinadecOffice',
            access_token: 'ghp_pr_sync',
          },
        });
        assertEqual(connRes.status, 201, 'SCM connection failed');
        const scmId = connRes.body.connection.id;
        const secret = connRes.body.webhook_secret;

        const wiRes = await boot.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'PR linked work item', source_conversation_id: boot.conversationId },
        });
        assertEqual(wiRes.status, 201, 'Work item create failed');
        const wrkId = wiRes.body.id;

        const openBody = JSON.stringify({
          action: 'opened',
          pull_request: {
            number: 42,
            title: `feat: sync ${wrkId}`,
            body: `Closes ${wrkId}`,
            html_url: 'https://github.com/Tinadec/TinadecOffice/pull/42',
            merged: false,
          },
        });
        const openRes = await target.client.request<{ accepted: boolean; processed_events: number }>(
          'POST',
          `/api/v1/webhooks/scm/github/${scmId}`,
          {
            rawBody: openBody,
            headers: {
              'Content-Type': 'application/json',
              'X-GitHub-Event': 'pull_request',
              'X-GitHub-Delivery': 'deliv_pr_open_1',
              'X-Hub-Signature-256': signGithubWebhook(secret, openBody),
            },
          },
        );
        assertEqual(openRes.status, 200, `Webhook open failed: ${openRes.rawText}`);
        assertEqual(openRes.body.accepted, true, 'Expected accepted=true');
        assertEqual(openRes.body.processed_events, 1, 'Expected 1 processed event');

        const midViews = await boot.ownerClient.request<{
          items: Array<{ id: string; status: string }>;
          scm_links: Array<{ external_state: string; external_number: number }>;
        }>('GET', '/api/v1/work/views/query');
        assertEqual(
          midViews.body.items.find((i) => i.id === wrkId)?.status,
          'in_review',
          'PR opened must transition work item to in_review',
        );
        assertEqual(midViews.body.scm_links[0]?.external_state, 'open', 'PR state must be open');

        const mergeBody = JSON.stringify({
          action: 'closed',
          pull_request: {
            number: 42,
            title: `feat: sync ${wrkId}`,
            html_url: 'https://github.com/Tinadec/TinadecOffice/pull/42',
            merged: true,
          },
        });
        const mergeRes = await target.client.request<{ accepted: boolean; processed_events: number }>(
          'POST',
          `/api/v1/webhooks/scm/github/${scmId}`,
          {
            rawBody: mergeBody,
            headers: {
              'Content-Type': 'application/json',
              'X-GitHub-Event': 'pull_request',
              'X-GitHub-Delivery': 'deliv_pr_merge_2',
              'X-Hub-Signature-256': signGithubWebhook(secret, mergeBody),
            },
          },
        );
        assertEqual(mergeRes.status, 200, 'Webhook merge failed');

        const finalViews = await boot.ownerClient.request<{
          items: Array<{ id: string; status: string; progress_pct: number }>;
          scm_links: Array<{ external_state: string; ci_status: string }>;
        }>('GET', '/api/v1/work/views/query');
        const finalWi = finalViews.body.items.find((i) => i.id === wrkId)!;
        assertEqual(finalWi.status, 'done', 'Merged PR must transition work item to done');
        assertEqual(finalWi.progress_pct, 100, 'Merged PR must set progress_pct=100');
        assertEqual(finalViews.body.scm_links[0]?.external_state, 'merged', 'PR state must be merged');

        // Late CI webhook arriving after merge must NOT revert merged PR or done work item
        const lateCiBody = JSON.stringify({
          action: 'completed',
          check_run: {
            status: 'completed',
            conclusion: 'failure',
            html_url: 'https://github.com/Tinadec/TinadecOffice/runs/420',
            pull_requests: [{ number: 42 }],
          },
        });
        const lateCiRes = await target.client.request(
          'POST',
          `/api/v1/webhooks/scm/github/${scmId}`,
          {
            rawBody: lateCiBody,
            headers: {
              'Content-Type': 'application/json',
              'X-GitHub-Event': 'check_run',
              'X-GitHub-Delivery': 'deliv_late_ci_3',
              'X-Hub-Signature-256': signGithubWebhook(secret, lateCiBody),
            },
          },
        );
        assertEqual(lateCiRes.status, 200, 'Late check_run webhook failed');
        const postCiViews = await boot.ownerClient.request<{
          items: Array<{ id: string; status: string }>;
          scm_links: Array<{ external_state: string; ci_status: string }>;
        }>('GET', '/api/v1/work/views/query');
        assertEqual(
          postCiViews.body.items.find((i) => i.id === wrkId)?.status,
          'done',
          'Late CI webhook must NOT revert done work item',
        );
        assertEqual(
          postCiViews.body.scm_links[0]?.external_state,
          'merged',
          'Late CI webhook must NOT revert merged PR state',
        );
        assertEqual(postCiViews.body.scm_links[0]?.ci_status, 'failure', 'ci_status should still update');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T1-004',
      featureId: 23,
      tier: 1,
      name: 'GitHub check_run & GitLab Pipeline Hook webhooks update ci_status and post thread work_card',
      tags: ['scm', 'github', 'gitlab', 'ci'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const ghConn = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/GHRepo',
            access_token: 'ghp_ci_1',
          },
        });
        const glConn = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'gitlab',
            base_url: 'https://gitlab.com',
            repo_full_name: 'Tinadec/GLRepo',
            access_token: 'glpat_ci_1',
          },
        });

        const ghBody = JSON.stringify({
          action: 'completed',
          check_run: {
            status: 'completed',
            conclusion: 'success',
            html_url: 'https://github.com/Tinadec/GHRepo/runs/9',
            pull_requests: [{ number: 77 }],
          },
        });
        const ghRes = await target.client.request('POST', `/api/v1/webhooks/scm/github/${ghConn.body.connection.id}`, {
          rawBody: ghBody,
          headers: {
            'Content-Type': 'application/json',
            'X-GitHub-Event': 'check_run',
            'X-Hub-Signature-256': signGithubWebhook(ghConn.body.webhook_secret, ghBody),
          },
        });
        assertEqual(ghRes.status, 200, 'GitHub check_run webhook failed');

        const glBody = JSON.stringify({
          object_attributes: { status: 'failed' },
          merge_request: { iid: 88, url: 'https://gitlab.com/Tinadec/GLRepo/-/merge_requests/88' },
        });
        const glRes = await target.client.request('POST', `/api/v1/webhooks/scm/gitlab/${glConn.body.connection.id}`, {
          rawBody: glBody,
          headers: {
            'Content-Type': 'application/json',
            'X-Gitlab-Event': 'Pipeline Hook',
            'X-Gitlab-Token': glConn.body.webhook_secret,
          },
        });
        assertEqual(glRes.status, 200, 'GitLab Pipeline Hook failed');

        const views = await boot.ownerClient.request<{
          scm_links: Array<{ provider: string; external_number: number; ci_status: string }>;
        }>('GET', '/api/v1/work/views/query');
        const ghLink = views.body.scm_links.find((l) => l.provider === 'github' && l.external_number === 77);
        const glLink = views.body.scm_links.find((l) => l.provider === 'gitlab' && l.external_number === 88);
        assertEqual(ghLink?.ci_status, 'success', 'GitHub ci_status mismatch');
        assertEqual(glLink?.ci_status, 'failure', 'GitLab ci_status mismatch');

        const msgs = await boot.ownerClient.request<{
          items: Array<{ kind: string; body_text: string }>;
        }>('GET', `/api/v1/conversations/${boot.conversationId}/messages`);
        assert(
          msgs.body.items.some((m) => m.kind === 'work_card' && m.body_text.includes('ci=success')),
          'Expected work_card message for CI update',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T1-005',
      featureId: 23,
      tier: 1,
      name: 'Gitee HMAC+timestamp Issue Hook syncs in and PATCH work_items propagates close outbound',
      tags: ['scm', 'gitee', 'bidirectional'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const giteeConn = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'gitee',
            base_url: `${target.url}/mock-ext/scm/gitee`,
            repo_full_name: 'Tinadec/GiteeRepo',
            access_token: 'gitee_pat_888',
          },
        });
        assertEqual(giteeConn.status, 201, 'Gitee connection failed');
        const scmId = giteeConn.body.connection.id;
        const tsMs = Date.now();
        const giteeBody = JSON.stringify({
          action: 'open',
          issue: {
            number: 15,
            title: 'Gitee Task #15',
            body: 'From Gitee',
            html_url: 'https://gitee.com/Tinadec/GiteeRepo/issues/I15',
          },
        });
        const whRes = await target.client.request('POST', `/api/v1/webhooks/scm/gitee/${scmId}`, {
          rawBody: giteeBody,
          headers: {
            'Content-Type': 'application/json',
            'X-Gitee-Event': 'Issue Hook',
            'X-Gitee-Timestamp': String(tsMs),
            'X-Gitee-Token': signGiteeWebhookHmac(giteeConn.body.webhook_secret, tsMs),
          },
        });
        assertEqual(whRes.status, 200, `Gitee webhook failed: ${whRes.rawText}`);

        const views = await boot.ownerClient.request<{
          items: Array<{ id: string }>;
          scm_links: Array<{ work_item_id: string; external_state: string }>;
        }>('GET', '/api/v1/work/views/query');
        const wiId = views.body.scm_links[0]!.work_item_id;
        assertEqual(views.body.scm_links[0]!.external_state, 'open', 'Expected open Gitee issue');

        const patchRes = await boot.ownerClient.request<{ status: string }>(
          'PATCH',
          `/api/v1/work/items/${wiId}`,
          { body: { status: 'done' } },
        );
        assertEqual(patchRes.status, 200, 'PATCH work item failed');

        const viewsAfter = await boot.ownerClient.request<{
          scm_links: Array<{ external_state: string }>;
        }>('GET', '/api/v1/work/views/query');
        assertEqual(
          viewsAfter.body.scm_links[0]!.external_state,
          'closed',
          'Outbound close must update scm_work_links.external_state to closed',
        );

        const harness = requireMockHarness(target, 'selfhost', 'Requires outbound SCM mock check');
        assert(
          harness.outboundScmCalls.some((c) => c.provider === 'gitee' && c.method === 'PATCH' && c.body.state === 'closed'),
          'Expected outbound PATCH state=closed to Gitee API',
        );
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T2-001',
      featureId: 23,
      tier: 2,
      name: 'Tampered or missing X-Hub-Signature-256 returns 401 invalid_webhook_signature with zero mutation',
      tags: ['scm', 'security', 'hmac', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const connRes = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/SecRepo',
            access_token: 'ghp_sec',
          },
        });
        const scmId = connRes.body.connection.id;
        const body = JSON.stringify({
          action: 'opened',
          issue: { number: 99, title: 'Malicious Issue' },
        });

        const missingRes = await target.client.request('POST', `/api/v1/webhooks/scm/github/${scmId}`, {
          rawBody: body,
          headers: { 'Content-Type': 'application/json', 'X-GitHub-Event': 'issues' },
        });
        assertProblemDetails(missingRes.status, missingRes.body, 401, 'invalid_webhook_signature');

        const badSigRes = await target.client.request('POST', `/api/v1/webhooks/scm/github/${scmId}`, {
          rawBody: body,
          headers: {
            'Content-Type': 'application/json',
            'X-GitHub-Event': 'issues',
            'X-Hub-Signature-256': 'sha256=' + '0'.repeat(64),
          },
        });
        assertProblemDetails(badSigRes.status, badSigRes.body, 401, 'invalid_webhook_signature');

        const views = await boot.ownerClient.request<{ items: unknown[]; scm_links: unknown[] }>(
          'GET',
          '/api/v1/work/views/query',
        );
        assertEqual(views.body.items.length, 0, 'Rejected webhook must not create work items');
        assertEqual(views.body.scm_links.length, 0, 'Rejected webhook must not create scm_work_links');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T2-002',
      featureId: 23,
      tier: 2,
      name: 'Invalid X-Gitlab-Token or stale X-Gitee-Timestamp returns 401 without secret leak',
      tags: ['scm', 'gitlab', 'gitee', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const glConn = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'gitlab',
            base_url: 'https://gitlab.com',
            repo_full_name: 'Tinadec/GLSec',
            access_token: 'glpat_sec',
            webhook_secret: 'super_secret_gl_tok',
          },
        });
        const glBad = await target.client.request('POST', `/api/v1/webhooks/scm/gitlab/${glConn.body.connection.id}`, {
          rawBody: JSON.stringify({ object_attributes: { iid: 1 } }),
          headers: {
            'Content-Type': 'application/json',
            'X-Gitlab-Event': 'Issue Hook',
            'X-Gitlab-Token': 'wrong_token',
          },
        });
        assertProblemDetails(glBad.status, glBad.body, 401, 'invalid_webhook_signature');
        assert(!glBad.rawText.includes('super_secret_gl_tok'), 'Error response leaked webhook_secret');

        const gtConn = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'gitee',
            base_url: 'https://gitee.com',
            repo_full_name: 'Tinadec/GiteeSec',
            access_token: 'gt_sec',
          },
        });
        const staleTs = Date.now() - 2 * 3_600_000; // > 1h old
        const gtBad = await target.client.request('POST', `/api/v1/webhooks/scm/gitee/${gtConn.body.connection.id}`, {
          rawBody: JSON.stringify({ action: 'open', issue: { number: 2 } }),
          headers: {
            'Content-Type': 'application/json',
            'X-Gitee-Event': 'Issue Hook',
            'X-Gitee-Timestamp': String(staleTs),
            'X-Gitee-Token': signGiteeWebhookHmac(gtConn.body.webhook_secret, staleTs),
          },
        });
        assertProblemDetails(gtBad.status, gtBad.body, 401, 'invalid_webhook_signature');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T2-003',
      featureId: 23,
      tier: 2,
      name: 'Duplicate X-GitHub-Delivery replay and sync_issues=false are handled idempotently',
      tags: ['scm', 'idempotency', 'boundary'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);
        const connRes = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/IdempRepo',
            access_token: 'ghp_idemp',
            sync_issues: false,
            sync_prs: true,
          },
        });
        const scmId = connRes.body.connection.id;
        const secret = connRes.body.webhook_secret;

        // 1. sync_issues=false ignores issue events
        const issueBody = JSON.stringify({
          action: 'opened',
          issue: { number: 5, title: 'Ignored issue' },
        });
        const issueRes = await target.client.request<{ accepted: boolean; processed_events: number }>(
          'POST',
          `/api/v1/webhooks/scm/github/${scmId}`,
          {
            rawBody: issueBody,
            headers: {
              'Content-Type': 'application/json',
              'X-GitHub-Event': 'issues',
              'X-GitHub-Delivery': 'deliv_ignored_issue',
              'X-Hub-Signature-256': signGithubWebhook(secret, issueBody),
            },
          },
        );
        assertEqual(issueRes.status, 200, 'Expected 200');
        assertEqual(issueRes.body.processed_events, 0, 'sync_issues=false must process 0 events');

        // 2. Duplicate delivery ID on PR is deduplicated
        const prBody = JSON.stringify({
          action: 'opened',
          pull_request: { number: 7, title: 'Unique PR', merged: false },
        });
        const headers = {
          'Content-Type': 'application/json',
          'X-GitHub-Event': 'pull_request',
          'X-GitHub-Delivery': 'deliv_pr_unique_7',
          'X-Hub-Signature-256': signGithubWebhook(secret, prBody),
        };
        const first = await target.client.request<{ processed_events: number }>(
          'POST',
          `/api/v1/webhooks/scm/github/${scmId}`,
          { rawBody: prBody, headers },
        );
        const second = await target.client.request<{ processed_events: number }>(
          'POST',
          `/api/v1/webhooks/scm/github/${scmId}`,
          { rawBody: prBody, headers },
        );
        assertEqual(first.body.processed_events, 1, 'First delivery must process 1 event');
        assertEqual(second.body.processed_events, 0, 'Replayed delivery must process 0 events');

        const views = await boot.ownerClient.request<{ scm_links: unknown[] }>(
          'GET',
          '/api/v1/work/views/query',
        );
        assertEqual(views.body.scm_links.length, 1, 'Replay must not create duplicate scm_links');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T2-004',
      featureId: 23,
      tier: 2,
      name: 'Unknown bindingId, provider mismatch, or non-HTTP base_url returns 400/404 ProblemDetails',
      tags: ['scm', 'validation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const boot = await bootstrapM3Channel(ctx, target);

        const badUrl = await boot.ownerClient.request('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'javascript:alert(1)',
            repo_full_name: 'Tinadec/X',
            access_token: 'tok',
          },
        });
        assertProblemDetails(badUrl.status, badUrl.body, 400, 'validation_error');

        const whitespaceSecret = await boot.ownerClient.request('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/WhitespaceSec',
            access_token: 'tok',
            webhook_secret: '   ',
          },
        });
        assertProblemDetails(whitespaceSecret.status, whitespaceSecret.body, 400, 'validation_error');

        const connRes = await boot.ownerClient.request<{
          connection: { id: string };
          webhook_secret: string;
        }>('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/Mismatch',
            access_token: 'tok',
          },
        });
        const mismatch = await target.client.request(
          'POST',
          `/api/v1/webhooks/scm/gitlab/${connRes.body.connection.id}`,
          {
            rawBody: '{}',
            headers: { 'Content-Type': 'application/json', 'X-Gitlab-Token': connRes.body.webhook_secret },
          },
        );
        assertProblemDetails(mismatch.status, mismatch.body, 400, 'validation_error');

        const missing = await target.client.request(
          'POST',
          '/api/v1/webhooks/scm/github/scm_nonexistent_999',
          { rawBody: '{}', headers: { 'Content-Type': 'application/json' } },
        );
        assertProblemDetails(missing.status, missing.body, 404, 'scm_connection_not_found');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M3-F23-T2-005',
      featureId: 23,
      tier: 2,
      name: 'Non-admin cannot create SCM connection and cross-channel scm_connection_id is rejected',
      tags: ['scm', 'rbac', 'isolation', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const target = await resolveM3ChannelTarget(ctx);
        const chnA = await bootstrapM3Channel(ctx, target, { channelId: 'chn_scm_a' });
        const chnB = await bootstrapM3Channel(ctx, target, { channelId: 'chn_scm_b' });

        const memberAttempt = await chnA.memberClient.request('POST', '/api/v1/scm/connections', {
          body: {
            provider: 'github',
            base_url: 'https://github.com',
            repo_full_name: 'Tinadec/NoPerm',
            access_token: 'tok',
          },
        });
        assertProblemDetails(memberAttempt.status, memberAttempt.body, 403, 'forbidden');

        const connB = await chnB.ownerClient.request<{ connection: { id: string } }>(
          'POST',
          '/api/v1/scm/connections',
          {
            body: {
              provider: 'github',
              base_url: 'https://github.com',
              repo_full_name: 'Tinadec/RepoB',
              access_token: 'tok_b',
            },
          },
        );
        assertEqual(connB.status, 201, 'Channel B connection failed');

        const crossBind = await chnA.ownerClient.request('POST', '/api/v1/work/items', {
          body: {
            title: 'Cross channel steal',
            create_scm_issue: true,
            scm_connection_id: connB.body.connection.id,
          },
        });
        assertProblemDetails(crossBind.status, crossBind.body, [403, 404]);

        const crossSourceConv = await chnA.ownerClient.request('POST', '/api/v1/work/items', {
          body: {
            title: 'Cross channel source conv',
            source_conversation_id: chnB.conversationId,
          },
        });
        assertProblemDetails(crossSourceConv.status, crossSourceConv.body, [403, 404]);

        const ownerWi = await chnA.ownerClient.request<{ id: string }>('POST', '/api/v1/work/items', {
          body: { title: 'Confidential task', source_conversation_id: chnA.conversationId },
        });
        assertEqual(ownerWi.status, 201, 'Owner work item create failed');

        const guestCreateWi = await chnA.guestClient.request('POST', '/api/v1/work/items', {
          body: { title: 'Guest unauthorized task' },
        });
        assertProblemDetails(guestCreateWi.status, guestCreateWi.body, 403, 'forbidden');

        const guestPatchWi = await chnA.guestClient.request(
          'PATCH',
          `/api/v1/work/items/${ownerWi.body.id}`,
          { body: { status: 'cancelled' } },
        );
        assertProblemDetails(guestPatchWi.status, guestPatchWi.body, 403, 'forbidden');
      },
    }),
  );
}
