#!/usr/bin/env node
// Idempotent user-local .NET 11.0.100 SDK + `wasm-tools` workload bootstrapper.
// Uses FileBased workload mode inside a user-writable install directory so
// Windows MSI UAC elevation is never required.
//
// Usage:
//   bun scripts/bootstrap-dotnet-wasm.mjs [--install-dir <dir>] [--version <ver>] [--force] [--dry-run]

import { spawnSync } from "node:child_process";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { homedir, tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import {
  TARGET_DOTNET_SDK_VERSION,
  isValidDotnetRoot,
  sanitizeDotnetEnv,
} from "./dotnet.mjs";

const scriptPath = fileURLToPath(import.meta.url);
const scriptDir = dirname(scriptPath);
const dotnetScriptPath = resolve(scriptDir, "dotnet.mjs");

export const DEFAULT_SDK_VERSION = TARGET_DOTNET_SDK_VERSION;
export const DEFAULT_WORKLOAD = "wasm-tools";
export const DOTNET_INSTALL_PS1_URL = "https://dot.net/v1/dotnet-install.ps1";
export const DOTNET_INSTALL_SH_URL = "https://dot.net/v1/dotnet-install.sh";

function getEnvInsensitive(env, targetKey) {
  const lower = targetKey.toLowerCase();
  for (const [k, v] of Object.entries(env)) {
    if (k.toLowerCase() === lower && typeof v === "string") {
      return v;
    }
  }
  return undefined;
}

export function defaultInstallDir(env = process.env, platform = process.platform) {
  if (platform === "win32") {
    const localAppData = getEnvInsensitive(env, "LOCALAPPDATA");
    if (!localAppData || localAppData.trim() === "") {
      throw new Error(
        "LOCALAPPDATA environment variable is not set; pass --install-dir <dir> explicitly.",
      );
    }
    return resolve(localAppData.trim(), "TinadecDenv", "dotnet");
  }
  const xdgDataHome = getEnvInsensitive(env, "XDG_DATA_HOME");
  const base =
    xdgDataHome && xdgDataHome.trim() !== ""
      ? xdgDataHome.trim()
      : join(homedir(), ".local", "share");
  return resolve(base, "TinadecDenv", "dotnet");
}

export function isWasmToolsInstalledOutput(stdout) {
  return /^\s*wasm-tools(?:\s+|$)/im.test(stdout ?? "");
}

export function resolveBootstrapPlan(options = {}) {
  const platform = options.platform ?? process.platform;
  const env = options.env ?? process.env;
  const sdkVersion = (options.version ?? DEFAULT_SDK_VERSION).trim();
  // Match the launcher: reuse an explicitly configured SDK, but never install
  // into an invalid environment path supplied by an unrelated shell.
  const configured = getEnvInsensitive(env, "TINADEC_DOTNET_ROOT")?.trim();
  const useConfigured = !options.installDir && !options.force && isValidDotnetRoot(configured, {
    platform, sdkVersion, existsSync: options.existsSync,
  });
  const installDir = options.installDir
    ? resolve(options.installDir)
    : useConfigured ? resolve(configured) : defaultInstallDir(env, platform);
  const dryRun = Boolean(options.dryRun);
  const force = Boolean(options.force);
  const sdkInstalled = isValidDotnetRoot(installDir, {
    platform,
    sdkVersion,
    existsSync: options.existsSync,
  });

  return {
    platform,
    installDir,
    sdkVersion,
    workload: DEFAULT_WORKLOAD,
    dryRun,
    force,
    sdkInstalled,
    dotnetScriptPath,
  };
}

export function isWasmToolsInstalled(installDir, options = {}) {
  const script = options.dotnetScriptPath ?? dotnetScriptPath;
  const baseEnv = sanitizeDotnetEnv(options.env ?? process.env);
  const res = spawnSync("node", [script, "workload", "list"], {
    env: {
      ...baseEnv,
      TINADEC_DOTNET_ROOT: installDir,
    },
    encoding: "utf8",
    windowsHide: true,
    stdio: "pipe",
  });
  if (res.error) {
    throw new Error(`Failed to execute 'dotnet workload list': ${res.error.message}`);
  }
  if ((res.status ?? 1) !== 0) {
    throw new Error(
      `'dotnet workload list' failed (exit ${res.status}):\n${res.stdout ?? ""}\n${res.stderr ?? ""}`,
    );
  }
  return isWasmToolsInstalledOutput(res.stdout ?? "");
}

function resolvePowerShellExecutable() {
  const pwsh = spawnSync("pwsh.exe", ["-NoProfile", "-Command", "exit 0"], {
    windowsHide: true,
  });
  return pwsh.error === undefined ? "pwsh.exe" : "powershell.exe";
}

async function downloadText(url) {
  const res = await fetch(url);
  if (!res.ok) {
    throw new Error(`Failed to download ${url}: HTTP ${res.status} ${res.statusText}`);
  }
  return await res.text();
}

export async function bootstrapDotnetWasm(options = {}) {
  const plan = resolveBootstrapPlan(options);

  if (plan.dryRun) {
    console.log(`[bootstrap-dotnet-wasm] DRY RUN`);
    console.log(`  installDir   : ${plan.installDir}`);
    console.log(`  sdkVersion   : ${plan.sdkVersion}`);
    console.log(`  sdkInstalled : ${plan.sdkInstalled}`);
    console.log(`  workload     : ${plan.workload}`);
    console.log(`  force        : ${plan.force}`);
    if (!plan.sdkInstalled || plan.force) {
      if (plan.platform === "win32") {
        console.log(
          `  step 1 (SDK) : download ${DOTNET_INSTALL_PS1_URL} -> dotnet-install.ps1 -Version ${plan.sdkVersion} -InstallDir ${plan.installDir} -NoPath`,
        );
      } else {
        console.log(
          `  step 1 (SDK) : download ${DOTNET_INSTALL_SH_URL} -> bash dotnet-install.sh --version ${plan.sdkVersion} --install-dir ${plan.installDir} --no-path`,
        );
      }
    } else {
      console.log(`  step 1 (SDK) : skip (SDK ${plan.sdkVersion} already present)`);
    }
    console.log(
      `  step 2 (WASM): TINADEC_DOTNET_ROOT=${plan.installDir} node scripts/dotnet.mjs workload install ${plan.workload} (if missing or --force)`,
    );
    return { dryRun: true, plan };
  }

  // Step 1: Install user-local .NET SDK if absent or --force
  if (!plan.sdkInstalled || plan.force) {
    mkdirSync(plan.installDir, { recursive: true });
    const tempDir = mkdtempSync(join(tmpdir(), "tinadec-dotnet-install-"));
    try {
      const cleanEnv = sanitizeDotnetEnv(options.env ?? process.env);
      if (plan.platform === "win32") {
        console.log(
          `[bootstrap-dotnet-wasm] Installing .NET SDK ${plan.sdkVersion} into ${plan.installDir}...`,
        );
        const scriptContent = await downloadText(DOTNET_INSTALL_PS1_URL);
        const installerPath = join(tempDir, "dotnet-install.ps1");
        writeFileSync(installerPath, scriptContent, "utf8");
        const psExe = resolvePowerShellExecutable();
        const res = spawnSync(
          psExe,
          [
            "-NoProfile",
            "-ExecutionPolicy",
            "Bypass",
            "-File",
            installerPath,
            "-Version",
            plan.sdkVersion,
            "-InstallDir",
            plan.installDir,
            "-NoPath",
          ],
          {
            env: cleanEnv,
            stdio: "inherit",
            windowsHide: true,
          },
        );
        if (res.error) {
          throw new Error(`Failed to launch ${psExe}: ${res.error.message}`);
        }
        if ((res.status ?? 1) !== 0) {
          throw new Error(`dotnet-install.ps1 exited with code ${res.status ?? 1}`);
        }
      } else {
        console.log(
          `[bootstrap-dotnet-wasm] Installing .NET SDK ${plan.sdkVersion} into ${plan.installDir}...`,
        );
        const scriptContent = await downloadText(DOTNET_INSTALL_SH_URL);
        const installerPath = join(tempDir, "dotnet-install.sh");
        writeFileSync(installerPath, scriptContent, "utf8");
        chmodSync(installerPath, 0o755);
        const res = spawnSync(
          "bash",
          [
            installerPath,
            "--version",
            plan.sdkVersion,
            "--install-dir",
            plan.installDir,
            "--no-path",
          ],
          {
            env: cleanEnv,
            stdio: "inherit",
            windowsHide: true,
          },
        );
        if (res.error) {
          throw new Error(`Failed to launch bash: ${res.error.message}`);
        }
        if ((res.status ?? 1) !== 0) {
          throw new Error(`dotnet-install.sh exited with code ${res.status ?? 1}`);
        }
      }
    } finally {
      rmSync(tempDir, { recursive: true, force: true });
    }

    if (!isValidDotnetRoot(plan.installDir, { platform: plan.platform, sdkVersion: plan.sdkVersion })) {
      throw new Error(
        `SDK installation completed, but ${plan.installDir} is still missing dotnet executable or sdk/${plan.sdkVersion}.`,
      );
    }
  } else {
    console.log(
      `[bootstrap-dotnet-wasm] .NET SDK ${plan.sdkVersion} already installed at ${plan.installDir}; skipping SDK download.`,
    );
  }

  // Step 2: Install wasm-tools workload in FileBased mode if absent or --force
  const alreadyInstalled = isWasmToolsInstalled(plan.installDir, {
    dotnetScriptPath: plan.dotnetScriptPath,
    env: options.env,
  });
  if (!alreadyInstalled || plan.force) {
    console.log(
      `[bootstrap-dotnet-wasm] Installing workload '${plan.workload}' in ${plan.installDir}...`,
    );
    const baseEnv = sanitizeDotnetEnv(options.env ?? process.env);
    const res = spawnSync(
      "node",
      [plan.dotnetScriptPath, "workload", "install", plan.workload],
      {
        env: {
          ...baseEnv,
          TINADEC_DOTNET_ROOT: plan.installDir,
        },
        stdio: "inherit",
        windowsHide: true,
      },
    );
    if (res.error) {
      throw new Error(`Failed to run 'dotnet workload install': ${res.error.message}`);
    }
    if ((res.status ?? 1) !== 0) {
      throw new Error(`'dotnet workload install ${plan.workload}' exited with code ${res.status ?? 1}`);
    }
    const verified = isWasmToolsInstalled(plan.installDir, {
      dotnetScriptPath: plan.dotnetScriptPath,
      env: options.env,
    });
    if (!verified) {
      throw new Error(
        `Workload '${plan.workload}' install exited 0, but 'dotnet workload list' does not show '${plan.workload}' under ${plan.installDir}.`,
      );
    }
  } else {
    console.log(
      `[bootstrap-dotnet-wasm] Workload '${plan.workload}' already installed at ${plan.installDir}; skipping workload install.`,
    );
  }

  return {
    dryRun: false,
    plan,
    sdkInstalled: true,
    wasmToolsInstalled: true,
  };
}

function parseCliArgs(argv) {
  let dryRun = false;
  let force = false;
  let installDir;
  let version;
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--dry-run") {
      dryRun = true;
    } else if (arg === "--force") {
      force = true;
    } else if (arg === "--install-dir") {
      const val = argv[i + 1];
      if (!val) throw new Error("--install-dir requires a value");
      installDir = val;
      i++;
    } else if (arg === "--version") {
      const val = argv[i + 1];
      if (!val) throw new Error("--version requires a value");
      version = val;
      i++;
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return { dryRun, force, installDir, version };
}

const isMain =
  typeof process.argv[1] === "string" &&
  resolve(process.argv[1]) === resolve(scriptPath);

if (isMain) {
  try {
    const cli = parseCliArgs(process.argv.slice(2));
    await bootstrapDotnetWasm(cli);
  } catch (err) {
    console.error(
      `[bootstrap-dotnet-wasm] ERROR: ${err instanceof Error ? err.message : String(err)}`,
    );
    process.exit(1);
  }
}
