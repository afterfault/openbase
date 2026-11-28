// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// X11 scene helpers: a private Xvfb display, kitty and Chromium windows on it,
// xdotool input and an ffmpeg x11grab recording. Every process started here is
// tracked and killed by stopAll().
import { spawn, spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { sleep } from "./lib.mjs";

const procs = [];
const here = new URL(".", import.meta.url).pathname;

function track(cmd, args, opts = {}) {
  const p = spawn(cmd, args, { stdio: opts.stdio ?? "ignore", env: { ...process.env, ...opts.env }, detached: true });
  procs.push(p);
  p.on("error", (err) => console.error(`${cmd}: ${err.message}`));
  return p;
}

export async function startX(display, width, height) {
  const p = track("Xvfb", [`:${display}`, "-screen", "0", `${width}x${height}x24`, "-nolisten", "tcp", "-ac", "+extension", "GLX"]);
  for (let i = 0; i < 50; i++) {
    if (existsSync(`/tmp/.X11-unix/X${display}`)) break;
    await sleep(100);
  }
  process.env.DISPLAY = `:${display}`;
  // A flat background in the dashboard's colour behind every window.
  spawnSync("xsetroot", ["-solid", "#f5f4f0"], { env: process.env });
  return p;
}

// kitty opens a terminal running cmd (argv) at a place on the display.
export async function kitty(cmd, { x = 0, y = 0, width, height, fontSize = 13, env = {}, title = "demo" } = {}) {
  const args = ["--config", here + "kitty.conf", "-o", `font_size=${fontSize}`, "-o", `initial_window_width=${width}`, "-o", `initial_window_height=${height}`, "--title", title, "--class", title, ...cmd];
  const p = track("kitty", args, { env: { KITTY_DISABLE_WAYLAND: "1", LIBGL_ALWAYS_SOFTWARE: "1", ...env } });
  await waitWindow(title);
  xdo(["search", "--class", title, "windowmove", "--sync", String(x), String(y)]);
  return p;
}

export async function waitWindow(cls, ms = 15000) {
  for (let t = 0; t < ms; t += 200) {
    const r = spawnSync("xdotool", ["search", "--onlyvisible", "--class", cls], { env: process.env, encoding: "utf8" });
    if (r.stdout.trim()) return r.stdout.trim().split("\n")[0];
    await sleep(200);
  }
  throw new Error(`window ${cls} did not appear`);
}

export function xdo(args) {
  return spawnSync("xdotool", args, { env: process.env, encoding: "utf8" }).stdout;
}

// typeText types into the focused window like a person: steady, not instant.
export async function typeText(text, delayMs = 45) {
  xdo(["type", "--delay", String(delayMs), text]);
}

// record captures a region of the display to a lossless-ish MP4 until stop().
export function record(file, { x = 0, y = 0, width, height, fps = 30 }) {
  const p = spawn("ffmpeg", ["-y", "-loglevel", "error", "-f", "x11grab", "-draw_mouse", "0", "-framerate", String(fps), "-video_size", `${width}x${height}`, "-i", `${process.env.DISPLAY}+${x},${y}`,
    "-c:v", "libx264", "-preset", "veryfast", "-crf", "12", "-pix_fmt", "yuv444p", file], { stdio: ["pipe", "ignore", "inherit"], detached: true });
  procs.push(p);
  return async () => {
    p.stdin.write("q");
    p.stdin.end();
    await new Promise((r) => p.on("exit", r));
  };
}

// grab saves one frame of a region as PNG.
export function grab(file, { x = 0, y = 0, width, height }) {
  const r = spawnSync("ffmpeg", ["-y", "-loglevel", "error", "-f", "x11grab", "-video_size", `${width}x${height}`, "-i", `${process.env.DISPLAY}+${x},${y}`, "-frames:v", "1", file], { encoding: "utf8" });
  if (r.status !== 0) throw new Error(`grab ${file}: ${r.stderr}`);
}

export async function stopAll() {
  for (const p of procs.reverse()) {
    if (p.exitCode !== null) continue;
    try {
      process.kill(-p.pid, "SIGTERM");
    } catch {}
  }
  await sleep(300);
  for (const p of procs) {
    if (p.exitCode !== null) continue;
    try {
      process.kill(-p.pid, "SIGKILL");
    } catch {}
  }
  procs.length = 0;
}
