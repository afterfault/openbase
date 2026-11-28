// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Independent Web Bot Auth verifier for OpenBase's integration tests. It
// uses Cloudflare's web-bot-auth and http-message-sig packages, not
// OpenBase's Go code, to check a key directory response and requests
// captured at a test site.
//
// Input (stdin, JSON):
//   { "directory": { "url", "status", "headers": [[name, value]], "body" },
//     "requests": [ { "method", "url", "headers": [[name, value]] } ],
//     "now"?: unix seconds, "clockSkew"?: seconds, "maxAge"?: seconds }
// Output (stdout, JSON): { "directory": {...}, "requests": [...] }
import { verifySignature } from "http-message-sig";
import { verify } from "web-bot-auth";
import { verifierFromJWK } from "web-bot-auth/crypto";

const MEDIA_TYPE = "application/http-message-signatures-directory+json";
const TAG = "http-message-signatures-directory";

type Pair = [string, string];
interface Message { method?: string; url: string; status?: number; headers: Pair[]; body?: string }
interface Input { directory: Message; requests?: Message[]; now?: number; clockSkew?: number; maxAge?: number }

const fields = (h: Pair[]) => h.map(([name, value]) => ({ name: name.toLowerCase(), value }));
const get = (h: Pair[], name: string) => h.find(([n]) => n.toLowerCase() === name)?.[1];
const message = (e: unknown) => (e instanceof Error ? e.message : String(e));

function b64(bytes: ArrayBuffer): string {
  return Buffer.from(bytes).toString("base64");
}

async function checkDirectory(d: Message, now: number) {
  const out: { ok: boolean; keys: string[]; signed: string[]; errors: string[] } = { ok: false, keys: [], signed: [], errors: [] };
  if (d.status !== 200) out.errors.push(`status ${d.status}`);
  const type = get(d.headers, "content-type") ?? "";
  if (type.split(";")[0].trim() !== MEDIA_TYPE) out.errors.push(`content-type ${type}`);
  const body = d.body ?? "";
  const digest = "sha-256=:" + b64(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(body))) + ":";
  if (get(d.headers, "content-digest") !== digest) out.errors.push("content-digest does not match the body");
  const byKid = new Map<string, JsonWebKey>();
  let jwks: (JsonWebKey & { kid?: string })[] = [];
  try {
    jwks = JSON.parse(body).keys;
    if (!Array.isArray(jwks)) throw new Error("keys is not a list");
  } catch (e) {
    out.errors.push(`body: ${message(e)}`);
    jwks = [];
  }
  for (const jwk of jwks) {
    try {
      // The library computes the RFC 7638 thumbprint as the verifier's keyid.
      const kid = (await verifierFromJWK(jwk)).keyid;
      if (jwk.kid !== kid) out.errors.push(`kid ${jwk.kid} is not the key's thumbprint ${kid}`);
      byKid.set(kid, jwk);
      out.keys.push(kid);
    } catch (e) {
      out.errors.push(`key ${jwk.kid}: ${message(e)}`);
    }
  }
  // One signature per key, each covering @authority;req and content-digest.
  const input = get(d.headers, "signature-input") ?? "";
  const labels = input ? [...input.matchAll(/(?:^|,)\s*([a-z*][a-z0-9_.*-]*)=\(/g)].map((m) => m[1]) : [];
  const request = { kind: "request" as const, method: "GET", targetUri: d.url, fields: [] };
  const response = { kind: "response" as const, status: d.status ?? 0, fields: fields(d.headers), request };
  for (const label of labels) {
    try {
      const v = await verifySignature(response, {
        label,
        policy: { algorithms: ["ed25519"], requiredComponents: [{ name: "@authority", parameters: { req: true } }, "content-digest"], requiredParameters: ["created", "expires", "keyid", "tag"], now, maxAge: 86400 * 7 },
        async resolveVerifier(c) {
          const jwk = byKid.get(String(c.parameters.keyid));
          if (!jwk) throw new Error(`signature by a key not in the directory: ${c.parameters.keyid}`);
          return verifierFromJWK(jwk);
        },
      });
      if (v.parameters.tag !== TAG) throw new Error(`tag ${v.parameters.tag}`);
      out.signed.push(String(v.parameters.keyid));
    } catch (e) {
      out.errors.push(`${label}: ${message(e)}`);
    }
  }
  for (const kid of out.keys) if (!out.signed.includes(kid)) out.errors.push(`key ${kid} has no valid directory signature`);
  out.ok = out.errors.length === 0;
  return { out, byKid };
}

async function main() {
  const input = JSON.parse(await Bun.stdin.text()) as Input;
  const now = input.now ?? Math.floor(Date.now() / 1000);
  const { out: directory, byKid } = await checkDirectory(input.directory, now);
  const requests = [];
  for (const r of input.requests ?? []) {
    if (!get(r.headers, "signature")) {
      requests.push({ ok: false, signed: false, error: "unsigned" });
      continue;
    }
    try {
      const v = await verify({ kind: "request", method: r.method ?? "GET", targetUri: r.url, fields: fields(r.headers) }, {
        algorithms: ["ed25519"],
        now: new Date(now * 1000),
        clockSkew: input.clockSkew ?? 0,
        maxAge: input.maxAge ?? 86400,
        async resolver(c) {
          const jwk = byKid.get(c.keyid);
          if (!jwk) throw new Error(`key ${c.keyid} is not in the directory`);
          return verifierFromJWK(jwk);
        },
      });
      requests.push({ ok: true, signed: true, keyid: v.keyid, created: v.created.getTime() / 1000, expires: v.expires.getTime() / 1000, nonce: v.nonce ?? "", agent: v.signatureAgent ?? null });
    } catch (e) {
      requests.push({ ok: false, signed: true, error: message(e) });
    }
  }
  process.stdout.write(JSON.stringify({ directory, requests }) + "\n");
}

await main();
