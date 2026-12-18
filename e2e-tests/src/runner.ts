import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { loadConfig } from './config.ts';
import { createMockHubController } from './helpers/mocks.ts';
import {
  type E2EConfig,
  type E2ETestDefinition,
  type ExecutionMode,
  type JsonReport,
  MissingLiveCapabilityError,
  type TestContext,
  type TestRegistry,
  type TestRunResult,
  type TestTier,
} from './types.ts';

export interface CliOptions {
  list: boolean;
  dryRun: boolean;
  mode: ExecutionMode;
  tiers: Set<TestTier>;
  filter?: string;
  jsonReport?: string;
  allowMissingLive: boolean;
}

export function createRegistry(): TestRegistry {
  const items: E2ETestDefinition[] = [];
  return {
    register(test: E2ETestDefinition) {
      items.push(test);
    },
    list() {
      return items;
    },
  };
}

export function parseCliArgs(argv: string[]): CliOptions {
  const envMode = (process.env.DENV_E2E_MODE || 'mock').toLowerCase() === 'live' ? 'live' : 'mock';
  const opts: CliOptions = {
    list: false,
    dryRun: false,
    mode: envMode,
    tiers: new Set<TestTier>([1, 2, 3, 4]),
    allowMissingLive: process.env.DENV_ALLOW_MISSING_LIVE === '1',
  };

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    const nextVal = (flag: string): string => {
      const val = argv[++i];
      if (!val) throw new Error(`Missing value after ${flag}`);
      return val;
    };

    if (arg === '--list') {
      opts.list = true;
    } else if (arg === '--dry-run') {
      opts.dryRun = true;
    } else if (arg === '--allow-missing-live') {
      opts.allowMissingLive = true;
    } else if (arg === '--mode' || arg.startsWith('--mode=')) {
      const val = (arg === '--mode' ? nextVal('--mode') : arg.slice('--mode='.length)).toLowerCase();
      if (val !== 'mock' && val !== 'live') {
        throw new Error(`Invalid --mode value '${val}'. Expected 'mock' or 'live'.`);
      }
      opts.mode = val;
    } else if (arg === '--tier' || arg.startsWith('--tier=')) {
      const val = (arg === '--tier' ? nextVal('--tier') : arg.slice('--tier='.length)).toLowerCase();
      if (val === 'all') {
        opts.tiers = new Set<TestTier>([1, 2, 3, 4]);
      } else {
        const parsed = new Set<TestTier>();
        for (const part of val.split(',')) {
          const n = Number.parseInt(part.trim(), 10);
          if (n !== 1 && n !== 2 && n !== 3 && n !== 4) {
            throw new Error(`Invalid tier '${part}'. Expected 1, 2, 3, 4, or all.`);
          }
          parsed.add(n as TestTier);
        }
        opts.tiers = parsed;
      }
    } else if (arg === '--filter' || arg.startsWith('--filter=')) {
      opts.filter = arg === '--filter' ? nextVal('--filter') : arg.slice('--filter='.length);
    } else if (arg === '--json-report' || arg.startsWith('--json-report=')) {
      opts.jsonReport =
        arg === '--json-report' ? nextVal('--json-report') : arg.slice('--json-report='.length);
    } else {
      throw new Error(`Unknown CLI flag '${arg}'`);
    }
  }

  return opts;
}

export async function discoverTests(e2eRoot?: string): Promise<E2ETestDefinition[]> {
  const root = e2eRoot ?? path.resolve(import.meta.dir, '..');
  const glob = new Bun.Glob('tests/*/*.test.ts');
  const files: string[] = [];
  for await (const rel of glob.scan({ cwd: root })) {
    files.push(path.resolve(root, rel));
  }
  files.sort((a, b) => a.localeCompare(b));

  const registry = createRegistry();
  for (const file of files) {
    const mod = (await import(pathToFileURL(file).href)) as {
      registerTests?: (reg: TestRegistry) => void;
    };
    if (typeof mod.registerTests !== 'function') {
      throw new Error(`Test module ${file} must export registerTests(registry)`);
    }
    mod.registerTests(registry);
  }
  return [...registry.list()];
}

export function validateTests(tests: readonly E2ETestDefinition[]): string[] {
  const errors: string[] = [];
  const seenIds = new Set<string>();

  for (const t of tests) {
    if (!t.id || typeof t.id !== 'string') {
      errors.push('Test missing non-empty id');
      continue;
    }
    if (seenIds.has(t.id)) {
      errors.push(`Duplicate test id '${t.id}'`);
    }
    seenIds.add(t.id);

    if (!Number.isInteger(t.featureId) || t.featureId < 1 || t.featureId > 35) {
      errors.push(`Test '${t.id}' has invalid featureId=${t.featureId} (expected 1..35)`);
    }
    if (t.tier !== 1 && t.tier !== 2 && t.tier !== 3 && t.tier !== 4) {
      errors.push(`Test '${t.id}' has invalid tier=${String(t.tier)} (expected 1..4)`);
    }
    if (!Array.isArray(t.tags) || t.tags.length === 0) {
      errors.push(`Test '${t.id}' must declare at least one tag`);
    }
    if (!Array.isArray(t.requires) || t.requires.length === 0) {
      errors.push(`Test '${t.id}' must declare at least one capability in 'requires'`);
    }
    if (typeof t.run !== 'function') {
      errors.push(`Test '${t.id}' missing run(ctx) function`);
    }
  }
  return errors;
}

function compileFilterMatcher(pattern?: string): (test: E2ETestDefinition) => boolean {
  if (!pattern) return () => true;
  let rx: RegExp | null = null;
  if (pattern.startsWith('/') && pattern.endsWith('/') && pattern.length > 2) {
    try {
      rx = new RegExp(pattern.slice(1, -1), 'i');
    } catch (err) {
      throw new Error(
        `Invalid --filter regex '${pattern}': ${err instanceof Error ? err.message : String(err)}`,
      );
    }
  }
  const needle = pattern.toLowerCase();
  return (test: E2ETestDefinition) => {
    const featureTag = `F${String(test.featureId).padStart(2, '0')}`;
    const featureRaw = `F${test.featureId}`;
    const haystack = `${test.id} ${test.name} ${featureTag} ${featureRaw} ${test.tags.join(' ')}`;
    return rx ? rx.test(haystack) : haystack.toLowerCase().includes(needle);
  };
}

function computeSummary(results: TestRunResult[]): JsonReport['summary'] {
  const byTier: Record<TestTier, number> = { 1: 0, 2: 0, 3: 0, 4: 0 };
  const byFeature: Record<number, number> = {};
  let passed = 0;
  let failed = 0;
  let skipped = 0;

  for (const r of results) {
    if (r.status === 'passed') passed++;
    else if (r.status === 'failed') failed++;
    else skipped++;

    byTier[r.tier] = (byTier[r.tier] ?? 0) + 1;
    byFeature[r.featureId] = (byFeature[r.featureId] ?? 0) + 1;
  }

  return {
    total: results.length,
    passed,
    failed,
    skipped,
    byTier,
    byFeature,
  };
}

function writeJsonReportAtomic(targetPath: string, report: JsonReport): void {
  const resolved = path.resolve(targetPath);
  fs.mkdirSync(path.dirname(resolved), { recursive: true });
  const tmp = `${resolved}.${crypto.randomBytes(4).toString('hex')}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(report, null, 2), 'utf8');
  fs.renameSync(tmp, resolved);
}

export async function runSuite(
  cliOpts: CliOptions,
  configOverrides: Partial<E2EConfig> = {},
): Promise<{ exitCode: number; report?: JsonReport }> {
  const config = loadConfig({
    mode: cliOpts.mode,
    allowMissingLive: cliOpts.allowMissingLive,
    ...configOverrides,
  });
  const allTests = await discoverTests();
  const validationErrors = validateTests(allTests);
  if (validationErrors.length > 0) {
    for (const err of validationErrors) {
      console.error(`[VALIDATION ERROR] ${err}`);
    }
    return { exitCode: 1 };
  }

  let filterMatcher: (test: E2ETestDefinition) => boolean;
  try {
    filterMatcher = compileFilterMatcher(cliOpts.filter);
  } catch (err) {
    console.error(`[CLI ERROR] ${err instanceof Error ? err.message : String(err)}`);
    return { exitCode: 1 };
  }

  const selected = allTests.filter(
    (t) => cliOpts.tiers.has(t.tier) && filterMatcher(t),
  );

  if (cliOpts.list || cliOpts.dryRun) {
    for (const t of selected) {
      const fStr = `F${String(t.featureId).padStart(2, '0')}`;
      console.log(`${t.id}\t[T${t.tier}]\t[${fStr}]\t${t.name}`);
    }
    const tierCounts: Record<TestTier, number> = { 1: 0, 2: 0, 3: 0, 4: 0 };
    const features = new Set<number>();
    for (const t of selected) {
      tierCounts[t.tier]++;
      features.add(t.featureId);
    }
    console.log(
      `\nTotal: ${selected.length} tests across ${features.size} features (T1=${tierCounts[1]}, T2=${tierCounts[2]}, T3=${tierCounts[3]}, T4=${tierCounts[4]})`,
    );
    if (cliOpts.dryRun) {
      console.log('Dry-run validation: OK (0 execution side effects)');
    }
    return { exitCode: 0 };
  }

  const runId = `run_${new Date().toISOString().replace(/[:.]/g, '-')}_${crypto.randomBytes(3).toString('hex')}`;
  const startedAt = new Date().toISOString();
  const results: TestRunResult[] = [];
  fs.mkdirSync(config.tempRoot, { recursive: true });

  for (const test of selected) {
    const t0 = Date.now();
    const tempDir = fs.mkdtempSync(path.join(config.tempRoot, `${test.id}_`));
    const cleanupFns: Array<() => Promise<void> | void> = [];
    const mocks = createMockHubController();
    const logs: string[] = [];

    const ctx: TestContext = {
      mode: config.mode,
      config,
      tempDir,
      cleanupFns,
      onCleanup(fn) {
        cleanupFns.push(fn);
      },
      log(msg) {
        logs.push(msg);
      },
      mocks,
    };

    let status: 'passed' | 'failed' | 'skipped' = 'passed';
    let errorMsg: string | undefined;
    let timeoutHandle: ReturnType<typeof setTimeout> | undefined;

    try {
      const timeoutMs = test.timeoutMs ?? 30_000;
      await Promise.race([
        test.run(ctx),
        new Promise<never>((_, reject) => {
          timeoutHandle = setTimeout(
            () => reject(new Error(`Test ${test.id} timed out after ${timeoutMs}ms`)),
            timeoutMs,
          );
        }),
      ]);
    } catch (err) {
      if (
        config.mode === 'live' &&
        config.allowMissingLive &&
        err instanceof MissingLiveCapabilityError
      ) {
        status = 'skipped';
        errorMsg = err.message;
      } else {
        status = 'failed';
        errorMsg = err instanceof Error ? err.stack || err.message : String(err);
      }
    } finally {
      if (timeoutHandle !== undefined) {
        clearTimeout(timeoutHandle);
      }
      while (cleanupFns.length > 0) {
        const fn = cleanupFns.pop()!;
        try {
          await fn();
        } catch {
          // best-effort teardown
        }
      }
      await mocks.stopAll();
      try {
        fs.rmSync(tempDir, { recursive: true, force: true });
      } catch {
        // best-effort temp cleanup
      }
    }

    const durationMs = Date.now() - t0;
    results.push({
      id: test.id,
      featureId: test.featureId,
      tier: test.tier,
      name: test.name,
      status,
      durationMs,
      error: errorMsg,
    });

    const badge = status === 'passed' ? 'PASS' : status === 'skipped' ? 'SKIP' : 'FAIL';
    console.log(`[${badge}] ${test.id} (${durationMs}ms) ${test.name}`);
    if (status === 'failed' && errorMsg) {
      console.error(`  -> ${errorMsg}`);
      if (logs.length > 0) {
        console.error(`  -> logs: ${logs.join(' | ')}`);
      }
    }
  }

  const finishedAt = new Date().toISOString();
  const report: JsonReport = {
    runId,
    mode: config.mode,
    startedAt,
    finishedAt,
    summary: computeSummary(results),
    results,
  };

  if (cliOpts.jsonReport) {
    writeJsonReportAtomic(cliOpts.jsonReport, report);
  }

  console.log(
    `\nSummary (${config.mode}): ${report.summary.passed}/${report.summary.total} passed, ${report.summary.failed} failed, ${report.summary.skipped} skipped`,
  );

  return {
    exitCode: report.summary.failed > 0 ? 1 : 0,
    report,
  };
}

if (import.meta.main) {
  try {
    const cli = parseCliArgs(Bun.argv.slice(2));
    const { exitCode } = await runSuite(cli);
    process.exit(exitCode);
  } catch (err) {
    console.error(`[CLI ERROR] ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
