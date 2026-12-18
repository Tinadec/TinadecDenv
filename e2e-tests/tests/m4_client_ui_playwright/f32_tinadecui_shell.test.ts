import fs from 'node:fs';
import path from 'node:path';
import { scanClosedSourceCompliance } from '../../src/helpers/compliance.ts';
import { defineE2ETest, MissingLiveCapabilityError, type TestRegistry } from '../../src/types.ts';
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
      id: 'E2E-M4-F32-T1-001',
      featureId: 32,
      tier: 1,
      name: '4-region shell bounding boxes fit 1440x900 without overflow, plus offline cached threads & outbox badge',
      tags: ['ui', 'shell', 'layout', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const pwaMock = requireMock(pwa.mock, ctx, 'Offline channel simulation requires mock PWA server');
        pwaMock.setChannelOnline('chn_alpha', false);

        const layout = await runPlaywrightScript<{
          overflowX: number;
          regions: Array<{ name: string; width: number; height: number }>;
          offlineVisible: boolean;
          pendingBadgeText: string;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          viewport: { width: 1440, height: 900 },
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="msg-row"]');
            const metrics = await page.evaluate(() => {
              const regions = ['space-rail', 'conv-list', 'main-stage', 'inspector-drawer'].map((id) => {
                const r = document.querySelector('[data-testid="' + id + '"]').getBoundingClientRect();
                return { name: id, width: r.width, height: r.height };
              });
              return {
                overflowX: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                regions
              };
            });
            // Send message while offline -> triggers outbox pending badge
            await page.fill('[data-testid="composer-input"]', 'Offline pending message');
            await page.click('[data-testid="composer-send"]');
            await page.waitForSelector('[data-testid="outbox-pending-badge"]');
            return {
              overflowX: metrics.overflowX,
              regions: metrics.regions,
              offlineVisible: await page.locator('[data-testid="offline-cache-badge"]').isVisible(),
              pendingBadgeText: await page.locator('[data-testid="outbox-pending-badge"]').textContent()
            };
          `,
        });
        assertEqual(layout.overflowX, 0, 'Must have zero horizontal overflow at 1440x900');
        for (const r of layout.regions) {
          assert(r.width > 40 && r.height > 400, `Region ${r.name} has invalid dimensions: ${JSON.stringify(r)}`);
        }
        assertEqual(layout.offlineVisible, true, 'Offline cached badge must appear when channel offline');
        assert(layout.pendingBadgeText.includes('1 pending'), `Expected pending badge, got ${layout.pendingBadgeText}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T1-002',
      featureId: 32,
      tier: 1,
      name: 'TinadecUI CSS tokens, data-panel-effect (opaque|translucent|blur), and dark theme remap --surface-*',
      tags: ['ui', 'tinadec-ui', 'tokens', 'panel-effect', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const styles = await runPlaywrightScript<{
          lightBg: string;
          darkBg: string;
          blurSurface: string;
          backdrop: string;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            const lightBg = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--bg-primary').trim());
            await page.selectOption('[data-testid="panel-effect-select"]', 'blur');
            await page.click('[data-testid="theme-toggle"]');
            const after = await page.evaluate(() => {
              const darkBg = getComputedStyle(document.documentElement).getPropertyValue('--bg-primary').trim();
              const rail = document.querySelector('[data-testid="space-rail"]');
              const blurSurface = getComputedStyle(rail).getPropertyValue('--surface-chrome').trim();
              const backdrop = getComputedStyle(rail).backdropFilter;
              return { darkBg, blurSurface, backdrop };
            });
            return { lightBg, ...after };
          `,
        });
        assertEqual(styles.lightBg, '#ffffff', 'Light --bg-primary token mismatch');
        assertEqual(styles.darkBg, '#09090b', 'Dark --bg-primary token mismatch');
        assert(styles.blurSurface.includes('rgba'), `Blur mode must remap --surface-chrome to translucent rgba, got ${styles.blurSurface}`);
        assert(styles.backdrop.includes('blur'), `Expected backdrop-filter blur, got ${styles.backdrop}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T1-003',
      featureId: 32,
      tier: 1,
      name: 'WorkCenterView switches live between Kanban, Gantt (SVG bars + dep edges), and Table with filter',
      tags: ['ui', 'work-center', 'kanban', 'gantt', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const work = await runPlaywrightScript<{
          kanbanVisible: boolean;
          ganttBars: number;
          ganttEdges: number;
          tableRows: number;
          filteredRows: number;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.click('[data-testid="work-center-entry"]');
            await page.waitForSelector('[data-testid="kanban-board"]');
            const kanbanVisible = await page.locator('[data-testid="kanban-board"]').isVisible();
            await page.click('[data-testid="work-tab-gantt"]');
            await page.waitForSelector('[data-testid="gantt-svg"]');
            const ganttBars = await page.locator('[data-testid^="gantt-bar-"]').count();
            const ganttEdges = await page.locator('[data-testid="gantt-dep-edge"]').count();
            await page.click('[data-testid="work-tab-table"]');
            await page.waitForSelector('[data-testid="work-table"]');
            const tableRows = await page.locator('[data-testid^="work-row-"]').count();
            await page.fill('[data-testid="work-filter-input"]', 'status:in_progress');
            const filteredRows = await page.locator('[data-testid^="work-row-"]').count();
            return { kanbanVisible, ganttBars, ganttEdges, tableRows, filteredRows };
          `,
        });
        assertEqual(work.kanbanVisible, true, 'Kanban board must render');
        assert(work.ganttBars >= 3, 'Gantt must render task bars');
        assert(work.ganttEdges >= 1, 'Gantt must render SVG dependency edge');
        assertEqual(work.tableRows, 3, 'Table must show 3 items');
        assertEqual(work.filteredRows, 1, 'Filter status:in_progress must narrow to 1 row');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T1-004',
      featureId: 32,
      tier: 1,
      name: 'AgentProfileDrawer NL permission preview renders Diff entries and confirms via PUT /permissions/grants',
      tags: ['ui', 'agent', 'nl-permissions', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          diffTexts: string[];
          grants: { denied_actions?: string[] };
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.fill('[data-testid="nl-perm-input"]', 'Allow run_test and deny git_push');
            await page.click('[data-testid="nl-perm-compile-btn"]');
            await page.waitForSelector('[data-testid="perm-diff-entry"]');
            const diffTexts = await page.locator('[data-testid="perm-diff-entry"]').allTextContents();
            await page.click('[data-testid="perm-confirm-btn"]');
            await page.waitForFunction(() => document.querySelectorAll('[data-testid="perm-diff-entry"]').length === 0);
            const grantsRes = await page.evaluate(async () => {
              const r = await fetch('/api/v1/channels/chn_alpha/permissions/grants');
              return await r.json();
            });
            return { diffTexts, grants: grantsRes.grants || grantsRes };
          `,
        });
        assert(res.diffTexts.some((t) => t.includes('ALLOW run_test')), 'Diff must show + ALLOW run_test');
        assert(res.diffTexts.some((t) => t.includes('DENY git_push')), 'Diff must show - DENY git_push');
        assert(
          Array.isArray(res.grants?.denied_actions) && res.grants.denied_actions.includes('git_push'),
          `GET /permissions/grants must include git_push in denied_actions, got ${JSON.stringify(res.grants)}`,
        );
        if (pwa.mock) {
          assertEqual(pwa.mock.getGrantPutCount(), 1, 'Confirm must invoke PUT /permissions/grants once');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T1-005',
      featureId: 32,
      tier: 1,
      name: 'Thread drawer opens from message row, posts thread reply, and updates reply counter',
      tags: ['ui', 'thread', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{ replyCountBefore: number; replyCountAfter: number; btnText: string }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="open-thread-msg_u1"]');
            await page.click('[data-testid="open-thread-msg_u1"]');
            await page.waitForSelector('[data-testid="thread-reply-item"]');
            const before = await page.locator('[data-testid="thread-reply-item"]').count();
            const initialBtnText = (await page.locator('[data-testid="open-thread-msg_u1"]').textContent()) || '';
            await page.fill('[data-testid="thread-reply-input"]', 'Confirmed thread reply');
            await page.click('[data-testid="thread-reply-send"]');
            await page.waitForFunction(
              (n) => document.querySelectorAll('[data-testid="thread-reply-item"]').length > n,
              before
            );
            // The row badge is rebuilt by a separate re-render of the message list, so it can
            // still be stale once the drawer has re-rendered. Wait for the badge itself to
            // change instead of reading it in the same tick as the drawer update.
            await page.waitForFunction(
              (prev) => {
                const el = document.querySelector('[data-testid="open-thread-msg_u1"]');
                const now = (el && el.textContent) || '';
                return now !== prev && now.indexOf('Thread (') === 0;
              },
              initialBtnText
            );
            const after = await page.locator('[data-testid="thread-reply-item"]').count();
            const btnText = (await page.locator('[data-testid="open-thread-msg_u1"]').textContent()) || '';
            return { replyCountBefore: before, replyCountAfter: after, btnText };
          `,
        });
        assertEqual(res.replyCountAfter, res.replyCountBefore + 1, 'Thread reply must append');
        assert(res.btnText.includes('Thread (2)'), `Expected Thread (2), got ${res.btnText}`);
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T2-001',
      featureId: 32,
      tier: 2,
      name: 'Narrow mobile PWA viewport (390x844) collapses side rails with zero horizontal overflow',
      tags: ['ui', 'responsive', 'mobile', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{ overflowX: number; drawerHidden: boolean }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          viewport: { width: 390, height: 844 },
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="msg-row"]');
            return {
              overflowX: await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth),
              drawerHidden: !(await page.locator('[data-testid="inspector-drawer"]').isVisible())
            };
          `,
        });
        assertEqual(res.overflowX, 0, 'Mobile viewport must have zero horizontal overflow');
        assertEqual(res.drawerHidden, true, 'Side inspector drawer must collapse at 390px');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T2-002',
      featureId: 32,
      tier: 2,
      name: 'Guest zero-visibility UI isolation + TinadecUI LicenseRef-Proprietary compliance check',
      tags: ['ui', 'guest', 'compliance', 'security', 'playwright'],
      requires: ['playwright', 'build_artifacts'],
      timeoutMs: 60_000,
      async run(ctx) {
        // Verify TinadecUI proprietary sanitization rule
        const compliance = await scanClosedSourceCompliance({
          repoRoot: ctx.config.repoRoot,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(compliance.passed, `Compliance check failed: ${JSON.stringify(compliance.violations)}`);

        // Verify guest UI hides non-whitelisted conversations, work center, and agent drawer
        const pwa = await resolvePwaUiTarget(ctx, {
          initialRole: 'guest',
          guestWhitelist: ['cnv_general'],
        });
        const guestDom = await runPlaywrightScript<{
          convIds: string[];
          workCenterVisible: boolean;
          agentDrawerVisible: boolean;
          bodyText: string;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="conv-item-cnv_general"]');
            const convIds = await page.locator('[data-testid^="conv-item-"]').evaluateAll(
              els => els.map(e => e.getAttribute('data-testid'))
            );
            return {
              convIds,
              workCenterVisible: await page.locator('[data-testid="work-center-entry"]').isVisible(),
              agentDrawerVisible: await page.locator('[data-testid="agent-profile-drawer"]').isVisible(),
              bodyText: await page.evaluate(() => document.body.textContent || '')
            };
          `,
        });
        assertEqual(JSON.stringify(guestDom.convIds), JSON.stringify(['conv-item-cnv_general']), 'Guest must ONLY see whitelisted cnv_general');
        assertEqual(guestDom.workCenterVisible, false, 'Guest must not see Work Center');
        assertEqual(guestDom.agentDrawerVisible, false, 'Guest must not see AgentProfileDrawer');
        assert(
          !guestDom.bodyText.includes('Default Coder (online)') && !guestDom.bodyText.includes('AgentProfileDrawer'),
          'Guest DOM must not leak agent drawer details in document.body.textContent',
        );
        assert(!guestDom.bodyText.includes('Work Center'), 'Guest DOM must not leak work center text in document.body.textContent');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T2-003',
      featureId: 32,
      tier: 2,
      name: 'XSS payload in message body rendered strictly as text (window.__xss === undefined)',
      tags: ['ui', 'security', 'xss', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const xssRes = await runPlaywrightScript<{ xssFlag: unknown; renderedText: string }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="composer-input"]');
            const xssInput = '<img src=x onerror="window.__xss=1">';
            await page.fill('[data-testid="composer-input"]', xssInput);
            await page.click('[data-testid="composer-send"]');
            await page.waitForFunction(() => document.body.innerText.includes('<img src=x'));
            return {
              xssFlag: await page.evaluate(() => window.__xss),
              renderedText: await page.locator('[data-testid="message-list"]').innerText()
            };
          `,
        });
        assertEqual(xssRes.xssFlag, undefined, 'XSS payload must never execute');
        assert(xssRes.renderedText.includes('<img src=x'), 'XSS payload must render literally as escaped text');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T2-004',
      featureId: 32,
      tier: 2,
      name: 'Unconfirmed NL permission diff (Cancel) does NOT mutate PUT /api/v1/permissions/grants',
      tags: ['ui', 'permissions', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          beforeGrants: unknown;
          afterGrants: unknown;
          putRequests: number;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            let putRequests = 0;
            page.on('request', req => {
              if (req.method() === 'PUT' && req.url().includes('/permissions/grants')) putRequests += 1;
            });
            const beforeGrants = await page.evaluate(async () => {
              const r = await fetch('/api/v1/channels/chn_alpha/permissions/grants');
              return await r.json();
            });
            await page.fill('[data-testid="nl-perm-input"]', 'Deny git_push');
            await page.click('[data-testid="nl-perm-compile-btn"]');
            await page.waitForSelector('[data-testid="perm-diff-entry"]');
            await page.click('[data-testid="perm-cancel-btn"]');
            await page.waitForFunction(() => document.querySelectorAll('[data-testid="perm-diff-entry"]').length === 0);
            const afterGrants = await page.evaluate(async () => {
              const r = await fetch('/api/v1/channels/chn_alpha/permissions/grants');
              return await r.json();
            });
            return { beforeGrants, afterGrants, putRequests };
          `,
        });
        assertEqual(res.putRequests, 0, 'Canceling NL diff must NOT issue PUT /permissions/grants');
        assertEqual(
          JSON.stringify(res.afterGrants),
          JSON.stringify(res.beforeGrants),
          'Canceling NL diff must NOT mutate GET /permissions/grants',
        );
        if (pwa.mock) {
          assertEqual(pwa.mock.getGrantPutCount(), 0, 'Canceling NL diff must NOT call PUT /permissions/grants');
        }
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F32-T2-005',
      featureId: 32,
      tier: 2,
      name: 'Read-only expired channel (readonly_expired) disables composer & work mutations with banner',
      tags: ['ui', 'readonly', 'grace', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        if (ctx.mode === 'live') {
          throw new MissingLiveCapabilityError(
            'mock_only',
            'Read-only expired grace state simulation requires mock PWA and daemon',
          );
        }
        const pwa = await resolvePwaUiTarget(ctx, { readonlyExpired: true });
        const roState = await runPlaywrightScript<{
          bannerVisible: boolean;
          composerDisabled: boolean;
          workBtnDisabled: boolean;
          msgCount: number;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="readonly-banner"]');
            return {
              bannerVisible: await page.locator('[data-testid="readonly-banner"]').isVisible(),
              composerDisabled: await page.locator('[data-testid="composer-input"]').isDisabled(),
              workBtnDisabled: await page.locator('[data-testid="work-create-btn"]').isDisabled(),
              msgCount: await page.locator('[data-testid="msg-row"]').count()
            };
          `,
        });
        assertEqual(roState.bannerVisible, true, 'Read-only banner must be visible');
        assertEqual(roState.composerDisabled, true, 'Composer must be disabled in readonly_expired');
        assertEqual(roState.workBtnDisabled, true, 'Work create button must be disabled in readonly_expired');
        assert(roState.msgCount >= 3, 'Historical messages must remain readable');

        // Also check daemon REST enforcement
        const daemon = await resolveDaemonTarget(ctx);
        const daemonMock = requireMock(daemon.mock, ctx, 'Read-only expired grace state simulation requires mock daemon');
        daemonMock.setChannelReadonlyExpired('chn_alpha', true);
        const wRes = await daemon.authedClient.request('POST', '/api/v1/channels/chn_alpha/work/items', {
          body: { title: 'Blocked task' },
        });
        assertEqual(wRes.status, 403, 'Work mutation must be blocked with 403 in readonly_expired');
      },
    }),
  );
}
