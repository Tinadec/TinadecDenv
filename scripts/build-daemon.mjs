#!/usr/bin/env node
// Build script for TinadecDenv .NET 11 NativeAOT desktop daemon (denv-clientd).
//
// Usage:
//   bun scripts/build-daemon.mjs [--rid win-x64|win-arm64|osx-arm64|osx-x64|linux-x64|linux-arm64] [--config Release] [--out <dir>] [--dry-run]

import { existsSync, mkdirSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { runDotnet } from "./dotnet.mjs";

const scriptPath = fileURLToPath(import.meta.url);
const repoRoot = resolve(dirname(scriptPath), "..");

export const SUPPORTED_RIDS = [
  "win-x64",
  "win-arm64",
  "osx-arm64",
  "osx-x64",
  "linux-x64",
  "linux-arm64",
];

export function detectHostRid() {
  const arch = process.arch === "arm64" ? "arm64" : "x64";
  if (process.platform === "win32") return `win-${arch}`;
  if (process.platform === "darwin") return `osx-${arch}`;
  return `linux-${arch}`;
}

export function resolveDaemonPlan(options = {}) {
  const rootDir = resolve(options.rootDir ?? repoRoot);
  const rid = options.rid ?? detectHostRid();
  if (!SUPPORTED_RIDS.includes(rid)) {
    throw new Error(
      `Unsupported --rid '${rid}'. Supported RIDs: ${SUPPORTED_RIDS.join(", ")}`,
    );
  }
  const config = options.config ?? "Release";
  const projectPath = resolve(
    rootDir,
    "services/client-core/TinadecDenv.Daemon/TinadecDenv.Daemon.csproj",
  );
  const outputDir = resolve(
    rootDir,
    options.outDir ?? "apps/client-desktop/resources/daemon",
  );

  const missingPreconditions = [];
  if (!existsSync(projectPath)) {
    missingPreconditions.push(
      `TinadecDenv.Daemon.csproj not found at ${projectPath} (implemented in M4)`,
    );
  }

  const dotnetArgs = [
    "publish",
    projectPath,
    "-c",
    config,
    "-r",
    rid,
    "-p:PublishAot=true",
    "-o",
    outputDir,
  ];

  return {
    rootDir,
    rid,
    config,
    projectPath,
    outputDir,
    dotnetArgs,
    missingPreconditions,
  };
}

export function buildDaemon(options = {}) {
  const dryRun = Boolean(options.dryRun);
  const plan = resolveDaemonPlan(options);

  if (dryRun) {
    console.log(`[build-daemon] DRY RUN (rid=${plan.rid})`);
    console.log(`  - dotnet ${plan.dotnetArgs.join(" ")}`);
    if (plan.missingPreconditions.length > 0) {
      console.log("[build-daemon] Preconditions pending:");
      for (const m of plan.missingPreconditions) {
        console.log(`  * ${m}`);
      }
    }
    return { dryRun: true, plan };
  }

  if (plan.missingPreconditions.length > 0) {
    throw new Error(
      `Cannot build .NET NativeAOT daemon; missing preconditions:\n  - ${plan.missingPreconditions.join("\n  - ")}`,
    );
  }

  mkdirSync(plan.outputDir, { recursive: true });
  console.log(`[build-daemon] publishing NativeAOT daemon (${plan.rid}) -> ${plan.outputDir}`);
  const result = runDotnet(plan.dotnetArgs, { cwd: plan.rootDir });
  if (result.error) {
    throw new Error(`Failed to invoke dotnet wrapper: ${result.error.message}`);
  }
  if ((result.status ?? 1) !== 0) {
    throw new Error(`dotnet publish failed with exit code ${result.status ?? 1}`);
  }

  return { dryRun: false, plan };
}

function parseCliArgs(argv) {
  let rid;
  let config = "Release";
  let outDir;
  let dryRun = false;
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--dry-run") {
      dryRun = true;
    } else if (arg === "--rid") {
      rid = argv[++i];
      if (!rid) throw new Error("--rid requires a value");
    } else if (arg === "--config") {
      config = argv[++i];
      if (!config) throw new Error("--config requires a value");
    } else if (arg === "--out") {
      outDir = argv[++i];
      if (!outDir) throw new Error("--out requires a directory");
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return { rid, config, outDir, dryRun };
}

const isMain =
  typeof process.argv[1] === "string" &&
  resolve(process.argv[1]) === resolve(scriptPath);

if (isMain) {
  try {
    const cli = parseCliArgs(process.argv.slice(2));
    buildDaemon(cli);
  } catch (err) {
    console.error(`[build-daemon] ERROR: ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
