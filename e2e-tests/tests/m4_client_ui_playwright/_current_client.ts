import fs from 'node:fs';
import path from 'node:path';
import type { TestContext } from '../../src/types.ts';

export async function runNative(ctx: TestContext, command: string[]): Promise<string> {
  const child = Bun.spawn(command, {
    cwd: path.join(ctx.config.repoRoot, 'apps/client-mygo'),
    env: { ...process.env, CGO_ENABLED: '0', GOWORK: 'off' },
    stdout: 'pipe',
    stderr: 'pipe',
  });
  ctx.onCleanup(() => { if (child.exitCode === null) child.kill(); });
  const [code, out, err] = await Promise.all([
    child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
  ]);
  if (code !== 0) throw new Error(`${command.join(' ')} exited with ${code}\n${out}\n${err}`);
  return out + err;
}

export function generatedGoContracts(root: string): string[] {
  return ['packages/denv-go/protocol', 'services/server/internal/protocol']
    .map((dir) => fs.readFileSync(path.join(root, dir, 'gen_types.go'), 'utf8'));
}

export function workerAssets(root: string) {
  const dir = path.join(root, 'services/server/internal/webui/dist/assets');
  const assets = new Map<string, Bun.BunFile>();
  for (const kind of ['sharedWorker', 'dedicatedWorker']) {
    const files = fs.readdirSync(dir).filter((item) => item.startsWith(kind + '-') && item.endsWith('.js'));
    if (files.length !== 1) throw new Error(`Expected a single ${kind} bundle. Run bun run build:web before M4`);
    assets.set('/' + kind + '.js', Bun.file(path.join(dir, files[0]!)));
  }
  return assets;
}

export function serveWorkers(ctx: TestContext) {
  const assets = workerAssets(ctx.config.repoRoot);
  const requests: string[] = [];
  const server = Bun.serve({
    hostname: '127.0.0.1',
    port: 0,
    fetch(req) {
      const pathname = new URL(req.url).pathname;
      requests.push(pathname);
      const asset = assets.get(pathname);
      if (asset) return new Response(asset, { headers: { 'Content-Type': 'text/javascript' } });
      if (pathname === '/') return new Response('<!doctype html><title>Worker</title><link rel="icon" href="data:,">', {
        headers: { 'Content-Type': 'text/html' },
      });
      return new Response(null, { status: 404 });
    },
  });
  ctx.onCleanup(() => server.stop(true));
  return { url: server.url.href, requests };
}
