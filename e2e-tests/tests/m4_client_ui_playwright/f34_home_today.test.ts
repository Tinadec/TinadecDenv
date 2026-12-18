import { assertProblemDetails } from '../../src/helpers/http.ts';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  assert,
  assertEqual,
  requireMock,
  resolveDaemonTarget,
  resolvePwaUiTarget,
  runPlaywrightScript,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T1-001',
      featureId: 34,
      tier: 1,
      name: 'Pinned Home Space renders at top of SpaceRail with combined unread & pending-approval badge',
      tags: ['home', 'space-rail', 'badge', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{ firstChildTestId: string; badgeCount: number }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(() => Number(document.querySelector('[data-testid="home-badge"]').textContent) > 0);
            return await page.evaluate(() => {
              const rail = document.querySelector('[data-testid="space-rail"]');
              return {
                firstChildTestId: rail.firstElementChild.getAttribute('data-testid'),
                badgeCount: Number(document.querySelector('[data-testid="home-badge"]').textContent)
              };
            });
          `,
        });
        assertEqual(res.firstChildTestId, 'space-home', 'Home space must be pinned at top of SpaceRail');
        assert(res.badgeCount >= 3, `Expected combined badge count >= 3, got ${res.badgeCount}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T1-002',
      featureId: 34,
      tier: 1,
      name: 'Home "My Today" aggregates @me mentions, pending approvals, and due-today tasks across chn_alpha + chn_beta',
      tags: ['home', 'today-inbox', 'aggregation', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const items = await runPlaywrightScript<string[]>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.waitForSelector('[data-testid^="today-item-"]');
            return await page.locator('[data-testid^="today-item-"]').allTextContents();
          `,
        });
        assert(items.some((t) => t.includes('[mention]') && t.includes('chn_alpha')), 'Missing chn_alpha mention');
        assert(items.some((t) => t.includes('[mention]') && t.includes('chn_beta')), 'Missing chn_beta mention');
        assert(items.some((t) => t.includes('[approval]')), 'Missing pending approval');
        assert(items.some((t) => t.includes('[work_item]')), 'Missing due-today work item');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T1-003',
      featureId: 34,
      tier: 1,
      name: 'Home Friends & 1v1 DMs: accept friend request, send DM text, and verify p2p_file_receipt card',
      tags: ['home', 'friends', 'dm', 'p2p', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          claireFriendVisible: boolean;
          hasP2pReceipt: boolean;
          dmTextRendered: boolean;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.click('[data-testid="home-tab-friends"]');
            await page.waitForSelector('[data-testid="accept-friend-fr_pending_1"]');
            await page.click('[data-testid="accept-friend-fr_pending_1"]');
            await page.waitForSelector('[data-testid="friend-row-usr_claire"]');
            await page.fill('[data-testid="dm-input"]', 'Hey Alice, received the zip');
            await page.click('[data-testid="dm-send-btn"]');
            await page.waitForFunction(() => document.body.innerText.includes('Hey Alice, received the zip'));
            return {
              claireFriendVisible: await page.locator('[data-testid="friend-row-usr_claire"]').isVisible(),
              hasP2pReceipt: await page.locator('[data-testid="dm-msg-p2p_file_receipt"]').isVisible(),
              dmTextRendered: await page.evaluate(() => document.body.innerText.includes('Hey Alice, received the zip'))
            };
          `,
        });
        assertEqual(res.claireFriendVisible, true, 'Accepted friend Claire must appear in Friends list');
        assertEqual(res.hasP2pReceipt, true, 'p2p_file_receipt card must render in DM');
        assertEqual(res.dmTextRendered, true, 'Sent DM text must render');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T1-004',
      featureId: 34,
      tier: 1,
      name: 'Public Discovery tab queries /api/v1/directory/public and renders public channels + agent cards',
      tags: ['home', 'discovery', 'directory', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{ channels: string[]; agents: string[] }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.click('[data-testid="home-tab-discovery"]');
            await page.waitForSelector('[data-testid="discovery-channel-card"]');
            return {
              channels: await page.locator('[data-testid="discovery-channel-card"]').allTextContents(),
              agents: await page.locator('[data-testid="discovery-agent-card"]').allTextContents()
            };
          `,
        });
        assert(res.channels.some((c) => c.includes('Open Engineering Guild')), 'Public channel card missing');
        assert(res.agents.some((a) => a.includes('Rust Reviewer')), 'Public agent card missing');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T1-005',
      featureId: 34,
      tier: 1,
      name: 'Clicking a "My Today" item jumps directly to source channel and conversation/work context',
      tags: ['home', 'today-inbox', 'navigation', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const jumped = await runPlaywrightScript<{ space: string; streamText: string }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.waitForSelector('[data-testid="today-item-m_b1"]');
            await page.click('[data-testid="today-item-m_b1"]');
            await page.waitForFunction(
              () =>
                window.__state.space === 'chn_beta' &&
                window.__state.channelMeta?.id === 'chn_beta' &&
                (document.querySelector('[data-testid="message-list"]')?.textContent || '').includes(
                  'Beta verification scheduled today',
                ),
            );
            return {
              space: await page.evaluate(() => window.__state.space),
              streamText: await page.locator('[data-testid="message-list"]').innerText()
            };
          `,
        });
        assertEqual(jumped.space, 'chn_beta', 'Clicking chn_beta Today item must switch space to chn_beta');
        assert(jumped.streamText.includes('Beta verification scheduled today'), 'Target channel conversation must load');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T2-001',
      featureId: 34,
      tier: 2,
      name: 'Blocked user excluded from Friends list and rejected (403 user_blocked) when initiating 1v1 DM',
      tags: ['home', 'friends', 'blocked', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const friendsText = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.click('[data-testid="home-tab-friends"]');
            await page.waitForSelector('[data-testid="friend-row-usr_alice"]');
            return await page.locator('[data-testid="home-content"]').innerText();
          `,
        });
        assert(!friendsText.includes('mallory'), 'Blocked user must never appear in Friends list');

        const dmAttempt = await fetch(`${pwa.url}/api/v1/dms/dmc_mallory/messages`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ body_text: 'Blocked DM attempt' }),
        });
        const dmBody = await dmAttempt.json();
        assertProblemDetails(dmAttempt.status, dmBody, 403, 'user_blocked');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T2-002',
      featureId: 34,
      tier: 2,
      name: 'Tasks due tomorrow (now + 36h) or already done are excluded from due_today_tasks bucket',
      tags: ['home', 'today-inbox', 'boundary'],
      requires: ['daemon'],
      async run(ctx) {
        const daemon = await resolveDaemonTarget(ctx);
        const res = await daemon.authedClient.request<{
          mentions: unknown[];
          pending_approvals: unknown[];
          due_today_tasks: Array<{ work_item_id: string; title: string }>;
        }>('GET', '/local/v1/today-inbox');
        assertEqual(res.status, 200, 'today-inbox failed');
        assert(
          Array.isArray(res.body.mentions) &&
            Array.isArray(res.body.pending_approvals) &&
            Array.isArray(res.body.due_today_tasks),
          'today-inbox must return mentions, pending_approvals, and due_today_tasks arrays',
        );
        requireMock(
          daemon.mock,
          ctx,
          'Mock-seeded due_today_tasks BVA fixtures (wrk_a1/a2/a3) require mock daemon',
        );
        const ids = res.body.due_today_tasks.map((t) => t.work_item_id);
        assert(ids.includes('wrk_a1'), 'Active due-today task wrk_a1 must be included');
        assert(!ids.includes('wrk_a2'), 'Due-tomorrow (+36h) task wrk_a2 must be excluded');
        assert(!ids.includes('wrk_a3'), 'Completed (done) task wrk_a3 must be excluded');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T2-003',
      featureId: 34,
      tier: 2,
      name: 'Unlisted private channels excluded and unmatched search renders clean empty state & pagination bounds',
      tags: ['home', 'discovery', 'privacy', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          allChannelsText: string;
          emptyVisible: boolean;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.click('[data-testid="home-tab-discovery"]');
            await page.waitForSelector('[data-testid="discovery-channel-card"]');
            const allChannelsText = await page.locator('[data-testid="home-content"]').innerText();
            await page.fill('[data-testid="discovery-search-input"]', 'zzz_nonexistent_query_999');
            await page.click('[data-testid="discovery-search-btn"]');
            await page.waitForSelector('[data-testid="discovery-empty"]');
            return {
              allChannelsText,
              emptyVisible: await page.locator('[data-testid="discovery-empty"]').isVisible()
            };
          `,
        });
        assert(!res.allChannelsText.includes('Hidden Executive Channel'), 'Unlisted private channel must never leak in Discovery');
        assertEqual(res.emptyVisible, true, 'Unmatched Discovery search must render empty state');

        // Verify pagination bounds on /api/v1/directory/public
        const pageRes = await fetch(`${pwa.url}/api/v1/directory/public?q=&kind=channel&cursor=end`);
        assertEqual(pageRes.status, 200, 'Directory cursor query must return 200');
        const pageJson = (await pageRes.json()) as { next_cursor: string | null };
        assertEqual(pageJson.next_cursor, null, 'End of directory must return next_cursor=null');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T2-004',
      featureId: 34,
      tier: 2,
      name: 'Unavailable remote channel (chn_beta offline) shows reconnect banner without crashing "My Today"',
      tags: ['home', 'today-inbox', 'resilience', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const pwaMock = requireMock(pwa.mock, ctx, 'Channel offline simulation requires mock PWA server');
        pwaMock.setChannelOnline('chn_beta', false);

        const res = await runPlaywrightScript<{
          bannerText: string;
          itemCount: number;
          hasAlpha: boolean;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.waitForSelector('[data-testid="degraded-channels-banner"]');
            const texts = await page.locator('[data-testid^="today-item-"]').allTextContents();
            return {
              bannerText: await page.locator('[data-testid="degraded-channels-banner"]').textContent(),
              itemCount: texts.length,
              hasAlpha: texts.some(t => t.includes('chn_alpha'))
            };
          `,
        });
        assert(res.bannerText.includes('chn_beta'), `Expected reconnect banner for chn_beta, got ${res.bannerText}`);
        assertEqual(res.hasAlpha, true, 'chn_alpha items must still render while chn_beta is offline');
        assert(res.itemCount >= 3, 'Cached + healthy Today items must remain accessible');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F34-T2-005',
      featureId: 34,
      tier: 2,
      name: 'Empty-state Home rendering with 0 mentions, 0 approvals, 0 tasks, and 0 friends (zero crashes)',
      tags: ['home', 'empty-state', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx, { emptyToday: true });
        const res = await runPlaywrightScript<{
          badge: string;
          todayEmpty: boolean;
          friendsEmpty: boolean;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="space-home"]');
            await page.waitForSelector('[data-testid="today-empty"]');
            const todayEmpty = await page.locator('[data-testid="today-empty"]').isVisible();
            await page.click('[data-testid="home-tab-friends"]');
            await page.waitForSelector('[data-testid="friends-empty"]');
            return {
              badge: await page.locator('[data-testid="home-badge"]').textContent(),
              todayEmpty,
              friendsEmpty: await page.locator('[data-testid="friends-empty"]').isVisible()
            };
          `,
        });
        assertEqual(res.badge, '0', 'Home badge must display 0');
        assertEqual(res.todayEmpty, true, 'My Today empty state must render');
        assertEqual(res.friendsEmpty, true, 'Friends empty state must render');
      },
    }),
  );
}
