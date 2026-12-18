#!/usr/bin/env node
// 7-step full repository build pipeline for TinadecDenv (Open-Source Self-Host & Clients).
//
// Steps:
//   1. gen-contracts   : bun scripts/gen-contracts.mjs
//   2. wasm-worker     : bun run --cwd services/client-core/TinadecDenv.WasmWorker build-wasm
//   3. client-web      : bun run --cwd apps/client-web build
//   4. selfhost-admin  : bun run --cwd apps/selfhost-admin build
//   5. build-server    : bun scripts/build-server.mjs
//   6. build-daemon    : bun scripts/build-daemon.mjs
//   7. client-desktop  : bun run --cwd apps/client-desktop build
//
// Usage:
//   bun scripts/build-all.mjs [--dry-run] [--step <list>] [--from <step>] [--target <serverTarget>] [--rid <daemonRid>] [--version <ver>]

import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const scriptPath = fileURLToPath(import.meta.url);
const repoRoot = resolve(dirname(scriptPath), "..");

export function resolvePipelineSteps(options = {}) {
  const rootDir = resolve(options.rootDir ?? repoRoot);
  const serverTarget = options.target ?? "all";
  const daemonRid = options.rid;
  const version = typeof options.version === "string" && options.version.trim() ? options.version.trim() : undefined;

  const steps = [
    {
      index: 1,
      id: "gen-contracts",
      title: "Generate Go / C# / TypeScript contracts",
      cmd: "bun",
      args: ["scripts/gen-contracts.mjs"],
      cwd: rootDir,
      requiredPaths: ["packages/contracts/index.ts", "scripts/gen-contracts.mjs"],
      expectedMilestone: "M1",
    },
    {
      index: 2,
      id: "wasm-worker",
      title: "Build .NET 11 WASM AOT Worker -> apps/client-web/public/_framework",
      cmd: "bun",
      args: ["run", "--cwd", "services/client-core/TinadecDenv.WasmWorker", "build-wasm"],
      cwd: rootDir,
      requiredPaths: [
        "services/client-core/TinadecDenv.WasmWorker/package.json",
        "services/client-core/TinadecDenv.WasmWorker/TinadecDenv.WasmWorker.csproj",
      ],
      expectedMilestone: "M4",
    },
    {
      index: 3,
      id: "client-web",
      title: "Build Vite client-web -> services/server/internal/webui/dist",
      cmd: "bun",
      args: ["run", "--cwd", "apps/client-web", "build"],
      cwd: rootDir,
      requiredPaths: ["apps/client-web/package.json"],
      expectedMilestone: "M5",
    },
    {
      index: 4,
      id: "selfhost-admin",
      title: "Build Vite selfhost-admin -> services/server/internal/adminui/dist",
      cmd: "bun",
      args: ["run", "--cwd", "apps/selfhost-admin", "build"],
      cwd: rootDir,
      requiredPaths: ["apps/selfhost-admin/package.json"],
      expectedMilestone: "M5",
    },
    {
      index: 5,
      id: "build-server",
      title: "Build Go 6-target denv-selfhost (CGO_ENABLED=0)",
      cmd: "bun",
      args: version
        ? ["scripts/build-server.mjs", "--target", serverTarget, "--version", version]
        : ["scripts/build-server.mjs", "--target", serverTarget],
      cwd: rootDir,
      requiredPaths: [
        "services/server/go.mod",
        "services/server/cmd/denv-selfhost",
      ],
      expectedMilestone: "M2",
    },
    {
      index: 6,
      id: "build-daemon",
      title: "Build .NET 11 NativeAOT desktop daemon (denv-clientd)",
      cmd: "bun",
      args: daemonRid
        ? ["scripts/build-daemon.mjs", "--rid", daemonRid]
        : ["scripts/build-daemon.mjs"],
      cwd: rootDir,
      requiredPaths: ["services/client-core/TinadecDenv.Daemon/TinadecDenv.Daemon.csproj"],
      expectedMilestone: "M4",
    },
    {
      index: 7,
      id: "client-desktop",
      title: "Build Electron desktop app (client-web + denv-clientd)",
      cmd: "bun",
      args: ["run", "--cwd", "apps/client-desktop", "build"],
      cwd: rootDir,
      requiredPaths: ["apps/client-desktop/package.json"],
      expectedMilestone: "M5",
    },
  ];

  return steps.map((step) => {
    const missing = step.requiredPaths.filter((p) => !existsSync(resolve(rootDir, p)));
    return { ...step, missing };
  });
}

function selectSteps(allSteps, options) {
  let selected = allSteps;
  if (options.step) {
    const tokens = options.step
      .split(",")
      .map((s) => s.trim().toLowerCase())
      .filter(Boolean);
    selected = allSteps.filter(
      (s) => tokens.includes(String(s.index)) || tokens.includes(s.id),
    );
    if (selected.length === 0) {
      throw new Error(
        `No matching steps for --step '${options.step}'. Valid: ${allSteps.map((s) => `${s.index}:${s.id}`).join(", ")}`,
      );
    }
  } else if (options.from) {
    const needle = options.from.trim().toLowerCase();
    const startIdx = allSteps.findIndex(
      (s) => String(s.index) === needle || s.id === needle,
    );
    if (startIdx < 0) {
      throw new Error(`Unknown --from step '${options.from}'`);
    }
    selected = allSteps.slice(startIdx);
  }
  return selected;
}

export function runBuildAll(options = {}) {
  const dryRun = Boolean(options.dryRun);
  const allSteps = resolvePipelineSteps(options);
  const selected = selectSteps(allSteps, options);

  if (dryRun) {
    console.log(`[build-all] DRY RUN (${selected.length}/${allSteps.length} steps)`);
    for (const s of selected) {
      const status =
        s.missing.length === 0
          ? "ready"
          : `pending ${s.expectedMilestone} (missing: ${s.missing.join(", ")})`;
      console.log(`  [${s.index}/${allSteps.length} ${s.id}] ${s.title}`);
      console.log(`      cmd: ${s.cmd} ${s.args.join(" ")}`);
      console.log(`      status: ${status}`);
    }
    return { dryRun: true, selected };
  }

  for (const s of selected) {
    console.log(`\n=== [${s.index}/${allSteps.length}] ${s.id}: ${s.title} ===`);
    if (s.missing.length > 0) {
      throw new Error(
        `Step ${s.index} (${s.id}) preconditions missing (expected in ${s.expectedMilestone}):\n  - ${s.missing.join("\n  - ")}`,
      );
    }
    const started = Date.now();
    const res = spawnSync(s.cmd, s.args, {
      cwd: s.cwd,
      stdio: "inherit",
      windowsHide: true,
    });
    const elapsedMs = Date.now() - started;
    if (res.error) {
      throw new Error(`Step ${s.index} (${s.id}) failed to launch: ${res.error.message}`);
    }
    if ((res.status ?? 1) !== 0) {
      throw new Error(
        `Step ${s.index} (${s.id}) exited with code ${res.status ?? 1} after ${elapsedMs}ms`,
      );
    }
    console.log(`=== [${s.index}/${allSteps.length}] ${s.id} completed in ${elapsedMs}ms ===`);
  }

  return { dryRun: false, selected };
}

function parseCliArgs(argv) {
  let dryRun = false;
  let step;
  let from;
  let target;
  let rid;
  let version;
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--dry-run") {
      dryRun = true;
    } else if (arg === "--step") {
      step = argv[++i];
      if (!step) throw new Error("--step requires a value");
    } else if (arg === "--from") {
      from = argv[++i];
      if (!from) throw new Error("--from requires a value");
    } else if (arg === "--target") {
      target = argv[++i];
      if (!target) throw new Error("--target requires a value");
    } else if (arg === "--rid") {
      rid = argv[++i];
      if (!rid) throw new Error("--rid requires a value");
    } else if (arg === "--version") {
      version = argv[++i];
      if (!version) throw new Error("--version requires a value");
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return { dryRun, step, from, target, rid, version };
}

const isMain =
  typeof process.argv[1] === "string" &&
  resolve(process.argv[1]) === resolve(scriptPath);

if (isMain) {
  try {
    const cli = parseCliArgs(process.argv.slice(2));
    runBuildAll(cli);
  } catch (err) {
    console.error(`[build-all] ERROR: ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
