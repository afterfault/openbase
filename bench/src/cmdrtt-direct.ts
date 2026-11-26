// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

/**
 * Runs inside a session container's network namespace (perf.ts starts it with
 * nsenter) and times the gateway-overhead commands against Chromium's own
 * DevTools port, with no gateway or agent in between. Prints JSON samples.
 */
import { Cdp } from "./cdp.ts";
import { commandRtt } from "./cmdrtt.ts";

const n = Number(process.argv[2] ?? 100);
const version = (await (await fetch("http://127.0.0.1:9222/json/version")).json()) as {
  webSocketDebuggerUrl: string;
};
const cdp = await Cdp.connect(version.webSocketDebuggerUrl);
const { sessionId } = await cdp.attachPage();
await commandRtt(cdp, sessionId, 20);
console.log(JSON.stringify(await commandRtt(cdp, sessionId, n)));
cdp.close();
