// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// The fixture site the MCP comparison drives: a shop page with a search that
// answers after a short fetch, add-to-cart buttons, and a sign-in form that
// navigates to an account page. Everything is local, so runs repeat.
import http from "node:http";

const products = [
  "Desk lamp",
  "Floor lamp",
  "Reading lamp",
  "Office chair",
  "Standing desk",
  "Bookshelf",
  "Monitor arm",
  "Keyboard tray",
  "Cable box",
  "Footrest",
  "Wall clock",
  "Plant pot",
  "Coat rack",
  "Side table",
  "Rug",
  "Curtains",
  "Mirror",
  "Laundry basket",
  "Shoe rack",
  "Stool",
  "Coffee table",
  "Armchair",
  "Pillow",
  "Blanket",
  "Vase",
  "Picture frame",
  "Candle",
  "Doormat",
  "Bean bag",
  "Ottoman",
];
const price = (i) => (9.99 + i * 3.5).toFixed(2);
const card = (name, i) =>
  `<li class="product"><h3>${name}</h3><p class="price">$${price(i)}</p><p>Free delivery over $50. In stock.</p><button type="button" data-add="${name}">Add ${name} to cart</button></li>`;

const links = (names, base) =>
  names.map((n) => `<a href="${base}${n.toLowerCase().replace(/ /g, "-")}">${n}</a>`).join(" ");

const page = (
  title,
  body,
) => `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>${title}</title></head><body>
<header><a href="/">Home Goods</a><nav aria-label="Main">${links(["New", "Living room", "Bedroom", "Office", "Kitchen", "Outdoor", "Lighting", "Storage", "Decor", "Sale", "Gift cards", "Help"], "/c/")}</nav>
<a href="/login.html">Sign in</a> <span>Cart: <output id="cart">0</output> items</span></header>
<main>${body}</main>
<footer><nav aria-label="Footer">${links(["About", "Careers", "Press", "Stores", "Shipping", "Returns", "Warranty", "Privacy", "Terms", "Accessibility", "Contact", "Sitemap"], "/p/")}</nav><p>&copy; 2026 Home Goods. All rights reserved.</p></footer>
</body></html>`;

const shop = page(
  "Home Goods: shop",
  `<h1>Shop</h1>
<form id="search" role="search"><label>Search products <input name="q" type="search"></label> <button>Search</button></form>
<p id="status">${products.length} products</p>
<ul id="results">${products.map(card).join("")}</ul>
<script>
const cart = document.getElementById("cart");
document.addEventListener("click", (e) => { const b = e.target.closest("[data-add]"); if (b) { cart.value = String(Number(cart.value) + 1); b.textContent = "Added " + b.dataset.add; } });
document.getElementById("search").addEventListener("submit", async (e) => {
  e.preventDefault();
  const q = new FormData(e.target).get("q");
  document.getElementById("status").textContent = "Searching...";
  const r = await fetch("/api/search?q=" + encodeURIComponent(q)).then((r) => r.json());
  document.getElementById("results").innerHTML = r.html;
  document.getElementById("status").textContent = r.count + " results for " + q;
});
</script>`,
);

const login = page(
  "Home Goods: sign in",
  `<h1>Sign in</h1><form method="post" action="/account"><label>Email <input name="email" type="email" autocomplete="username"></label>
<label>Password <input name="password" type="password" autocomplete="current-password"></label><button>Sign in</button></form>`,
);

// The checkout task's pages: a catalog that links to product pages, a
// product page, a checkout form and a confirmation, all under the same
// header and footer, so an agent reads several pages of one site.
const catalog = page(
  "Home Goods: catalog",
  `<h1>Catalog</h1><p>Free delivery over $50. Members get 10% off.</p><ul>${products
    .map(
      (n, i) =>
        `<li><h2>${n}</h2><p>${n} for every room. Ships in 2 days, 30-day returns.</p><p>$${price(i)}</p><a href="/product/${i}">View ${n}</a></li>`,
    )
    .join("")}</ul>`,
);

const product = (i) =>
  page(
    `Home Goods: ${products[i]}`,
    `<h1>${products[i]}</h1><p>$${price(i)}</p><p>${products[i]} for every room. Ships in 2 days, 30-day returns.</p>
<label>Colour <select><option>Oak</option><option>Walnut</option><option>White</option></select></label>
<a href="/checkout?id=${i}">Buy now</a><h2>Reviews</h2><p>4.6 out of 5 from 212 reviews.</p>
<blockquote>Sturdy and easy to put together. - Sam</blockquote><blockquote>Colour is a little darker than the photo. - Lee</blockquote>`,
  );

const checkout = page(
  "Home Goods: checkout",
  `<h1>Checkout</h1><form method="post" action="/order"><label>Full name <input name="name" required></label>
<label>Email <input type="email" name="email" required></label><label>Address <input name="address"></label><label>City <input name="city"></label>
<label>Country <select name="country"><option>United States</option><option>Canada</option><option>United Kingdom</option><option>Germany</option><option>India</option></select></label>
<fieldset><legend>Shipping</legend><label><input type="radio" name="ship" value="std" checked> Standard (free)</label><label><input type="radio" name="ship" value="exp"> Express ($12)</label></fieldset>
<label><input type="checkbox" name="terms" required> I accept the terms</label><button type="submit">Place order</button></form>`,
);

const esc = (s) => String(s || "").replace(/[<&"]/g, "");

// start serves the fixture on a free port; it returns the origin and close.
export async function start() {
  const srv = http.createServer((req, res) => {
    const url = new URL(req.url, "http://x");
    const send = (type, body, status = 200) => {
      res.writeHead(status, { "content-type": type, "cache-control": "no-store" });
      res.end(body);
    };
    if (url.pathname === "/" || url.pathname === "/shop.html") return send("text/html", shop);
    if (url.pathname === "/login.html") return send("text/html", login);
    if (url.pathname === "/catalog") return send("text/html", catalog);
    const pm = url.pathname.match(/^\/product\/(\d+)$/);
    if (pm && products[Number(pm[1])]) return send("text/html", product(Number(pm[1])));
    if (url.pathname === "/checkout") return send("text/html", checkout);
    if (url.pathname === "/order" && req.method === "POST") {
      let body = "";
      req.on("data", (c) => {
        body += c;
      });
      req.on("end", () => {
        res.writeHead(303, { location: `/done?${body}` });
        res.end();
      });
      return;
    }
    if (url.pathname === "/done") {
      const q = url.searchParams;
      return send(
        "text/html",
        page(
          "Home Goods: order confirmed",
          `<h1>Order HG-48213 confirmed</h1><p>Thanks ${esc(q.get("name"))}. Shipping: ${esc(q.get("ship"))}. Country: ${esc(q.get("country"))}.</p>`,
        ),
      );
    }
    if (url.pathname === "/api/search") {
      const q = (url.searchParams.get("q") || "").toLowerCase();
      const hits = products.map((n, i) => [n, i]).filter(([n]) => n.toLowerCase().includes(q));
      // A real search takes a moment: the action has to wait for it.
      setTimeout(
        () =>
          send(
            "application/json",
            JSON.stringify({ count: hits.length, html: hits.map(([n, i]) => card(n, i)).join("") }),
          ),
        120,
      );
      return;
    }
    if (url.pathname === "/account" && req.method === "POST") {
      let body = "";
      req.on("data", (c) => {
        body += c;
      });
      req.on("end", () => {
        const email = new URLSearchParams(body).get("email") || "";
        send(
          "text/html",
          page(
            "Home Goods: account",
            `<h1>Welcome, ${email.replace(/[<&"]/g, "")}</h1><p>You have no orders yet.</p>`,
          ),
        );
      });
      return;
    }
    send("text/html", page("Not found", "<h1>Not found</h1>"), 404);
  });
  await new Promise((r) => srv.listen(0, "127.0.0.1", r));
  return { origin: `http://127.0.0.1:${srv.address().port}`, close: () => srv.close() };
}
