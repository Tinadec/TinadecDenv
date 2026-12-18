#!/usr/bin/env node
// Cross-platform dotnet launcher for TinadecDenv (.NET 11).
//
// Strips `Version` and `Ice-Version` (case-insensitive) from the child environment
// and prefers user-local .NET 11.0.100 SDKs (`TINADEC_DOTNET_ROOT` ->
// `%LOCALAPPDATA%\TinadecDenv\dotnet` -> `%LOCALAPPDATA%\Microsoft\dotnet`) so
// FileBased workloads (`wasm-tools`) work without elevation. On Windows, delegates
// through scripts/setup-dotnet-env.ps1 via pwsh.exe (or powershell.exe fallback);
// on POSIX, invokes dotnet directly.

import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, posix, resolve, win32 } from "node:path";
import { fileURLToPath } from "node:url";

const scriptPath = fileURLToPath(import.meta.url);
const scriptDir = dirname(scriptPath);
const wrapperPath = resolve(scriptDir, "setup-dotnet-env.ps1");

const STRIPPED_ENV_KEYS = new Set(["version", "ice-version"]);
export const TARGET_DOTNET_SDK_VERSION = "11.0.100";

function getEnvValue(env, targetKey) {
  const lower = targetKey.toLowerCase();
  for (const [key, value] of Object.entries(env)) {
    if (key.toLowerCase() === lower && typeof value === "string") {
      return value;
    }
  }
  return undefined;
}

function getAllEnvValues(env, targetKey) {
  const lower = targetKey.toLowerCase();
  const values = [];
  for (const [key, value] of Object.entries(env)) {
    if (key.toLowerCase() === lower && typeof value === "string" && value.length > 0) {
      values.push(value);
    }
  }
  return values;
}

function deleteEnvKeyInsensitive(env, targetKey) {
  const lower = targetKey.toLowerCase();
  for (const key of Object.keys(env)) {
    if (key.toLowerCase() === lower) {
      delete env[key];
    }
  }
}

function normalizePathEntry(entry, platform) {
  let normalized = entry.trim();
  if (normalized.length > 1 && !/^[A-Za-z]:[/\\]$/.test(normalized)) {
    normalized = normalized.replace(/[/\\]+$/, "");
  }
  return platform === "win32" ? normalized.toLowerCase() : normalized;
}

/**
 * Return a shallow copy of `env` with `Version` and `Ice-Version`
 * removed (case-insensitive).
 * @param {Record<string, string | undefined>} [env]
 * @returns {Record<string, string | undefined>}
 */
export function sanitizeDotnetEnv(env = process.env) {
  /** @type {Record<string, string | undefined>} */
  const clean = {};
  for (const [key, value] of Object.entries(env)) {
    if (!STRIPPED_ENV_KEYS.has(key.toLowerCase())) {
      clean[key] = value;
    }
  }
  return clean;
}

/**
 * Check whether `dir` contains a valid .NET SDK root (`dotnet(.exe)` + `sdk/<version>`).
 * @param {string} dir
 * @param {{ platform?: string, existsSync?: (p: string) => boolean, sdkVersion?: string }} [options]
 * @returns {boolean}
 */
export function isValidDotnetRoot(dir, options = {}) {
  if (typeof dir !== "string" || dir.trim() === "") {
    return false;
  }
  const platform = options.platform ?? process.platform;
  const fsExists = options.existsSync ?? existsSync;
  const sdkVersion = options.sdkVersion ?? TARGET_DOTNET_SDK_VERSION;
  const pathImpl = platform === "win32" ? win32 : posix;
  const exeName = platform === "win32" ? "dotnet.exe" : "dotnet";
  return (
    fsExists(pathImpl.join(dir, exeName)) &&
    fsExists(pathImpl.join(dir, "sdk", sdkVersion))
  );
}

/**
 * Resolve a user-local .NET 11.0.100 SDK root in strict priority order:
 *   1. TINADEC_DOTNET_ROOT
 *   2. %LOCALAPPDATA%\TinadecDenv\dotnet
 *   3. %LOCALAPPDATA%\Microsoft\dotnet
 * Falls back to `null` (use host PATH) if none match.
 * @param {Record<string, string | undefined>} [env]
 * @param {{ platform?: string, existsSync?: (p: string) => boolean, sdkVersion?: string, onWarning?: (msg: string) => void }} [options]
 * @returns {{ root: string, source: string } | null}
 */
export function resolveUserLocalDotnetRoot(env = process.env, options = {}) {
  const platform = options.platform ?? process.platform;
  const pathImpl = platform === "win32" ? win32 : posix;
  const sdkVersion = options.sdkVersion ?? TARGET_DOTNET_SDK_VERSION;
  const onWarning = options.onWarning ?? console.warn;
  const exeName = platform === "win32" ? "dotnet.exe" : "dotnet";

  const explicitRoot = getEnvValue(env, "TINADEC_DOTNET_ROOT");
  const localAppData = getEnvValue(env, "LOCALAPPDATA");

  /** @type {Array<{ source: string, raw: string | undefined }>} */
  const candidates = [{ source: "TINADEC_DOTNET_ROOT", raw: explicitRoot }];
  if (localAppData && localAppData.trim() !== "") {
    const base = localAppData.trim();
    candidates.push({
      source: "LOCALAPPDATA\\TinadecDenv\\dotnet",
      raw: pathImpl.join(base, "TinadecDenv", "dotnet"),
    });
    candidates.push({
      source: "LOCALAPPDATA\\Microsoft\\dotnet",
      raw: pathImpl.join(base, "Microsoft", "dotnet"),
    });
  }

  for (const candidate of candidates) {
    if (!candidate.raw || candidate.raw.trim() === "") {
      continue;
    }
    const normalized = pathImpl.resolve(candidate.raw.trim());
    if (isValidDotnetRoot(normalized, { platform, existsSync: options.existsSync, sdkVersion })) {
      return { root: normalized, source: candidate.source };
    }
    if (candidate.source === "TINADEC_DOTNET_ROOT") {
      onWarning(
        `[dotnet] WARNING: TINADEC_DOTNET_ROOT='${normalized}' is missing ${exeName} or sdk/${sdkVersion}; checking fallback locations.`,
      );
    }
  }

  return null;
}

/**
 * Prepend `dir` to a PATH string without duplicating it if already first,
 * removing any later duplicate occurrences.
 * @param {string} currentPath
 * @param {string} dir
 * @param {string} [platform]
 * @returns {string}
 */
export function prependPathEntry(currentPath, dir, platform = process.platform) {
  const sep = platform === "win32" ? ";" : ":";
  const entries = (currentPath ?? "")
    .split(sep)
    .map((entry) => entry.trim())
    .filter((entry) => entry.length > 0);
  const targetNorm = normalizePathEntry(dir, platform);

  if (entries.length > 0 && normalizePathEntry(entries[0], platform) === targetNorm) {
    const rest = entries.slice(1).filter((entry) => normalizePathEntry(entry, platform) !== targetNorm);
    if (rest.length === entries.length - 1) {
      return currentPath;
    }
    return [entries[0], ...rest].join(sep);
  }

  const filtered = entries.filter((entry) => normalizePathEntry(entry, platform) !== targetNorm);
  return [dir, ...filtered].join(sep);
}

/**
 * Prepare child environment for `dotnet`: strips `Version`/`Ice-Version` and,
 * when a user-local .NET 11 SDK is detected, sets `DOTNET_ROOT`,
 * `DOTNET_MULTILEVEL_LOOKUP=0`, and prepends the SDK root to `PATH` while
 * deduplicating case-variant Windows keys (`Path`/`PATH`, etc.).
 * @param {Record<string, string | undefined>} [env]
 * @param {{ platform?: string, existsSync?: (p: string) => boolean, sdkVersion?: string, onWarning?: (msg: string) => void }} [options]
 * @returns {{ env: Record<string, string | undefined>, dotnetRoot: string | null, source: string | null }}
 */
export function prepareDotnetEnv(env = process.env, options = {}) {
  const platform = options.platform ?? process.platform;
  const clean = sanitizeDotnetEnv(env);
  const match = resolveUserLocalDotnetRoot(clean, options);

  if (match) {
    const sep = platform === "win32" ? ";" : ":";
    const existingPath = getAllEnvValues(clean, "PATH").join(sep);
    deleteEnvKeyInsensitive(clean, "PATH");
    deleteEnvKeyInsensitive(clean, "DOTNET_ROOT");
    deleteEnvKeyInsensitive(clean, "DOTNET_MULTILEVEL_LOOKUP");
    clean.DOTNET_ROOT = match.root;
    clean.DOTNET_MULTILEVEL_LOOKUP = "0";
    clean.PATH = prependPathEntry(existingPath, match.root, platform);
  }

  return {
    env: clean,
    dotnetRoot: match?.root ?? null,
    source: match?.source ?? null,
  };
}

/**
 * Resolve the platform-appropriate command and argument list for running dotnet.
 * @param {string[]} args
 * @param {{ platform?: string, dotnetRoot?: string | null }} [options]
 * @returns {{ command: string, commandArgs: string[] }}
 */
export function resolveDotnetCommand(args, options = {}) {
  const platform = options.platform ?? process.platform;
  if (platform === "win32") {
    const pwsh = spawnSync("pwsh.exe", ["-NoProfile", "-Command", "exit 0"], {
      windowsHide: true,
    });
    const command = pwsh.error === undefined ? "pwsh.exe" : "powershell.exe";
    return {
      command,
      commandArgs: [
        "-NoProfile",
        "-ExecutionPolicy",
        "Bypass",
        "-File",
        wrapperPath,
        ...args,
      ],
    };
  }
  return {
    command: options.dotnetRoot ? posix.join(options.dotnetRoot, "dotnet") : "dotnet",
    commandArgs: args,
  };
}

/**
 * Execute `dotnet <args>` with a sanitized environment and user-local SDK resolution.
 * @param {string[]} args
 * @param {{ cwd?: string, env?: Record<string, string | undefined>, stdio?: import("node:child_process").StdioOptions, onWarning?: (msg: string) => void }} [options]
 * @returns {import("node:child_process").SpawnSyncReturns<Buffer | string>}
 */
export function runDotnet(args, options = {}) {
  if (!Array.isArray(args) || args.length === 0) {
    throw new Error("[dotnet] no arguments provided; usage: runDotnet(['--info'])");
  }
  const { env: cleanEnv, dotnetRoot } = prepareDotnetEnv(options.env ?? process.env, options);
  const { command, commandArgs } = resolveDotnetCommand(args, { dotnetRoot });
  const result = spawnSync(command, commandArgs, {
    cwd: options.cwd ?? process.cwd(),
    env: cleanEnv,
    stdio: options.stdio ?? "inherit",
    windowsHide: true,
    encoding: options.stdio === "pipe" ? "utf8" : undefined,
  });
  return result;
}

const isMain =
  typeof process.argv[1] === "string" &&
  resolve(process.argv[1]) === resolve(scriptPath);

if (isMain) {
  const args = process.argv.slice(2);
  if (args.length === 0) {
    console.error(
      "[dotnet] no arguments provided; usage: node scripts/dotnet.mjs <dotnet args...>",
    );
    process.exit(1);
  }
  const result = runDotnet(args);
  if (result.error) {
    console.error(`[dotnet] failed to launch dotnet wrapper: ${result.error.message}`);
    process.exit(1);
  }
  process.exit(result.status ?? 1);
}
