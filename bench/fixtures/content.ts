// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { createCipheriv, createHash } from "node:crypto";

// Deterministic file bodies shared by the fixture server and the bench harness:
// an AES-256-CTR keystream keyed by the file name, so both sides can produce or
// verify any size without storing it.
export function* fileChunks(name: string, size: number, chunk = 1 << 20): Generator<Buffer> {
  const key = createHash("sha256").update(`openbase-bench:${name}`).digest();
  const cipher = createCipheriv("aes-256-ctr", key, Buffer.alloc(16));
  const zeros = Buffer.alloc(chunk);
  for (let sent = 0; sent < size; sent += chunk) {
    const n = Math.min(chunk, size - sent);
    yield cipher.update(n === chunk ? zeros : zeros.subarray(0, n));
  }
}

export function fileDigest(name: string, size: number): string {
  const hash = createHash("sha256");
  for (const part of fileChunks(name, size)) hash.update(part);
  return hash.digest("hex");
}

export function fileBytes(name: string, size: number): Buffer {
  return Buffer.concat([...fileChunks(name, size)]);
}
