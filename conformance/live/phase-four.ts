import {
  createCipheriv,
  createHmac,
  createPublicKey,
  diffieHellman,
  generateKeyPairSync,
  randomUUID,
} from "node:crypto";
import type { ConformanceCase } from "../src/cases";
import { cover } from "../src/coverage-matrix";
import { check } from "../src/fixture";

const webhookCreate = "POST /v1/webhooks";
const webhookList = "GET /v1/webhooks";
const webhookGet = "GET /v1/webhooks/{id}";
const webhookUpdate = "PATCH /v1/webhooks/{id}";
const webhookDelete = "DELETE /v1/webhooks/{id}";
const webhookRotate = "POST /v1/webhooks/{id}/secret";
const secretKeypair = "GET /v1/secrets/keypair";
const secretCreate = "POST /v1/secrets";
const secretList = "GET /v1/secrets";
const secretGet = "GET /v1/secrets/{id}";
const secretUpdate = "PATCH /v1/secrets/{id}";
const secretDelete = "DELETE /v1/secrets/{id}";
const fetchCreate = "POST /v1/fetch";
const functionList = "GET /v1/functions";
const functionGet = "GET /v1/functions/{id}";
const buildGet = "GET /v1/functions/builds/{id}";
const invocationGet = "GET /v1/functions/invocations/{id}";

const phaseFourCase = (
  name: string,
  operations: readonly string[],
  run: ConformanceCase["run"],
): ConformanceCase => ({ name, phase: 4, operations, run, timeoutMs: 90_000 });

// HPKE base mode (RFC 9180): DHKEM(X25519, HKDF-SHA256), HKDF-SHA256,
// AES-256-GCM, empty info and AAD; returns enc || ciphertext || tag, which
// is what Browserbase documents for sealedSecretValue.
function hpkeSeal(publicKey: Buffer, plaintext: Buffer): Buffer {
  const i2osp = (n: number, w: number) => {
    const b = Buffer.alloc(w);
    b.writeUIntBE(n, 0, w);
    return b;
  };
  const extract = (salt: Buffer, ikm: Buffer) =>
    createHmac("sha256", salt).update(ikm).digest();
  const expand = (prk: Buffer, info: Buffer, length: number) => {
    let t = Buffer.alloc(0);
    let out = Buffer.alloc(0);
    for (let i = 1; out.length < length; i++) {
      t = createHmac("sha256", prk)
        .update(Buffer.concat([t, info, Buffer.from([i])]))
        .digest();
      out = Buffer.concat([out, t]);
    }
    return out.subarray(0, length);
  };
  const v1 = Buffer.from("HPKE-v1");
  const labeledExtract = (
    suite: Buffer,
    salt: Buffer,
    label: string,
    ikm: Buffer,
  ) => extract(salt, Buffer.concat([v1, suite, Buffer.from(label), ikm]));
  const labeledExpand = (
    suite: Buffer,
    prk: Buffer,
    label: string,
    info: Buffer,
    length: number,
  ) =>
    expand(
      prk,
      Buffer.concat([i2osp(length, 2), v1, suite, Buffer.from(label), info]),
      length,
    );
  const kemSuite = Buffer.concat([Buffer.from("KEM"), i2osp(0x20, 2)]);
  const suite = Buffer.concat([
    Buffer.from("HPKE"),
    i2osp(0x20, 2),
    i2osp(1, 2),
    i2osp(2, 2),
  ]);
  const ephemeral = generateKeyPairSync("x25519");
  const enc = Buffer.from(
    ephemeral.publicKey.export({ format: "jwk" }).x as string,
    "base64url",
  );
  const recipient = createPublicKey({
    key: { kty: "OKP", crv: "X25519", x: publicKey.toString("base64url") },
    format: "jwk",
  });
  const dh = diffieHellman({
    privateKey: ephemeral.privateKey,
    publicKey: recipient,
  });
  const empty = Buffer.alloc(0);
  const eae = labeledExtract(kemSuite, empty, "eae_prk", dh);
  const shared = labeledExpand(
    kemSuite,
    eae,
    "shared_secret",
    Buffer.concat([enc, publicKey]),
    32,
  );
  const context = Buffer.concat([
    Buffer.from([0]),
    labeledExtract(suite, empty, "psk_id_hash", empty),
    labeledExtract(suite, empty, "info_hash", empty),
  ]);
  const secret = labeledExtract(suite, shared, "secret", empty);
  const key = labeledExpand(suite, secret, "key", context, 32);
  const nonce = labeledExpand(suite, secret, "base_nonce", context, 12);
  const cipher = createCipheriv("aes-256-gcm", key, nonce);
  const sealed = Buffer.concat([
    cipher.update(plaintext),
    cipher.final(),
    cipher.getAuthTag(),
  ]);
  return Buffer.concat([enc, sealed]);
}

type Webhook = {
  id: string;
  endpoint: string;
  eventTypes: string[];
  secret?: string;
};
type Secret = { id: string; secretKey: string; keypairId?: string };

export const phaseFour = [
  phaseFourCase(
    "Webhook endpoints are created, listed, updated, rotated and deleted",
    cover(
      webhookCreate,
      webhookList,
      webhookGet,
      webhookUpdate,
      webhookDelete,
      webhookRotate,
    ),
    async (f) => {
      const endpoint = `https://example.com/openbase-conformance/${randomUUID()}`;
      const created = await f.request<Webhook>(webhookCreate, [200, 201], {
        body: { endpoint, eventTypes: ["functions.invocations.completed"] },
      });
      try {
        check(
          typeof created.secret === "string" &&
            created.secret.startsWith("whsec_"),
          "Created webhook has no whsec_ secret",
        );
        const got = await f.request<Webhook>(webhookGet, 200, {
          id: created.id,
        });
        check(
          got.endpoint === endpoint && got.secret === undefined,
          "Retrieved webhook differs or shows its secret",
        );
        const list = await f.request<{ data: Webhook[] }>(webhookList, 200, {
          query: { limit: "100" },
        });
        check(
          list.data.some((w) => w.id === created.id),
          "Webhook list misses the new webhook",
        );
        const updated = await f.request<Webhook>(webhookUpdate, 200, {
          id: created.id,
          body: {
            eventTypes: [
              "functions.builds.failed",
              "functions.invocations.failed",
            ],
          },
        });
        check(
          updated.eventTypes.length === 2,
          "Webhook update did not change eventTypes",
        );
        const rotated = await f.request<{ secret: string }>(
          webhookRotate,
          200,
          {
            id: created.id,
            body: { revokeImmediately: true },
          },
        );
        check(
          rotated.secret.startsWith("whsec_") &&
            rotated.secret !== created.secret,
          "Rotation returned no new secret",
        );
        await f.request(webhookCreate, 400, {
          body: {
            endpoint: "ftp://example.com/",
            eventTypes: ["functions.invocations.completed"],
          },
        });
        await f.request(webhookGet, 404, { id: created.id, key: "second" });
      } finally {
        await f.request(webhookDelete, [200, 204], { id: created.id });
      }
      await f.request(webhookGet, 404, { id: created.id });
    },
  ),
  phaseFourCase(
    "Secrets are sealed with HPKE and never returned",
    cover(
      secretKeypair,
      secretCreate,
      secretList,
      secretGet,
      secretUpdate,
      secretDelete,
    ),
    async (f) => {
      const keypair = await f.request<{ id: string; publicKey: string }>(
        secretKeypair,
        200,
      );
      const publicKey = Buffer.from(keypair.publicKey, "base64");
      check(
        publicKey.length === 32,
        "Keypair publicKey is not a raw X25519 key",
      );
      const value = `conformance-${randomUUID()}`;
      const secretKey = `CONFORMANCE_${randomUUID().slice(0, 8).toUpperCase()}`;
      const sealedSecretValue = hpkeSeal(
        publicKey,
        Buffer.from(value),
      ).toString("base64");
      const created = await f.request<Secret>(secretCreate, [200, 201], {
        body: { secretKey, sealedSecretValue, keypairId: keypair.id },
      });
      try {
        check(
          created.secretKey === secretKey &&
            !JSON.stringify(created).includes(value),
          "Created secret differs or shows its value",
        );
        await f.request(secretCreate, 409, {
          body: { secretKey, sealedSecretValue, keypairId: keypair.id },
        });
        await f.request(secretCreate, 400, {
          body: {
            secretKey: `${secretKey}_X`,
            sealedSecretValue: Buffer.from("not sealed").toString("base64"),
            keypairId: keypair.id,
          },
        });
        const list = await f.request<{ data: Secret[] }>(secretList, 200);
        check(
          list.data.some((s) => s.id === created.id) &&
            !JSON.stringify(list).includes(value),
          "Secret list misses the secret or shows a value",
        );
        const got = await f.request<Secret>(secretGet, 200, { id: created.id });
        check(got.secretKey === secretKey, "Retrieved secret differs");
        await f.request(secretGet, 404, { id: created.id, key: "second" });
        const next = hpkeSeal(publicKey, Buffer.from(`${value}-2`)).toString(
          "base64",
        );
        await f.request<Secret>(secretUpdate, 200, {
          id: created.id,
          body: { sealedSecretValue: next, keypairId: keypair.id },
        });
      } finally {
        await f.request(secretDelete, [200, 204], { id: created.id });
      }
      await f.request(secretGet, 404, { id: created.id });
    },
  ),
  phaseFourCase(
    "Fetch returns a page's status, headers, final URL and content",
    cover(fetchCreate),
    async (f) => {
      const res = await f.request<{
        statusCode: number;
        content: string;
        url: string;
        headers: Record<string, string>;
      }>(fetchCreate, 200, {
        body: {
          url: "https://example.com/",
          format: "markdown",
          allowRedirects: true,
        },
      });
      check(
        res.statusCode === 200 && res.content.includes("Example Domain"),
        "Fetched page has the wrong status or content",
      );
      check(
        res.url.startsWith("https://example.com"),
        "Fetch did not return the final URL",
      );
      check(
        Object.keys(res.headers).some(
          (h) => h.toLowerCase() === "content-type",
        ),
        "Fetch returned no content-type header",
      );
      await f.request(fetchCreate, 400, {
        body: { url: "http://169.254.169.254/latest/meta-data/" },
      });
    },
  ),
  phaseFourCase(
    "Functions list for a project and unknown ids answer 404",
    cover(functionList, functionGet, buildGet, invocationGet),
    async (f) => {
      const list = await f.request<{ data: unknown[] }>(functionList, 200);
      check(Array.isArray(list.data), "Function list has no data array");
      for (const operation of [functionGet, buildGet, invocationGet])
        await f.request(operation, 404, { id: randomUUID() });
    },
  ),
];
