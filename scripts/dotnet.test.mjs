import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import {
  isValidDotnetRoot,
  prepareDotnetEnv,
  prependPathEntry,
  resolveDotnetCommand,
  resolveUserLocalDotnetRoot,
  sanitizeDotnetEnv,
} from "./dotnet.mjs";
import {
  isWasmToolsInstalledOutput,
  resolveBootstrapPlan,
} from "./bootstrap-dotnet-wasm.mjs";

const testDir = resolve(fileURLToPath(import.meta.url), "..");
const repoRoot = resolve(testDir, "..");

function withTempDir(prefix, fn) {
  const dir = mkdtempSync(join(tmpdir(), `${prefix}-`));
  try {
    return fn(dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

function createFakeDotnetRoot(dir, { platform = process.platform, sdkVersion = "11.0.100" } = {}) {
  mkdirSync(join(dir, "sdk", sdkVersion), { recursive: true });
  const exe = platform === "win32" ? "dotnet.exe" : "dotnet";
  writeFileSync(join(dir, exe), "", "utf8");
  return dir;
}

describe("scripts/dotnet.mjs user-local SDK auto-detection", () => {
  test("resolveUserLocalDotnetRoot enforces priority: TINADEC_DOTNET_ROOT > LOCALAPPDATA\\TinadecDenv\\dotnet > LOCALAPPDATA\\Microsoft\\dotnet", () => {
    withTempDir("tinadec-dotnet-prio", (root) => {
      const explicitDir = createFakeDotnetRoot(join(root, "explicit"));
      const localAppData = join(root, "LocalAppData");
      const denvDir = createFakeDotnetRoot(join(localAppData, "TinadecDenv", "dotnet"));
      const msDir = createFakeDotnetRoot(join(localAppData, "Microsoft", "dotnet"));

      // 1. TINADEC_DOTNET_ROOT wins when valid
      const r1 = resolveUserLocalDotnetRoot({
        TINADEC_DOTNET_ROOT: explicitDir,
        LOCALAPPDATA: localAppData,
      });
      expect(r1).toEqual({ root: resolve(explicitDir), source: "TINADEC_DOTNET_ROOT" });

      // 2. LOCALAPPDATA\TinadecDenv\dotnet wins when TINADEC_DOTNET_ROOT unset
      const r2 = resolveUserLocalDotnetRoot({
        LOCALAPPDATA: localAppData,
      });
      expect(r2).toEqual({
        root: resolve(denvDir),
        source: "LOCALAPPDATA\\TinadecDenv\\dotnet",
      });

      // 3. LOCALAPPDATA\Microsoft\dotnet wins when TinadecDenv\dotnet absent
      rmSync(denvDir, { recursive: true, force: true });
      const r3 = resolveUserLocalDotnetRoot({
        LOCALAPPDATA: localAppData,
      });
      expect(r3).toEqual({
        root: resolve(msDir),
        source: "LOCALAPPDATA\\Microsoft\\dotnet",
      });

      // 4. Returns null when none match
      rmSync(msDir, { recursive: true, force: true });
      const r4 = resolveUserLocalDotnetRoot({
        LOCALAPPDATA: localAppData,
      });
      expect(r4).toBeNull();
    });
  });

  test("resolveUserLocalDotnetRoot warns and falls back when TINADEC_DOTNET_ROOT is incomplete or invalid", () => {
    withTempDir("tinadec-dotnet-fallback", (root) => {
      const incompleteDir = join(root, "incomplete");
      mkdirSync(incompleteDir, { recursive: true });
      writeFileSync(
        join(incompleteDir, process.platform === "win32" ? "dotnet.exe" : "dotnet"),
        "",
        "utf8",
      );
      // Missing sdk/11.0.100

      const localAppData = join(root, "LocalAppData");
      const denvDir = createFakeDotnetRoot(join(localAppData, "TinadecDenv", "dotnet"));

      const warnings = [];
      const match = resolveUserLocalDotnetRoot(
        {
          TINADEC_DOTNET_ROOT: incompleteDir,
          LOCALAPPDATA: localAppData,
        },
        { onWarning: (msg) => warnings.push(msg) },
      );

      expect(warnings.length).toBe(1);
      expect(warnings[0]).toContain("TINADEC_DOTNET_ROOT");
      expect(warnings[0]).toContain("sdk/11.0.100");
      expect(match).toEqual({
        root: resolve(denvDir),
        source: "LOCALAPPDATA\\TinadecDenv\\dotnet",
      });
    });
  });

  test("prepareDotnetEnv deduplicates Windows case-variant Path/DOTNET_ROOT keys and avoids duplicate PATH prepends", () => {
    withTempDir("tinadec-dotnet-env", (root) => {
      const localAppData = join(root, "LocalAppData");
      const denvDir = createFakeDotnetRoot(join(localAppData, "TinadecDenv", "dotnet"));
      const systemDir = process.platform === "win32" ? "C:\\Windows\\System32" : "/usr/bin";

      const prepared = prepareDotnetEnv({
        Version: "1.2.3",
        "Ice-Version": "4.5.6",
        Path: `${systemDir}${delimiter}${denvDir}`,
        dotnet_root: process.platform === "win32" ? "C:\\stale\\dotnet" : "/stale/dotnet",
        dotnet_multilevel_lookup: "1",
        LOCALAPPDATA: localAppData,
      });

      expect(prepared.dotnetRoot).toBe(resolve(denvDir));
      expect(prepared.env.Version).toBeUndefined();
      expect(prepared.env["Ice-Version"]).toBeUndefined();
      expect(prepared.env.Path).toBeUndefined();
      expect(prepared.env.dotnet_root).toBeUndefined();
      expect(prepared.env.dotnet_multilevel_lookup).toBeUndefined();
      expect(prepared.env.DOTNET_ROOT).toBe(resolve(denvDir));
      expect(prepared.env.DOTNET_MULTILEVEL_LOOKUP).toBe("0");

      const pathEntries = (prepared.env.PATH ?? "").split(delimiter);
      expect(pathEntries[0]).toBe(resolve(denvDir));
      expect(pathEntries).toContain(systemDir);
      const norm = (entry) => (process.platform === "win32" ? entry.toLowerCase() : entry);
      expect(pathEntries.filter((e) => norm(e) === norm(resolve(denvDir))).length).toBe(1);

      // Explicitly verify Windows case-variant Path/PATH + ';' deduplication on ALL host OSes
      const winRoot = "C:\\Users\\dev\\AppData\\Local\\TinadecDenv\\dotnet";
      const winExisting = new Set([`${winRoot}\\dotnet.exe`, `${winRoot}\\sdk\\11.0.100`]);
      const winPrepared = prepareDotnetEnv(
        {
          Version: "1.2.3",
          "Ice-Version": "4.5.6",
          Path: `C:\\Windows\\System32;${winRoot.toUpperCase()}`,
          dotnet_root: "C:\\stale\\dotnet",
          dotnet_multilevel_lookup: "1",
          LOCALAPPDATA: "C:\\Users\\dev\\AppData\\Local",
        },
        {
          platform: "win32",
          existsSync: (p) => winExisting.has(p),
        },
      );
      expect(winPrepared.dotnetRoot).toBe(winRoot);
      expect(winPrepared.env.Path).toBeUndefined();
      expect(winPrepared.env.dotnet_root).toBeUndefined();
      expect(winPrepared.env.dotnet_multilevel_lookup).toBeUndefined();
      expect(winPrepared.env.DOTNET_ROOT).toBe(winRoot);
      expect(winPrepared.env.DOTNET_MULTILEVEL_LOOKUP).toBe("0");
      expect(winPrepared.env.PATH).toBe(`${winRoot};C:\\Windows\\System32`);

      // Does not duplicate when already first in PATH (and removes any trailing duplicates)
      const alreadyFirst = prependPathEntry(
        `${winRoot};C:\\Windows\\System32`,
        winRoot,
        "win32",
      );
      expect(alreadyFirst).toBe(`${winRoot};C:\\Windows\\System32`);

      const dedupTrailing = prependPathEntry(
        `${winRoot};C:\\Windows\\System32;${winRoot.toUpperCase()}`,
        winRoot,
        "win32",
      );
      expect(dedupTrailing).toBe(`${winRoot};C:\\Windows\\System32`);
    });
  });

  test("prepareDotnetEnv falls back cleanly when no user-local SDK exists and keeps sanitizeDotnetEnv pure", () => {
    withTempDir("tinadec-dotnet-none", (root) => {
      const inputEnv = {
        Version: "9.9.9",
        PATH: "C:\\Program Files\\dotnet",
        LOCALAPPDATA: join(root, "EmptyLocalAppData"),
      };
      const pure = sanitizeDotnetEnv(inputEnv);
      expect(pure.PATH).toBe("C:\\Program Files\\dotnet");
      expect(pure.DOTNET_ROOT).toBeUndefined();

      const prepared = prepareDotnetEnv(inputEnv);
      expect(prepared.dotnetRoot).toBeNull();
      expect(prepared.source).toBeNull();
      expect(prepared.env.PATH).toBe("C:\\Program Files\\dotnet");
      expect(prepared.env.DOTNET_ROOT).toBeUndefined();
      expect(prepared.env.DOTNET_MULTILEVEL_LOOKUP).toBeUndefined();
    });
  });

  test("cross-platform POSIX checks use 'dotnet' (not 'dotnet.exe') and ':' delimiter", () => {
    const existing = new Set([
      "/home/dev/.local/share/TinadecDenv/dotnet/dotnet",
      "/home/dev/.local/share/TinadecDenv/dotnet/sdk/11.0.100",
    ]);
    expect(
      isValidDotnetRoot("/home/dev/.local/share/TinadecDenv/dotnet", {
        platform: "linux",
        existsSync: (p) => existing.has(p),
      }),
    ).toBe(true);

    const cmd = resolveDotnetCommand(["--info"], {
      platform: "linux",
      dotnetRoot: "/home/dev/.local/share/TinadecDenv/dotnet",
    });
    expect(cmd).toEqual({
      command: "/home/dev/.local/share/TinadecDenv/dotnet/dotnet",
      commandArgs: ["--info"],
    });

    const posixPath = prependPathEntry("/usr/bin:/bin", "/opt/dotnet", "linux");
    expect(posixPath).toBe("/opt/dotnet:/usr/bin:/bin");
  });

  test("setup-dotnet-env.ps1 exits 1 with clear message when no user-local SDK and no dotnet on PATH", () => {
    if (process.platform !== "win32") return;
    withTempDir("tinadec-ps1-missing", (root) => {
      const systemRoot = process.env.SystemRoot ?? "C:\\Windows";
      const ps51Exe = join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe");
      const res = spawnSync(
        ps51Exe,
        [
          "-NoProfile",
          "-ExecutionPolicy",
          "Bypass",
          "-File",
          resolve(testDir, "setup-dotnet-env.ps1"),
          "--version",
        ],
        {
          cwd: repoRoot,
          env: {
            SystemRoot: systemRoot,
            PATH: join(systemRoot, "System32"),
            LOCALAPPDATA: join(root, "NoDotnetHere"),
          },
          encoding: "utf8",
          windowsHide: true,
        },
      );
      if (res.error) {
        throw res.error;
      }
      expect(res.status).toBe(1);
      expect(res.stdout).toContain("not found on PATH");
    });
  });
});

describe("scripts/bootstrap-dotnet-wasm.mjs", () => {
  test("bootstrap reuses the launcher's valid SDK and respects an explicit install directory", () => {
    withTempDir("tinadec-bootstrap-sdk", (root) => {
      const env = { TINADEC_DOTNET_ROOT: createFakeDotnetRoot(join(root, "sdk-root")), LOCALAPPDATA: root, XDG_DATA_HOME: root };
      const existing = resolveBootstrapPlan({ env });
      expect(existing.sdkInstalled).toBe(true);
      expect(existing.installDir).toBe(env.TINADEC_DOTNET_ROOT);
      const override = join(root, "override");
      expect(resolveBootstrapPlan({ env, installDir: override }).installDir).toBe(override);
      env.TINADEC_DOTNET_ROOT = join(root, "not-an-sdk");
      expect(resolveBootstrapPlan({ env }).installDir).toBe(join(root, "TinadecDenv", "dotnet"));
    });
  });

  test("isWasmToolsInstalledOutput parses both en-US and zh-CN workload list outputs accurately", () => {
    const zhOutput = `
[setup-dotnet-env] Running: dotnet workload list
已安装的工作负载 ID      清单版本                安装源
--------------------------------------------------------------------
wasm-tools               11.0.100/11.0.100       SDK 11.0.100
`;
    const enOutput = `
Installed Workload Id      Manifest Version      Installation Source
--------------------------------------------------------------------
wasm-tools                 11.0.100/11.0.100     SDK 11.0.100
`;
    const emptyOutput = `
[setup-dotnet-env] Running: dotnet workload list
已安装的工作负载 ID      清单版本                安装源
--------------------------------------------------------------------
`;
    const partialNameOutput = `
wasm-tools-net9            11.0.100/11.0.100     SDK 11.0.100
`;
    expect(isWasmToolsInstalledOutput(zhOutput)).toBe(true);
    expect(isWasmToolsInstalledOutput(enOutput)).toBe(true);
    expect(isWasmToolsInstalledOutput(emptyOutput)).toBe(false);
    expect(isWasmToolsInstalledOutput(partialNameOutput)).toBe(false);
  });

  test("resolveBootstrapPlan defaults to %LOCALAPPDATA%\\TinadecDenv\\dotnet and --dry-run CLI succeeds", () => {
    withTempDir("tinadec-bootstrap-plan", (root) => {
      const plan = resolveBootstrapPlan({
        platform: "win32",
        env: { LOCALAPPDATA: root },
        dryRun: true,
      });
      expect(plan.installDir).toBe(resolve(root, "TinadecDenv", "dotnet"));
      expect(plan.sdkVersion).toBe("11.0.100");
      expect(plan.workload).toBe("wasm-tools");
      expect(plan.sdkInstalled).toBe(false);

      const cli = spawnSync(
        "bun",
        ["scripts/bootstrap-dotnet-wasm.mjs", "--dry-run", "--install-dir", join(root, "custom")],
        { cwd: repoRoot, encoding: "utf8", windowsHide: true },
      );
      expect(cli.status).toBe(0);
      expect(cli.stdout).toContain("DRY RUN");
      expect(cli.stdout).toContain("wasm-tools");
    });
  });
});
