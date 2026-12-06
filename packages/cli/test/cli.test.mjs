// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import {
  cachedBinaryPath,
  ensureBinary,
  fetchBuffer,
  parseChecksum,
  resolveDownloadBase,
  resolveTarget,
  resolveVersion,
  sha256Hex,
  windowsTar,
} from "../lib/install.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const binEntry = path.join(here, "..", "bin", "openbase.mjs");

function makeArchive(dir, target, binaryBytes) {
  const stage = path.join(dir, "stage");
  fs.mkdirSync(stage, { recursive: true });
  const exePath = path.join(stage, target.exeName);
  fs.writeFileSync(exePath, binaryBytes, { mode: 0o755 });
  const archivePath = path.join(dir, target.asset);
  if (target.ext === "tar.gz") {
    execFileSync("tar", ["-czf", archivePath, "-C", stage, target.exeName]);
  } else {
    // Windows 10+ bsdtar creates standard .zip archives via -a -cf.
    try {
      execFileSync(windowsTar(), ["-a", "-cf", archivePath, "-C", stage, target.exeName]);
    } catch {
      execFileSync(
        "powershell.exe",
        [
          "-NoProfile",
          "-NonInteractive",
          "-Command",
          "Compress-Archive -LiteralPath $env:OPENBASE_EXE -DestinationPath $env:OPENBASE_ZIP -Force",
        ],
        { env: { ...process.env, OPENBASE_EXE: exePath, OPENBASE_ZIP: archivePath } },
      );
    }
  }
  return fs.readFileSync(archivePath);
}

async function startFixtureServer(files) {
  let requests = 0;
  const server = http.createServer((req, res) => {
    requests++;
    const name = (req.url || "/").replace(/^\/+/, "");
    if (!Object.hasOwn(files, name)) {
      res.writeHead(404);
      res.end("not found");
      return;
    }
    res.writeHead(200, { "Content-Type": "application/octet-stream" });
    res.end(files[name]);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  return {
    base: `http://127.0.0.1:${port}`,
    getRequests: () => requests,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

describe("resolveTarget", () => {
  it("maps macOS, Linux and Windows targets", () => {
    assert.equal(resolveTarget("darwin", "arm64", () => false).asset, "openbase_darwin_arm64.tar.gz");
    assert.equal(resolveTarget("darwin", "x64", () => false).asset, "openbase_darwin_amd64.tar.gz");
    assert.equal(resolveTarget("darwin", "x64", () => true).asset, "openbase_darwin_arm64.tar.gz");
    assert.equal(resolveTarget("linux", "x64", () => false).asset, "openbase_linux_amd64.tar.gz");
    assert.equal(resolveTarget("linux", "arm64", () => false).asset, "openbase_linux_arm64.tar.gz");
    assert.equal(resolveTarget("win32", "x64", () => false).asset, "openbase_windows_amd64.zip");
    assert.equal(resolveTarget("win32", "arm64", () => false).asset, "openbase_windows_arm64.zip");
  });

  it("rejects unsupported platforms and CPUs", () => {
    assert.throws(() => resolveTarget("freebsd", "x64"), /unsupported OS/);
    assert.throws(() => resolveTarget("linux", "ia32"), /unsupported CPU/);
  });
});

describe("validation", () => {
  it("validates OPENBASE_VERSION tags", () => {
    assert.equal(resolveVersion({}, "0.2.0"), "v0.2.0");
    assert.equal(resolveVersion({ OPENBASE_VERSION: "v1.2.3-rc.1" }, "0.2.0"), "v1.2.3-rc.1");
    assert.equal(resolveVersion({ OPENBASE_VERSION: "latest" }, "0.2.0"), "latest");
    assert.throws(
      () => resolveVersion({ OPENBASE_VERSION: "../../../../evil/repo/v1" }, "0.2.0"),
      /must be a release tag/,
    );
  });

  it("refuses non-loopback plain HTTP download bases", () => {
    assert.equal(
      resolveDownloadBase({ OPENBASE_DOWNLOAD_BASE: "https://mirror.example.com/ob/" }).requireHTTPS,
      true,
    );
    assert.equal(
      resolveDownloadBase({ OPENBASE_DOWNLOAD_BASE: "http://127.0.0.1:9999/r" }).requireHTTPS,
      false,
    );
    assert.throws(
      () => resolveDownloadBase({ OPENBASE_DOWNLOAD_BASE: "http://example.invalid/r" }),
      /must be an https:\/\/ URL/,
    );
  });

  it("parses GNU and binary-mode SHA256SUMS entries", () => {
    const hash = "a".repeat(64);
    const sums = `${hash}  openbase_linux_amd64.tar.gz\n${"b".repeat(64)} *openbase_windows_amd64.zip\n`;
    assert.equal(parseChecksum(sums, "openbase_linux_amd64.tar.gz"), hash);
    assert.equal(parseChecksum(sums, "openbase_windows_amd64.zip"), "b".repeat(64));
    assert.equal(parseChecksum(sums, "missing.tar.gz"), null);
  });

  it("refuses HTTPS-to-HTTP downgrade redirects", async () => {
    const fakeFetch = async () =>
      new Response(null, {
        status: 302,
        headers: { location: "http://evil.example.com/openbase.tar.gz" },
      });
    await assert.rejects(
      () => fetchBuffer("https://github.com/afterfault/openbase/releases/latest/download/SHA256SUMS", true, fakeFetch),
      /refused non-HTTPS redirect/,
    );
  });
});

describe("ensureBinary", () => {
  it("downloads, verifies SHA-256, caches, and reuses cached binary", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "openbase-cli-test-"));
    try {
      const target = resolveTarget(process.platform, process.arch);
      const fakeBin = Buffer.from(
        target.os === "windows" ? "@echo off\r\necho fake-openbase\r\n" : "#!/bin/sh\necho fake-openbase\n",
      );
      const archive = makeArchive(tmp, target, fakeBin);
      const sums = Buffer.from(`${sha256Hex(archive)}  ${target.asset}\n`);

      const srv = await startFixtureServer({
        [target.asset]: archive,
        SHA256SUMS: sums,
      });
      try {
        const cacheDir = path.join(tmp, "cache");
        const env = {
          OPENBASE_DOWNLOAD_BASE: srv.base,
          OPENBASE_VERSION: "v0.2.0",
          OPENBASE_CLI_CACHE_DIR: cacheDir,
        };
        const first = await ensureBinary({ env, pkgVersion: "0.2.0", log: () => {} });
        assert.equal(first, cachedBinaryPath({ env, platform: process.platform, home: os.homedir(), version: "v0.2.0", target }));
        assert.deepEqual(fs.readFileSync(first), fakeBin);
        assert.equal(srv.getRequests(), 2);

        // Second call must hit cache without making any HTTP request.
        const second = await ensureBinary({ env, pkgVersion: "0.2.0", log: () => {} });
        assert.equal(second, first);
        assert.equal(srv.getRequests(), 2);
      } finally {
        await srv.close();
      }
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });

  it("refuses a checksum mismatch and leaves no binary cached", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "openbase-cli-bad-"));
    try {
      const target = resolveTarget(process.platform, process.arch);
      const archive = makeArchive(tmp, target, Buffer.from("tampered-binary"));
      const wrongSums = Buffer.from(`${"0".repeat(64)}  ${target.asset}\n`);

      const srv = await startFixtureServer({
        [target.asset]: archive,
        SHA256SUMS: wrongSums,
      });
      try {
        const cacheDir = path.join(tmp, "cache");
        const env = {
          OPENBASE_DOWNLOAD_BASE: srv.base,
          OPENBASE_VERSION: "v0.2.0",
          OPENBASE_CLI_CACHE_DIR: cacheDir,
        };
        await assert.rejects(
          () => ensureBinary({ env, pkgVersion: "0.2.0", log: () => {} }),
          /checksum mismatch/,
        );
        const expectedPath = cachedBinaryPath({ env, platform: process.platform, home: os.homedir(), version: "v0.2.0", target });
        assert.equal(fs.existsSync(expectedPath), false);
      } finally {
        await srv.close();
      }
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });

  it("runs bin/openbase.mjs with OPENBASE_BINARY and forwards args", () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "openbase-cli-run-"));
    try {
      // Reuse node itself as a portable executable and pass -e to print args.
      const out = execFileSync(
        process.execPath,
        [binEntry, "-e", "process.stdout.write(process.argv.slice(1).join(','))", "--", "hello", "world"],
        {
          env: { ...process.env, OPENBASE_BINARY: process.execPath },
          encoding: "utf8",
        },
      );
      assert.equal(out, "hello,world");
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
