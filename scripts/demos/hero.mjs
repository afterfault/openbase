// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// hero.mjs: the README hero clip. agent.mjs (left, in kitty) creates a session
// with the Browserbase SDK and drives books.toscrape.com; the dashboard
// (right) picks the session up and shows its live view.
import { followSession, splitScene } from "./scene.mjs";

const out = process.argv[2] ?? "out";
await splitScene({ name: "hero", script: "agent.mjs", display: Number(process.env.DEMOS_DISPLAY ?? 186), out, right: followSession, tailMs: 1800 });
