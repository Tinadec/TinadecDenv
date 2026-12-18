#!/usr/bin/env node
// Publishes TinadecDenv.WasmWorker with RunAOTCompilation=true and syncs
// _framework/** + denv-wasm-worker.mjs into apps/client-web/public/_framework/.

import { cpSync, existsSync, mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { runDotnet } from "../../../scripts/dotnet.mjs";

const workerDir = dirname(fileURLToPath(import.meta.url));
const stagingDir = resolve(workerDir, "obj/wasm-publish");
const targetDir = resolve(workerDir, process.argv.includes("--no-sync") ? "obj/wasm-framework" : "../../../apps/client-web/public/_framework");

rmSync(stagingDir, { recursive: true, force: true });
mkdirSync(stagingDir, { recursive: true });

console.log("[build-wasm] publishing TinadecDenv.WasmWorker (net11.0-browser, RunAOTCompilation=true)...");
const result = runDotnet(
  [
    "publish",
    "TinadecDenv.WasmWorker.csproj",
    "-c",
    "Release",
    "-o",
    stagingDir,
  ],
  { cwd: workerDir },
);

if (result.error) {
  throw new Error(`Failed to invoke dotnet wrapper: ${result.error.message}`);
}
if ((result.status ?? 1) !== 0) {
  throw new Error(`dotnet publish failed with exit code ${result.status ?? 1}`);
}

const publishedFrameworkDir = resolve(stagingDir, "wwwroot/_framework");
if (!existsSync(publishedFrameworkDir)) {
  throw new Error(`Expected published _framework directory not found: ${publishedFrameworkDir}`);
}

const frameworkEntries = readdirSync(publishedFrameworkDir);
const hasDotnetJs = frameworkEntries.includes("dotnet.js");
const hasNativeJs = frameworkEntries.some(
  (name) => name.startsWith("dotnet.native.") && name.endsWith(".js"),
);
const hasNativeWasm = frameworkEntries.some(
  (name) => name.startsWith("dotnet.native.") && name.endsWith(".wasm"),
);
const hasRuntimeJs = frameworkEntries.some(
  (name) => name.startsWith("dotnet.runtime.") && name.endsWith(".js"),
);
const hasWorkerWasm = frameworkEntries.some(
  (name) => name.startsWith("TinadecDenv.WasmWorker.") && name.endsWith(".wasm"),
);

if (!hasDotnetJs) {
  throw new Error(`Missing dotnet.js in ${publishedFrameworkDir}`);
}
if (!hasNativeJs) {
  throw new Error(`Missing dotnet.native.*.js in ${publishedFrameworkDir}`);
}
if (!hasNativeWasm) {
  throw new Error(`Missing dotnet.native.*.wasm in ${publishedFrameworkDir}`);
}
if (!hasRuntimeJs) {
  throw new Error(`Missing dotnet.runtime.*.js in ${publishedFrameworkDir}`);
}
if (!hasWorkerWasm) {
  throw new Error(`Missing TinadecDenv.WasmWorker.*.wasm in ${publishedFrameworkDir}`);
}

const publishedWorkerMjs = resolve(stagingDir, "wwwroot/denv-wasm-worker.mjs");
const sourceWorkerMjs = existsSync(publishedWorkerMjs)
  ? publishedWorkerMjs
  : resolve(workerDir, "wwwroot/denv-wasm-worker.mjs");
if (!existsSync(sourceWorkerMjs)) {
  throw new Error(`Missing denv-wasm-worker.mjs at ${sourceWorkerMjs}`);
}

rmSync(targetDir, { recursive: true, force: true });
mkdirSync(targetDir, { recursive: true });
cpSync(publishedFrameworkDir, targetDir, { recursive: true });
cpSync(sourceWorkerMjs, resolve(targetDir, "denv-wasm-worker.mjs"));

const bootManifestPath = resolve(targetDir, "blazor.boot.json");
if (!existsSync(bootManifestPath)) {
  const dotnetText = readFileSync(resolve(targetDir, "dotnet.js"), "utf8");
  const startMarker = "/*json-start*/";
  const endMarker = "/*json-end*/";
  const startIdx = dotnetText.indexOf(startMarker);
  const endIdx = startIdx >= 0 ? dotnetText.indexOf(endMarker, startIdx + startMarker.length) : -1;
  const bootJson =
    startIdx >= 0 && endIdx > startIdx
      ? dotnetText.slice(startIdx + startMarker.length, endIdx).trim()
      : JSON.stringify({ entryAssembly: "TinadecDenv.WasmWorker", assets: {} });
  writeFileSync(bootManifestPath, `${bootJson}\n`, "utf8");
}

const finalEntries = readdirSync(targetDir);
console.log(`[build-wasm] synced ${finalEntries.length} entries to ${targetDir}`);
