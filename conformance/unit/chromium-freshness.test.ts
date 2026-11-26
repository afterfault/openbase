// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { spawnSync } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, test } from "vitest";

const script = new URL("../../scripts/chromium-freshness.sh", import.meta.url);

function check({
  pin = "ARG CHROMIUM=156.0.8078.108-1~deb13u1",
  response = '{"versions":[{"version":"157.0.8103.78"},{"version":"157.0.8103.9"}]}',
  curlExit = 0,
  env = {},
  flavors = {},
}: {
  pin?: string;
  response?: string;
  curlExit?: number;
  env?: Record<string, string>;
  flavors?: Record<string, string>;
} = {}) {
  const dir = mkdtempSync(join(tmpdir(), "openbase-chromium-"));
  try {
    const bin = join(dir, "bin");
    mkdirSync(bin);
    mkdirSync(join(dir, "scripts"));
    mkdirSync(join(dir, "images", "browser"), { recursive: true });
    copyFileSync(script, join(dir, "scripts", "chromium-freshness.sh"));
    writeFileSync(
      join(dir, "images", "browser", "Dockerfile"),
      `FROM debian\nARG SNAPSHOT=20261124T120000Z\n${pin}\n`,
    );
    for (const [name, body] of Object.entries(flavors))
      writeFileSync(join(dir, "images", "browser", `Dockerfile.${name}`), body);
    for (const tool of ["dirname", "sed", "grep", "sort", "tail", "cat"])
      symlinkSync(`/usr/bin/${tool}`, join(bin, tool));
    writeFileSync(join(dir, "response.json"), response);
    writeFileSync(
      join(bin, "curl"),
      `#!/bin/bash\necho "$*" > "$CURL_LOG"\n[[ ${curlExit} == 0 ]] || exit ${curlExit}\ncat "${join(dir, "response.json")}"\n`,
    );
    chmodSync(join(bin, "curl"), 0o755);
    const result = spawnSync(
      "/bin/bash",
      [join(dir, "scripts", "chromium-freshness.sh")],
      {
        encoding: "utf8",
        timeout: 10_000,
        env: { PATH: bin, CURL_LOG: join(dir, "curl.log"), ...env },
      },
    );
    return result;
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test("passes when the pin is at most one major behind", () => {
  const result = check();
  expect(result.status).toBe(0);
  expect(result.stdout).toContain(
    "Pinned Chromium 156.0.8078.108-1~deb13u1 (major 156); Chrome stable 157.0.8103.78 (major 157): 1 major(s) behind, limit 1.",
  );
});

test("fails when the pin is more than one major behind, using the newest listed version", () => {
  const result = check({
    response:
      '{"versions":[{"version":"157.0.8103.78"},{"version":"158.0.8127.88"},{"version":"158.0.8127.9"}]}',
  });
  expect(result.status).toBe(1);
  expect(result.stdout).toContain(
    "158.0.8127.88 (major 158): 2 major(s) behind",
  );
  expect(result.stderr).toContain("too far behind");
});

test("honours CHROMIUM_MAX_BEHIND and a pin ahead of stable", () => {
  expect(
    check({
      response: '{"versions":[{"version":"158.0.8127.88"}]}',
      env: { CHROMIUM_MAX_BEHIND: "2" },
    }).status,
  ).toBe(0);
  const ahead = check({ pin: "ARG CHROMIUM=160.0.1.2-1" });
  expect(ahead.status).toBe(0);
  expect(ahead.stdout).toContain("0 major(s) behind");
});

test.each([
  ["the API is unreachable", { curlExit: 22 }, "could not read"],
  [
    "the response has no version",
    { response: '{"versions":[]}' },
    "no Chrome stable version",
  ],
  ["the Dockerfile has no pin", { pin: "ARG OTHER=1" }, "no ARG CHROMIUM"],
  [
    "the limit is not a number",
    { env: { CHROMIUM_MAX_BEHIND: "x" } },
    "whole number",
  ],
])("exits 2 when %s", (_name, options, message) => {
  const result = check(options);
  expect(result.status).toBe(2);
  expect(result.stderr).toContain(message);
});

test("passes when every image flavor pins the same build", () => {
  const result = check({
    flavors: {
      "headless-shell":
        "FROM debian\nARG SNAPSHOT=20261124T120000Z\nARG CHROMIUM=156.0.8078.108-1~deb13u1\n",
    },
  });
  expect(result.status).toBe(0);
  expect(result.stderr).toBe("");
});

test.each([
  [
    "Chromium",
    "ARG SNAPSHOT=20261124T120000Z\nARG CHROMIUM=156.0.8078.79-1~deb13u1",
  ],
  [
    "snapshot",
    "ARG SNAPSHOT=20261119T120000Z\nARG CHROMIUM=156.0.8078.108-1~deb13u1",
  ],
])("fails when an image flavor pins a different %s", (_what, pins) => {
  const result = check({
    flavors: { "headless-shell": `FROM debian\n${pins}\n` },
  });
  expect(result.status).toBe(1);
  expect(result.stderr).toContain("image flavors disagree");
  expect(result.stderr).toContain("Dockerfile.headless-shell");
});
