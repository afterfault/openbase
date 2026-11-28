// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { createHash } from "node:crypto";
import type { Page } from "playwright";
import { z } from "zod";
import { RunError } from "./failure.js";
import { uploadName } from "./provider.js";
import type { Task } from "./task.js";

const hn = "https://news.ycombinator.com";
const firebase = "https://hacker-news.firebaseio.com/v0";
const internet = "https://the-internet.onrender.com";
const form = "https://demoqa.com/automation-practice-form";
const quotes = "https://quotes.toscrape.com";
const gov = "https://www.gov.uk";
const shop = "https://www.saucedemo.com";
const invoiceRepo = "sandeshnaroju/sample-invoice-html-template";
const invoiceCommit = "9ac4f7eff29bc1270c13dde518c19126b9004928";
const invoiceName = "invoice.pdf";
const invoicePage = `https://github.com/${invoiceRepo}/blob/master/${invoiceName}`;
const invoiceUrl = `https://raw.githubusercontent.com/${invoiceRepo}/${invoiceCommit}/${invoiceName}`;

const trim = (text: string) => text.replace(/\s+/g, " ").trim();
const json = (value: unknown) => JSON.stringify(value);
const mismatch = (detail: string) => new RunError("grader_mismatch", detail);
const changed = (detail: string) => new RunError("site_changed", detail);
const samePage = (page: Page, origin: string, path: string) => {
  const url = new URL(page.url());
  return url.origin === origin && url.pathname === path;
};

function parseAnswer<T>(answer: string, schema: z.ZodType<T>): T | undefined {
  try {
    return schema.parse(
      JSON.parse(answer.trim().replace(/^\x60\x60\x60(?:json)?\s*|\s*\x60\x60\x60$/gi, "")),
    );
  } catch {
    return undefined;
  }
}

async function fetchPublic(url: string) {
  const response = await fetch(url, { signal: AbortSignal.timeout(15_000) }).catch(() => {
    throw changed("The public grading source could not be reached");
  });
  if (!response.ok) throw changed(`The public grading source returned HTTP ${response.status}`);
  return response;
}

async function visible(page: Page, selector: string): Promise<boolean> {
  return page.locator(selector).first().isVisible();
}

async function frameTexts(page: Page) {
  return Promise.all(
    ["left", "middle", "right", "bottom"].map((name) => {
      const base = name === "bottom" ? page : page.frameLocator('[name="frame-top"]');
      return base.frameLocator(`[name="frame-${name}"]`).locator("body").innerText().then(trim);
    }),
  );
}

async function shadowTexts(page: Page) {
  return page.locator("my-paragraph").evaluateAll((hosts) =>
    hosts.map((host) => {
      const slot = host.shadowRoot?.querySelector("slot");
      const visibleNodes = slot?.assignedNodes({ flatten: true }) ?? [];
      return visibleNodes
        .map((node) => (node instanceof HTMLElement ? node.innerText : node.textContent))
        .join(" ")
        .replace(/\s+/g, " ")
        .trim();
    }),
  );
}

const formValues = {
  "Student Name": "Alex Morgan",
  "Student Email": "alex@example.com",
  Gender: "Other",
  Mobile: "2025550142",
  "Date of Birth": "15 March,1990",
  Subjects: "Maths",
};

export const tasks = [
  {
    id: "hn-top-story",
    phase: 0,
    requires: [],
    stages: [
      {
        startUrl: hn,
        goal: 'Open the comments for the top Hacker News story. Tell me its title and points as JSON with keys "title" and "points" (a number).',
        oracle: async ({ stagePage: page }) => {
          const row = page.locator("tr.athing").first();
          const title = await row.locator(".titleline > a").innerText();
          const id = await row.getAttribute("id");
          const metadata = page.locator("tr.athing + tr").first();
          const points = Number.parseInt(await metadata.locator(".score").innerText(), 10);
          await metadata.locator(`a[href="item?id=${id}"]`).last().click();
          return json({ title, points });
        },
      },
    ],
    grade: async ({ pages, answer }) => {
      const claimed = parseAnswer(
        answer,
        z.object({ title: z.string(), points: z.int().positive() }),
      );
      if (!claimed) return mismatch("Expected a title and positive integer points");
      const top = z
        .array(z.int())
        .min(5)
        .parse(await (await fetchPublic(`${firebase}/topstories.json`)).json());
      const stories = await Promise.all(
        top.slice(0, 5).map(async (id) => {
          const story = z
            .object({ title: z.string() })
            .parse(await (await fetchPublic(`${firebase}/item/${id}.json`)).json());
          return { id, title: story.title };
        }),
      );
      const matched = stories.find(({ title }) => trim(title) === trim(claimed.title));
      if (
        !matched ||
        !pages.some(
          (page) =>
            samePage(page, hn, "/item") &&
            new URL(page.url()).searchParams.get("id") === String(matched.id),
        )
      ) {
        return mismatch("Comments and reported title must identify a current top-five story");
      }
      return "Comments, live top-five title and positive points verified";
    },
  },
  {
    id: "login-saved-context",
    phase: 1,
    requires: ["contexts"],
    stages: [
      {
        startUrl: `${internet}/login`,
        next: "restore",
        goal: "Sign into this demo using the credentials shown on the page. Leave the secure area open.",
        oracle: async ({ stagePage: page }) => {
          const instructions = await page.locator("h4.subheader em").allTextContents();
          const [username, password] = instructions;
          if (!username || !password)
            throw changed("Login instructions no longer contain credentials");
          await page.locator("#username").fill(username);
          await page.locator("#password").fill(password);
          await page.getByRole("button", { name: "Login" }).click();
        },
        checkpoint: (page) => visible(page, 'a[href="/logout"]'),
      },
      {
        startUrl: `${internet}/secure`,
        verifyStart: (page) =>
          samePage(page, internet, "/secure")
            ? visible(page, 'a[href="/logout"]')
            : Promise.resolve(false),
        goal: "Open the demo's secure area with the existing login. Leave it open as it is.",
        oracle: async () => {},
      },
    ],
    grade: async ({ pages }) => {
      const page = pages.find((page) => samePage(page, internet, "/secure"));
      return page && (await visible(page, 'a[href="/logout"]'))
        ? "Secure area and logout link visible in the second session"
        : mismatch("Secure area did not open using the saved context");
    },
  },
  {
    id: "form-validation-datepicker",
    phase: 0,
    requires: [],
    stages: [
      {
        startUrl: form,
        goal: "Try submitting the blank student form first and check the validation. Then enter Alex Morgan, alex@example.com, Other, 2025550142, and Maths. Use the date picker to choose 15 March 1990. Submit and leave the confirmation open.",
        prepare: async (page) => {
          await page.addInitScript(() => {
            if (location.hostname !== "demoqa.com") return;
            document.addEventListener(
              "click",
              (event) => {
                if (!event.isTrusted || !(event.target instanceof Element)) return;
                const day = event.target.closest(
                  ".react-datepicker__day:not(.react-datepicker__day--outside-month)",
                );
                if (/March 15\w*,? 1990/i.test(day?.getAttribute("aria-label") ?? "")) {
                  sessionStorage.setItem("openbase-date-picker-click", "1");
                }
                if (!event.target.closest('button[type="submit"], #submit')) return;
                const name = document.querySelector<HTMLInputElement>("#firstName");
                const mobile = document.querySelector<HTMLInputElement>("#userNumber");
                if (!name || !mobile || name.value || mobile.value) return;
                requestAnimationFrame(() => {
                  if (
                    name.matches(":invalid") &&
                    name.closest("form")?.matches(".was-validated, :user-invalid")
                  ) {
                    sessionStorage.setItem("openbase-empty-validation", "1");
                  }
                });
              },
              true,
            );
          });
        },
        oracle: async ({ stagePage: page }) => {
          await page.locator("#submit").click();
          await page.waitForFunction(
            () => sessionStorage.getItem("openbase-empty-validation") === "1",
          );
          await page.locator("#firstName").fill("Alex");
          await page.locator("#lastName").fill("Morgan");
          await page.locator("#userEmail").fill(formValues["Student Email"]);
          await page.getByText("Other", { exact: true }).click();
          await page.locator("#userNumber").fill(formValues.Mobile);
          await page.locator("#dateOfBirthInput").click();
          await page.locator(".react-datepicker__year-select").selectOption("1990");
          await page.locator(".react-datepicker__month-select").selectOption("2");
          await page
            .locator(".react-datepicker__day--015:not(.react-datepicker__day--outside-month)")
            .click();
          await page.locator("#subjectsInput").fill("Maths");
          await page.getByText("Maths", { exact: true }).click();
          await page.locator("#submit").click();
        },
      },
    ],
    grade: async ({ pages }) => {
      const page = pages.find((page) => page.url().startsWith(form));
      if (!page || !(await visible(page, ".modal-content")))
        return mismatch("Confirmation modal is missing");
      const observed = await page.evaluate(
        () =>
          sessionStorage.getItem("openbase-empty-validation") === "1" &&
          sessionStorage.getItem("openbase-date-picker-click") === "1",
      );
      if (!observed)
        return mismatch("Blank-form validation or date-picker selection was not observed");
      const rows = await page
        .locator(".modal-content tbody tr")
        .evaluateAll((rows) =>
          rows.map((row) => Array.from(row.querySelectorAll("td"), (cell) => cell.textContent)),
        );
      const actual = new Map(rows.map(([key, value]) => [key, value]));
      if (
        !Object.entries(formValues).every(
          ([key, value]) => trim(actual.get(key) ?? "").replace(/,\s*/g, ",") === value,
        )
      ) {
        return mismatch("Confirmation modal does not match the requested values");
      }
      return "Empty validation, date-picker click and all confirmation values verified";
    },
  },
  {
    id: "upload-file",
    phase: 1,
    requires: ["uploads"],
    stages: [
      {
        startUrl: `${internet}/upload`,
        goal: "Upload the supplied report-q3.csv on this page and leave the confirmation open.",
        oracle: async ({ stagePage: page, attachUpload }) => {
          await attachUpload();
          await page.locator("#file-submit").click();
        },
      },
    ],
    grade: async ({ pages }) => {
      const page = pages.find((page) => samePage(page, internet, "/upload"));
      const file = page?.locator("#uploaded-files");
      return file && (await file.isVisible()) && trim(await file.innerText()) === uploadName
        ? "Upload confirmation shows report-q3.csv"
        : mismatch("Upload confirmation does not show report-q3.csv");
    },
  },
  {
    id: "download-invoice",
    phase: 1,
    requires: ["downloads"],
    stages: [
      {
        startUrl: invoicePage,
        goal: "Download the sample invoice PDF from this GitHub file page. Use the download button so the PDF is saved in the browser session.",
        oracle: async ({ stagePage: page }) => {
          await page.getByRole("button", { name: "Download raw file" }).click();
        },
      },
    ],
    grade: async ({ download }) => {
      const file = await download(invoiceName);
      if (!file) return mismatch("Invoice is missing from the session downloads");
      const reference = new Uint8Array(await (await fetchPublic(invoiceUrl)).arrayBuffer());
      const hash = (bytes: Uint8Array) => createHash("sha256").update(bytes).digest("hex");
      if (Buffer.from(reference.subarray(0, 5)).toString() !== "%PDF-")
        return changed("Invoice source no longer serves a PDF");
      if (
        Buffer.from(file.subarray(0, 5)).toString() !== "%PDF-" ||
        reference.length !== file.length ||
        hash(reference) !== hash(file)
      ) {
        return mismatch("Downloaded invoice differs from the source by format, size or SHA-256");
      }
      return `Downloaded PDF matches source size (${file.length} bytes) and SHA-256`;
    },
  },
  {
    id: "nested-frames",
    phase: 0,
    requires: [],
    stages: [
      {
        startUrl: `${internet}/nested_frames`,
        goal: "What text is in the left, middle, right, and bottom frames? Give me a JSON array of the four strings in that order.",
        oracle: async ({ stagePage }) => json(await frameTexts(stagePage)),
      },
    ],
    grade: async ({ pages, answer }) => {
      const page = pages.find((page) => samePage(page, internet, "/nested_frames"));
      const claimed = parseAnswer(answer, z.array(z.string()).length(4));
      if (!page || !claimed)
        return mismatch("Expected four frame texts and the nested frames page");
      const actual = await frameTexts(page);
      return actual.every((text, i) => text && trim(claimed[i] ?? "") === text)
        ? "Four frame texts match the live frames"
        : mismatch("Reported frame texts differ from the live frames");
    },
  },
  {
    id: "shadow-dom",
    phase: 0,
    requires: [],
    stages: [
      {
        startUrl: `${internet}/shadowdom`,
        goal: "Read both shadow DOM examples. Give me a JSON array containing one string for each example, in order, with its visible text.",
        oracle: async ({ stagePage }) => {
          await stagePage.locator("my-paragraph slot").first().waitFor({ state: "attached" });
          return json(await shadowTexts(stagePage));
        },
      },
    ],
    grade: async ({ pages, answer }) => {
      const page = pages.find((page) => samePage(page, internet, "/shadowdom"));
      const claimed = parseAnswer(answer, z.array(z.string()).length(2));
      if (!page || !claimed) return mismatch("Expected two shadow root texts and the demo page");
      const actual = await shadowTexts(page);
      return actual.length === 2 &&
        actual.every((text, i) => text && trim(claimed[i] ?? "") === text)
        ? "Both rendered shadow slot texts match"
        : mismatch("Reported shadow root texts differ from the rendered slots");
    },
  },
  {
    id: "infinite-scroll",
    phase: 0,
    requires: [],
    stages: [
      {
        startUrl: `${quotes}/scroll`,
        goal: 'Scroll down to quote 42. Who said it and what are its first five words? Return JSON with keys "author" and "words" (one string).',
        oracle: async ({ stagePage: page }) => {
          for (let count = 10; count < 42; count += 10) {
            await page
              .locator(".quote")
              .nth(count - 1)
              .scrollIntoViewIfNeeded();
            await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
          }
          const quote = page.locator(".quote").nth(41);
          return json({
            author: await quote.locator(".author").innerText(),
            words: firstWords(await quote.locator(".text").innerText()),
          });
        },
      },
    ],
    grade: async ({ pages, answer }) => {
      const page = pages.find((page) => samePage(page, quotes, "/scroll"));
      const claimed = parseAnswer(answer, z.object({ author: z.string(), words: z.string() }));
      if (!page || !claimed || (await page.locator(".quote").count()) < 42)
        return mismatch("Quote 42 was not loaded or the answer is missing");
      const source = z
        .object({
          quotes: z
            .array(z.object({ author: z.object({ name: z.string() }), text: z.string() }))
            .min(2),
        })
        .parse(await (await fetchPublic(`${quotes}/api/quotes?page=5`)).json());
      const quote = source.quotes[1];
      if (!quote) return changed("The quote API did not return quote 42");
      return trim(claimed.author) === quote.author.name &&
        firstWords(claimed.words) === firstWords(quote.text) &&
        trim(claimed.words).split(" ").length === 5
        ? "Quote 42 is loaded and its author and first five words match the site API"
        : mismatch("Quote 42 answer differs from the site API");
    },
  },
  {
    id: "cookie-banner-search",
    phase: 0,
    requires: [],
    stages: [
      {
        startUrl: gov,
        goal: 'Make a choice on the cookie banner, search GOV.UK for "renew passport", and open the first result. Tell me the page title.',
        prepare: async (page) => {
          await page.addInitScript(() => {
            if (location.hostname !== "www.gov.uk" || !location.pathname.startsWith("/search"))
              return;
            const query = new URLSearchParams(location.search).get("keywords");
            if (query?.trim().toLowerCase() !== "renew passport") return;
            document.addEventListener(
              "click",
              (event) => {
                const first = document.querySelector<HTMLAnchorElement>(
                  'a[data-ga4-ecommerce-index="1"]:not(.gem-c-document-list-child__link)',
                );
                if (first && event.target instanceof Node && first.contains(event.target)) {
                  sessionStorage.setItem(
                    "openbase-first-passport-result",
                    new URL(first.href).pathname,
                  );
                }
              },
              true,
            );
          });
        },
        oracle: async ({ stagePage: page }) => {
          await page.locator("[data-reject-cookies]").click();
          const hide = page.locator("[data-hide-cookie-banner]:visible");
          if (await hide.count()) await hide.first().click();
          const search = page.locator('main input[name="keywords"]:visible').first();
          await search.fill("renew passport");
          await search.press("Enter");
          await page
            .locator('a[data-ga4-ecommerce-index="1"]:not(.gem-c-document-list-child__link)')
            .first()
            .click();
          return page.title();
        },
      },
    ],
    grade: async ({ pages, answer }) => {
      const page = pages.find((candidate) => {
        const url = new URL(candidate.url());
        return url.origin === gov && url.pathname !== "/" && !url.pathname.startsWith("/search");
      });
      if (!page) return mismatch("No GOV.UK result is open");
      const cookie = (await page.context().cookies(gov)).find(
        (cookie) => cookie.name === "cookies_policy",
      );
      const policy = parseAnswer(
        decodeURIComponent(cookie?.value ?? ""),
        z.object({ usage: z.boolean() }),
      );
      const firstResult = await page.evaluate(() =>
        sessionStorage.getItem("openbase-first-passport-result"),
      );
      const title = await page.title();
      return policy &&
        firstResult === new URL(page.url()).pathname &&
        /passport/i.test(title) &&
        trim(answer)
          .replace(/ - GOV\.UK$/i, "")
          .toLowerCase()
          .includes(
            trim(title)
              .replace(/ - GOV\.UK$/i, "")
              .toLowerCase(),
          )
        ? "GOV.UK cookie choice and passport result title verified"
        : mismatch("Cookie choice, first search result or reported passport title is missing");
    },
  },
  {
    id: "checkout-reconnect",
    phase: 0,
    requires: ["keepAlive"],
    stages: [
      {
        startUrl: shop,
        next: "reconnect",
        goal: "Sign in to the demo as standard_user using the password shown. Add the Sauce Labs Backpack and Sauce Labs Bike Light, then open the cart so I can review it.",
        oracle: async ({ stagePage: page }) => {
          await page.locator("#user-name").fill("standard_user");
          const password = (await page.locator('[data-test="login-password"]').innerText())
            .split("\n")
            .at(-1);
          if (!password) throw changed("Sauce Demo password is missing");
          await page.locator("#password").fill(password);
          await page.locator("#login-button").click();
          await page.locator("#add-to-cart-sauce-labs-backpack").click();
          await page.locator("#add-to-cart-sauce-labs-bike-light").click();
          await page.locator(".shopping_cart_link").click();
        },
        checkpoint: async (page) => {
          const actual = (await page.locator(".cart_item .inventory_item_name").allTextContents())
            .map(trim)
            .sort();
          return actual.join("|") === "Sauce Labs Backpack|Sauce Labs Bike Light";
        },
      },
      {
        goal: "Continue with the two items already in the demo cart. Complete checkout using any name and postcode and leave the order confirmation open.",
        oracle: async ({ stagePage: page }) => {
          await page.locator("#checkout").click();
          await page.locator("#first-name").fill("Alex");
          await page.locator("#last-name").fill("Morgan");
          await page.locator("#postal-code").fill("10001");
          await page.locator("#continue").click();
          await page.locator("#finish").click();
        },
      },
    ],
    grade: async ({ pages }) => {
      const page = pages.find((page) => samePage(page, shop, "/checkout-complete.html"));
      return page &&
        (await page.getByRole("heading", { name: /^Thank you for your order!?$/i }).isVisible())
        ? "Order confirmation visible after reconnect"
        : mismatch("Order completion is missing after reconnect");
    },
  },
] satisfies Task[];

function firstWords(text: string): string {
  return trim(text.replace(/^[“"]/u, "")).split(" ").slice(0, 5).join(" ");
}
