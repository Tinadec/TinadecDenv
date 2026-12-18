import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import {
  MANIFEST_FILENAME,
  computeBundleDigest,
  packDenvBundle,
  sha256File,
} from "./pack-denv-bundle.mjs";

const scriptDir = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(scriptDir, "..");

function withTempDir(prefix, fn) {
  const dir = mkdtempSync(join(tmpdir(), prefix));
  try {
    return fn(dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

function seedWebDist(dir) {
  mkdirSync(join(dir, "assets"), { recursive: true });
  writeFileSync(join(dir, "index.html"), "<!doctype html><html><body>TinadecDenv</body></html>\n");
  writeFileSync(join(dir, "assets", "app.js"), "console.log('tinadec-denv');\n");
  writeFileSync(join(dir, "assets", "app.css"), "body{margin:0}\n");
}

describe("scripts/pack-denv-bundle.mjs", () => {
  test("packs web-wasm tar.gz + .sha256 with canonical manifest matching TinadecOffice", () => {
    withTempDir("denv-pack-web-", (root) => {
      const webDir = join(root, "dist");
      const outDir = join(root, "out");
      const extractDir = join(root, "extracted");
      seedWebDist(webDir);

      const res = packDenvBundle({
        webDir,
        version: "0.1.0-alpha.1",
        outDir,
        now: () => "2026-12-07T08:30:00.000Z",
      });

      expect(res.archiveName).toBe("denv-bundle-web-0.1.0-alpha.1.tar.gz");
      expect(existsSync(res.archivePath)).toBe(true);
      expect(existsSync(res.sha256Path)).toBe(true);
      expect(res.fileCount).toBe(3);

      const shaSidecar = readFileSync(res.sha256Path, "utf8");
      expect(shaSidecar).toBe(`${res.archiveSha256}  ${res.archiveName}\n`);
      expect(sha256File(res.archivePath)).toBe(res.archiveSha256);

      mkdirSync(extractDir, { recursive: true });
      const untar = spawnSync("tar", ["-xzf", res.archivePath, "-C", extractDir], {
        encoding: "utf8",
        windowsHide: true,
      });
      expect(untar.status).toBe(0);

      const manifestPath = join(extractDir, MANIFEST_FILENAME);
      expect(existsSync(manifestPath)).toBe(true);
      const manifest = JSON.parse(readFileSync(manifestPath, "utf8"));

      expect(manifest.schemaVersion).toBe(1);
      expect(manifest.version).toBe("0.1.0-alpha.1");
      expect(manifest.kind).toBe("web-wasm");
      expect(manifest.platform).toBe("any");
      expect(manifest.arch).toBe("any");
      expect(manifest.webDir).toBe("web");
      expect(manifest.daemonBinary).toBeNull();
      expect(manifest.builtAt).toBe("2026-12-07T08:30:00.000Z");
      expect(manifest.generatedAt).toBe("2026-12-07T08:30:00.000Z");

      expect(Object.keys(manifest.files).sort()).toEqual([
        "web/assets/app.css",
        "web/assets/app.js",
        "web/index.html",
      ]);
      for (const [rel, expectedHash] of Object.entries(manifest.files)) {
        expect(sha256File(join(extractDir, ...rel.split("/")))).toBe(expectedHash);
      }
      expect(manifest.sha256).toBe(computeBundleDigest(manifest.files));
    });
  }, 30_000);

  test("packs optional --daemon into bin/ with kind=desktop-daemon", () => {
    withTempDir("denv-pack-daemon-", (root) => {
      const webDir = join(root, "dist");
      const outDir = join(root, "out");
      const extractDir = join(root, "extracted");
      const daemonBin = join(root, "denv-clientd.exe");
      seedWebDist(webDir);
      writeFileSync(daemonBin, "MZ-mock-nativeaot-daemon");

      const res = packDenvBundle({
        webDir,
        version: "0.2.0",
        outDir,
        daemon: daemonBin,
        platform: "win32",
        arch: "x64",
      });

      expect(res.archiveName).toBe("denv-bundle-win32-x64-0.2.0.tar.gz");
      expect(res.manifest.kind).toBe("desktop-daemon");
      expect(res.manifest.daemonBinary).toBe("bin/denv-clientd.exe");
      expect(res.manifest.platform).toBe("win32");
      expect(res.manifest.arch).toBe("x64");
      expect(res.manifest.files["bin/denv-clientd.exe"]).toBe(sha256File(daemonBin));

      mkdirSync(extractDir, { recursive: true });
      const untar = spawnSync("tar", ["-xzf", res.archivePath, "-C", extractDir], {
        encoding: "utf8",
        windowsHide: true,
      });
      expect(untar.status).toBe(0);
      expect(existsSync(join(extractDir, "bin", "denv-clientd.exe"))).toBe(true);
    });
  }, 30_000);

  test("strictly rejects symbolic links inside --web-dir", () => {
    withTempDir("denv-pack-symlink-", (root) => {
      const webDir = join(root, "dist");
      const outside = join(root, "outside");
      seedWebDist(webDir);
      mkdirSync(outside, { recursive: true });
      writeFileSync(join(outside, "secret.txt"), "do-not-bundle");

      // Use directory junction on Windows (works without admin) or symlink on POSIX
      const linkType = process.platform === "win32" ? "junction" : "dir";
      symlinkSync(outside, join(webDir, "linked-dir"), linkType);

      expect(() =>
        packDenvBundle({
          webDir,
          version: "0.1.0-alpha.1",
          outDir: join(root, "out"),
        }),
      ).toThrow(/symbolic link/i);
    });
  });

  test("rejects missing index.html and invalid version", () => {
    withTempDir("denv-pack-invalid-", (root) => {
      const emptyDir = join(root, "empty");
      mkdirSync(emptyDir, { recursive: true });

      expect(() =>
        packDenvBundle({ webDir: emptyDir, version: "0.1.0", outDir: join(root, "out") }),
      ).toThrow(/index\.html/i);

      seedWebDist(emptyDir);
      expect(() =>
        packDenvBundle({ webDir: emptyDir, version: "../bad", outDir: join(root, "out") }),
      ).toThrow(/Invalid --version/i);
    });
  });

  test("CLI invocation produces tar.gz and .sha256 with exit code 0", () => {
    withTempDir("denv-pack-cli-", (root) => {
      const webDir = join(root, "dist");
      const outDir = join(root, "bundle-out");
      seedWebDist(webDir);

      const cli = spawnSync(
        "bun",
        [
          "scripts/pack-denv-bundle.mjs",
          "--web-dir",
          webDir,
          "--version",
          "0.1.0-alpha.1",
          "--out-dir",
          outDir,
        ],
        {
          cwd: repoRoot,
          encoding: "utf8",
          windowsHide: true,
        },
      );
      expect(cli.status).toBe(0);
      expect(cli.stdout).toContain("[pack-denv-bundle] OK:");
      expect(existsSync(join(outDir, "denv-bundle-web-0.1.0-alpha.1.tar.gz"))).toBe(true);
      expect(existsSync(join(outDir, "denv-bundle-web-0.1.0-alpha.1.tar.gz.sha256"))).toBe(true);
    });
  }, 30_000);
});
