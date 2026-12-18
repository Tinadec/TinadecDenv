import fs from 'node:fs';
import path from 'node:path';
import type { E2EConfig, ExecutionMode } from './types.ts';

function firstExisting(candidates: Array<string | undefined>): string | undefined {
  for (const candidate of candidates) {
    if (candidate && fs.existsSync(candidate)) {
      return candidate;
    }
  }
  return undefined;
}

export function loadConfig(overrides: Partial<E2EConfig> = {}): E2EConfig {
  const e2eRoot = path.resolve(import.meta.dir, '..');
  const defaultRepoRoot = path.resolve(e2eRoot, '..');
  const repoRoot = path.resolve(process.env.DENV_E2E_REPO_ROOT || overrides.repoRoot || defaultRepoRoot);
  const officeRoot = path.resolve(
    process.env.DENV_E2E_OFFICE_ROOT || overrides.officeRoot || path.resolve(repoRoot, '..', 'TinadecOffice'),
  );
  const tinadecUiRoot = path.resolve(
    process.env.DENV_E2E_TINADECUI_ROOT || overrides.tinadecUiRoot || path.resolve(repoRoot, '..', 'TinadecUI'),
  );

  const rawMode = (overrides.mode || process.env.DENV_E2E_MODE || 'mock').toLowerCase();
  const mode: ExecutionMode = rawMode === 'live' ? 'live' : 'mock';

  const ext = process.platform === 'win32' ? '.exe' : '';
  const officialBin =
    overrides.officialBin ??
    process.env.DENV_OFFICIAL_BIN ??
    firstExisting([path.join(repoRoot, 'artifacts', 'server', `denv-official${ext}`)]);

  const selfhostBin =
    overrides.selfhostBin ??
    process.env.DENV_SELFHOST_BIN ??
    firstExisting([
      path.join(
        repoRoot,
        'artifacts',
        'server',
        `denv-selfhost-${process.platform === 'win32' ? 'win' : process.platform}-${process.arch === 'arm64' ? 'arm64' : 'amd64'}${ext}`,
      ),
      path.join(repoRoot, 'artifacts', 'server', `denv-selfhost${ext}`),
    ]);

  const daemonBin =
    overrides.daemonBin ??
    process.env.DENV_DAEMON_BIN ??
    firstExisting([
      path.join(repoRoot, 'apps', 'client-desktop', 'resources', 'daemon', `denv-clientd${ext}`),
      path.join(repoRoot, 'artifacts', 'daemon', `denv-clientd${ext}`),
    ]);

  const electronBin =
    overrides.electronBin ??
    process.env.DENV_ELECTRON_BIN ??
    firstExisting([
      path.join(repoRoot, 'apps', 'client-desktop', 'dist', 'win-unpacked', 'TinadecDenv.exe'),
    ]);

  const portParsed = Number.parseInt(process.env.DENV_PG_WSL_PORT || '55432', 10);
  const mockPortParsed = Number.parseInt(process.env.DENV_MOCK_PORT_BASE || '0', 10);

  return {
    mode,
    repoRoot,
    officeRoot,
    tinadecUiRoot,
    officialBin,
    officialUrl: overrides.officialUrl ?? (process.env.DENV_OFFICIAL_URL || undefined),
    selfhostBin,
    selfhostUrl: overrides.selfhostUrl ?? (process.env.DENV_SELFHOST_URL || undefined),
    daemonBin,
    daemonUrl: overrides.daemonUrl ?? (process.env.DENV_DAEMON_URL || 'http://127.0.0.1:48740'),
    daemonToken: overrides.daemonToken ?? (process.env.DENV_DAEMON_TOKEN || undefined),
    coreUrl: overrides.coreUrl ?? (process.env.DENV_CORE_URL || 'http://127.0.0.1:48731'),
    coreBin:
      overrides.coreBin ??
      (process.env.DENV_CORE_BIN ||
        'C:\\Program Files\\TinadecOffice\\resources\\runtime\\core\\TinadecCore.Api.exe'),
    electronBin,
    pwaUrl: overrides.pwaUrl ?? (process.env.DENV_PWA_URL || undefined),
    pgDsn: overrides.pgDsn ?? (process.env.DENV_PG_DSN || undefined),
    pgWslDistro: overrides.pgWslDistro ?? (process.env.DENV_PG_WSL_DISTRO || 'FedoraLinux-44'),
    pgWslPort: Number.isFinite(portParsed) ? portParsed : 55432,
    playwrightChannel: overrides.playwrightChannel ?? (process.env.DENV_PLAYWRIGHT_CHANNEL || 'chrome'),
    playwrightExecutable: overrides.playwrightExecutable ?? (process.env.DENV_PLAYWRIGHT_EXECUTABLE || undefined),
    licensePrivkeyPem: overrides.licensePrivkeyPem ?? (process.env.DENV_LICENSE_PRIVKEY_PEM || undefined),
    licensePubkeyHex: overrides.licensePubkeyHex ?? (process.env.DENV_LICENSE_PUBKEY_HEX || undefined),
    mockPortBase: Number.isFinite(mockPortParsed) ? mockPortParsed : 0,
    allowMissingLive:
      overrides.allowMissingLive ?? process.env.DENV_ALLOW_MISSING_LIVE === '1',
    tempRoot: overrides.tempRoot ?? path.join(e2eRoot, '.e2e-tmp'),
  };
}

export function resolveArtifactPath(config: E2EConfig, relativePath: string): string {
  return path.resolve(config.repoRoot, relativePath);
}
