import fs from 'node:fs';
import path from 'node:path';
import { chromium, _electron, expect } from '@playwright/test';

const RESULT_MARKER = '__PW_RESULT__:';

function sanitizeEnv(baseEnv) {
  const cleaned = {};
  for (const [k, v] of Object.entries(baseEnv)) {
    if (v === undefined) continue;
    const lower = k.toLowerCase();
    if (lower === 'version' || lower === 'ice-version' || lower === 'electron_run_as_node') {
      continue;
    }
    cleaned[k] = v;
  }
  return cleaned;
}

async function main() {
  const payloadPath = process.argv[2];
  if (!payloadPath) {
    throw new Error('Usage: node _playwright_worker.mjs <payload.json>');
  }
  const req = JSON.parse(fs.readFileSync(path.resolve(payloadPath), 'utf8'));

  const consoleErrors = [];
  const pageErrors = [];
  const logs = [];
  let browser;
  let context;
  let electronApp;
  let page;

  try {
    const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
    const fn = new AsyncFunction(
      'args',
      `const { page, browser, context, electronApp, url, payload, expect, log } = args;\n${req.script}`,
    );

    if (req.mode === 'electron') {
      if (!req.electronBin || !fs.existsSync(req.electronBin)) {
        throw new Error(`Electron binary not found: ${req.electronBin || '<unset>'}`);
      }
      const env = {
        ...sanitizeEnv(process.env),
        ...(req.env ? sanitizeEnv(req.env) : {}),
      };
      electronApp = await _electron.launch({
        executablePath: req.electronBin,
        args: Array.isArray(req.electronArgs) ? req.electronArgs : [],
        env,
        timeout: req.timeoutMs ?? 30_000,
      });
      page = await electronApp.firstWindow({ timeout: req.timeoutMs ?? 30_000 });
      context = page.context();
    } else {
      const launchOpts = {
        headless: true,
        timeout: req.timeoutMs ?? 30_000,
        args: ['--no-sandbox', '--disable-dev-shm-usage'],
      };
      if (req.executablePath) {
        launchOpts.executablePath = req.executablePath;
      } else {
        launchOpts.channel = req.channel || 'chrome';
      }
      browser = await chromium.launch(launchOpts);
      context = await browser.newContext({
        viewport: req.viewport ?? { width: 1440, height: 900 },
      });
      page = await context.newPage();
    }

    page.on('console', (msg) => {
      if (msg.type() === 'error') {
        consoleErrors.push(msg.text());
      }
    });
    page.on('pageerror', (err) => {
      pageErrors.push(err instanceof Error ? err.stack || err.message : String(err));
    });

    if (req.url && req.mode !== 'electron') {
      await page.goto(req.url, { waitUntil: 'domcontentloaded', timeout: req.timeoutMs ?? 30_000 });
    }

    const result = await fn({
      page,
      browser,
      context,
      electronApp,
      url: req.url,
      payload: req.payload ?? {},
      expect,
      log: (m) => logs.push(String(m)),
    });

    const out = {
      ok: true,
      result: result ?? null,
      consoleErrors,
      pageErrors,
      logs,
    };
    process.stdout.write(`\n${RESULT_MARKER}${JSON.stringify(out)}\n`);
  } catch (err) {
    const out = {
      ok: false,
      error: err instanceof Error ? err.message : String(err),
      stack: err instanceof Error ? err.stack : undefined,
      consoleErrors,
      pageErrors,
      logs,
    };
    process.stdout.write(`\n${RESULT_MARKER}${JSON.stringify(out)}\n`);
    process.exitCode = 1;
  } finally {
    if (electronApp) {
      await electronApp.close().catch(() => {});
    }
    if (browser) {
      await browser.close().catch(() => {});
    }
  }
}

await main();
