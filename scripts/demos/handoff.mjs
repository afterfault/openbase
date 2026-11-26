// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// handoff.mjs: the human-handoff clip. handoff-flow.mjs (left) hands the browser
// over; on the right, a person (played by this script through the real
// handoff page and its live view) signs in, writes a note and presses Done.
import { sleep } from "./lib.mjs";
import { splitScene } from "./scene.mjs";

const out = process.argv[2] ?? "out";
process.env.DEMOS_RELEASE_AFTER_MS ??= "6000";
await splitScene({
  name: "handoff", script: "handoff-flow.mjs", display: Number(process.env.DEMOS_DISPLAY ?? 189), out, tailMs: 3500, signedIn: false,
  startUrl: null,
  right: async ({ open, files, wait }) => {
    const link = await wait(files.handoff, "the handoff link");
    await sleep(1500);
    const page = await open(link);
    const screen = page.frameLocator("#view").locator("#screen");
    await screen.waitFor({ state: "visible", timeout: 20000 });
    await sleep(2500);
    // Focus the page in the live view, then use the keyboard like a person:
    // Tab past the header link to the username field.
    const box = await screen.boundingBox();
    await page.mouse.click(box.x + box.width / 2, box.y + box.height - 20);
    await sleep(500);
    await page.keyboard.press("Tab");
    await sleep(250);
    await page.keyboard.press("Tab");
    await sleep(500);
    await page.keyboard.type("Ada Lovelace", { delay: 90 });
    await sleep(400);
    await page.keyboard.press("Tab");
    await page.keyboard.type("correct horse battery", { delay: 60 });
    await sleep(500);
    await page.keyboard.press("Enter");
    await sleep(2500);
    await page.click("#note");
    await page.keyboard.type("Signed in. Carry on.", { delay: 70 });
    await sleep(700);
    await page.click("#finish");
  },
});
