// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The control plane serves the build at /dashboard/ (internal/web).
export default defineConfig({
  base: "/dashboard/",
  plugins: [react()],
  // license: Vite writes dist/.vite/license.md with the license of every bundled
  // npm package; scripts/notices puts it into THIRD_PARTY_NOTICES.
  build: { outDir: "../internal/web/dist", emptyOutDir: false, sourcemap: false, license: true },
  server: { proxy: { "/v1": "http://127.0.0.1:8080", "/live": { target: "http://127.0.0.1:8080", ws: true } } },
});
