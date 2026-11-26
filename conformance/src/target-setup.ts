// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { writeSync } from "node:fs";
import { config, preflight } from "./config";

export default async function setup() {
  try {
    await preflight(config());
  } catch (error) {
    const message =
      error instanceof Error
        ? error.message
        : "Conformance target preflight failed";
    // No workers or session resources exist at this point. Exit before Vitest
    // renders an unrelated collection error and a stack trace.
    writeSync(2, `Conformance preflight: ${message}\n`);
    process.exit(1);
  }
}
