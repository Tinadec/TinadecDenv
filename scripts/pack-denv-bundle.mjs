#!/usr/bin/env node
// Precompiled TinadecDenv bundle packer for cross-repo TinadecOffice distribution.
//
// Stages a clean web/ (+ optional bin/<daemon>) tree with zero symlinks, generates a
// canonical `denv-bundle.manifest.json` matching TinadecOffice's `denvWindow.cjs` and
// `sync-denv-bundle.mjs`, creates a `.tar.gz` archive, and writes `<archive>.sha256`.
//
// Usage:
//   bun scripts/pack-denv-bundle.mjs \
//     [--web-dir services/server/internal/webui/dist] \
//     --version 0.1.0-alpha.1 \
//     [--out-dir artifacts/bundle] \
//     [--daemon <path-to-denv-clientd>] \
//     [--platform any] \
//     [--arch any]

import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const scriptPath = fileURLToPath(import.meta.url);
const repoRoot = resolve(dirname(scriptPath), "..");

export const MANIFEST_FILENAME = "denv-bundle.manifest.json";
export const DEFAULT_WEB_DIR = resolve(repoRoot, "services/server/internal/webui/dist");
export const DEFAULT_OUT_DIR = resolve(repoRoot, "artifacts/bundle");

const SAFE_TOKEN_RE = /^[a-zA-Z0-9._+-]+$/;

export function sha256Buffer(buffer) {
  return createHash("sha256").update(buffer).digest("hex");
}

export function sha256File(filePath) {
  return sha256Buffer(readFileSync(filePath));
}

// Canonical bundle digest matching TinadecOffice/scripts/sync-denv-bundle.mjs:computeBundleDigest
export function computeBundleDigest(fileHashes) {
  const entries = Object.entries(fileHashes)
    .map(([rel, hash]) => [rel.replace(/\\/g, "/"), String(hash).toLowerCase()])
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  const payload = entries.map(([rel, hash]) => `${rel}:${hash}\n`).join("");
  return createHash("sha256").update(payload, "utf8").digest("hex");
}

function assertSafeToken(label, value) {
  const cleaned = typeof value === "string" ? value.trim() : "";
  if (!cleaned || !SAFE_TOKEN_RE.test(cleaned) || cleaned.includes("..")) {
    throw new Error(`Invalid ${label} '${value}': must match ${SAFE_TOKEN_RE.source}`);
  }
  return cleaned;
}

function copyDirectoryNoSymlinks(srcDir, destDir) {
  const rootStat = lstatSync(srcDir);
  if (rootStat.isSymbolicLink()) {
    throw new Error(`Refusing to pack symbolic link directory: ${srcDir}`);
  }
  if (!rootStat.isDirectory()) {
    throw new Error(`Expected directory at ${srcDir}`);
  }
  mkdirSync(destDir, { recursive: true });
  const entries = readdirSync(srcDir, { withFileTypes: true });
  entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
  for (const entry of entries) {
    const srcPath = join(srcDir, entry.name);
    const destPath = join(destDir, entry.name);
    const st = lstatSync(srcPath);
    if (st.isSymbolicLink()) {
      throw new Error(`Refusing to pack symbolic link: ${srcPath}`);
    }
    if (st.isDirectory()) {
      copyDirectoryNoSymlinks(srcPath, destPath);
    } else if (st.isFile()) {
      copyFileSync(srcPath, destPath);
    } else {
      throw new Error(`Unsupported special filesystem entry: ${srcPath}`);
    }
  }
}

function collectBundleFiles(rootDir) {
  const files = {};
  const walk = (absDir, relPrefix) => {
    const entries = readdirSync(absDir, { withFileTypes: true });
    entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    for (const entry of entries) {
      if (!relPrefix && entry.name === MANIFEST_FILENAME) continue;
      const absChild = join(absDir, entry.name);
      const relChild = relPrefix ? `${relPrefix}/${entry.name}` : entry.name;
      const st = lstatSync(absChild);
      if (st.isSymbolicLink()) {
        throw new Error(`Unexpected symbolic link in staging directory: ${relChild}`);
      }
      if (st.isDirectory()) {
        walk(absChild, relChild);
      } else if (st.isFile()) {
        files[relChild] = sha256File(absChild);
      }
    }
  };
  walk(resolve(rootDir), "");
  return files;
}

export function packDenvBundle(options = {}) {
  const rawVersion =
    options.version !== undefined ? options.version : (process.env.DENV_VERSION ?? "");
  const version = assertSafeToken("--version", rawVersion);
  const platform = assertSafeToken("--platform", options.platform ?? "any");
  const arch = assertSafeToken("--arch", options.arch ?? "any");

  const webDir = resolve(options.webDir ?? DEFAULT_WEB_DIR);
  const outDir = resolve(options.outDir ?? DEFAULT_OUT_DIR);
  const daemonPath = options.daemon ? resolve(options.daemon) : null;
  const nowIso = (options.now ?? (() => new Date().toISOString()))();

  if (!existsSync(webDir)) {
    throw new Error(`Web dist directory does not exist: ${webDir}`);
  }
  const webIndex = join(webDir, "index.html");
  if (!existsSync(webIndex) || lstatSync(webIndex).isSymbolicLink() || !lstatSync(webIndex).isFile()) {
    throw new Error(`Web dist directory missing regular index.html: ${webIndex}`);
  }

  let daemonBasename = null;
  if (daemonPath) {
    if (!existsSync(daemonPath)) {
      throw new Error(`Daemon binary does not exist: ${daemonPath}`);
    }
    const dStat = lstatSync(daemonPath);
    if (dStat.isSymbolicLink() || !dStat.isFile()) {
      throw new Error(`Daemon binary must be a regular file (not a symlink): ${daemonPath}`);
    }
    daemonBasename = basename(daemonPath);
  }

  const defaultArchiveName = daemonBasename
    ? `denv-bundle-${platform}-${arch}-${version}.tar.gz`
    : `denv-bundle-web-${version}.tar.gz`;
  const archiveName = options.archiveName ? options.archiveName.trim() : defaultArchiveName;
  if (!archiveName || archiveName.includes("/") || archiveName.includes("\\") || archiveName.includes("..")) {
    throw new Error(`Invalid archive name: ${archiveName}`);
  }

  const stagingRoot = mkdtempSync(join(tmpdir(), "tinadec-denv-pack-"));
  try {
    copyDirectoryNoSymlinks(webDir, join(stagingRoot, "web"));

    let daemonBinary = null;
    if (daemonPath && daemonBasename) {
      const binDir = join(stagingRoot, "bin");
      mkdirSync(binDir, { recursive: true });
      const stagedDaemon = join(binDir, daemonBasename);
      copyFileSync(daemonPath, stagedDaemon);
      if (process.platform !== "win32") {
        try {
          chmodSync(stagedDaemon, 0o755);
        } catch {
          // Best-effort executable bit on POSIX.
        }
      }
      daemonBinary = `bin/${daemonBasename}`;
    }

    const files = collectBundleFiles(stagingRoot);
    if (!Object.prototype.hasOwnProperty.call(files, "web/index.html")) {
      throw new Error("Staged bundle is missing web/index.html");
    }
    if (daemonBinary && !Object.prototype.hasOwnProperty.call(files, daemonBinary)) {
      throw new Error(`Staged bundle is missing ${daemonBinary}`);
    }

    const bundleSha256 = computeBundleDigest(files);
    const manifest = {
      schemaVersion: 1,
      version,
      kind: daemonBinary ? "desktop-daemon" : "web-wasm",
      platform,
      arch,
      webDir: "web",
      daemonBinary,
      builtAt: nowIso,
      generatedAt: nowIso,
      files,
      sha256: bundleSha256,
    };

    writeFileSync(
      join(stagingRoot, MANIFEST_FILENAME),
      `${JSON.stringify(manifest, null, 2)}\n`,
      "utf8",
    );

    mkdirSync(outDir, { recursive: true });
    const archivePath = join(outDir, archiveName);
    rmSync(archivePath, { force: true });

    const topEntries = [MANIFEST_FILENAME, "web"];
    if (daemonBinary) {
      topEntries.push("bin");
    }

    const tarRes = spawnSync("tar", ["-czf", archivePath, "-C", stagingRoot, ...topEntries], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
      windowsHide: true,
    });
    if (tarRes.error) {
      throw new Error(`Failed to execute tar: ${tarRes.error.message}`);
    }
    if ((tarRes.status ?? 1) !== 0) {
      throw new Error(`tar -czf failed (exit ${tarRes.status}): ${tarRes.stderr || tarRes.stdout || ""}`);
    }

    const archiveSha256 = sha256File(archivePath);
    const sha256Path = `${archivePath}.sha256`;
    writeFileSync(sha256Path, `${archiveSha256}  ${archiveName}\n`, "utf8");

    return {
      archivePath,
      archiveName,
      sha256Path,
      archiveSha256,
      manifest,
      fileCount: Object.keys(files).length,
    };
  } finally {
    rmSync(stagingRoot, { recursive: true, force: true });
  }
}

export function parseCliArgs(argv) {
  const opts = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    const nextVal = () => {
      const v = argv[++i];
      if (!v) throw new Error(`${arg} requires a value`);
      return v;
    };
    if (arg === "--web-dir") {
      opts.webDir = nextVal();
    } else if (arg === "--version") {
      opts.version = nextVal();
    } else if (arg === "--out-dir") {
      opts.outDir = nextVal();
    } else if (arg === "--daemon") {
      opts.daemon = nextVal();
    } else if (arg === "--platform") {
      opts.platform = nextVal();
    } else if (arg === "--arch") {
      opts.arch = nextVal();
    } else if (arg === "--archive-name") {
      opts.archiveName = nextVal();
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return opts;
}

const isMain =
  typeof process.argv[1] === "string" &&
  resolve(process.argv[1]) === resolve(scriptPath);

if (isMain) {
  try {
    const cli = parseCliArgs(process.argv.slice(2));
    const result = packDenvBundle(cli);
    console.log(
      `[pack-denv-bundle] OK: ${result.archivePath} (${result.fileCount} files, sha256=${result.archiveSha256})`,
    );
    console.log(`[pack-denv-bundle] checksum: ${result.sha256Path}`);
  } catch (err) {
    console.error(`[pack-denv-bundle] ERROR: ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
