// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// One stylesheet for both components. Colours are CSS custom properties, so
// a host app themes the element from outside:
//   openbase-browser { --ob-accent: #2f6df6; }
// No web fonts are loaded: --ob-font falls back to the host's sans.

export const css = `
:host {
  --ob-font: Geist, "Instrument Sans", ui-sans-serif, system-ui, sans-serif;
  --ob-mono: "Geist Mono", ui-monospace, SFMono-Regular, Menlo, monospace;
  --ob-bg: #f6f6f4;
  --ob-surface: #ecece9;
  --ob-raised: #e2e2de;
  --ob-text: #1c1c1a;
  --ob-muted: #6b6b66;
  --ob-hairline: rgba(0, 0, 0, 0.08);
  --ob-accent: #2f6df6;
  --ob-accent-text: #ffffff;
  --ob-warn: #f3e3b5;
  --ob-warn-text: #5a4405;
  --ob-danger: #f4d4d0;
  --ob-danger-text: #6d1d14;
  --ob-human: #e4ecfd;
  --ob-cursor: #2f6df6;
  --ob-radius: 8px;
  display: block;
  position: relative;
  min-height: 240px;
  font: 13px/1.4 var(--ob-font);
  color: var(--ob-text);
  background: var(--ob-bg);
  border-radius: var(--ob-radius);
  overflow: hidden;
  min-width: 0;
}
:host([theme="dark"]) {
  --ob-bg: #161615;
  --ob-surface: #1f1f1d;
  --ob-raised: #2a2a27;
  --ob-text: #ececea;
  --ob-muted: #9a9a94;
  --ob-hairline: rgba(255, 255, 255, 0.08);
  --ob-accent: #5b8cff;
  --ob-warn: #3b3214;
  --ob-warn-text: #f1dc9c;
  --ob-danger: #3d1d1a;
  --ob-danger-text: #f3b9b1;
  --ob-human: #1d2a45;
  --ob-cursor: #7aa3ff;
}
@media (prefers-color-scheme: dark) {
  :host([theme="auto"]) {
    --ob-bg: #161615;
    --ob-surface: #1f1f1d;
    --ob-raised: #2a2a27;
    --ob-text: #ececea;
    --ob-muted: #9a9a94;
    --ob-hairline: rgba(255, 255, 255, 0.08);
    --ob-accent: #5b8cff;
    --ob-warn: #3b3214;
    --ob-warn-text: #f1dc9c;
    --ob-danger: #3d1d1a;
    --ob-danger-text: #f3b9b1;
    --ob-human: #1d2a45;
    --ob-cursor: #7aa3ff;
  }
}
* { box-sizing: border-box; }
[hidden] { display: none !important; }
.root { display: flex; flex-direction: column; height: 100%; min-height: inherit; }
.bar { display: flex; align-items: center; gap: 8px; padding: 6px 8px; background: var(--ob-surface); min-width: 0; }
.tabs { display: flex; gap: 2px; min-width: 0; overflow: hidden; flex: 0 1 auto; }
.tab { all: unset; cursor: default; max-width: 160px; padding: 3px 8px; border-radius: 6px; color: var(--ob-muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.tab[aria-selected="true"] { background: var(--ob-raised); color: var(--ob-text); }
.tab .owner { margin-left: 6px; padding: 0 6px; border-radius: 999px; background: var(--ob-raised); color: var(--ob-muted); font-size: 11px; }
.tab[aria-selected="true"] .owner { background: var(--ob-surface); }
.tab .owner[data-owner="human"] { background: var(--ob-human); color: var(--ob-text); }
.where { flex: 1 1 auto; min-width: 0; display: flex; gap: 8px; align-items: baseline; }
.url { font-family: var(--ob-mono); font-size: 12px; color: var(--ob-text); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.title { color: var(--ob-muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.chip { flex: none; padding: 2px 8px; border-radius: 999px; background: var(--ob-raised); color: var(--ob-muted); font-size: 12px; }
.chip[data-holder="human"] { background: var(--ob-human); color: var(--ob-text); }
.chip[data-state="ended"] { background: var(--ob-danger); color: var(--ob-danger-text); }
button.act { all: unset; flex: none; cursor: pointer; padding: 4px 10px; border-radius: 6px; background: var(--ob-accent); color: var(--ob-accent-text); font-weight: 500; }
button.act:hover, button.act:focus-visible { filter: brightness(1.08); }
button.act.quiet { background: var(--ob-raised); color: var(--ob-text); }
button.act[disabled] { opacity: 0.5; cursor: default; }
.main { flex: 1 1 auto; display: flex; min-height: 0; }
.stage { position: relative; flex: 1 1 auto; min-width: 0; background: var(--ob-bg); outline: none; }
.stage img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: contain; user-select: none; -webkit-user-drag: none; }
.stage[data-input="true"] { cursor: default; background: var(--ob-human); }
.stage[data-pointing="true"] { cursor: crosshair; }
.pick { position: absolute; background: var(--ob-cursor); opacity: 0.22; border-radius: 2px; }
.pick[data-kind="point"] { width: 14px; height: 14px; margin: -7px 0 0 -7px; border-radius: 50%; opacity: 0.45; }
.note { position: absolute; left: 8px; right: 8px; bottom: 8px; display: flex; gap: 6px; padding: 6px; border-radius: 6px; background: var(--ob-surface); }
.note input { all: unset; flex: 1 1 auto; min-width: 0; padding: 4px 8px; border-radius: 6px; background: var(--ob-raised); color: var(--ob-text); font: inherit; }
.note input::placeholder { color: var(--ob-muted); font: inherit; }
.note input:focus { background: var(--ob-bg); }
.empty { position: absolute; inset: 0; display: grid; place-items: center; color: var(--ob-muted); }
.overlay { position: absolute; inset: 0; pointer-events: none; overflow: hidden; }
.cursor { position: absolute; left: 0; top: 0; width: 18px; height: 18px; transform: translate(-2px, -2px); transition: left 140ms ease-out, top 140ms ease-out; color: var(--ob-cursor); }
.cursor[hidden] { display: none; }
.cursor.down svg { transform: scale(0.86); }
.ripple { position: absolute; width: 28px; height: 28px; margin: -14px 0 0 -14px; border-radius: 50%; background: var(--ob-cursor); opacity: 0.35; animation: ob-ripple 600ms ease-out forwards; }
@keyframes ob-ripple { from { transform: scale(0.3); opacity: 0.45; } to { transform: scale(1.6); opacity: 0; } }
@media (prefers-reduced-motion: reduce) { .cursor { transition: none; } .ripple { animation-duration: 1ms; } }
.banners { position: absolute; left: 8px; right: 8px; top: 8px; display: flex; flex-direction: column; gap: 6px; pointer-events: none; }
.banner { align-self: center; max-width: 100%; padding: 6px 10px; border-radius: 6px; background: var(--ob-warn); color: var(--ob-warn-text); pointer-events: auto; }
.banner[data-kind="ended"], .banner[data-kind="failed"] { background: var(--ob-danger); color: var(--ob-danger-text); }
.banner[data-kind="control"] { background: var(--ob-human); color: var(--ob-text); }
.passkey { align-self: center; width: min(360px, 100%); padding: 12px; border-radius: 8px; background: var(--ob-surface); color: var(--ob-text); pointer-events: auto; display: flex; flex-direction: column; gap: 8px; }
.passkey strong { font-weight: 600; }
.passkey dl { margin: 0; display: grid; grid-template-columns: auto 1fr; gap: 2px 10px; }
.passkey dt { color: var(--ob-muted); }
.passkey dd { margin: 0; font-family: var(--ob-mono); font-size: 12px; word-break: break-all; }
.passkey .note { margin: 0; color: var(--ob-muted); }
.passkey .row { display: flex; gap: 6px; align-items: center; }
.passkey .count { margin-left: auto; color: var(--ob-muted); font-size: 12px; }
.passkey .status { margin: 0; color: var(--ob-muted); }
.passkey .status:empty { display: none; }
.steps { flex: 0 0 240px; margin: 0; padding: 6px; list-style: none; overflow: auto; background: var(--ob-surface); }
.steps[hidden] { display: none; }
.step { display: grid; grid-template-columns: 1fr auto; gap: 0 6px; padding: 5px 6px; border-radius: 6px; }
.step + .step { margin-top: 2px; }
.step .tool { font-weight: 500; }
.step .args { grid-column: 1 / -1; color: var(--ob-muted); font-family: var(--ob-mono); font-size: 11px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.step .ms { color: var(--ob-muted); font-size: 11px; }
.step[data-state="running"] { background: var(--ob-raised); }
.step[data-state="failed"] .tool { color: var(--ob-danger-text); }
.connect-head { padding: 10px 12px; display: flex; gap: 10px; align-items: center; background: var(--ob-surface); }
.connect-head .what { flex: 1 1 auto; min-width: 0; }
.connect-head .what strong { display: block; font-weight: 600; }
.connect-head .what span { color: var(--ob-muted); }
.connect-body { flex: 1 1 auto; display: flex; min-height: 0; }
.connect-body openbase-browser { flex: 1 1 auto; border-radius: 0; }
.status { color: var(--ob-muted); }
.status[data-kind="failed"] { color: var(--ob-danger-text); }
`;
