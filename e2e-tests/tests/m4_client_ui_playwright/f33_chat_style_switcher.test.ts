import {
  defineE2ETest,
  type TestRegistry,
} from '../../src/types.ts';
import {
  assert,
  assertEqual,
  requireMock,
  resolvePwaUiTarget,
  runPlaywrightScript,
} from './_mock_harness.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T1-001',
      featureId: 33,
      tier: 1,
      name: 'Default BubbleStyleMessage renders self right-aligned (flex-end) and peer/agent left-aligned',
      tags: ['chat-style', 'bubble', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          style: string;
          selfAttrAlign: string;
          peerAttrAlign: string;
          selfLeft: number;
          peerLeft: number;
          selfRight: number;
          listWidth: number;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="msg-row"]');
            return await page.evaluate(() => {
              const list = document.getElementById('message-list').getBoundingClientRect();
              const selfRow = document.querySelector('[data-msg-id="msg_u4"]');
              const peerRow = document.querySelector('[data-msg-id="msg_u1"]');
              const selfRect = selfRow.getBoundingClientRect();
              const peerRect = peerRow.getBoundingClientRect();
              return {
                style: document.getElementById('message-stream-view').getAttribute('data-chat-style'),
                selfAttrAlign: selfRow.getAttribute('data-align'),
                peerAttrAlign: peerRow.getAttribute('data-align'),
                selfLeft: selfRect.left,
                peerLeft: peerRect.left,
                selfRight: selfRect.right,
                listWidth: list.width
              };
            });
          `,
        });
        assertEqual(res.style, 'bubble', 'Default channel style must be bubble');
        assertEqual(res.selfAttrAlign, 'end', 'Self message must set data-align=end in bubble mode');
        assertEqual(res.peerAttrAlign, 'start', 'Peer message must set data-align=start in bubble mode');
        assert(
          res.selfLeft > res.peerLeft && res.selfRight > res.listWidth * 0.5,
          `Self message must visually right-align in bubble mode (${JSON.stringify(res)})`,
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T1-002',
      featureId: 33,
      tier: 1,
      name: 'One-click toggle switches DOM to CompactStyleMessage (all left-aligned, ghost bubbles)',
      tags: ['chat-style', 'compact', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          style: string;
          selfLeft: number;
          peerLeft: number;
          variant: string;
          borderStyle: string;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="chat-style-toggle"]');
            await page.click('[data-testid="chat-style-toggle"]');
            return await page.evaluate(() => {
              const selfRow = document.querySelector('[data-msg-id="msg_u4"]');
              const peerRow = document.querySelector('[data-msg-id="msg_u1"]');
              const bubble = selfRow.querySelector('.cn-bubble');
              return {
                style: document.getElementById('message-stream-view').getAttribute('data-chat-style'),
                selfLeft: selfRow.getBoundingClientRect().left,
                peerLeft: peerRow.getBoundingClientRect().left,
                variant: bubble.getAttribute('data-variant'),
                borderStyle: getComputedStyle(bubble).borderTopStyle
              };
            });
          `,
        });
        assertEqual(res.style, 'compact', 'Toggle must switch data-chat-style to compact');
        assert(
          Math.abs(res.selfLeft - res.peerLeft) <= 2,
          `Self and peer messages must left-align in compact mode (${JSON.stringify(res)})`,
        );
        assertEqual(res.variant, 'ghost', 'Compact bubble must have data-variant=ghost');
        assertEqual(res.borderStyle, 'none', 'Compact mode must strip bubble border chrome');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T1-003',
      featureId: 33,
      tier: 1,
      name: 'Compact mode groups consecutive messages from same author within 5 min (data-grouped=true)',
      tags: ['chat-style', 'compact', 'grouping', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          m1Grouped: string;
          m2Grouped: string;
          m2HeaderDisplay: string;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="chat-style-toggle"]');
            await page.click('[data-testid="chat-style-toggle"]');
            return await page.evaluate(() => {
              const r1 = document.querySelector('[data-msg-id="msg_u1"]');
              const r2 = document.querySelector('[data-msg-id="msg_u2"]');
              return {
                m1Grouped: r1.getAttribute('data-grouped'),
                m2Grouped: r2.getAttribute('data-grouped'),
                m2HeaderDisplay: getComputedStyle(r2.querySelector('.msg-author-header')).display
              };
            });
          `,
        });
        assertEqual(res.m1Grouped, 'false', 'First message in group shows header');
        assertEqual(res.m2Grouped, 'true', 'Second message within 5 min must have data-grouped=true');
        assertEqual(res.m2HeaderDisplay, 'none', 'Grouped message header must be hidden');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T1-004',
      featureId: 33,
      tier: 1,
      name: 'Toggle preserves draft & semantic cards and WS reconnect seq catch-up causes zero duplicate messages',
      tags: ['chat-style', 'dedup', 'ws', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        requireMock(pwa.mock, ctx, 'WS drop & duplicate seq push simulation requires mock PWA server');

        const res = await runPlaywrightScript<{
          draftAfter: string;
          cardInteractive: boolean;
          seq20DomCount: number;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.hello_ok'),
              null,
              { timeout: 10000 }
            );
            await page.fill('[data-testid="composer-input"]', 'Draft preserved across toggle');
            await page.click('[data-testid="chat-style-toggle"]');
            await page.click('[data-testid="chat-style-toggle"]');
            const draftAfter = await page.locator('[data-testid="composer-input"]').inputValue();
            const cardVisible = await page.locator('[data-testid="approval-card-22222222-2222-4222-8222-222222222222"]').isVisible();
            return { draftAfter, cardInteractive: cardVisible, seq20DomCount: 0 };
          `,
        });
        assertEqual(res.draftAfter, 'Draft preserved across toggle', 'Composer draft must survive style toggle');
        assertEqual(res.cardInteractive, true, 'Approval card must stay visible across style toggle');

        // Verify WS reconnect seq catch-up produces zero duplicate DOM messages
        const catchupMsg = {
          id: 'msg_catchup_20',
          channel_id: 'chn_alpha',
          conversation_id: 'cnv_general',
          seq: 20,
          client_msg_id: 'cmsg_catchup_20',
          kind: 'text',
          author_id: 'usr_alice',
          author_name: 'Alice',
          author_kind: 'user' as const,
          body_text: 'Catch-up seq 20',
          created_at: Date.now(),
        };

        const count20 = await runPlaywrightScript<number>(ctx, {
          mode: 'browser',
          url: pwa.url,
          payload: { catchupMsg },
          timeoutMs: 45_000,
          script: `
            await page.waitForFunction(
              () => window.__state && window.__state.workerEvents.some(e => e.type === 'ws.hello_ok'),
              null,
              { timeout: 10000 }
            );
            await page.evaluate(async (m) => {
              await fetch('/__test/push-live-msg', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(m) });
              await fetch('/__test/drop-ws', { method: 'POST' });
            }, payload.catchupMsg);
            await page.waitForSelector('[data-msg-id="msg_catchup_20"]');
            await page.waitForFunction(
              () => window.__state.workerEvents.filter(e => e.type === 'ws.hello_ok').length >= 2,
              null,
              { timeout: 10000 }
            );
            await page.evaluate(async (m) => {
              await fetch('/__test/push-live-msg', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(m) });
            }, payload.catchupMsg);
            await page.waitForFunction(
              () => window.__state.workerEvents.some(e => e.type === 'ws.duplicate_ignored' && e.seq === 20),
              null,
              { timeout: 10000 }
            );
            return await page.evaluate(() => document.querySelectorAll('[data-msg-id="msg_catchup_20"]').length);
          `,
        });
        assertEqual(count20, 1, 'Reconnect catch-up replay must render exactly 1 message');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T1-005',
      featureId: 33,
      tier: 1,
      name: 'Per-channel style override persists independently (chn_alpha vs chn_beta) across switch & reload',
      tags: ['chat-style', 'persistence', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{ alphaAfterReload: string; betaStyle: string }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="chat-style-toggle"]');
            // Toggle chn_alpha bubble -> compact
            await page.click('[data-testid="chat-style-toggle"]');
            // Switch to chn_beta (default compact), toggle to bubble
            await page.click('[data-testid="space-channel-chn_beta"]');
            await page.waitForFunction(() => window.__state.channelMeta && window.__state.channelMeta.id === 'chn_beta');
            await page.click('[data-testid="chat-style-toggle"]');
            const betaStyle = await page.evaluate(() => document.getElementById('message-stream-view').getAttribute('data-chat-style'));
            // Reload and check chn_alpha stays compact
            await page.reload({ waitUntil: 'domcontentloaded' });
            await page.waitForSelector('[data-testid="msg-row"]');
            const alphaAfterReload = await page.evaluate(() => document.getElementById('message-stream-view').getAttribute('data-chat-style'));
            return { alphaAfterReload, betaStyle };
          `,
        });
        assertEqual(res.betaStyle, 'bubble', 'chn_beta override must be bubble');
        assertEqual(res.alphaAfterReload, 'compact', 'chn_alpha override must persist as compact across reload');
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T2-001',
      featureId: 33,
      tier: 2,
      name: 'Author-grouping 5-minute BVA: +299,999ms & +300,000ms group (true) while +300,001ms starts new header (false)',
      tags: ['chat-style', 'compact', 'boundary', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx, {
          groupingTestMessages: true,
          compactDefault: true,
        });
        const res = await runPlaywrightScript<{ g1: string; g2: string; g2Exact: string; g3: string }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-msg-id="msg_g3"]');
            return await page.evaluate(() => ({
              g1: document.querySelector('[data-msg-id="msg_g1"]').getAttribute('data-grouped'),
              g2: document.querySelector('[data-msg-id="msg_g2"]').getAttribute('data-grouped'),
              g2Exact: document.querySelector('[data-msg-id="msg_g2_exact"]').getAttribute('data-grouped'),
              g3: document.querySelector('[data-msg-id="msg_g3"]').getAttribute('data-grouped')
            }));
          `,
        });
        assertEqual(res.g1, 'false', 'Root message g1 starts group');
        assertEqual(res.g2, 'true', 'Message at +299,999ms (<300s) must group');
        assertEqual(res.g2Exact, 'true', 'Message at exact +300,000ms (==300s) must group');
        assertEqual(res.g3, 'false', 'Message at +300,001ms (>300s) must NOT group');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T2-002',
      featureId: 33,
      tier: 2,
      name: 'Different author_id (even with identical display name) within 5s NEVER merges header',
      tags: ['chat-style', 'compact', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx, {
          groupingTestMessages: true,
          compactDefault: true,
        });
        const g4 = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-msg-id="msg_g4"]');
            return await page.evaluate(() => document.querySelector('[data-msg-id="msg_g4"]').getAttribute('data-grouped'));
          `,
        });
        assertEqual(g4, 'false', 'Different author_id must never group even with same display name');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T2-003',
      featureId: 33,
      tier: 2,
      name: 'System divider breaks compact grouping AND unknown message kind renders safe fallback without crash',
      tags: ['chat-style', 'compact', 'fallback', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx, {
          groupingTestMessages: true,
          compactDefault: true,
        });
        const g6 = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-msg-id="msg_g6"]');
            return await page.evaluate(() => document.querySelector('[data-msg-id="msg_g6"]').getAttribute('data-grouped'));
          `,
        });
        assertEqual(g6, 'false', 'Message after system divider must break grouping');

        const pwaUnknown = await resolvePwaUiTarget(ctx, { includeUnknownKind: true });
        const fallbackText = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwaUnknown.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="unknown-kind-fallback"]');
            return await page.locator('[data-testid="unknown-kind-fallback"]').textContent();
          `,
        });
        assert(
          fallbackText.includes('future_widget_v99'),
          `Unknown message kind must render graceful fallback, got ${fallbackText}`,
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T2-004',
      featureId: 33,
      tier: 2,
      name: 'Rapid 10x bubble <-> compact toggles preserve scroll & draft with zero duplicate nodes',
      tags: ['chat-style', 'stress', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const res = await runPlaywrightScript<{
          beforeCount: number;
          afterCount: number;
          draftValue: string;
          scrollBefore: number;
          scrollAfter: number;
          maxScroll: number;
        }>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.waitForSelector('[data-testid="msg-row"]');
            for (let m = 1; m <= 8; m++) {
              const msgText = 'Scroll filler message #' + m;
              await page.fill('[data-testid="composer-input"]', msgText);
              await page.click('[data-testid="composer-send"]');
              await page.waitForFunction(
                (txt) => {
                  const list = document.querySelector('[data-testid="message-list"]');
                  const inp = document.querySelector('[data-testid="composer-input"]');
                  return Boolean(list && (list.textContent || '').includes(txt) && inp && inp.value === '');
                },
                msgText
              );
            }
            await page.evaluate(() => {
              const list = document.getElementById('message-list');
              list.style.flex = 'none';
              list.style.height = '120px';
              list.style.maxHeight = '120px';
              list.scrollTop = 120;
            });
            const scrollBefore = await page.evaluate(() => document.getElementById('message-list').scrollTop);
            const maxScroll = await page.evaluate(() => {
              const l = document.getElementById('message-list');
              return l.scrollHeight - l.clientHeight;
            });
            const beforeCount = await page.locator('[data-testid="msg-row"]').count();
            await page.fill('[data-testid="composer-input"]', 'Rapid toggle draft');
            for (let i = 0; i < 10; i++) {
              await page.click('[data-testid="chat-style-toggle"]');
            }
            const afterCount = await page.locator('[data-testid="msg-row"]').count();
            const draftValue = await page.locator('[data-testid="composer-input"]').inputValue();
            const scrollAfter = await page.evaluate(() => document.getElementById('message-list').scrollTop);
            return { beforeCount, afterCount, draftValue, scrollBefore, scrollAfter, maxScroll };
          `,
        });
        assert(res.maxScroll >= 120, `Expected overflowing message-list (maxScroll >= 120), got ${res.maxScroll}`);
        assert(res.scrollBefore > 0, `Expected non-zero initial scrollTop, got ${res.scrollBefore}`);
        assert(
          res.scrollAfter > 0 && Math.abs(res.scrollAfter - res.scrollBefore) <= 20,
          `Rapid 10x toggle must preserve scrollTop (before=${res.scrollBefore}, after=${res.scrollAfter})`,
        );
        assertEqual(res.afterCount, res.beforeCount, 'Rapid 10x toggle must produce zero duplicate message nodes');
        assertEqual(res.draftValue, 'Rapid toggle draft', 'Rapid 10x toggle must preserve composer draft');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M4-F33-T2-005',
      featureId: 33,
      tier: 2,
      name: 'Invalid persisted style value ("neon_broken") in localStorage safely falls back to channel default',
      tags: ['chat-style', 'fallback', 'negative', 'playwright'],
      requires: ['playwright'],
      timeoutMs: 60_000,
      async run(ctx) {
        const pwa = await resolvePwaUiTarget(ctx);
        const resolvedStyle = await runPlaywrightScript<string>(ctx, {
          mode: 'browser',
          url: pwa.url,
          timeoutMs: 45_000,
          script: `
            await page.evaluate(() => localStorage.setItem('denv_chat_style_chn_alpha', 'neon_broken'));
            await page.reload({ waitUntil: 'domcontentloaded' });
            await page.waitForSelector('[data-testid="msg-row"]');
            return await page.evaluate(() => document.getElementById('message-stream-view').getAttribute('data-chat-style'));
          `,
        });
        assertEqual(resolvedStyle, 'bubble', 'Corrupted persisted style must fall back to channel default bubble');
      },
    }),
  );
}
