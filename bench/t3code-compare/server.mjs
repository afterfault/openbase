// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import http from "node:http";

const names = [
  "Trail Runner 3",
  "Summit Shell Jacket",
  "Basecamp Tent 2P",
  "Ridge Daypack 24L",
  "Alpine Gloves",
  "Canyon Water Filter",
  "Glacier Sunglasses",
  "Peak Headlamp 400",
  "Forest Hammock",
  "River Dry Bag 20L",
  "Ember Camp Stove",
  "Coastline Fleece",
  "Talus Trekking Poles",
  "Ridgeline Socks 3-pack",
  "Granite Climbing Shoes",
  "Drift Sleeping Bag",
  "Meadow Camp Chair",
  "Cirrus Rain Pants",
  "Solstice Beanie",
  "Quarry Chalk Bag",
  "Harbor Windbreaker",
  "Mesa Sun Hoodie",
  "Tundra Mittens",
  "Boulder Crash Pad",
];
const products = names.map((n, i) => ({
  id: i + 1,
  name: n,
  price: (19 + i * 7.5).toFixed(2),
  desc: `${n} built for long days outside. Recycled materials, lifetime repairs, ships in 2 days.`,
}));
const nav = ["Men", "Women", "Kids", "Camp", "Climb", "Run", "Hike", "Snow", "Water", "Sale"]
  .map((x) => `<a href="/c/${x.toLowerCase()}">${x}</a>`)
  .join(" ");
const foot = [
  "About",
  "Careers",
  "Stores",
  "Repairs",
  "Returns",
  "Shipping",
  "Warranty",
  "Gift cards",
  "Accessibility",
  "Privacy",
  "Terms",
  "Contact",
  "Press",
  "Affiliates",
  "Sustainability",
  "Help",
]
  .map((x) => `<a href="/p/${x}">${x}</a>`)
  .join(" · ");
const page = (t, b) =>
  `<!doctype html><html><head><title>${t} – Northpeak Outfitters</title></head><body><header><a href="/">Northpeak</a><nav>${nav}</nav><form action="/search"><input name="q" aria-label="Search"><button>Search</button></form><a href="/cart">Cart (0)</a></header><main>${b}</main><footer>${foot}<p>© 2026 Northpeak Outfitters. Prices in USD.</p></footer></body></html>`;
http
  .createServer((req, res) => {
    const u = new URL(req.url, "http://x");
    let html;
    if (u.pathname === "/")
      html = page(
        "Shop",
        `<h1>Gear for every trail</h1><p>Free shipping over $75. Members get 10% off.</p><ul>${products.map((p) => `<li><h2>${p.name}</h2><p>${p.desc}</p><p>$${p.price}</p><a href="/product/${p.id}">View ${p.name}</a></li>`).join("")}</ul>`,
      );
    else if (u.pathname.startsWith("/product/")) {
      const p = products[+u.pathname.split("/")[2] - 1];
      html = page(
        p.name,
        `<h1>${p.name}</h1><p>$${p.price}</p><p>${p.desc}</p><label>Size <select><option>S</option><option>M</option><option>L</option></select></label><a href="/checkout?id=${p.id}">Buy now</a><h2>Reviews</h2><p>4.6 out of 5 from 212 reviews.</p><blockquote>Great on wet rock. – Sam</blockquote><blockquote>Runs a half size small. – Lee</blockquote>`,
      );
    } else if (u.pathname === "/checkout")
      html = page(
        "Checkout",
        `<h1>Checkout</h1><form method="post" action="/order"><label>Full name <input name="name" required></label><label>Email <input type="email" name="email" required></label><label>Address <input name="address"></label><label>City <input name="city"></label><label>Country <select name="country"><option>United States</option><option>Canada</option><option>United Kingdom</option><option>Germany</option><option>India</option></select></label><fieldset><legend>Shipping</legend><label><input type="radio" name="ship" value="std" checked> Standard (free)</label><label><input type="radio" name="ship" value="exp"> Express ($12)</label></fieldset><label><input type="checkbox" name="terms" required> I accept the terms</label><button type="submit">Place order</button></form>`,
      );
    else if (u.pathname === "/order" && req.method === "POST") {
      let b = "";
      req.on("data", (d) => (b += d));
      req.on("end", () => {
        res.writeHead(303, { location: "/done?" + b });
        res.end();
      });
      return;
    } else if (u.pathname === "/done")
      html = page(
        "Order confirmed",
        `<h1>Order NP-48213 confirmed</h1><p>Thanks ${u.searchParams.get("name")}. Shipping: ${u.searchParams.get("ship")}. Country: ${u.searchParams.get("country")}.</p>`,
      );
    else html = page("Page", `<h1>${u.pathname}</h1>`);
    res.writeHead(200, { "content-type": "text/html; charset=utf-8" });
    res.end(html);
  })
  .listen(4173, () => console.log("up"));
