// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { execFileSync } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export const DEFAULT_REPO = "afterfault/openbase";
const VERSION_RE = /^v[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$/;
const SHA256_RE = /^[0-9a-f]{64}$/;
const MAX_REDIRECTS = 10;

export function detectRosettaArm64() {
  try {
    const out = execFileSync("sysctl", ["-n", "hw.optional.arm64"], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    });
    return out.trim() === "1";
  } catch {
    return false;
  }
}

export function resolveTarget(
  platform = process.platform,
  arch = process.arch,
  isRosettaArm64 = detectRosettaArm64,
) {
  let targetOS;
  switch (platform) {
    case "darwin":
      targetOS = "darwin";
      break;
    case "linux":
      targetOS = "linux";
      break;
    case "win32":
      targetOS = "windows";
      break;
    default:
      throw new Error(
        `unsupported OS ${platform} (macOS, Linux and Windows are published)`,
      );
  }

  let targetArch;
  switch (arch) {
    case "x64":
      targetArch = "amd64";
      break;
    case "arm64":
      targetArch = "arm64";
      break;
    default:
      throw new Error(
        `unsupported CPU ${arch} (amd64 and arm64 are published)`,
      );
  }

  // A Node process running under Rosetta 2 on Apple Silicon reports x64; use
  // the Mac's native arm64 build instead.
  if (targetOS === "darwin" && targetArch === "amd64" && isRosettaArm64()) {
    targetArch = "arm64";
  }

  const ext = targetOS === "windows" ? "zip" : "tar.gz";
  const exeName = targetOS === "windows" ? "openbase.exe" : "openbase";
  const asset = `openbase_${targetOS}_${targetArch}.${ext}`;
  return { os: targetOS, arch: targetArch, ext, exeName, asset };
}

export function resolveVersion(env = process.env, pkgVersion = "") {
  const raw = env.OPENBASE_VERSION?.trim();
  const version =
    raw || (pkgVersion && pkgVersion !== "0.0.0-dev" ? `v${pkgVersion.replace(/^v/, "")}` : "latest");
  if (version !== "latest" && !VERSION_RE.test(version)) {
    throw new Error(
      `OPENBASE_VERSION must be a release tag such as v1.2.3 (got '${version}')`,
    );
  }
  return version;
}

export function resolveDownloadBase(
  env = process.env,
  version = "latest",
  repo = DEFAULT_REPO,
) {
  const override = env.OPENBASE_DOWNLOAD_BASE?.trim();
  if (override) {
    const clean = override.replace(/\/+$/, "");
    let parsed;
    try {
      parsed = new URL(clean);
    } catch {
      throw new Error(`OPENBASE_DOWNLOAD_BASE is not a valid URL: ${clean}`);
    }
    const isHTTPS = parsed.protocol === "https:";
    const isLoopbackHTTP =
      parsed.protocol === "http:" &&
      (parsed.hostname === "127.0.0.1" || parsed.hostname === "localhost");
    if (!isHTTPS && !isLoopbackHTTP) {
      throw new Error(
        "OPENBASE_DOWNLOAD_BASE must be an https:// URL (http:// is allowed only on 127.0.0.1 or localhost)",
      );
    }
    return { base: clean, requireHTTPS: isHTTPS };
  }
  const base =
    version === "latest"
      ? `https://github.com/${repo}/releases/latest/download`
      : `https://github.com/${repo}/releases/download/${version}`;
  return { base, requireHTTPS: true };
}

export function cacheRoot(env = process.env, platform = process.platform, home = os.homedir()) {
  if (env.OPENBASE_CLI_CACHE_DIR?.trim()) {
    return path.resolve(env.OPENBASE_CLI_CACHE_DIR.trim());
  }
  if (platform === "win32") {
    const localAppData = env.LOCALAPPDATA || path.join(home, "AppData", "Local");
    return path.join(localAppData, "openbase", "cli");
  }
  if (platform === "darwin") {
    return path.join(home, "Library", "Caches", "openbase", "cli");
  }
  const xdg = env.XDG_CACHE_HOME || path.join(home, ".cache");
  return path.join(xdg, "openbase", "cli");
}

export function cachedBinaryPath(opts) {
  const root = cacheRoot(opts.env, opts.platform, opts.home);
  return path.join(root, opts.version, `${opts.target.os}_${opts.target.arch}`, opts.target.exeName);
}

export function parseChecksum(sumsText, assetName) {
  for (const rawLine of sumsText.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const match = line.match(/^([0-9a-fA-F]{64})\s+\*?(.+)$/);
    if (!match) continue;
    if (match[2] === assetName) {
      return match[1].toLowerCase();
    }
  }
  return null;
}

export function sha256Hex(buffer) {
  return createHash("sha256").update(buffer).digest("hex");
}

export async function fetchBuffer(urlStr, requireHTTPS, fetchImpl = globalThis.fetch) {
  let current = urlStr;
  for (let hop = 0; hop <= MAX_REDIRECTS; hop++) {
    const parsed = new URL(current);
    if (requireHTTPS && parsed.protocol !== "https:") {
      throw new Error(`refused non-HTTPS redirect to ${current}`);
    }
    const res = await fetchImpl(current, {
      redirect: "manual",
      headers: { "User-Agent": "openbase-cli-npm" },
    });
    if (res.status >= 300 && res.status < 400) {
      const loc = res.headers.get("location");
      if (!loc) {
        throw new Error(`redirect (${res.status}) with no Location header from ${current}`);
      }
      current = new URL(loc, current).toString();
      continue;
    }
    if (!res.ok) {
      throw new Error(`HTTP ${res.status} downloading ${current}`);
    }
    return Buffer.from(await res.arrayBuffer());
  }
  throw new Error(`too many redirects downloading ${urlStr}`);
}

async function fetchWithRetry(urlStr, requireHTTPS, fetchImpl = globalThis.fetch) {
  let lastErr;
  for (let attempt = 1; attempt <= 3; attempt++) {
    try {
      return await fetchBuffer(urlStr, requireHTTPS, fetchImpl);
    } catch (err) {
      lastErr = err;
      if (attempt < 3) {
        await new Promise((r) => setTimeout(r, 200 * attempt));
      }
    }
  }
  throw lastErr;
}

export function windowsTar(env = process.env) {
  const root = env.SystemRoot || env.SYSTEMROOT;
  if (root) {
    const bsdtar = path.join(root, "System32", "tar.exe");
    if (fs.existsSync(bsdtar)) return bsdtar;
  }
  return "tar";
}

function extractArchive(archivePath, target, outDir) {
  if (target.ext === "tar.gz") {
    execFileSync("tar", ["-xzf", archivePath, "-C", outDir, target.exeName], {
      stdio: ["ignore", "pipe", "pipe"],
    });
  } else {
    // Windows 10+ ships bsdtar, which extracts .zip directly. Call it by its
    // full path: in Git Bash or MSYS2 a plain "tar" is GNU tar, which cannot
    // read .zip. Fall back to PowerShell's Expand-Archive without bsdtar.
    try {
      execFileSync(windowsTar(), ["-xf", archivePath, "-C", outDir, target.exeName], {
        stdio: ["ignore", "pipe", "pipe"],
      });
    } catch {
      // -Command does not bind trailing arguments to $args, so the paths go
      // in through the environment.
      execFileSync(
        "powershell.exe",
        [
          "-NoProfile",
          "-NonInteractive",
          "-Command",
          "Expand-Archive -LiteralPath $env:OPENBASE_ZIP -DestinationPath $env:OPENBASE_DEST -Force",
        ],
        {
          stdio: ["ignore", "pipe", "pipe"],
          env: { ...process.env, OPENBASE_ZIP: archivePath, OPENBASE_DEST: outDir },
        },
      );
    }
  }

  const extracted = path.join(outDir, target.exeName);
  let stat;
  try {
    stat = fs.lstatSync(extracted);
  } catch {
    throw new Error(`the archive has no ${target.exeName} binary`);
  }
  if (!stat.isFile() || stat.isSymbolicLink()) {
    throw new Error(`refused non-regular extracted file ${target.exeName}`);
  }
  return extracted;
}

export async function ensureBinary(options = {}) {
  const env = options.env ?? process.env;
  const platform = options.platform ?? process.platform;
  const arch = options.arch ?? process.arch;
  const home = options.home ?? os.homedir();
  const pkgVersion = options.pkgVersion ?? "";
  const repo = options.repo ?? DEFAULT_REPO;
  const fetchImpl = options.fetch ?? globalThis.fetch;
  const log = options.log ?? ((msg) => process.stderr.write(`${msg}\n`));

  if (env.OPENBASE_BINARY?.trim()) {
    const custom = env.OPENBASE_BINARY.trim();
    if (!fs.existsSync(custom)) {
      throw new Error(`OPENBASE_BINARY does not exist: ${custom}`);
    }
    return custom;
  }

  const target = resolveTarget(platform, arch, options.isRosettaArm64);
  const version = resolveVersion(env, pkgVersion);
  const dest = cachedBinaryPath({ env, platform, home, version, target });

  if (fs.existsSync(dest)) {
    return dest;
  }

  const { base, requireHTTPS } = resolveDownloadBase(env, version, repo);
  const assetURL = `${base}/${target.asset}`;
  const sumsURL = `${base}/SHA256SUMS`;

  log(`openbase: downloading ${target.asset} (${version})...`);
  const [archiveBuf, sumsBuf] = await Promise.all([
    fetchWithRetry(assetURL, requireHTTPS, fetchImpl),
    fetchWithRetry(sumsURL, requireHTTPS, fetchImpl),
  ]);

  const expected = parseChecksum(sumsBuf.toString("utf8"), target.asset);
  if (!expected || !SHA256_RE.test(expected)) {
    throw new Error(`SHA256SUMS has no entry for ${target.asset}`);
  }
  const actual = sha256Hex(archiveBuf);
  if (actual !== expected) {
    throw new Error(
      `checksum mismatch for ${target.asset} (expected ${expected}, got ${actual}); nothing was installed`,
    );
  }

  const destDir = path.dirname(dest);
  fs.mkdirSync(destDir, { recursive: true });
  const tmpDir = fs.mkdtempSync(path.join(destDir, ".openbase-dl-"));
  try {
    const archivePath = path.join(tmpDir, target.asset);
    fs.writeFileSync(archivePath, archiveBuf);
    const extracted = extractArchive(archivePath, target, tmpDir);
    if (target.os !== "windows") {
      fs.chmodSync(extracted, 0o755);
    }
    const staged = path.join(
      destDir,
      `.${target.exeName}.${process.pid}.${randomBytes(4).toString("hex")}`,
    );
    fs.copyFileSync(extracted, staged);
    if (target.os !== "windows") {
      fs.chmodSync(staged, 0o755);
    }
    try {
      fs.renameSync(staged, dest);
    } catch (err) {
      try {
        fs.unlinkSync(staged);
      } catch {
        // ignore cleanup errors
      }
      if (!fs.existsSync(dest)) {
        throw err;
      }
    }
    return dest;
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}
