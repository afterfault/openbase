// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// A small OpenBase Function for the demos: the cheapest books in a category.
import { defineFn } from "@browserbasehq/sdk-functions";
import { chromium } from "playwright-core";
import { z } from "zod";

defineFn(
  "cheapest-books",
  async (ctx, params) => {
    const browser = await chromium.connectOverCDP(ctx.session.connectUrl);
    const page = browser.contexts()[0].pages()[0];
    await page.goto("https://books.toscrape.com/");
    await page.getByRole("link", { name: params.category, exact: true }).click();
    const books = await page.locator("article.product_pod").evaluateAll((els) =>
      els.map((el) => ({
        title: el.querySelector("h3 a")?.getAttribute("title") ?? "",
        price: Number(el.querySelector(".price_color")?.textContent?.replace(/[^0-9.]/g, "")),
      })),
    );
    return books.sort((a, b) => a.price - b.price).slice(0, params.limit);
  },
  {
    parametersSchema: z.object({ category: z.string(), limit: z.number().int().min(1).max(20).default(3) }),
    sessionConfig: { browserSettings: { viewport: { width: 1280, height: 800 } } },
  },
);
