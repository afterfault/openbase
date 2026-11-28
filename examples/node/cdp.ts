// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Raw REST and raw CDP on OpenBase: no SDK and no browser library. Creates a
// session with one HTTP request, speaks the Chrome DevTools Protocol over the
// session's WebSocket, and releases the session.
//
//   eval "$(openbase up | grep '^  export')"
//   bun cdp.ts
const url = process.env.EXAMPLE_URL ?? "https://example.com";
const base = (process.env.BROWSERBASE_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");
const headers = { "X-BB-API-Key": process.env.BROWSERBASE_API_KEY ?? "", "Content-Type": "application/json" };

const created = await fetch(`${base}/v1/sessions`, { method: "POST", headers, body: "{}" });
if (created.status !== 201) throw new Error(`POST /v1/sessions: ${created.status} ${await created.text()}`);
const session = (await created.json()) as { id: string; connectUrl: string };

const ws = new WebSocket(session.connectUrl);
const pending = new Map<number, (m: { result?: any; error?: { message: string } }) => void>();
let next = 0;
ws.onmessage = (e) => {
  const m = JSON.parse(String(e.data));
  pending.get(m.id)?.(m);
  pending.delete(m.id);
};
function cdp(method: string, params: object = {}, sessionId?: string): Promise<any> {
  const id = ++next;
  ws.send(JSON.stringify({ id, method, params, sessionId }));
  return new Promise((resolve, reject) => {
    pending.set(id, (m) => (m.error ? reject(new Error(`${method}: ${m.error.message}`)) : resolve(m.result)));
  });
}

try {
  await new Promise((resolve, reject) => {
    ws.onopen = resolve;
    ws.onerror = () => reject(new Error("CDP WebSocket failed"));
  });
  const { targetInfos } = await cdp("Target.getTargets");
  const page = targetInfos.find((t: { type: string }) => t.type === "page");
  if (!page) throw new Error("no page target");
  const { sessionId } = await cdp("Target.attachToTarget", { targetId: page.targetId, flatten: true });
  await cdp("Page.navigate", { url }, sessionId);
  let title = "";
  for (let i = 0; i < 50 && !title; i++) {
    const { result } = await cdp("Runtime.evaluate", {
      expression: "document.readyState === 'complete' && location.href !== 'about:blank' ? document.title : ''",
      returnByValue: true,
    }, sessionId);
    title = result.value;
    if (!title) await Bun.sleep(200);
  }
  console.log(`The page title is ${JSON.stringify(title)}.`);
} finally {
  ws.close();
  const released = await fetch(`${base}/v1/sessions/${session.id}`, { method: "POST", headers, body: JSON.stringify({ status: "REQUEST_RELEASE" }) });
  if (!released.ok) throw new Error(`release: ${released.status}`);
}
