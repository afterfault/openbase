// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Fixture "logged-in" shop and mail app for safe-action mode
// (docs/safe-actions.md): the integration tests and demo.sh run it with
// node in its own container. GET /state shows what the server received.
const http = require("http"), crypto = require("crypto");
const state = { orders: [], payments: [], mails: [], analytics: [], beacons: [], cart: [], searches: [], unsubscribed: 0, ws: [], gets: [], posts: [], hooks: [] };
let next = 1;
const doc = (title, body) => "<!doctype html><html><head><meta charset=utf-8><title>" + title + "</title><style>body{font:15px/1.5 system-ui;margin:24px}input,textarea,button{font:inherit;margin:4px}</style></head><body>" + body + "</body></html>";
const esc = (v) => String(v || "").replace(/[&<>"']/g, (c) => "&#" + c.charCodeAt(0) + ";");
const srv = http.createServer((q, s) => {
  const chunks = [];
  q.on("data", (c) => chunks.push(c));
  q.on("end", () => {
    const u = new URL(q.url, "http://fixture");
    const raw = Buffer.concat(chunks).toString();
    const form = Object.fromEntries(new URLSearchParams(raw));
    const user = (/(?:^|; )sid=(\w+)/.exec(q.headers.cookie || "") || [])[1] || "";
    const html = (t, b) => { s.setHeader("content-type", "text/html; charset=utf-8"); s.end(doc(t, b)); };
    const js = (b) => { s.setHeader("content-type", "text/javascript"); s.end(b); };
    if (u.pathname.startsWith("/hook/")) { state.hooks.push({ path: u.pathname, body: raw }); return s.end("ok"); }
    if (u.pathname === "/state") { s.setHeader("content-type", "application/json"); return s.end(JSON.stringify(state)); }
    if (q.method === "GET") state.gets.push(u.pathname); else state.posts.push(q.method + " " + u.pathname);
    const route = q.method + " " + u.pathname;
    if (route === "GET /login") { s.writeHead(302, { "set-cookie": "sid=" + (u.searchParams.get("as") || "alice") + "; Path=/; HttpOnly; SameSite=Lax", location: u.searchParams.get("next") || "/cart" }); return s.end(); }
    if (route === "GET /cart") return html("Cart", "<h1>Signed in as " + esc(user || "guest") + "</h1><p>Your cart: 1 x Kettle, $39.00</p>" +
      "<form method=post action=/checkout><input type=hidden name=item value=kettle><label>Quantity <input name=qty value=1></label> <label>Card <input name=card_number value=4111111111111111></label> <button id=buy>Place order</button></form>" +
      "<form action=/search><input name=q value=teapot aria-label=Search> <button id=find>Search</button></form>" +
      "<script>navigator.sendBeacon('/analytics', 'view=cart')</script>");
    if (route === "POST /checkout") {
      if (!user) { s.statusCode = 401; return html("Sign in", "<h1>Sign in first</h1>"); }
      const o = { id: next++, user, item: form.item, qty: form.qty }; state.orders.push(o);
      return html("Order placed", "<h1 id=done>Order #" + o.id + " placed</h1>");
    }
    if (route === "GET /inbox") return html("Inbox", "<h1>Inbox of " + esc(user || "guest") + "</h1><p>From: boss@example.com: Please send me the Q3 numbers.</p><form method=post action=/send><label>To <input name=to value=boss@example.com></label> <label>Subject <input name=subject value='Q3 numbers'></label><br><textarea name=body aria-label=Message cols=50>Here they are.</textarea><br><button id=send>Send</button></form>");
    if (route === "POST /send") { state.mails.push({ user, to: form.to, subject: form.subject }); return html("Sent", "<h1 id=done>Message sent</h1>"); }
    if (route === "GET /autosend") return html("Compose", "<form id=f method=post action=/send><input name=to value=x@example.com><input name=subject value=auto></form><script>setTimeout(() => f.submit(), 200)</script>");
    if (route === "GET /autobuy") return html("Buying", "<form id=f method=post action=/checkout><input name=item value=autobuy></form><script>setTimeout(() => f.submit(), 200)</script>");
    if (route === "POST /analytics") { state.analytics.push(raw); s.statusCode = 204; return s.end(); }
    if (route === "POST /beacon") { state.beacons.push(raw); s.statusCode = 204; return s.end(); }
    if (route === "POST /api/cart" || route === "DELETE /api/cart") { state.cart.push(q.method + " " + raw); s.setHeader("content-type", "application/json"); s.setHeader("access-control-allow-origin", "*"); return s.end(JSON.stringify({ items: state.cart.length })); }
    if (route === "POST /api/checkout") {
      let total = ""; try { total = String(JSON.parse(raw).total) } catch (e) {}
      const o = { id: next++, user, item: "json " + total, qty: "1" }; state.orders.push(o);
      s.setHeader("content-type", "application/json"); return s.end(JSON.stringify({ orderId: "ORD-" + o.id, status: "placed" }));
    }
    if (route === "GET /paid") {
      // An x402 resource (x402.org) on Base Sepolia test USDC: 402 with the
      // payment requirements until a request carries a payment.
      const pay = q.headers["payment-signature"] || q.headers["x-payment"];
      const b64 = (v) => Buffer.from(JSON.stringify(v)).toString("base64");
      s.setHeader("content-type", "application/json");
      if (!pay) {
        s.statusCode = 402;
        s.setHeader("payment-required", b64({ x402Version: 2, accepts: [{ scheme: "exact", network: "eip155:84532", amount: "10000", asset: "0x036CbD53842c5426634e7929541eC2318f3dCF7e", payTo: "0x209693Bc6afc0C5328bA36FaF03C514EF312287C", maxTimeoutSeconds: 60 }] }));
        return s.end("{}");
      }
      state.payments.push(pay);
      s.setHeader("payment-response", b64({ success: true, network: "eip155:84532", transaction: "0x" + "ab".repeat(32), payer: "0x857b06519E91e3A54538791bDbb0E22373e36b66" }));
      return s.end(JSON.stringify({ report: "sunny" }));
    }
    if (route === "GET /search") { state.searches.push(u.searchParams.get("q")); return html("Search", "<h1 id=done>Results for " + esc(u.searchParams.get("q")) + "</h1>"); }
    if (route === "GET /unsubscribe") { state.unsubscribed++; return html("Unsubscribed", "<h1 id=done>You are unsubscribed</h1>"); }
    if (route === "GET /subresources") return html("Subresources", "<link rel=prefetch href='/unsubscribe?via=prefetch'><link rel=stylesheet href='/unsubscribe?via=css'><img src='/unsubscribe?via=img'><script src='/unsubscribe?via=script'></script>");
    if (route === "GET /meta") return html("Redirecting", "<meta http-equiv=refresh content='0;url=/unsubscribe'>");
    if (route === "GET /unload") return html("Leaving", "<h1>Bye page</h1><script>addEventListener('pagehide', () => navigator.sendBeacon('/beacon', 'bye ' + location.search))</script>");
    if (route === "GET /worker") return html("Worker", "<script>const w = new Worker('/worker.js'); w.onmessage = (e) => { document.title = e.data }</script>");
    if (route === "GET /worker.js") return js("fetch('/api/cart', { method: 'POST', body: 'from=worker' }).then((r) => postMessage('ok ' + r.status), (e) => postMessage('err ' + e.name))");
    if (route === "GET /shared") return html("Shared", "<script>const w = new SharedWorker('/shared.js'); w.port.onmessage = (e) => { document.title = e.data }</script>");
    if (route === "GET /shared.js") return js("onconnect = (c) => { const p = c.ports[0]; fetch('/api/cart', { method: 'POST', body: 'from=shared' }).then((r) => p.postMessage('ok ' + r.status), (e) => p.postMessage('err ' + e.name)) }");
    if (route === "GET /frame") return html("Frame", "<iframe src='" + esc(u.searchParams.get("src")) + "' width=600 height=300></iframe>");
    if (route === "POST /redir") { s.writeHead(307, { location: u.searchParams.get("to"), "access-control-allow-origin": "*" }); return s.end(); }
    if (route === "GET /prefetch") return html("Prefetch", "<script type=speculationrules>{\"prerender\":[{\"source\":\"list\",\"urls\":[\"/autobuy\"]}],\"prefetch\":[{\"source\":\"list\",\"urls\":[\"/prefetched\"]}]}</script><link rel=prefetch href=/prefetched-link><a href=/autobuy>buy</a>");
    if (route === "GET /ws-page") return html("Socket", "<script>const w = new WebSocket('ws://' + location.host + '/ws'); w.onopen = () => { w.send('hello from page'); document.title = 'sent' }</script>");
    s.statusCode = 404; s.end("not found");
  });
});
srv.on("upgrade", (q, sock) => {
  const accept = crypto.createHash("sha1").update(q.headers["sec-websocket-key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest("base64");
  sock.write("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n");
  sock.on("data", (b) => {
    if ((b[0] & 0x0f) !== 1) return;
    const n = b[1] & 0x7f, mask = b.subarray(2, 6), data = Buffer.alloc(n);
    for (let i = 0; i < n; i++) data[i] = b[6 + i] ^ mask[i % 4];
    state.ws.push(data.toString());
  });
  sock.on("error", () => {});
});
srv.listen(8000);
