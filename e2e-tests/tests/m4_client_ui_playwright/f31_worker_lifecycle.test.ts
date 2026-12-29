import fs from 'node:fs';
import path from 'node:path';
import { defineE2ETest, type TestRegistry } from '../../src/types.ts';
import {
  ChannelId, FrameType, decodeFrame, decodeJsonPayload, encodeFrame, encodeJsonFrame,
} from '../../src/helpers/ws_frame.ts';
import { assertEqual, requireMock, runPlaywrightScript } from './_mock_harness.ts';

// CI builds the Vite assets before M4. Only the remote gateway is mocked here.
// Use a real worker, two browser tabs and real IndexedDB transactions.
export function registerTests(registry: TestRegistry): void {
  registry.register(defineE2ETest({
    id: 'E2E-M4-F31-T1-006',
    featureId: 31,
    tier: 1,
    name: 'Production TS workers isolate logins, share live sessions and retain bounded history',
    tags: ['worker', 'playwright', 'indexeddb'],
    requires: ['playwright'],
    timeoutMs: 60_000,
    async run(ctx) {
      requireMock(ctx.mode === 'mock', ctx, 'Uses a loopback WebSocket gateway');
      const dir = path.join(ctx.config.repoRoot, 'services/server/internal/webui/dist/assets');
      const assets = new Map<string, Bun.BunFile>();
      for (const kind of ['sharedWorker', 'dedicatedWorker']) {
        const file = fs.readdirSync(dir).find((item) => item.startsWith(kind + '-') && item.endsWith('.js'));
        if (!file) throw new Error('Run bun run build:web before the worker tests');
        assets.set('/' + kind + '.js', Bun.file(path.join(dir, file)));
      }
      let handshakes = 0;
      const server = Bun.serve({
        hostname: '127.0.0.1',
        port: 0,
        fetch(req, srv) {
          const pathname = new URL(req.url).pathname;
          if (pathname === '/ws/v1' && srv.upgrade(req)) return;
          const asset = assets.get(pathname);
          if (asset) return new Response(asset, { headers: { 'Content-Type': 'text/javascript' } });
          if (pathname === '/count') return Response.json(handshakes);
          return new Response('<!doctype html><title>Denv worker test</title>', {
            headers: { 'Content-Type': 'text/html' },
          });
        },
        websocket: {
          message(ws, raw) {
            if (typeof raw === 'string') throw new Error('Expected a binary frame');
            const { frame } = decodeFrame(raw);
            const reqId = frame.reqId;
            if (frame.frameType === FrameType.PING) {
              ws.send(encodeFrame({ channelId: ChannelId.CTRL, frameType: FrameType.PONG, reqId, flags: 0, payload: new Uint8Array() }));
              return;
            }
            const env = decodeJsonPayload<{ op: string; data: { token: string; conversation_id: string } }>(frame);
            if (env.op === 'ctrl.hello') {
              handshakes++;
              ws.send(encodeJsonFrame(ChannelId.CTRL, 'ctrl.hello_ok', {
                user: { id: env.data.token === 'test-b' ? 'b' : 'a' }, channel_id: 'chn_1',
              }, { reqId, frameType: FrameType.ACK }));
            } else if (env.op === 'im.send') {
              ws.send(encodeJsonFrame(ChannelId.IM, 'im.send', {
                message_id: 'sent', conversation_id: env.data.conversation_id, seq: 201, deduplicated: true,
              }, { reqId, frameType: FrameType.ACK }));
            }
          },
        },
      });
      ctx.onCleanup(() => server.stop(true));
      const result = await runPlaywrightScript<number>(ctx, {
        mode: 'browser',
        url: server.url.href,
        timeoutMs: 45_000,
        script: `
          const open = async (tab, user, shared = true) => {
            if (tab !== page) await tab.goto(url);
            await tab.evaluate(({ user, shared }) => {
              const worker = shared
                ? new SharedWorker('/sharedWorker.js', { type: 'module' })
                : new Worker('/dedicatedWorker.js', { type: 'module' });
              const port = shared ? worker.port : worker;
              const events = window.events = [];
              const pending = new Map();
              port.onmessage = ({ data }) => {
                events.push(data);
                const done = pending.get(data.request_id);
                if (done) { pending.delete(data.request_id); done(data); }
              };
              window.command = (op, data) => new Promise((resolve, reject) => {
                const request_id = 'r' + events.length;
                pending.set(request_id, r => r.ok ? resolve(r.data) : reject(new Error(r.error.message)));
                port.postMessage({ op, request_id, data, channel_id: 'chn_1' });
              });
              window.leave = () => {
                if (shared) { port.postMessage({ type: 'port_close' }); port.close(); }
                else worker.terminate();
              };
              port.postMessage({ type: 'init', channel_id: 'chn_1', user_id: user, device_id: 'dev',
                token: 'test-' + user, base_url: location.origin, wsUrl: location.origin });
            }, { user, shared });
            await tab.waitForFunction(() => window.events.some(e => e.type === 'ws.hello_ok'));
          };
          const count = () => page.evaluate(() => fetch('/count').then(r => r.json()));
          const other = await context.newPage();
          await open(page, 'a');
          await open(other, 'a');
          expect(await count()).toBe(1);
          await page.evaluate(() => window.command('cache.upsert_messages', {
            items: Array.from({ length: 200 }, (_, i) => ({ id: 'm' + i, conversation_id: 'c', seq: i + 1 }))
          }));
          const list = tab => tab.evaluate(async () => (await window.command(
            'cache.list_messages', { conversation_id: 'c', limit: 3 })).items.map(m => m.seq));
          expect(await list(other)).toEqual([198, 199, 200]);
          expect(await page.evaluate(() => window.events.filter(e => e.type === 'worker.command_response').length)).toBe(1);
          await other.evaluate(() => window.leave());
          await other.close();
          const status = await page.evaluate(() => window.command('channel.status'));
          expect(status.connected).toBe(true);
          await page.evaluate(() => window.command('im.send', {
            conversation_id: 'c', client_msg_id: 'client1', body: 'hello'
          }));
          await expect.poll(() => page.evaluate(async () => (await window.command('outbox.list')).items.length)).toBe(0);
          const separate = await context.newPage();
          await open(separate, 'b');
          expect(await list(separate)).toEqual([]);
          const dedicated = await context.newPage();
          await open(dedicated, 'a', false);
          expect(await list(dedicated)).toEqual([198, 199, 200]);
          expect(await page.evaluate(() => window.events.filter(e => e.type === 'ws.hello_ok').length)).toBe(1);
          return count();
        `,
      });
      assertEqual(result, 3, 'Expected two different shared logins and one dedicated worker');
    },
  }));
}
