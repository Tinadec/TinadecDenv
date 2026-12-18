#!/usr/bin/env node
// Build script for TinadecDenv Go self-hosted server (6-target denv-selfhost).
// Uses CGO_ENABLED=0 for static single-binary builds.
//
// Usage:
//   bun scripts/build-server.mjs [--target <selfhost|win-amd64|...>] [--version <ver>] [--dry-run]

import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const scriptPath = fileURLToPath(import.meta.url);
const repoRoot = resolve(dirname(scriptPath), "..");
export const SERVER_VERSION_VAR = "tinadec.dev/denv/server/cmd/shared.ServerVersion";
export const LICENSE_PRODUCTION_BUILD_VAR = "tinadec.dev/denv/server/internal/license.ProductionBuild";
export const LICENSE_PINNED_PUBKEY_VAR = "tinadec.dev/denv/server/internal/license.PinnedOfficialLicensePubkeyHex";

export const SELFHOST_TARGETS = [
  { id: "win-amd64", goos: "windows", goarch: "amd64", ext: ".exe" },
  { id: "win-arm64", goos: "windows", goarch: "arm64", ext: ".exe" },
  { id: "linux-amd64", goos: "linux", goarch: "amd64", ext: "" },
  { id: "linux-arm64", goos: "linux", goarch: "arm64", ext: "" },
  { id: "darwin-amd64", goos: "darwin", goarch: "amd64", ext: "" },
  { id: "darwin-arm64", goos: "darwin", goarch: "arm64", ext: "" },
];

export function detectHostGoTarget() {
  const goos =
    process.platform === "win32"
      ? "windows"
      : process.platform === "darwin"
        ? "darwin"
        : "linux";
  const goarch = process.arch === "arm64" ? "arm64" : "amd64";
  const ext = goos === "windows" ? ".exe" : "";
  return { goos, goarch, ext };
}

export function resolveServerLdflags(version, options = {}) {
  const parts = ["-s", "-w"];
  const cleaned = typeof version === "string" ? version.trim() : "";
  if (cleaned) {
    if (/[\s"'`]/.test(cleaned)) {
      throw new Error(`Invalid --version value '${cleaned}': must not contain whitespace or quotes`);
    }
    parts.push(`-X ${SERVER_VERSION_VAR}=${cleaned}`);
  }
  if (options.production === true) {
    parts.push(`-X ${LICENSE_PRODUCTION_BUILD_VAR}=true`);
  }
  const pubkeyHex = typeof options.licensePubkeyHex === "string" ? options.licensePubkeyHex.trim() : "";
  if (options.requireLicensePubkey === true && !pubkeyHex) {
    throw new Error(
      "Missing Official Ed25519 license public key: --require-license-pubkey requires a 64-hex --license-pubkey-hex or DENV_OFFICIAL_LICENSE_PUBKEY_HEX",
    );
  }
  if (pubkeyHex) {
    if (!/^[0-9a-fA-F]{64}$/.test(pubkeyHex)) {
      throw new Error(
        `Invalid --license-pubkey-hex value: expected 64 hex characters (32-byte Ed25519 public key)`,
      );
    }
    parts.push(`-X ${LICENSE_PINNED_PUBKEY_VAR}=${pubkeyHex.toLowerCase()}`);
  }
  return parts.join(" ");
}

export function resolveServerPlan(options = {}) {
  const rootDir = resolve(options.rootDir ?? repoRoot);
  const targetFilter = (options.target ?? "all").trim().toLowerCase();
  const rawVersion =
    options.version !== undefined ? options.version : (process.env.DENV_VERSION ?? "");
  const version = typeof rawVersion === "string" ? rawVersion.trim() : "";
  const production =
    options.production !== undefined
      ? Boolean(options.production)
      : /^(1|true|yes)$/i.test(String(process.env.DENV_PRODUCTION_BUILD ?? "").trim());
  const requireLicensePubkey =
    options.requireLicensePubkey !== undefined
      ? Boolean(options.requireLicensePubkey)
      : /^(1|true|yes)$/i.test(String(process.env.DENV_REQUIRE_LICENSE_PUBKEY ?? "").trim());
  const rawPubkeyHex =
    options.licensePubkeyHex !== undefined
      ? options.licensePubkeyHex
      : (process.env.DENV_OFFICIAL_LICENSE_PUBKEY_HEX ?? "");
  const licensePubkeyHex = typeof rawPubkeyHex === "string" ? rawPubkeyHex.trim() : "";
  const ldflags = resolveServerLdflags(version, {
    production,
    licensePubkeyHex,
    requireLicensePubkey,
  });
  const serverDir = resolve(rootDir, "services/server");
  const outDir = resolve(rootDir, "artifacts/server");
  const host = detectHostGoTarget();

  /** @type {Array<{ name: string, pkg: string, goos: string, goarch: string, output: string }>} */
  const builds = [];

  for (const t of SELFHOST_TARGETS) {
    if (
      targetFilter === "all" ||
      targetFilter === "selfhost" ||
      targetFilter === "denv-selfhost" ||
      targetFilter === t.id ||
      targetFilter === `${t.goos}-${t.goarch}`
    ) {
      builds.push({
        name: `denv-selfhost-${t.id}`,
        pkg: "./cmd/denv-selfhost",
        goos: t.goos,
        goarch: t.goarch,
        output: resolve(outDir, `denv-selfhost-${t.id}${t.ext}`),
      });
    }
  }

  if (builds.length === 0) {
    throw new Error(
      `Unknown --target '${options.target}'. Valid: all, selfhost, ${SELFHOST_TARGETS.map((t) => t.id).join(", ")}`,
    );
  }

  const goModPath = resolve(serverDir, "go.mod");
  const webuiDistDir = resolve(serverDir, "internal/webui/dist");
  const adminuiDistDir = resolve(serverDir, "internal/adminui/dist");
  const missingPreconditions = [];
  if (!existsSync(goModPath)) {
    missingPreconditions.push(`services/server/go.mod not found at ${goModPath} (implemented in M2)`);
  }
  const checkedCmdDirs = new Set();
  for (const b of builds) {
    const cmdDir = resolve(serverDir, b.pkg);
    if (checkedCmdDirs.has(cmdDir)) continue;
    checkedCmdDirs.add(cmdDir);
    if (!existsSync(cmdDir)) {
      missingPreconditions.push(`${b.pkg} directory not found at ${cmdDir} (implemented in M2)`);
    }
  }

  return {
    rootDir,
    serverDir,
    outDir,
    version: version || null,
    production,
    requireLicensePubkey,
    licensePubkeyHex: licensePubkeyHex || null,
    ldflags,
    webuiDistExists: existsSync(webuiDistDir),
    adminuiDistExists: existsSync(adminuiDistDir),
    missingPreconditions,
    builds,
  };
}

export function buildServer(options = {}) {
  const dryRun = Boolean(options.dryRun);
  const plan = resolveServerPlan(options);

  if (dryRun) {
    console.log(`[build-server] DRY RUN (serverDir=${plan.serverDir}, version=${plan.version ?? "default"})`);
    console.log(
      `[build-server] embedded UI dists: webui=${plan.webuiDistExists}, adminui=${plan.adminuiDistExists}`,
    );
    for (const b of plan.builds) {
      console.log(
        `  - CGO_ENABLED=0 GOOS=${b.goos} GOARCH=${b.goarch} go build -trimpath -ldflags="${plan.ldflags}" -o ${b.output} ${b.pkg}`,
      );
    }
    if (plan.missingPreconditions.length > 0) {
      console.log("[build-server] Preconditions pending:");
      for (const m of plan.missingPreconditions) {
        console.log(`  * ${m}`);
      }
    }
    return { dryRun: true, plan };
  }

  if (plan.missingPreconditions.length > 0) {
    throw new Error(
      `Cannot build Go server; missing preconditions:\n  - ${plan.missingPreconditions.join("\n  - ")}`,
    );
  }

  mkdirSync(plan.outDir, { recursive: true });

  for (const b of plan.builds) {
    console.log(`[build-server] building ${b.name} (${b.goos}/${b.goarch}) -> ${b.output}`);
    const res = spawnSync(
      "go",
      ["build", "-trimpath", `-ldflags=${plan.ldflags}`, "-o", b.output, b.pkg],
      {
        cwd: plan.serverDir,
        env: {
          ...process.env,
          CGO_ENABLED: "0",
          GOOS: b.goos,
          GOARCH: b.goarch,
        },
        stdio: "inherit",
        windowsHide: true,
      },
    );
    if (res.error) {
      throw new Error(`Failed to execute 'go build' for ${b.name}: ${res.error.message}`);
    }
    if ((res.status ?? 1) !== 0) {
      throw new Error(`'go build' failed for ${b.name} with exit code ${res.status ?? 1}`);
    }
  }

  return { dryRun: false, plan };
}

function parseCliArgs(argv) {
  let target = "all";
  let dryRun = false;
  let version;
  let production;
  let requireLicensePubkey;
  let licensePubkeyHex;
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--dry-run") {
      dryRun = true;
    } else if (arg === "--production") {
      production = true;
    } else if (arg === "--dev") {
      production = false;
    } else if (arg === "--require-license-pubkey") {
      requireLicensePubkey = true;
    } else if (arg === "--target") {
      const val = argv[i + 1];
      if (!val) throw new Error("--target requires a value");
      target = val;
      i++;
    } else if (arg === "--version") {
      const val = argv[i + 1];
      if (!val) throw new Error("--version requires a value");
      version = val;
      i++;
    } else if (arg === "--license-pubkey-hex") {
      const val = argv[i + 1];
      if (!val) throw new Error("--license-pubkey-hex requires a value");
      licensePubkeyHex = val;
      i++;
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return { target, dryRun, version, production, requireLicensePubkey, licensePubkeyHex };
}

const isMain =
  typeof process.argv[1] === "string" &&
  resolve(process.argv[1]) === resolve(scriptPath);

if (isMain) {
  try {
    const cli = parseCliArgs(process.argv.slice(2));
    buildServer(cli);
  } catch (err) {
    console.error(`[build-server] ERROR: ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
