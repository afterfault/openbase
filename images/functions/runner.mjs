// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// OpenBase function runner. One process handles one build or one
// invocation, reading its job as JSON on stdin. Control messages go to
// stdout as lines that start with the job's nonce: "<nonce> PART <chunk>"
// lines, then "<nonce> END <KIND>". Each chunk is the base64 of up to 24 KiB of
// the value's UTF-8 JSON, so a chunk line is ASCII, stays far below the line
// reader's limit and never splits a character.
import { readFileSync, writeFileSync, mkdirSync, symlinkSync, existsSync, readdirSync, statSync } from "node:fs";
import { spawnSync } from "node:child_process";
import net from "node:net";
import path from "node:path";
import { pathToFileURL } from "node:url";

const SOCKET = "/run/openbase-fn/agent.sock";
const MODULES = "/opt/openbase/node_modules";
const EXTERNAL = ["playwright-core", "puppeteer-core", "zod", "@browserbasehq/sdk-functions"];

const job = JSON.parse(readFileSync(0, "utf8"));
const nonce = job.nonce;

function send(kind, value) {
  const bytes = Buffer.from(JSON.stringify(value ?? null), "utf8");
  let out = "\n";
  for (let i = 0; i < bytes.length; i += 24576) out += nonce + " PART " + bytes.subarray(i, i + 24576).toString("base64") + "\n";
  out += nonce + " END " + kind + "\n";
  return new Promise((resolve) => process.stdout.write(out, resolve));
}

function describeError(err) {
  if (err instanceof Error) {
    return { errorMessage: err.message || String(err), errorType: err.name || "Error", stackTrace: (err.stack || "").split("\n").filter(Boolean).slice(0, 50) };
  }
  return { errorMessage: typeof err === "string" ? err : JSON.stringify(err) ?? String(err), errorType: "Error", stackTrace: [] };
}

function linkModules() {
  // Bundles import the preinstalled packages; ESM resolution walks up from
  // the bundle in /tmp, so /tmp/node_modules points at them.
  if (!existsSync("/tmp/node_modules")) symlinkSync(MODULES, "/tmp/node_modules");
}

function registry() {
  return globalThis.__openbaseFunctions ?? new Map();
}

function schemaOf(s) {
  if (s == null) return undefined;
  if (typeof s.safeParse === "function") {
    return globalThis.__openbaseZod.toJSONSchema(s, { unrepresentable: "any" });
  }
  return s;
}

async function build() {
  const src = "/tmp/src";
  mkdirSync(src, { recursive: true });
  writeFileSync("/tmp/src.tgz", Buffer.from(job.archive, "base64"));
  const tar = spawnSync("tar", ["-xzf", "/tmp/src.tgz", "-C", src, "--no-same-owner"], { encoding: "utf8" });
  if (tar.status !== 0) return fail("ARCHIVE_INVALID", "the archive is not a readable tar.gz file");
  const entry = path.resolve(src, job.entrypoint);
  if (!entry.startsWith(src + "/") || !existsSync(entry) || !statSync(entry).isFile()) {
    return fail("NO_MANIFESTS_FOUND", "entrypoint " + job.entrypoint + " is not a file in the archive");
  }
  linkModules();
  const args = ["build", entry, "--target=node", "--format=esm", "--outfile=/tmp/out/index.mjs"];
  for (const e of EXTERNAL) args.push("--external", e);
  const bundled = spawnSync("bun", args, { cwd: src, encoding: "utf8", env: { ...process.env, BUN_INSTALL_CACHE_DIR: "/tmp/.bun" } });
  if (bundled.status !== 0) {
    const detail = (bundled.stderr || bundled.stdout || "").trim().split("\n").slice(-8).join("\n");
    console.error(detail);
    return fail("BUILD_FAILED", "bundling failed: " + detail.slice(0, 900));
  }
  globalThis.__openbasePhase = "introspect";
  globalThis.__openbaseZod = await import(pathToFileURL(MODULES + "/zod/index.js").href).catch(() => import("zod"));
  try {
    await import(pathToFileURL("/tmp/out/index.mjs").href);
  } catch (err) {
    console.error(err?.stack ?? String(err));
    return fail("BUILD_FAILED", "loading the bundle threw: " + describeError(err).errorMessage);
  }
  const manifests = [];
  for (const fn of registry().values()) {
    let schema;
    try {
      schema = schemaOf(fn.config.parametersSchema);
    } catch {
      schema = undefined;
    }
    manifests.push({ name: fn.name, sessionCreateParams: fn.config.sessionConfig ?? {}, userParamsSchema: schema });
  }
  if (manifests.length === 0) return fail("NO_MANIFESTS_FOUND", "the entrypoint defines no functions; call defineFn");
  await send("BUILD", { manifests, bundle: readFileSync("/tmp/out/index.mjs").toString("base64") });
}

async function fail(code, message) {
  await send("BUILDERROR", { code, message });
}

function forward(port) {
  return new Promise((resolve, reject) => {
    const server = net.createServer((client) => {
      const upstream = net.connect(SOCKET);
      client.pipe(upstream).pipe(client);
      const close = () => { client.destroy(); upstream.destroy(); };
      client.on("error", close);
      upstream.on("error", close);
    });
    server.on("error", reject);
    server.listen(port, "127.0.0.1", () => { server.unref(); resolve(); });
  });
}

async function invoke() {
  await Promise.all([forward(9222), forward(3128)]);
  mkdirSync("/tmp/fn", { recursive: true });
  writeFileSync("/tmp/fn/index.mjs", Buffer.from(job.bundle, "base64"));
  linkModules();
  globalThis.__openbasePhase = "invoke";
  const context = { session: { id: job.sessionId, connectUrl: "ws://127.0.0.1:9222/cdp" }, secrets: job.secrets ?? {} };
  try {
    await import(pathToFileURL("/tmp/fn/index.mjs").href);
    const fn = registry().get(job.functionName);
    if (!fn) throw Object.assign(new Error("function " + job.functionName + " is not defined in this build"), { name: "FunctionNotFound" });
    let params = job.params ?? {};
    const schema = fn.config.parametersSchema;
    if (schema && typeof schema.safeParse === "function") {
      const parsed = schema.safeParse(params);
      if (!parsed.success) throw Object.assign(new Error("params do not match the function's schema: " + parsed.error.message), { name: "ValidationError" });
      params = parsed.data;
    }
    const result = await fn.handler(context, params);
    await send("RESULT", result === undefined ? null : result);
  } catch (err) {
    console.error(err?.stack ?? String(err));
    await send("ERROR", describeError(err));
  }
}

try {
  if (job.mode === "build") await build();
  else await invoke();
} catch (err) {
  await send("ERROR", describeError(err));
}
process.exit(0);
