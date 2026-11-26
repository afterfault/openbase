// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, test } from "vitest";
import { skipReason } from "../src/cases";
import { config } from "../src/config";
import { Fixture, TestFailure } from "../src/fixture";
import { cases } from "./catalog";

declare module "vitest" {
  interface TaskMeta {
    conformance?: {
      exchanges: Fixture["exchanges"];
      observations: Fixture["observations"];
      browserMinutes: number;
    };
  }
}

const options = config();
let active: Fixture | undefined;

afterEach(async ({ task }) => {
  const fixture = active;
  active = undefined;
  if (!fixture) return;
  try {
    await fixture.cleanup();
  } finally {
    task.meta.conformance = {
      exchanges: fixture.exchanges,
      observations: fixture.observations,
      browserMinutes: fixture.browserMinutes(),
    };
  }
  if (fixture.violations.size)
    throw new TestFailure([...fixture.violations].join("\n"));
}, 120_000);

for (const item of cases) {
  test.skipIf(!!skipReason(item, options))(
    item.name,
    async () => {
      const fixture = new Fixture(options, item.operations);
      active = fixture;
      try {
        await item.run(fixture);
      } catch (error) {
        if (error instanceof TestFailure) throw error;
        // Third-party exceptions may include a body, API key or signed CDP URL.
        const last = fixture.exchanges.at(-1);
        throw new TestFailure(
          last
            ? `Client or browser operation failed. Last exchange was ${last.method} ${last.path} (HTTP ${last.status}).`
            : "Client or browser operation failed before a response was recorded.",
        );
      }
    },
    item.timeoutMs ?? 75_000,
  );
}
