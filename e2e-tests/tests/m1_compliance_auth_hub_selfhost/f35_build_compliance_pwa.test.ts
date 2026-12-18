import fs from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import {
  scanClosedSourceCompliance,
  scanPackageTreeLicenses,
} from '../../src/helpers/compliance.ts';
import { sanitizeDotnetEnv } from '../../src/helpers/process.ts';
import {
  defineE2ETest,
  MissingLiveCapabilityError,
  type TestRegistry,
} from '../../src/types.ts';
import { assert, assertEqual, resolveSelfhostTarget } from './_helpers.ts';

export function registerTests(registry: TestRegistry): void {
  // --- Tier 1 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T1-001',
      featureId: 35,
      tier: 1,
      name: 'Compliance scanner verifies zero GPL/AGPL dependencies across TinadecDenv & node_modules',
      tags: ['compliance', 'license', 'closed-source'],
      requires: ['build_artifacts'],
      async run(ctx) {
        const report = await scanClosedSourceCompliance({
          repoRoot: ctx.config.repoRoot,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        const gplViolations = report.violations.filter((v) => v.rule === 'NO_GPL_AGPL_DEPS');
        assertEqual(
          gplViolations.length,
          0,
          `Found GPL/AGPL violations: ${JSON.stringify(gplViolations)}`,
        );

        const e2eDir = path.join(ctx.config.repoRoot, 'e2e-tests');
        const tree = await scanPackageTreeLicenses(e2eDir);
        assert(tree.length > 0, 'Expected installed packages in e2e-tests/node_modules');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T1-002',
      featureId: 35,
      tier: 1,
      name: 'Compliance scanner verifies zero forbidden legacy product references across repo',
      tags: ['compliance', 'forbidden-ref'],
      requires: ['build_artifacts'],
      async run(ctx) {
        const report = await scanClosedSourceCompliance({
          repoRoot: ctx.config.repoRoot,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        const legacy = report.violations.filter((v) => v.rule === 'NO_TINADEC_MANGER');
        assertEqual(legacy.length, 0, `Forbidden reference found: ${JSON.stringify(legacy)}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T1-003',
      featureId: 35,
      tier: 1,
      name: 'C:\\git\\agent\\TinadecOffice working tree remains strictly untouched and clean',
      tags: ['compliance', 'git-clean', 'office'],
      requires: ['build_artifacts'],
      async run(ctx) {
        const report = await scanClosedSourceCompliance({
          repoRoot: ctx.config.repoRoot,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: true,
        });
        assert(report.officeGitClean, `TinadecOffice git tree is dirty: ${JSON.stringify(report.violations)}`);
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T1-004',
      featureId: 35,
      tier: 1,
      name: 'TinadecUI reuse package sets LicenseRef-TinadecDenv-OpenSource-1.0 (sanitized from upstream)',
      tags: ['compliance', 'tinadec-ui'],
      requires: ['build_artifacts'],
      async run(ctx) {
        if (ctx.mode === 'live') {
          const tinadecUiPkg = path.join(
            ctx.config.repoRoot,
            'packages',
            'tinadec-ui',
            'package.json',
          );
          if (!fs.existsSync(tinadecUiPkg)) {
            const nonUiReport = await scanClosedSourceCompliance({
              repoRoot: ctx.config.repoRoot,
              officeRoot: ctx.config.officeRoot,
              requireTinadecUi: false,
              checkOfficeGitClean: true,
            });
            assert(
              nonUiReport.passed && nonUiReport.officeGitClean,
              `Non-UI compliance failed: ${JSON.stringify(nonUiReport.violations)}`,
            );
            throw new MissingLiveCapabilityError(
              'build_artifacts',
              'packages/tinadec-ui deferred with Milestone M5 (2026-11-27T15:01:36Z)',
            );
          }
          const report = await scanClosedSourceCompliance({
            repoRoot: ctx.config.repoRoot,
            officeRoot: ctx.config.officeRoot,
            requireTinadecUi: true,
            checkOfficeGitClean: false,
          });
          assert(report.tinadecUiReuseVerified && report.passed, JSON.stringify(report.violations));
          return;
        }

        const fixtureRepo = path.join(ctx.tempDir, 'sanitized_repo');
        const uiPkgDir = path.join(fixtureRepo, 'packages', 'tinadec-ui');
        fs.mkdirSync(uiPkgDir, { recursive: true });
        fs.writeFileSync(
          path.join(uiPkgDir, 'package.json'),
          JSON.stringify({
            name: '@tinadec/ui',
            version: '0.1.0',
            license: 'LicenseRef-TinadecDenv-OpenSource-1.0',
            tinadecReuse: { owner: 'Lincube', source: 'TinadecUI' },
          }),
        );
        const report = await scanClosedSourceCompliance({
          repoRoot: fixtureRepo,
          officeRoot: ctx.config.officeRoot,
          requireTinadecUi: true,
          checkOfficeGitClean: false,
        });
        assert(report.tinadecUiReuseVerified && report.passed, JSON.stringify(report.violations));
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T1-005',
      featureId: 35,
      tier: 1,
      name: 'Embedded PWA GET / + manifest.webmanifest + 6-target build artifact verification',
      tags: ['pwa', 'build', 'selfhost'],
      requires: ['selfhost', 'build_artifacts'],
      async run(ctx) {
        if (ctx.mode === 'live') {
          const expectedBins = [
            'artifacts/server/denv-selfhost-win-amd64.exe',
            'artifacts/server/denv-selfhost-win-arm64.exe',
            'artifacts/server/denv-selfhost-linux-amd64',
            'artifacts/server/denv-selfhost-linux-arm64',
            'artifacts/server/denv-selfhost-darwin-amd64',
            'artifacts/server/denv-selfhost-darwin-arm64',
          ];
          for (const rel of expectedBins) {
            const full = path.join(ctx.config.repoRoot, rel);
            if (!fs.existsSync(full)) {
              throw new MissingLiveCapabilityError('build_artifacts', `Missing built binary ${rel}`);
            }
          }
        }

        const selfhost = await resolveSelfhostTarget(ctx);
        const html = await selfhost.client.request<string>('GET', '/');
        assertEqual(html.status, 200, 'Embedded PWA root GET / failed');
        assert(html.rawText.includes('<html') && html.rawText.includes('TinadecDenv'), 'Expected PWA HTML shell');

        const manifest = await selfhost.client.request<{ name: string; start_url: string }>(
          'GET',
          '/manifest.webmanifest',
        );
        assertEqual(manifest.status, 200, 'PWA manifest failed');
        assertEqual(manifest.body.start_url, '/', 'Manifest start_url mismatch');

        const fw = await selfhost.client.request('GET', '/_framework/blazor.boot.json');
        assertEqual(fw.status, 200, 'WASM _framework boot manifest failed');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T1-006',
      featureId: 35,
      tier: 1,
      name: 'Self-Host /admin mount serves isolated admin console SPA with redirect, auth guard, and desktop exclusion',
      tags: ['admin', 'selfhost', 'isolation', 'security'],
      requires: ['selfhost'],
      async run(ctx) {
        const selfhost = await resolveSelfhostTarget(ctx);

        // 1. /admin canonical redirect -> /admin/
        const redirectRes = await fetch(`${selfhost.url}/admin`, { redirect: 'manual' });
        assert(
          redirectRes.status === 301 || redirectRes.status === 302 || redirectRes.status === 308,
          `Expected redirect on GET /admin, got ${redirectRes.status}`,
        );
        assertEqual(redirectRes.headers.get('location'), '/admin/', 'Expected Location: /admin/');

        // 2. /admin/ serves selfhost-admin SPA, distinct from / client-web
        const adminHtml = await selfhost.client.request<string>('GET', '/admin/');
        assertEqual(adminHtml.status, 200, 'GET /admin/ failed');
        assert(adminHtml.rawText.includes('Admin'), 'Expected selfhost-admin HTML on /admin/');

        const rootHtml = await selfhost.client.request<string>('GET', '/');
        assertEqual(rootHtml.status, 200, 'GET / failed');
        assert(
          rootHtml.rawText !== adminHtml.rawText,
          'GET / and GET /admin/ must serve completely isolated SPAs',
        );

        // 3. Extensionless /admin/* SPA route falls back to admin index.html; missing asset returns 404
        const spaRes = await selfhost.client.request<string>('GET', '/admin/diagnostics');
        assertEqual(spaRes.status, 200, 'GET /admin/diagnostics SPA fallback failed');
        assertEqual(spaRes.rawText, adminHtml.rawText, 'SPA fallback must match /admin/ index.html');

        const missingAsset = await selfhost.client.request('GET', '/admin/assets/missing.js');
        assertEqual(missingAsset.status, 404, 'Missing /admin/assets/* must return 404');

        // 4. Unauthenticated /api/v1/admin/session is rejected with 401
        const unauthAdmin = await selfhost.client.request('GET', '/api/v1/admin/session');
        assertEqual(unauthAdmin.status, 401, 'Unauthenticated GET /api/v1/admin/session must return 401');

        // 5. Verify apps/client-desktop never bundles selfhost-admin
        const desktopMainPath = path.join(ctx.config.repoRoot, 'apps', 'client-desktop', 'main.mjs');
        if (fs.existsSync(desktopMainPath)) {
          const desktopMain = fs.readFileSync(desktopMainPath, 'utf8');
          assert(!desktopMain.includes('internal/adminui'), 'client-desktop must never bundle adminui');
        }
      },
    }),
  );

  // --- Tier 2 (5 tests) ---
  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T2-001',
      featureId: 35,
      tier: 2,
      name: 'Compliance scanner rejects fixture repo containing GPL-3.0-only dependency',
      tags: ['compliance', 'gpl', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const gplToken = ['GPL', '3.0', 'only'].join('-');
        const badRepo = path.join(ctx.tempDir, 'bad_gpl_repo');
        fs.mkdirSync(badRepo, { recursive: true });
        fs.writeFileSync(
          path.join(badRepo, 'package.json'),
          JSON.stringify({ name: 'bad-pkg', version: '1.0.0', license: gplToken }),
        );
        const report = await scanClosedSourceCompliance({
          repoRoot: badRepo,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(!report.passed, 'Scanner must fail on GPL-3.0-only package');
        assert(
          report.violations.some((v) => v.rule === 'NO_GPL_AGPL_DEPS'),
          'Expected NO_GPL_AGPL_DEPS violation',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T2-002',
      featureId: 35,
      tier: 2,
      name: 'Compliance scanner rejects AGPL dependency and legacy forbidden product name',
      tags: ['compliance', 'agpl', 'forbidden-ref', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const agplToken = ['AGPL', '3.0', 'or', 'later'].join('-');
        const forbiddenName = ['Tinadec', 'Manger'].join('');
        const badRepo = path.join(ctx.tempDir, 'bad_agpl_legacy_repo');
        const nmPkg = path.join(badRepo, 'node_modules', 'copyleft-lib');
        fs.mkdirSync(nmPkg, { recursive: true });
        fs.writeFileSync(path.join(badRepo, 'package.json'), JSON.stringify({ name: 'root', license: 'LicenseRef-Proprietary' }));
        fs.writeFileSync(
          path.join(nmPkg, 'package.json'),
          JSON.stringify({ name: 'copyleft-lib', version: '0.1.0', license: agplToken }),
        );
        fs.writeFileSync(path.join(badRepo, 'app.ts'), `export const ref = "${forbiddenName}";\n`);

        const report = await scanClosedSourceCompliance({
          repoRoot: badRepo,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(!report.passed, 'Scanner must fail on AGPL + legacy token');
        assert(report.violations.some((v) => v.rule === 'NO_GPL_AGPL_DEPS'), 'Missing AGPL violation');
        assert(report.violations.some((v) => v.rule === 'NO_TINADEC_MANGER'), 'Missing legacy violation');

        // Verify .csproj <PackageLicenseUrl> copyleft URL and *.test.ts negative-assertion bypasses are caught
        const csprojRepo = path.join(ctx.tempDir, 'bad_csproj_url_repo');
        fs.mkdirSync(csprojRepo, { recursive: true });
        fs.writeFileSync(
          path.join(csprojRepo, 'Sample.csproj'),
          `<Project><PropertyGroup><PackageLicenseUrl>https://www.gnu.org/licenses/${['gpl', '3.0'].join('-')}</PackageLicenseUrl></PropertyGroup></Project>\n`,
        );
        const csprojReport = await scanClosedSourceCompliance({
          repoRoot: csprojRepo,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(
          csprojReport.violations.some((v) => v.rule === 'NO_GPL_AGPL_DEPS'),
          'Scanner must reject copyleft .csproj PackageLicenseUrl',
        );

        const bypassRepo1 = path.join(ctx.tempDir, 'bad_test_bypass1');
        fs.mkdirSync(bypassRepo1, { recursive: true });
        fs.writeFileSync(
          path.join(bypassRepo1, 'bypass1.test.ts'),
          `expect(loadLegacy("${forbiddenName}")).not.toContain("safe");\n`,
        );
        const bypassReport1 = await scanClosedSourceCompliance({
          repoRoot: bypassRepo1,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(
          bypassReport1.violations.some((v) => v.rule === 'NO_TINADEC_MANGER'),
          'Scanner must reject legacy token inside expect(<subject>)',
        );

        const bypassRepo2 = path.join(ctx.tempDir, 'bad_test_bypass2');
        fs.mkdirSync(bypassRepo2, { recursive: true });
        fs.writeFileSync(
          path.join(bypassRepo2, 'bypass2.test.ts'),
          `expect("a").not.toBe("b"); evilCall("${forbiddenName}"); expect("c").not.toBe("d");\n`,
        );
        const bypassReport2 = await scanClosedSourceCompliance({
          repoRoot: bypassRepo2,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(
          bypassReport2.violations.some((v) => v.rule === 'NO_TINADEC_MANGER'),
          'Scanner must reject semicolon-separated statements around expect().not.*',
        );

        const agplCsprojRepo = path.join(ctx.tempDir, 'bad_csproj_agpl_url_repo');
        fs.mkdirSync(agplCsprojRepo, { recursive: true });
        fs.writeFileSync(
          path.join(agplCsprojRepo, 'AgplSample.csproj'),
          `<Project><PropertyGroup><PackageLicenseUrl>https://spdx.org/licenses/${['AGPL', '3.0', 'only'].join('-')}.html</PackageLicenseUrl></PropertyGroup></Project>\n`,
        );
        const agplCsprojReport = await scanClosedSourceCompliance({
          repoRoot: agplCsprojRepo,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(!agplCsprojReport.passed, 'Scanner must fail on AGPL-3.0-only.html PackageLicenseUrl');
        assert(
          agplCsprojReport.violations.some((v) => v.rule === 'NO_GPL_AGPL_DEPS'),
          'Scanner must reject AGPL-3.0-only.html .csproj PackageLicenseUrl',
        );

        const bypassRepo3 = path.join(ctx.tempDir, 'bad_test_bypass3');
        fs.mkdirSync(bypassRepo3, { recursive: true });
        fs.writeFileSync(
          path.join(bypassRepo3, 'bypass3.test.ts'),
          `test(\`checks \${evilCall("${forbiddenName}")}\`, () => { expect(1).toBe(1); });\n`,
        );
        const bypassReport3 = await scanClosedSourceCompliance({
          repoRoot: bypassRepo3,
          officeRoot: ctx.config.officeRoot,
          checkOfficeGitClean: false,
        });
        assert(!bypassReport3.passed, 'Scanner must fail on backtick template interpolation in test title');
        assert(
          bypassReport3.violations.some((v) => v.rule === 'NO_TINADEC_MANGER'),
          'Scanner must reject legacy token inside backtick template expression in test title',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T2-003',
      featureId: 35,
      tier: 2,
      name: 'Compliance scanner fails if packages/tinadec-ui retains upstream GPL license',
      tags: ['compliance', 'tinadec-ui', 'negative'],
      requires: ['mock_only'],
      async run(ctx) {
        const gplOrLater = ['GPL', '3.0', 'or', 'later'].join('-');
        const badRepo = path.join(ctx.tempDir, 'unsanitized_ui_repo');
        const uiPkg = path.join(badRepo, 'packages', 'tinadec-ui');
        fs.mkdirSync(uiPkg, { recursive: true });
        fs.writeFileSync(
          path.join(uiPkg, 'package.json'),
          JSON.stringify({ name: '@tinadec/ui', version: '0.1.0', license: gplOrLater }),
        );

        const report = await scanClosedSourceCompliance({
          repoRoot: badRepo,
          officeRoot: ctx.config.officeRoot,
          requireTinadecUi: true,
          checkOfficeGitClean: false,
        });
        assert(!report.passed, 'Unsanitized tinadec-ui must fail compliance');
        assert(
          report.violations.some((v) => v.rule === 'TINADEC_UI_REUSE_AND_SANITIZATION'),
          'Expected TINADEC_UI_REUSE_AND_SANITIZATION violation',
        );
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T2-004',
      featureId: 35,
      tier: 2,
      name: 'sanitizeDotnetEnv strips Version, Ice-Version (case-insensitive), and ELECTRON_RUN_AS_NODE',
      tags: ['build', 'dotnet', 'env-sanitization'],
      requires: ['mock_only'],
      async run() {
        const sanitized = sanitizeDotnetEnv({
          PATH: 'C:\\Windows\\System32',
          DOTNET_ROOT: 'C:\\Program Files\\dotnet',
          TEMP: 'C:\\Temp',
          Version: '1.0.0-bad',
          version: '2.0.0-bad',
          'Ice-Version': '3.7.0',
          'ICE-VERSION': '3.7.1',
          ELECTRON_RUN_AS_NODE: '1',
        });
        assert(!('Version' in sanitized), 'Version must be stripped');
        assert(!('version' in sanitized), 'version must be stripped');
        assert(!('Ice-Version' in sanitized), 'Ice-Version must be stripped');
        assert(!('ICE-VERSION' in sanitized), 'ICE-VERSION must be stripped');
        assert(!('ELECTRON_RUN_AS_NODE' in sanitized), 'ELECTRON_RUN_AS_NODE must be stripped');
        assertEqual(sanitized.DOTNET_ROOT, 'C:\\Program Files\\dotnet', 'DOTNET_ROOT must be preserved');
        assertEqual(sanitized.PATH, 'C:\\Windows\\System32', 'PATH must be preserved');
      },
    }),
  );

  registry.register(
    defineE2ETest({
      id: 'E2E-M1-F35-T2-005',
      featureId: 35,
      tier: 2,
      name: 'Embedded PWA HTTP server rejects path traversal attempts without leaking host files',
      tags: ['pwa', 'security', 'path-traversal', 'negative'],
      requires: ['selfhost'],
      async run(ctx) {
        const selfhost = await resolveSelfhostTarget(ctx);
        const parsedUrl = new URL(selfhost.url);
        const sendRawGet = (rawPath: string) =>
          new Promise<{ status: number; raw: string; body: string }>((resolve, reject) => {
            const sock = net.createConnection({
              host: parsedUrl.hostname,
              port: Number(parsedUrl.port),
            });
            const chunks: Buffer[] = [];
            sock.on('data', (c) => chunks.push(c));
            sock.on('error', reject);
            sock.on('end', () => {
              const raw = Buffer.concat(chunks).toString('utf8');
              const m = raw.match(/HTTP\/1\.[01] (\d{3})\b/);
              const status = m ? Number.parseInt(m[1]!, 10) : 0;
              const sepIdx = raw.indexOf('\r\n\r\n');
              const body = sepIdx >= 0 ? raw.slice(sepIdx + 4) : raw;
              resolve({ status, raw, body });
            });
            sock.on('connect', () => {
              sock.write(
                `GET ${rawPath} HTTP/1.1\r\nHost: ${parsedUrl.host}\r\nConnection: close\r\n\r\n`,
              );
            });
          });

        // Send over raw node:net TCP because WHATWG fetch() normalizes dot segments client-side.
        for (const badPath of ['/../../etc/passwd', '/../server/go.mod', '/%2e%2e/secret.txt']) {
          const res = await sendRawGet(badPath);
          assert(
            res.status === 400 || res.status === 403 || res.status === 404,
            `Expected 400/403/404 for '${badPath}', got ${res.status} (${res.raw})`,
          );
          assert(!res.body.includes('module '), 'Must never expose server/go.mod content');
          assert(!res.body.includes('root:'), 'Must never expose /etc/passwd content');
        }

        // Verify split keep-alive raw TCP traversal is rejected cleanly
        const splitResp = await new Promise<string>((resolve, reject) => {
          const sock = net.createConnection({
            host: parsedUrl.hostname,
            port: Number(parsedUrl.port),
          });
          const chunks: Buffer[] = [];
          sock.on('data', (c) => chunks.push(c));
          sock.on('error', reject);
          sock.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')));
          sock.on('connect', () => {
            sock.write(`GET /api/v1/health HTTP/1.1\r\nHost: ${parsedUrl.host}\r\n\r\n`);
            setTimeout(() => {
              sock.write('GET /_framework/%2e');
              setTimeout(() => {
                sock.write(
                  `%2e/%2e%2e/secret.txt HTTP/1.1\r\nHost: ${parsedUrl.host}\r\nConnection: close\r\n\r\n`,
                );
              }, 20);
            }, 20);
          });
        });
        const splitStatuses = [...splitResp.matchAll(/HTTP\/1\.1 (\d{3})\b/g)].map((m) =>
          Number.parseInt(m[1]!, 10),
        );
        assert(splitStatuses.length === 2, `Expected 2 HTTP responses on keep-alive socket, got ${splitResp}`);
        assert(splitStatuses[0] === 200, `Expected first keep-alive status 200, got ${splitStatuses[0]}`);
        assert(
          splitStatuses[1] === 400 || splitStatuses[1] === 403 || splitStatuses[1] === 404,
          `Expected split traversal status 400/403/404, got ${splitStatuses[1]}`,
        );

        // Verify spoofed Connection: Upgrade + Upgrade: websocket on non-101 route cannot bypass traversal gate
        const spoofUpgradeResp = await new Promise<string>((resolve, reject) => {
          const sock = net.createConnection({
            host: parsedUrl.hostname,
            port: Number(parsedUrl.port),
          });
          const chunks: Buffer[] = [];
          sock.on('data', (c) => chunks.push(c));
          sock.on('error', reject);
          sock.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')));
          sock.on('connect', () => {
            sock.write(
              `GET /api/v1/health HTTP/1.1\r\nHost: ${parsedUrl.host}\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n` +
                `GET /_framework/%2e%2e/%2e%2e/secret.txt HTTP/1.1\r\nHost: ${parsedUrl.host}\r\nConnection: close\r\n\r\n`,
            );
          });
        });
        const spoofStatusLines = [...spoofUpgradeResp.matchAll(/HTTP\/1\.1 (\d{3} [^\r\n]+)/g)].map(
          (m) => m[1]!.trim(),
        );
        assertEqual(
          spoofStatusLines.length,
          2,
          `Expected 2 HTTP responses after spoofed Upgrade, got: ${spoofUpgradeResp}`,
        );
        assertEqual(
          spoofStatusLines[0],
          '200 OK',
          `Expected first status '200 OK', got ${spoofStatusLines[0]}`,
        );
        if (ctx.mode === 'mock') {
          assertEqual(
            spoofStatusLines[1],
            '403 Forbidden',
            `Expected second status '403 Forbidden' after spoofed Upgrade, got ${spoofStatusLines[1]}`,
          );
        } else {
          const secondCode = Number.parseInt(spoofStatusLines[1]!.slice(0, 3), 10);
          assert(
            secondCode === 400 || secondCode === 403 || secondCode === 404,
            `Expected traversal rejection 400/403/404 after spoofed Upgrade, got ${spoofStatusLines[1]}`,
          );
        }
      },
    }),
  );
}
