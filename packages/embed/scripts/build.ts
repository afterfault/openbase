// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Builds dist/ (one minified ES module) and prints its gzipped size.

import { gzipSync } from "bun";

const out = await Bun.build({ entrypoints: ["src/index.ts"], outdir: "dist", minify: true, format: "esm", target: "browser", naming: "openbase-embed.js" });
if (!out.success) {
  for (const log of out.logs) console.error(log);
  process.exit(1);
}
const code = await Bun.file("dist/openbase-embed.js").bytes();
console.log("dist/openbase-embed.js: " + code.length + " bytes, " + gzipSync(code).length + " bytes gzipped");
