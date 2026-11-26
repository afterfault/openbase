// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// devserver.mjs: serves the Fieldnotes demo app (scripts/demos/app) on
// 127.0.0.1:PORT, the "local dev server" a coding agent works on. With
// DEMOS_APP_V2 present in the working directory's flag file it also serves
// style-v2.css, the change visual_compare is asked about.
import { existsSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { extname, join } from "node:path";

const root = new URL("./app/", import.meta.url).pathname;
const port = Number(process.argv[2] ?? 18610);
const flag = process.argv[3];
const types = { ".html": "text/html; charset=utf-8", ".css": "text/css", ".js": "text/javascript" };

createServer((req, res) => {
  const path = new URL(req.url, "http://x").pathname;
  if (path.startsWith("/api/")) {
    res.writeHead(404, { "content-type": "application/json" }).end('{"error":"not found"}');
    return;
  }
  const name = path === "/" ? "index.html" : path.slice(1);
  if (!/^[a-z0-9-]+\.(html|css|js)$/.test(name) || !existsSync(join(root, name))) {
    res.writeHead(404).end("not found");
    return;
  }
  let body = readFileSync(join(root, name), "utf8");
  if (name === "style.css" && flag && existsSync(flag)) body += "\n" + readFileSync(join(root, "style-v2.css"), "utf8");
  res.writeHead(200, { "content-type": types[extname(name)], "cache-control": "no-store" }).end(body);
}).listen(port, "127.0.0.1", () => console.log(`dev server on http://127.0.0.1:${port}`));
