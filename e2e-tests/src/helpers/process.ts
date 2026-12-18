import fs from 'node:fs';
import net from 'node:net';
import path from 'node:path';

export interface ManagedProcess {
  pid: number;
  exitCode: Promise<number>;
  killTree(): Promise<void>;
  stdoutText(): string;
  stderrText(): string;
}

const INTERFERENCE_ENV_KEYS = new Set(['version', 'ice-version', 'electron_run_as_node']);

export function sanitizeDotnetEnv(baseEnv: NodeJS.ProcessEnv = process.env): Record<string, string> {
  const cleaned: Record<string, string> = {};
  for (const [key, value] of Object.entries(baseEnv)) {
    if (value === undefined) continue;
    if (INTERFERENCE_ENV_KEYS.has(key.toLowerCase())) {
      continue;
    }
    cleaned[key] = value;
  }
  return cleaned;
}

function sanitizeEnvKeysInPlace(env: Record<string, string>): void {
  for (const key of Object.keys(env)) {
    if (INTERFERENCE_ENV_KEYS.has(key.toLowerCase())) {
      delete env[key];
    }
  }
}

function getEnvInsensitive(env: Record<string, string>, targetKey: string): string | undefined {
  const lower = targetKey.toLowerCase();
  for (const [key, value] of Object.entries(env)) {
    if (key.toLowerCase() === lower) {
      return value;
    }
  }
  return undefined;
}

function deleteEnvInsensitive(env: Record<string, string>, targetKey: string): void {
  const lower = targetKey.toLowerCase();
  for (const key of Object.keys(env)) {
    if (key.toLowerCase() === lower) {
      delete env[key];
    }
  }
}

function resolveDotnetScriptPath(cwdOrRoot?: string, repoRoot?: string): string | null {
  if (repoRoot !== undefined && repoRoot !== '') {
    const explicit = path.resolve(repoRoot, 'scripts', 'dotnet.mjs');
    return fs.existsSync(explicit) ? explicit : null;
  }

  const candidates: string[] = [];
  if (cwdOrRoot) {
    candidates.push(path.resolve(cwdOrRoot, 'scripts', 'dotnet.mjs'));
  }
  candidates.push(path.resolve(import.meta.dir, '../../..', 'scripts', 'dotnet.mjs'));

  for (const candidate of candidates) {
    if (fs.existsSync(candidate)) {
      return candidate;
    }
  }
  return null;
}

function applyUserLocalDotnetFallback(env: Record<string, string>): void {
  const exeName = process.platform === 'win32' ? 'dotnet.exe' : 'dotnet';
  const explicitRoot = getEnvInsensitive(env, 'TINADEC_DOTNET_ROOT')?.trim();
  const localAppData = getEnvInsensitive(env, 'LOCALAPPDATA')?.trim();

  const candidates: string[] = [];
  if (explicitRoot) candidates.push(path.resolve(explicitRoot));
  if (localAppData) {
    candidates.push(path.resolve(localAppData, 'TinadecDenv', 'dotnet'));
    candidates.push(path.resolve(localAppData, 'Microsoft', 'dotnet'));
  }

  let matchedRoot: string | null = null;
  for (const dir of candidates) {
    if (fs.existsSync(path.join(dir, exeName)) && fs.existsSync(path.join(dir, 'sdk', '11.0.100'))) {
      matchedRoot = dir;
      break;
    }
  }
  if (!matchedRoot) {
    for (const dir of candidates) {
      if (fs.existsSync(path.join(dir, exeName))) {
        matchedRoot = dir;
        break;
      }
    }
  }
  if (!matchedRoot) return;

  const existingPath = getEnvInsensitive(env, 'PATH') ?? '';
  deleteEnvInsensitive(env, 'PATH');
  deleteEnvInsensitive(env, 'DOTNET_ROOT');
  deleteEnvInsensitive(env, 'DOTNET_MULTILEVEL_LOOKUP');

  env.DOTNET_ROOT = matchedRoot;
  env.DOTNET_MULTILEVEL_LOOKUP = '0';

  const normalizeEntry = (entry: string) => {
    let trimmed = entry.trim();
    if (trimmed.length > 1 && !/^[A-Za-z]:[/\\]$/.test(trimmed)) {
      trimmed = trimmed.replace(/[/\\]+$/, '');
    }
    return process.platform === 'win32' ? trimmed.toLowerCase() : trimmed;
  };
  const targetNorm = normalizeEntry(matchedRoot);
  const filtered = existingPath
    .split(path.delimiter)
    .map((e) => e.trim())
    .filter((e) => e.length > 0 && normalizeEntry(e) !== targetNorm);
  env.PATH = [matchedRoot, ...filtered].join(path.delimiter);
}

export function spawnManaged(opts: {
  cmd: string[];
  cwd?: string;
  repoRoot?: string;
  env?: Record<string, string>;
  sanitizeDotnet?: boolean;
  stdoutLog?: string;
  stderrLog?: string;
}): ManagedProcess {
  const cmd0 = opts.cmd[0] ?? '';
  const isBareDotnet = cmd0.toLowerCase() === 'dotnet' || cmd0.toLowerCase() === 'dotnet.exe';
  const shouldSanitize = Boolean(opts.sanitizeDotnet || isBareDotnet);

  const baseEnv = shouldSanitize ? sanitizeDotnetEnv(process.env) : { ...process.env };
  const mergedEnv: Record<string, string> = {};
  for (const [k, v] of Object.entries(baseEnv)) {
    if (v !== undefined) mergedEnv[k] = v;
  }
  if (opts.env) {
    for (const [k, v] of Object.entries(opts.env)) {
      mergedEnv[k] = v;
    }
  }
  if (shouldSanitize) {
    sanitizeEnvKeysInPlace(mergedEnv);
  }

  let spawnCmd = opts.cmd;
  if (isBareDotnet) {
    const dotnetScriptPath = resolveDotnetScriptPath(opts.cwd, opts.repoRoot);
    if (dotnetScriptPath) {
      spawnCmd = ['node', dotnetScriptPath, ...opts.cmd.slice(1)];
    } else {
      applyUserLocalDotnetFallback(mergedEnv);
    }
  }

  let stdoutBuf = '';
  let stderrBuf = '';

  const proc = Bun.spawn(spawnCmd, {
    cwd: opts.cwd,
    env: mergedEnv,
    stdout: 'pipe',
    stderr: 'pipe',
  });

  const pumpStream = async (
    stream: ReadableStream<Uint8Array> | null | undefined,
    onChunk: (text: string) => void,
    logPath?: string,
  ) => {
    if (!stream) return;
    const decoder = new TextDecoder();
    if (logPath) {
      fs.mkdirSync(path.dirname(logPath), { recursive: true });
      fs.writeFileSync(logPath, '', 'utf8');
    }
    const reader = stream.getReader();
    try {
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        const chunk = decoder.decode(value, { stream: true });
        onChunk(chunk);
        if (logPath) {
          fs.appendFileSync(logPath, chunk, 'utf8');
        }
      }
      const tail = decoder.decode();
      if (tail) {
        onChunk(tail);
        if (logPath) fs.appendFileSync(logPath, tail, 'utf8');
      }
    } catch {
      // Ignore stream close errors during teardown
    }
  };

  const stdoutDone = pumpStream(
    proc.stdout,
    (t) => {
      stdoutBuf += t;
    },
    opts.stdoutLog,
  );
  const stderrDone = pumpStream(
    proc.stderr,
    (t) => {
      stderrBuf += t;
    },
    opts.stderrLog,
  );

  let exited = false;
  const exitCode = proc.exited.then(async (code) => {
    exited = true;
    await Promise.allSettled([stdoutDone, stderrDone]);
    return code;
  });

  return {
    pid: proc.pid,
    exitCode,
    stdoutText: () => stdoutBuf,
    stderrText: () => stderrBuf,
    async killTree() {
      if (exited) return;
      try {
        proc.kill();
      } catch {
        // ignore
      }
      const timeout = new Promise<'timeout'>((resolve) => setTimeout(() => resolve('timeout'), 2000));
      const race = await Promise.race([exitCode.then(() => 'exited' as const), timeout]);
      if (race === 'timeout' && !exited) {
        if (process.platform === 'win32') {
          try {
            const killer = Bun.spawn(['taskkill', '/PID', String(proc.pid), '/T', '/F'], {
              stdout: 'ignore',
              stderr: 'ignore',
            });
            await killer.exited;
          } catch {
            // ignore
          }
        } else {
          try {
            proc.kill('SIGKILL');
          } catch {
            // ignore
          }
        }
        await Promise.race([exitCode, new Promise((r) => setTimeout(r, 2000))]);
      }
    },
  };
}

export function spawnDotnet(
  args: string[],
  opts?: Omit<Parameters<typeof spawnManaged>[0], 'cmd'>,
): ManagedProcess {
  return spawnManaged({
    ...opts,
    cmd: ['dotnet', ...args],
    sanitizeDotnet: true,
  });
}

export async function waitForHttpReady(
  url: string,
  opts: { timeoutMs?: number; intervalMs?: number; expectedStatuses?: number[] } = {},
): Promise<void> {
  const timeoutMs = opts.timeoutMs ?? 15_000;
  const intervalMs = opts.intervalMs ?? 150;
  const expected = new Set(opts.expectedStatuses ?? [200, 204]);
  const deadline = Date.now() + timeoutMs;
  let lastErr: unknown;

  while (Date.now() < deadline) {
    try {
      const res = await fetch(url, { signal: AbortSignal.timeout(2000) });
      if (expected.has(res.status)) {
        return;
      }
      lastErr = new Error(`Unexpected status ${res.status} from ${url}`);
    } catch (err) {
      lastErr = err;
    }
    await Bun.sleep(intervalMs);
  }
  throw new Error(`Timed out waiting for HTTP readiness at ${url}: ${String(lastErr)}`);
}

export async function allocateEphemeralPort(host = '127.0.0.1'): Promise<number> {
  return await new Promise<number>((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, host, () => {
      const addr = srv.address();
      if (!addr || typeof addr === 'string') {
        srv.close(() => reject(new Error('Failed to allocate ephemeral port')));
        return;
      }
      const { port } = addr;
      srv.close((err) => {
        if (err) reject(err);
        else resolve(port);
      });
    });
  });
}
