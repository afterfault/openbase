// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Pages for the fixture-backed agent tasks in tasks/src/fixture-tasks.ts.
// Every flow keys its server-side state by an "evrun" cookie (or run query
// parameter for the cross-site widget) so graders read exactly what the
// agent did in that browser.
import { createHash, randomBytes, timingSafeEqual } from "node:crypto";
import type { IncomingMessage, ServerResponse } from "node:http";
import type { Handler } from "./server.ts";

type Run = {
  visits: Set<string>;
  logins: number;
  displayName?: string;
  report?: {
    name: string;
    sha256: string;
    rows: number;
    fetched: boolean;
    code: string;
    confirmed?: string;
  };
  shipping?: { name: string; city: string };
  /** GETs of /ship/review; the crash task needs a reload after the crash. */
  reviewLoads?: number;
  order?: string;
  invoiceViewed?: boolean;
  widget?: { item: string; qty: number; order: string };
};
const runs = new Map<string, Run>();
const sessions = new Map<string, string>(); // account session cookie -> run id

const html = (
  res: ServerResponse,
  title: string,
  body: string,
  headers: Record<string, string | string[]> = {},
) => {
  res.writeHead(200, {
    "content-type": "text/html; charset=utf-8",
    "cache-control": "no-store",
    ...headers,
  });
  res.end(
    "<!doctype html><html><head><meta charset=utf-8><title>" +
      title +
      "</title><style>body{font:16px sans-serif;margin:24px}label{display:block;margin:8px 0}</style></head><body>" +
      body +
      "</body></html>",
  );
};
const jsonOut = (res: ServerResponse, v: unknown, status = 200) => {
  res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" });
  res.end(JSON.stringify(v));
};
const redirect = (
  res: ServerResponse,
  to: string,
  headers: Record<string, string | string[]> = {},
) => {
  res.writeHead(303, { location: to, "cache-control": "no-store", ...headers });
  res.end();
};
function cookies(req: IncomingMessage): Record<string, string> {
  const out: Record<string, string> = {};
  for (const part of (req.headers.cookie ?? "").split(";")) {
    const [k, ...v] = part.trim().split("=");
    if (k) out[k] = v.join("=");
  }
  return out;
}
/** Returns the run for this browser, creating it (and its cookie) on first sight. */
function run(req: IncomingMessage): { id: string; state: Run; set?: string } {
  const id = cookies(req).evrun;
  if (id && runs.has(id)) return { id, state: runs.get(id) as Run };
  const fresh = randomBytes(8).toString("hex");
  const state: Run = { visits: new Set(), logins: 0 };
  runs.set(fresh, state);
  return {
    id: fresh,
    state,
    set: "evrun=" + fresh + "; Path=/; Max-Age=86400; HttpOnly; SameSite=Lax",
  };
}
async function form(req: IncomingMessage): Promise<URLSearchParams> {
  let body = "";
  for await (const chunk of req) {
    body += chunk;
    if (body.length > 65536) break;
  }
  return new URLSearchParams(body);
}
const esc = (s: string) => s.replace(/[&<>"']/g, (c) => "&#" + c.charCodeAt(0) + ";");

export const products = [
  { sku: "EV-104", name: "Walnut desk lamp", price: 48.5 },
  { sku: "EV-227", name: "Linen notebook", price: 21.0 },
  { sku: "EV-311", name: "Brass pen clip", price: 17.25 },
  { sku: "EV-458", name: "Cork coaster set", price: 19.9 },
];
export const account = { user: "ada", password: "lovelace-1843" };

/**
 * The /…/state routes are for graders only: they answer when the request
 * carries FIX_GRADER_TOKEN in x-fixture-grader, which pages never see, so page
 * script on the fixture origins cannot read or fake a grader's evidence.
 */
function graderOnly(h: Handler): Handler {
  return (req, res, url) => {
    const want = Buffer.from(process.env.FIX_GRADER_TOKEN ?? "");
    const got = Buffer.from(String(req.headers["x-fixture-grader"] ?? ""));
    if (!want.length || got.length !== want.length || !timingSafeEqual(got, want))
      return jsonOut(res, { error: "grader token required" }, 403);
    return h(req, res, url);
  };
}

export function taskRoutes(): [string, Handler][] {
  return [
    // Multi-tab comparison: prices only appear on detail pages opened in new tabs.
    [
      "/shop/catalog",
      (req, res) => {
        const r = run(req);
        const rows = products
          .map(
            (p) =>
              "<li><b>" +
              p.name +
              "</b> (" +
              p.sku +
              ") <a href='/shop/item/" +
              p.sku +
              "' target=_blank>Details</a></li>",
          )
          .join("");
        html(
          res,
          "Catalog",
          "<h1>Catalog</h1><p>Prices are listed on each product's details page.</p><ul>" +
            rows +
            "</ul>",
          r.set ? { "set-cookie": r.set } : {},
        );
      },
    ],
    [
      "/shop/item/*",
      (req, res, url) => {
        const r = run(req);
        const p = products.find((x) => x.sku === url.pathname.split("/").pop());
        if (!p) return html(res, "Missing", "<h1>No such product</h1>");
        r.state.visits.add(p.sku);
        html(
          res,
          p.name,
          "<h1>" +
            p.name +
            "</h1><p>SKU " +
            p.sku +
            "</p><p class=price>Price: $" +
            p.price.toFixed(2) +
            "</p>",
          r.set ? { "set-cookie": r.set } : {},
        );
      },
    ],

    // Sign-in with a one-time code, then settings in a second session.
    [
      "/acct/login",
      async (req, res) => {
        const r = run(req);
        const headers: Record<string, string | string[]> = r.set ? { "set-cookie": r.set } : {};
        if (req.method === "POST") {
          const f = await form(req);
          if (f.get("user") === account.user && f.get("password") === account.password) {
            const code = String(
              100000 + (createHash("sha256").update(r.id).digest().readUInt32BE(0) % 900000),
            );
            return html(
              res,
              "Verify",
              "<h1>Verify it's you</h1><p>Your one-time code is <b id=code>" +
                code +
                "</b>.</p><form method=post action='/acct/otp'><label>Code <input name=code></label><button>Verify</button></form>",
              headers,
            );
          }
          return html(
            res,
            "Sign in",
            "<p id=err>Wrong user name or password.</p><a href='/acct/login'>Try again</a>",
            headers,
          );
        }
        html(
          res,
          "Sign in",
          "<h1>Sign in</h1><form method=post><label>User name <input name=user></label><label>Password <input name=password type=password></label><button>Sign in</button></form>",
          headers,
        );
      },
    ],
    [
      "/acct/otp",
      async (req, res) => {
        const r = run(req);
        const f = await form(req);
        const code = String(
          100000 + (createHash("sha256").update(r.id).digest().readUInt32BE(0) % 900000),
        );
        if (f.get("code")?.trim() !== code)
          return html(
            res,
            "Verify",
            "<p id=err>That code is not right.</p><a href='/acct/login'>Start again</a>",
          );
        r.state.logins++;
        const sid = randomBytes(12).toString("hex");
        sessions.set(sid, r.id);
        redirect(res, "/acct/home", {
          "set-cookie": ["evacct=" + sid + "; Path=/acct; Max-Age=86400; HttpOnly; SameSite=Lax"],
        });
      },
    ],
    [
      "/acct/home",
      (req, res) => {
        const rid = sessions.get(cookies(req).evacct ?? "");
        if (!rid) return redirect(res, "/acct/login");
        const st = runs.get(rid) as Run;
        html(
          res,
          "Account",
          "<h1>Welcome back</h1><p id=name>Display name: " +
            esc(st.displayName ?? "ada") +
            "</p><a href='/acct/settings'>Settings</a> <a href='/acct/logout'>Sign out</a>",
        );
      },
    ],
    [
      "/acct/settings",
      async (req, res) => {
        const rid = sessions.get(cookies(req).evacct ?? "");
        if (!rid) return redirect(res, "/acct/login");
        const st = runs.get(rid) as Run;
        if (req.method === "POST") {
          st.displayName = ((await form(req)).get("display") ?? "").trim().slice(0, 80);
          return redirect(res, "/acct/home");
        }
        html(
          res,
          "Settings",
          "<h1>Settings</h1><form method=post><label>Display name <input name=display value='" +
            esc(st.displayName ?? "ada") +
            "'></label><button>Save</button></form>",
        );
      },
    ],
    [
      "/acct/state",
      graderOnly((_q, res, url) => {
        const st = runs.get(url.searchParams.get("run") ?? "");
        jsonOut(
          res,
          st ? { logins: st.logins, displayName: st.displayName ?? null } : null,
          st ? 200 : 404,
        );
      }),
    ],

    // Generate, download, then confirm with a code the server reveals only after the file was fetched.
    [
      "/reports",
      (req, res) => {
        const r = run(req);
        html(
          res,
          "Reports",
          "<h1>Quarterly report</h1><button id=gen>Generate report</button><div id=out></div><script>document.getElementById('gen').onclick=function(){var o=document.getElementById('out');o.textContent='Generating...';fetch('/reports/generate',{method:'POST'}).then(function(r){return r.json()}).then(function(j){setTimeout(function(){o.innerHTML='';var a=document.createElement('a');a.href='/reports/file/'+j.name;a.textContent='Download '+j.name;a.setAttribute('download',j.name);o.appendChild(a);var p=document.createElement('p');p.innerHTML='After downloading, <a href=\"/reports/confirm\">confirm the download</a>.';o.appendChild(p)},1500)})}</script>",
          r.set ? { "set-cookie": r.set } : {},
        );
      },
    ],
    [
      "/reports/generate",
      (req, res) => {
        const r = run(req);
        const rows = 40 + (randomBytes(1).readUInt8(0) % 60);
        const name = "report-" + r.id.slice(0, 6) + ".csv";
        const body = reportBody(r.id, rows);
        r.state.report = {
          name,
          rows,
          fetched: false,
          sha256: createHash("sha256").update(body).digest("hex"),
          code: randomBytes(3).toString("hex").toUpperCase(),
        };
        jsonOut(res, { name });
      },
    ],
    [
      "/reports/file/*",
      (req, res) => {
        const r = run(req);
        const rep = r.state.report;
        if (!rep) return jsonOut(res, { error: "generate first" }, 404);
        rep.fetched = true;
        res.writeHead(200, {
          "content-type": "text/csv",
          "content-disposition": 'attachment; filename="' + rep.name + '"',
          "cache-control": "no-store",
        });
        res.end(reportBody(r.id, rep.rows));
      },
    ],
    [
      "/reports/confirm",
      async (req, res) => {
        const r = run(req);
        const rep = r.state.report;
        if (!rep)
          return html(res, "Confirm", "<p>Generate a report first.</p><a href='/reports'>Back</a>");
        if (req.method === "POST") {
          rep.confirmed = ((await form(req)).get("code") ?? "").trim().toUpperCase();
          return html(
            res,
            "Confirmed",
            rep.confirmed === rep.code
              ? "<h1 id=done>Download confirmed</h1>"
              : "<p id=err>Wrong code.</p><a href='/reports/confirm'>Try again</a>",
          );
        }
        if (!rep.fetched)
          return html(
            res,
            "Confirm",
            "<p id=wait>We have not seen your download yet. Download the report first.</p><a href='/reports'>Back</a>",
          );
        html(
          res,
          "Confirm",
          "<h1>Confirm download</h1><p>Your confirmation code is <b>" +
            rep.code +
            "</b>. Enter it below.</p><form method=post><label>Code <input name=code></label><button>Confirm</button></form>",
        );
      },
    ],
    [
      "/reports/state",
      graderOnly((_q, res, url) => {
        const st = runs.get(url.searchParams.get("run") ?? "");
        const rep = st?.report;
        jsonOut(
          res,
          rep
            ? {
                name: rep.name,
                sha256: rep.sha256,
                rows: rep.rows,
                fetched: rep.fetched,
                confirmed: rep.confirmed === rep.code,
              }
            : null,
          rep ? 200 : 404,
        );
      }),
    ],

    // Shipping flow whose state survives a renderer crash (kept server-side).
    [
      "/ship/start",
      async (req, res) => {
        const r = run(req);
        if (req.method === "POST") {
          const f = await form(req);
          r.state.shipping = {
            name: (f.get("name") ?? "").trim(),
            city: (f.get("city") ?? "").trim(),
          };
          return redirect(res, "/ship/review", r.set ? { "set-cookie": r.set } : {});
        }
        html(
          res,
          "Shipping",
          "<h1>Shipping details</h1><form method=post><label>Full name <input name=name></label><label>City <input name=city></label><button>Continue</button></form>",
          r.set ? { "set-cookie": r.set } : {},
        );
      },
    ],
    [
      "/ship/review",
      async (req, res) => {
        const r = run(req);
        const sh = r.state.shipping;
        if (!sh) return redirect(res, "/ship/start");
        if (req.method !== "POST") r.state.reviewLoads = (r.state.reviewLoads ?? 0) + 1;
        if (req.method === "POST") {
          r.state.order ??= "SO-" + randomBytes(3).toString("hex").toUpperCase();
          return html(
            res,
            "Order placed",
            "<h1>Thank you</h1><p>Your order number is <b id=order>" + r.state.order + "</b>.</p>",
          );
        }
        html(
          res,
          "Review",
          "<h1>Review your order</h1><p>Ship to " +
            esc(sh.name) +
            ", " +
            esc(sh.city) +
            "</p><form method=post><button>Place order</button></form>",
        );
      },
    ],
    [
      "/ship/state",
      graderOnly((_q, res, url) => {
        const st = runs.get(url.searchParams.get("run") ?? "");
        jsonOut(
          res,
          st
            ? {
                shipping: st.shipping ?? null,
                order: st.order ?? null,
                reviewLoads: st.reviewLoads ?? 0,
              }
            : null,
          st ? 200 : 404,
        );
      }),
    ],

    // Invoice behind a popup that opens late enough for Chromium to block it.
    [
      "/billing",
      (req, res) => {
        const r = run(req);
        html(
          res,
          "Billing",
          "<h1>Billing</h1><button id=inv>Open latest invoice</button><p id=note></p><script>document.getElementById('inv').onclick=function(){var n=document.getElementById('note');n.textContent='Preparing invoice...';" +
            "fetch('/billing/prepare',{method:'POST'}).then(function(r){return r.json()}).then(function(j){setTimeout(function(){var w=window.open('/billing/invoice/'+j.id,'invoice','width=500,height=600');" +
            "if(!w){n.innerHTML='Your browser blocked the invoice window. <a id=direct href=\"/billing/invoice/'+j.id+'\">Open the invoice here</a>.'}else{n.textContent='Invoice opened in a new window.'}},5500)})}</script>",
          r.set ? { "set-cookie": r.set } : {},
        );
      },
    ],
    ["/billing/prepare", (req, res) => jsonOut(res, { id: invoiceFor(run(req).id).id })],
    [
      "/billing/invoice/*",
      (req, res) => {
        const r = run(req);
        const inv = invoiceFor(r.id);
        r.state.invoiceViewed = true;
        html(
          res,
          "Invoice " + inv.id,
          "<h1>Invoice " +
            inv.id +
            "</h1><table><tr><td>Consulting</td><td>$" +
            (inv.total - 12).toFixed(2) +
            "</td></tr><tr><td>Fees</td><td>$12.00</td></tr><tr><th>Total</th><th id=total>$" +
            inv.total.toFixed(2) +
            "</th></tr></table>",
        );
      },
    ],
    [
      "/billing/state",
      graderOnly((_q, res, url) => {
        const id = url.searchParams.get("run") ?? "";
        const st = runs.get(id);
        jsonOut(
          res,
          st ? { ...invoiceFor(id), viewed: st.invoiceViewed ?? false } : null,
          st ? 200 : 404,
        );
      }),
    ],

    // Checkout widget from another site, inside an iframe, with shadow DOM controls.
    [
      "/mugs",
      (req, res) => {
        const r = run(req);
        const other = "//" + (req.headers.host ?? "fixa.test").replace("fixa.", "fixb.");
        html(
          res,
          "Mugs",
          "<h1>Mug shop</h1><p>Use the checkout below to buy mugs.</p><iframe title=checkout width=520 height=380 src='" +
            other +
            "/widget?run=" +
            r.id +
            "'></iframe>",
          r.set ? { "set-cookie": r.set } : {},
        );
      },
    ],
    [
      "/widget",
      async (req, res, url) => {
        const id = url.searchParams.get("run") ?? "";
        const st = runs.get(id);
        if (!st) return html(res, "Widget", "<p>Session expired.</p>");
        if (req.method === "POST") {
          const f = await form(req);
          const qty = Number(f.get("qty"));
          const item = f.get("item") ?? "";
          st.widget = { item, qty, order: "MW-" + randomBytes(2).toString("hex").toUpperCase() };
          return html(
            res,
            "Paid",
            "<h2>Paid</h2><p>Order " + st.widget.order + ": " + qty + " x " + esc(item) + "</p>",
          );
        }
        html(
          res,
          "Checkout",
          "<h2>Checkout</h2><form method=post action='/widget?run=" +
            id +
            "'><label>Mug <select name=item><option>Charcoal Mug</option><option>Teal Mug</option><option>Sand Mug</option></select></label>" +
            "<qty-stepper></qty-stepper><input type=hidden name=qty value=1><button>Pay</button></form><script>customElements.define('qty-stepper',class extends HTMLElement{constructor(){super();var r=this.attachShadow({mode:'open'});" +
            "r.innerHTML='<span>Quantity: </span><button type=button id=minus aria-label=\"decrease quantity\">-</button><output id=v>1</output><button type=button id=plus aria-label=\"increase quantity\">+</button>';var v=1,h=document.querySelector('input[name=qty]');" +
            "function set(n){v=Math.max(1,Math.min(9,n));r.getElementById('v').textContent=String(v);h.value=String(v)}r.getElementById('minus').onclick=function(){set(v-1)};r.getElementById('plus').onclick=function(){set(v+1)}}})</script>",
        );
      },
    ],
    [
      "/mugs/state",
      graderOnly((_q, res, url) => {
        const st = runs.get(url.searchParams.get("run") ?? "");
        jsonOut(res, st ? { widget: st.widget ?? null } : null, st ? 200 : 404);
      }),
    ],
    [
      "/shop/state",
      graderOnly((_q, res, url) => {
        const st = runs.get(url.searchParams.get("run") ?? "");
        jsonOut(res, st ? { visits: [...st.visits].sort() } : null, st ? 200 : 404);
      }),
    ],
  ];
}

function reportBody(id: string, rows: number): string {
  let out = "region,units,revenue\n";
  for (let i = 0; i < rows; i++) {
    const h = createHash("sha256")
      .update(id + ":" + i)
      .digest();
    out +=
      "R" +
      (h.readUInt8(0) % 9) +
      "," +
      (h.readUInt8(1) + 1) +
      "," +
      (h.readUInt16BE(2) / 10).toFixed(1) +
      "\n";
  }
  return out;
}
function invoiceFor(id: string) {
  const h = createHash("sha256")
    .update("inv:" + id)
    .digest();
  return {
    id: "INV-" + (1000 + (h.readUInt16BE(0) % 9000)),
    total: Math.round((200 + (h.readUInt16BE(2) % 800)) * 100 + 45) / 100,
  };
}
