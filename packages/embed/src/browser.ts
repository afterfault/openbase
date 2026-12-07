// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

import { connect, type Connection } from "./client";
import type { Holder, OpenBaseEvent } from "./events";
import { answerPasskey, type PasskeyRequest } from "./passkey";
import { css } from "./style";

/** Where the viewer token points: the server, session and token. */
export interface Viewer {
  base: string;
  sessionId: string;
  token: string;
}

export function parseViewerURL(link: string): Viewer {
  const u = new URL(link);
  const m = u.pathname.match(/^(.*)\/live\/([^/]+)\/?$/);
  const token = u.searchParams.get("live") ?? u.searchParams.get("token") ?? "";
  if (!m || !token) throw new Error("viewer-url must be the viewerUrl of an embed token");
  return { base: u.origin + m[1], sessionId: decodeURIComponent(m[2]), token };
}

interface Tab {
  id: string;
  url: string;
  title: string;
  /** "human", "agent:<name>", or undefined for an unowned tab. */
  owner?: string;
  private?: boolean;
}

/** What a person pointed at: a point, or a box when width and height are set, in page CSS pixels. */
export interface PointedRegion {
  x: number;
  y: number;
  width?: number;
  height?: number;
}

/** Who owns a tab, for people: "You" for the person, the agent's name otherwise. */
export function ownerLabel(owner: string | undefined): string {
  if (!owner) return "";
  if (owner === "human") return "You";
  return owner.startsWith("agent:") ? owner.slice(6) : owner;
}

interface Meta {
  deviceWidth: number;
  deviceHeight: number;
  offsetTop?: number;
}

const CURSOR_SVG =
  '<svg viewBox="0 0 18 18" width="18" height="18" aria-hidden="true"><path d="M2 1.5v13.2l3.6-3.3 2.4 5.3 2.3-1-2.4-5.2h4.9z" fill="currentColor"/></svg>';

const el = <K extends keyof HTMLElementTagNameMap>(tag: K, cls?: string, text?: string): HTMLElementTagNameMap[K] => {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
};

const BUTTONS = ["left", "middle", "right"];
const modifiers = (e: MouseEvent | KeyboardEvent) => (e.altKey ? 1 : 0) | (e.ctrlKey ? 2 : 0) | (e.metaKey ? 4 : 0) | (e.shiftKey ? 8 : 0);

function argText(args: Record<string, unknown>): string {
  return Object.entries(args)
    .map(([k, v]) => k + "=" + (typeof v === "string" ? v : JSON.stringify(v)))
    .join(" ");
}

/**
 * <openbase-browser viewer-url="…" [events-url="…"] [control] [steps]
 *   [theme="light|dark|auto"] [person="Ana"]>
 *
 * Shows a session's live screencast with the agent's cursor, a top bar
 * (tabs, URL, title, who is in control) and banners for held actions,
 * dialogs and the session ending. With a control token (and the control
 * attribute) the person can take control, use the page, and give it back.
 *
 * Events: "openbase-event" (detail: the activity event), "openbase-state"
 * (detail: {state}), "openbase-control" (detail: {holder, by}), "openbase-annotation"
 * (detail: the stored annotation).
 *
 * Tabs can be owned (docs/tab-ownership.md): each tab shows its owner, the
 * person can take a tab or release it, and types into a tab they own without
 * pausing the agents in other tabs. Point mode lets the person click an
 * element or drag a box, add a note, and send it to the agents.
 */
interface PasskeyCard {
  req: PasskeyRequest;
  box: HTMLElement;
  count: HTMLElement;
  status: HTMLElement;
  yes: HTMLButtonElement;
  no: HTMLButtonElement;
  busy: boolean;
  loaded?: Promise<PasskeyRequest | null>;
}

async function problemText(res: Response): Promise<string> {
  try {
    const p = (await res.json()) as { message?: string; error?: string };
    return p.message ?? p.error ?? "HTTP " + res.status;
  } catch {
    return "HTTP " + res.status;
  }
}

export class OpenBaseBrowser extends HTMLElement {
  static observedAttributes = ["viewer-url", "events-url", "steps", "control", "theme"];

  connection?: Connection;
  holder: Holder = "agent";
  holderBy = "";
  meta?: Meta;
  readonly tabs = new Map<string, Tab>();
  activeTab = "";

  private viewer?: Viewer;
  private ws?: WebSocket;
  private wsTab = "";
  private wsSeq = 0;
  private ended = false;
  private poll?: ReturnType<typeof setInterval>;
  private tick?: ReturnType<typeof setInterval>;
  private expiresAt = 0;
  private lastMove = 0;
  private readonly banners = new Map<string, HTMLElement>();
  private readonly steps = new Map<string, HTMLElement>();
  private readonly passkeys = new Map<string, PasskeyCard>();

  private readonly root: ShadowRoot;
  private readonly tabsEl: HTMLElement;
  private readonly urlEl: HTMLElement;
  private readonly titleEl: HTMLElement;
  private readonly chip: HTMLElement;
  private readonly button: HTMLButtonElement;
  private readonly tabButton: HTMLButtonElement;
  private readonly pointButton: HTMLButtonElement;
  private readonly box: HTMLElement;
  private readonly noteForm: HTMLFormElement;
  private readonly noteInput: HTMLInputElement;
  /** Point mode: the stage takes clicks and drags as annotations. */
  pointing = false;
  private dragFrom?: { x: number; y: number };
  /** The server has tab ownership (its /tabs answered). */
  private ownership = false;
  private region?: PointedRegion;
  readonly stage: HTMLElement;
  private readonly img: HTMLImageElement;
  private readonly empty: HTMLElement;
  readonly cursor: HTMLElement;
  private readonly overlay: HTMLElement;
  private readonly bannerBox: HTMLElement;
  private readonly stepList: HTMLOListElement;

  constructor() {
    super();
    this.root = this.attachShadow({ mode: "open" });
    const style = el("style");
    style.textContent = css;
    const wrap = el("div", "root");
    const bar = el("div", "bar");
    this.tabsEl = el("div", "tabs");
    this.tabsEl.setAttribute("role", "tablist");
    const where = el("div", "where");
    this.urlEl = el("span", "url");
    this.titleEl = el("span", "title");
    where.append(this.urlEl, this.titleEl);
    this.chip = el("span", "chip", "Agent in control");
    this.chip.dataset.holder = "agent";
    this.button = el("button", "act", "Take control");
    this.button.type = "button";
    this.button.hidden = true;
    this.button.addEventListener("click", () => void this.toggleControl());
    this.tabButton = el("button", "act quiet", "Take tab");
    this.tabButton.type = "button";
    this.tabButton.hidden = true;
    this.tabButton.addEventListener("click", () => void this.toggleTab());
    this.pointButton = el("button", "act quiet", "Point");
    this.pointButton.type = "button";
    this.pointButton.hidden = true;
    this.pointButton.title = "Click an element or drag a box to show it to the agent";
    this.pointButton.setAttribute("aria-pressed", "false");
    this.pointButton.addEventListener("click", () => this.setPointing(!this.pointing));
    this.tabButton.classList.add("own");
    this.pointButton.classList.add("point");
    bar.append(this.tabsEl, where, this.chip, this.button, this.tabButton, this.pointButton);
    const main = el("div", "main");
    this.stage = el("div", "stage");
    this.stage.tabIndex = 0;
    this.img = el("img");
    this.img.alt = "";
    this.img.hidden = true;
    this.empty = el("div", "empty", "Connecting");
    this.overlay = el("div", "overlay");
    this.cursor = el("div", "cursor");
    this.cursor.innerHTML = CURSOR_SVG;
    this.cursor.hidden = true;
    this.box = el("div", "pick");
    this.box.hidden = true;
    this.overlay.append(this.cursor, this.box);
    this.noteForm = el("form", "note");
    this.noteForm.hidden = true;
    this.noteInput = el("input");
    this.noteInput.type = "text";
    this.noteInput.maxLength = 2000;
    this.noteInput.placeholder = "Add a note for the agent (optional)";
    this.noteInput.setAttribute("aria-label", "Note for the agent");
    const send = el("button", "act", "Send");
    send.type = "submit";
    const cancel = el("button", "act quiet", "Cancel");
    cancel.type = "button";
    cancel.addEventListener("click", () => this.clearRegion());
    this.noteForm.append(this.noteInput, send, cancel);
    this.noteForm.addEventListener("submit", (e) => {
      e.preventDefault();
      const region = this.region;
      if (region) void this.annotate(region, this.noteInput.value);
      this.clearRegion();
    });
    this.bannerBox = el("div", "banners");
    this.bannerBox.setAttribute("role", "status");
    this.stage.append(this.img, this.empty, this.overlay, this.bannerBox, this.noteForm);
    this.stepList = el("ol", "steps");
    this.stepList.hidden = true;
    this.stepList.setAttribute("aria-label", "Agent steps");
    main.append(this.stage, this.stepList);
    wrap.append(bar, main);
    this.root.append(style, wrap);
    this.bindInput();
  }

  connectedCallback(): void {
    this.start();
  }

  disconnectedCallback(): void {
    this.stop();
  }

  attributeChangedCallback(name: string, old: string | null, value: string | null): void {
    if (old === value) return;
    if (name === "steps") this.stepList.hidden = value === null;
    else if (name === "control") this.renderControl();
    else if ((name === "viewer-url" || name === "events-url") && this.isConnected) {
      this.stop();
      this.start();
    }
  }

  /** The server, session and current token, once viewer-url is set. */
  get session(): Viewer | undefined {
    return this.viewer;
  }

  get canControl(): boolean {
    return this.hasAttribute("control");
  }

  /** Whether the person's input goes to the page now. */
  get inputOn(): boolean {
    if (!this.canControl || this.ended || this.pointing) return false;
    return this.holder === "human" || this.tabs.get(this.activeTab)?.owner === "human";
  }

  private start(): void {
    const link = this.getAttribute("viewer-url");
    if (!link) return;
    try {
      this.viewer = parseViewerURL(link);
    } catch (err) {
      this.showEmpty(String((err as Error).message));
      return;
    }
    this.ended = false;
    const v = this.viewer;
    const events = this.getAttribute("events-url") ?? v.base + "/v1/x/sessions/" + encodeURIComponent(v.sessionId) + "/events";
    // The token is read on each reconnect, so a renewed one is used.
    const conn = connect(events, () => v.token);
    this.connection = conn;
    conn.on("*", (e) => this.onEvent(e));
    conn.onState((state) => {
      this.dispatchEvent(new CustomEvent("openbase-state", { detail: { state } }));
      if (state === "revoked") this.end("This link has ended");
      else if (state === "unauthorized") this.end("This link does not work any more");
    });
    void this.refreshPages();
    void this.readControl();
    this.poll = setInterval(() => void this.refreshPages(), 10000);
    this.tick = setInterval(() => {
      this.renderExpiry();
      this.renderPasskeys();
    }, 1000);
  }

  private stop(): void {
    this.connection?.close();
    this.connection = undefined;
    this.closeSocket();
    clearInterval(this.poll);
    clearInterval(this.tick);
  }

  private url(path: string): string {
    const v = this.viewer as Viewer;
    return v.base + "/live/" + encodeURIComponent(v.sessionId) + path;
  }

  /** The current token, sent in a header to keep it out of URLs. */
  private auth(): Record<string, string> {
    return { "X-OpenBase-Embed-Token": (this.viewer as Viewer).token };
  }

  private renew(res: Response): void {
    const t = res.headers.get("X-OpenBase-Live");
    if (t && this.viewer) this.viewer.token = t;
  }

  private async refreshPages(): Promise<void> {
    if (!this.viewer || this.ended) return;
    try {
      const res = await fetch(this.url("/pages"), { headers: this.auth(), cache: "no-store" });
      if (res.status === 401 || res.status === 403) return;
      if (!res.ok) return;
      this.renew(res);
      const pages = (await res.json()) as Tab[];
      const seen = new Set<string>();
      for (const p of pages) {
        seen.add(p.id);
        this.tabs.set(p.id, { ...this.tabs.get(p.id), id: p.id, url: p.url, title: p.title });
      }
      for (const id of [...this.tabs.keys()]) if (!seen.has(id)) this.tabs.delete(id);
      if (!this.tabs.has(this.activeTab) && pages[0]) this.activeTab = pages[0].id;
      this.renderTabs();
      this.watchTab();
      void this.refreshOwners();
    } catch {
      // The next poll tries again.
    }
  }

  /** Reads who owns each tab. A server without tab ownership answers 404, and nothing changes. */
  private async refreshOwners(): Promise<void> {
    if (!this.viewer || this.ended) return;
    try {
      const res = await fetch(this.url("/tabs"), { headers: this.auth(), cache: "no-store" });
      if (!res.ok) return;
      const body = (await res.json()) as { tabs?: { pageId: string; owner?: string; private?: boolean }[] };
      this.ownership = true;
      for (const o of body.tabs ?? []) {
        const t = this.tabs.get(o.pageId);
        if (!t) continue;
        t.owner = o.owner || undefined;
        t.private = o.private || undefined;
      }
      this.renderTabs();
    } catch {
      // The next poll tries again.
    }
  }

  /** Takes the active tab for the person, or releases it when they own it. */
  async toggleTab(): Promise<boolean> {
    const t = this.tabs.get(this.activeTab);
    if (!t) return false;
    return this.setTabOwner(t.id, t.owner === "human" ? "" : "human");
  }

  /**
   * Sets a tab's owner: "human" takes it for the person, "" releases it, and
   * "agent:<name>" gives it to an agent. The person can always take a tab.
   */
  async setTabOwner(pageId: string, owner: string): Promise<boolean> {
    if (!this.viewer || !this.canControl) return false;
    this.tabButton.disabled = true;
    try {
      const res = await fetch(this.url("/tabs/" + encodeURIComponent(pageId) + "/owner"), {
        method: "POST",
        headers: { ...this.auth(), "Content-Type": "application/json" },
        body: JSON.stringify({ owner, by: this.getAttribute("person") ?? undefined }),
      });
      if (!res.ok) return false;
      const o = (await res.json()) as { owner?: string; private?: boolean };
      const t = this.tabs.get(pageId);
      if (t) {
        t.owner = o.owner || undefined;
        t.private = o.private || undefined;
      }
      this.ownership = true;
      this.renderTabs();
      if (t?.owner === "human" && pageId === this.activeTab) this.stage.focus();
      return true;
    } catch {
      return false;
    } finally {
      this.tabButton.disabled = false;
    }
  }

  /** Turns point mode on or off. */
  setPointing(on: boolean): void {
    this.pointing = on && this.canControl && !this.ended;
    if (!this.pointing) this.clearRegion();
    this.renderControl();
  }

  private clearRegion(): void {
    this.region = undefined;
    this.dragFrom = undefined;
    this.box.hidden = true;
    this.noteForm.hidden = true;
    this.noteInput.value = "";
  }

  /** Draws the pointed region over the screencast. */
  private drawRegion(r: PointedRegion): void {
    const a = this.pagePoint(r.x, r.y);
    const b = this.pagePoint(r.x + (r.width ?? 0), r.y + (r.height ?? 0));
    if (!a || !b) return;
    const point = !r.width || !r.height;
    this.box.hidden = false;
    this.box.dataset.kind = point ? "point" : "box";
    this.box.style.left = a.left + "px";
    this.box.style.top = a.top + "px";
    this.box.style.width = point ? "" : b.left - a.left + "px";
    this.box.style.height = point ? "" : b.top - a.top + "px";
  }

  /**
   * Sends what the person pointed at in the active tab to the agents, with
   * an optional note. Resolves the stored annotation, or undefined.
   */
  async annotate(region: PointedRegion, note = ""): Promise<Record<string, unknown> | undefined> {
    if (!this.viewer || !this.canControl || !this.activeTab) return undefined;
    try {
      const res = await fetch(this.url("/annotations"), {
        method: "POST",
        headers: { ...this.auth(), "Content-Type": "application/json" },
        body: JSON.stringify({ pageId: this.activeTab, ...region, note, by: this.getAttribute("person") ?? undefined }),
      });
      if (!res.ok) {
        this.flash("annotate", "failed", "Could not send that to the agent");
        return undefined;
      }
      const a = (await res.json()) as Record<string, unknown>;
      this.flash("annotate", "control", "Sent to the agent");
      this.dispatchEvent(new CustomEvent("openbase-annotation", { detail: a }));
      return a;
    } catch {
      this.flash("annotate", "failed", "Could not send that to the agent");
      return undefined;
    }
  }

  private flash(key: string, kind: string, text: string): void {
    this.banner(key, kind, text);
    setTimeout(() => this.clearBanner(key), 2500);
  }

  private async readControl(): Promise<void> {
    if (!this.viewer) return;
    try {
      const res = await fetch(this.url("/control"), { headers: this.auth(), cache: "no-store" });
      if (!res.ok) return;
      const c = (await res.json()) as { holder: Holder; by?: string };
      this.setHolder(c.holder, c.by ?? "");
    } catch {
      // Events bring the next change.
    }
  }

  /** Takes control for the person, or gives it back to the agent. */
  async toggleControl(): Promise<void> {
    await this.setControl(this.holder === "human" ? "agent" : "human");
  }

  async setControl(holder: Holder): Promise<boolean> {
    if (!this.viewer || !this.canControl) return false;
    this.button.disabled = true;
    try {
      const res = await fetch(this.url("/control"), {
        method: "POST",
        headers: { ...this.auth(), "Content-Type": "application/json" },
        body: JSON.stringify({ holder, by: this.getAttribute("person") ?? undefined }),
      });
      if (!res.ok) return false;
      const c = (await res.json()) as { holder: Holder; by?: string };
      this.setHolder(c.holder, c.by ?? "");
      if (c.holder === "human") this.stage.focus();
      return true;
    } catch {
      return false;
    } finally {
      this.button.disabled = false;
    }
  }

  private setHolder(holder: Holder, by: string): void {
    const changed = holder !== this.holder || by !== this.holderBy;
    this.holder = holder;
    this.holderBy = by;
    this.renderControl();
    if (changed) this.dispatchEvent(new CustomEvent("openbase-control", { detail: { holder, by } }));
    if (this.inputOn) void this.loadPasskeys();
    else this.clearPasskeys();
  }

  private renderControl(): void {
    const human = this.holder === "human";
    this.chip.dataset.holder = this.holder;
    this.chip.textContent = this.ended ? "Ended" : human ? (this.holderBy && this.holderBy !== "viewer" ? this.holderBy + " in control" : "You are in control") : "Agent in control";
    this.button.hidden = !this.canControl || this.ended;
    this.button.textContent = human ? "Give back" : "Take control";
    this.button.classList.toggle("quiet", human);
    const tab = this.tabs.get(this.activeTab);
    const owned = [...this.tabs.values()].some((t) => t.owner);
    this.tabButton.hidden = !this.canControl || this.ended || !tab || (!owned && !this.ownership);
    this.tabButton.textContent = tab?.owner === "human" ? "Release tab" : "Take tab";
    this.pointButton.hidden = !this.canControl || this.ended;
    this.pointButton.setAttribute("aria-pressed", String(this.pointing));
    this.pointButton.classList.toggle("quiet", !this.pointing);
    this.stage.dataset.input = String(this.inputOn);
    this.stage.dataset.pointing = String(this.pointing);
    if (human && !this.ended) this.banner("control", "control", "The agent is paused while you are in control. Give back when you are done.");
    else this.clearBanner("control");
  }

  /** Handles one activity event; exposed for hosts that bring their own stream. */
  onEvent(e: OpenBaseEvent): void {
    // Tabs are keyed by the live view's page id; events name it as pageId.
    const page = ("tab" in e.data ? (e.data.pageId ?? e.data.tab) : "") ?? "";
    switch (e.type) {
      case "pointer":
        if (!page || page === this.activeTab) this.pointer(e.data.action, e.data.x, e.data.y);
        break;
      case "navigation":
      case "tab.opened":
        this.tabs.set(page, { ...this.tabs.get(page), id: page, url: e.data.url, title: e.data.title });
        if (!this.activeTab) this.activeTab = page;
        this.renderTabs();
        break;
      case "tab.activated":
        this.tabs.set(page, { ...this.tabs.get(page), id: page, url: e.data.url, title: e.data.title });
        this.activeTab = page;
        this.renderTabs();
        this.watchTab();
        break;
      case "tab.closed":
        this.tabs.delete(page);
        if (this.activeTab === page) this.activeTab = this.tabs.keys().next().value ?? "";
        this.renderTabs();
        this.watchTab();
        break;
      case "dialog.opened":
        this.banner("dialog:" + e.data.tab, "dialog", "The page opened a " + e.data.kind + ": " + e.data.message);
        break;
      case "dialog.closed":
        this.clearBanner("dialog:" + e.data.tab);
        break;
      case "hold.pending":
        this.banner("hold:" + e.data.actionId, "hold", "Held for approval: " + e.data.summary);
        break;
      case "hold.resolved":
        this.clearBanner("hold:" + e.data.actionId);
        break;
      case "control.changed":
        this.setHolder(e.data.holder, e.data.by ?? "");
        break;
      case "tab.owner": {
        const t = this.tabs.get(e.data.pageId);
        if (t) {
          t.owner = e.data.owner || undefined;
          t.private = e.data.private || undefined;
        }
        this.ownership = true;
        this.renderTabs();
        break;
      }
      case "session.expiring":
        this.expiresAt = Date.now() + e.data.expiresInMs;
        this.renderExpiry();
        break;
      case "session.ended":
        this.end("The session has ended");
        break;
      case "step.started":
      case "step.finished":
        this.step(e);
        break;
      case "passkey.requested":
        if (this.inputOn) this.showPasskey(e.data);
        break;
      case "passkey.ended":
        this.endPasskey(e.data.requestId);
        break;
    }
    this.dispatchEvent(new CustomEvent("openbase-event", { detail: e }));
  }

  private end(text: string): void {
    this.ended = true;
    this.clearPasskeys();
    this.expiresAt = 0;
    this.clearBanner("expiring");
    this.banner("ended", "ended", text);
    this.chip.dataset.state = "ended";
    this.closeSocket();
    this.cursor.hidden = true;
    this.renderControl();
  }

  private renderExpiry(): void {
    if (!this.expiresAt || this.ended) return;
    const left = Math.max(0, Math.ceil((this.expiresAt - Date.now()) / 1000));
    this.banner("expiring", "expiring", "Session ending in " + left + " s");
  }

  banner(key: string, kind: string, text: string): void {
    let b = this.banners.get(key);
    if (!b) {
      b = el("div", "banner");
      b.dataset.kind = kind;
      this.banners.set(key, b);
      this.bannerBox.append(b);
    }
    b.textContent = text;
  }

  clearBanner(key: string): void {
    this.banners.get(key)?.remove();
    this.banners.delete(key);
  }

  /** The passkey requests waiting for the person's answer. */
  get passkeyRequests(): PasskeyRequest[] {
    return [...this.passkeys.values()].map((c) => c.req);
  }

  /** Reads the requests already waiting, for a person who takes control after a page asked. */
  private async loadPasskeys(): Promise<void> {
    if (!this.viewer) return;
    try {
      const res = await fetch(this.url("/passkeys"), { headers: this.auth(), cache: "no-store" });
      if (!res.ok) return;
      this.renew(res);
      const v = (await res.json()) as { requests?: PasskeyRequest[] };
      for (const r of v.requests ?? []) if (this.inputOn) this.showPasskey(r);
    } catch {
      // No relay, or not reachable now: requests still arrive as events.
    }
  }

  /** Shows the consent card for one request: who asks, for which site, until when. */
  private showPasskey(req: PasskeyRequest): void {
    if (this.passkeys.has(req.requestId)) return;
    const box = el("div", "passkey");
    box.dataset.kind = req.kind;
    box.setAttribute("role", "alertdialog");
    const head = el("strong", "", req.kind === "create" ? "Create a passkey?" : "Sign in with a passkey?");
    const what = el("dl");
    const row = (k: string, v: string) => what.append(el("dt", "", k), el("dd", "", v));
    row("Site", req.rpId);
    row("Page", req.origin + (req.crossOrigin ? " (in a frame)" : ""));
    if (req.userName) row("Account", req.userName);
    const tab = req.pageId ? this.tabs.get(req.pageId) : undefined;
    if (tab?.title) row("Tab", tab.title);
    const note = el("p", "note", "Your own passkey answers this request, as if you were on " + req.rpId + ".");
    if (this.hasAttribute("passkey-app-origin")) note.textContent += " If your browser will not answer as that page, it answers as this page (" + location.origin + ").";
    const count = el("span", "count");
    const status = el("p", "status");
    const yes = el("button", "act", req.kind === "create" ? "Create passkey" : "Use my passkey");
    const no = el("button", "act quiet", "Deny");
    yes.type = no.type = "button";
    const buttons = el("div", "row");
    buttons.append(yes, no, count);
    box.append(head, what, note, buttons, status);
    const card: PasskeyCard = { req, box, count, status, yes, no, busy: false };
    // The options are read now so the click goes straight to the authenticator.
    card.loaded = this.readPasskey(req.requestId);
    // The account name is not in the activity stream; it comes with the request.
    card.loaded.then((full) => {
      if (full?.userName && !req.userName) what.append(el("dt", "", "Account"), el("dd", "", full.userName));
    }, () => {});
    yes.addEventListener("click", () => void this.answerPasskey(req.requestId));
    no.addEventListener("click", () => void this.declinePasskey(req.requestId));
    this.passkeys.set(req.requestId, card);
    this.bannerBox.append(box);
    // No focus moves to the card: a keystroke meant for the live view never
    // answers a request.
    this.renderPasskeys();
  }

  private async readPasskey(id: string): Promise<PasskeyRequest | null> {
    const res = await fetch(this.url("/passkeys/" + encodeURIComponent(id)), { headers: this.auth(), cache: "no-store" });
    if (res.status === 410) {
      this.endPasskey(id);
      return null;
    }
    if (!res.ok) throw new Error(await problemText(res));
    this.renew(res);
    return (await res.json()) as PasskeyRequest;
  }

  /** Answers a request with the person's passkey (the card's first button). */
  async answerPasskey(id: string): Promise<boolean> {
    const card = this.passkeys.get(id);
    if (!card || card.busy) return false;
    this.busy(card, true, "Waiting for your passkey");
    try {
      const req = await (card.loaded ?? this.readPasskey(id)).catch(() => this.readPasskey(id));
      if (!req) return false;
      const { response } = await answerPasskey(req, undefined, undefined, { appOrigin: this.hasAttribute("passkey-app-origin") });
      const res = await this.postPasskey(id, { response });
      if (!res.ok) throw new Error(await problemText(res));
      this.endPasskey(id);
      return true;
    } catch (e) {
      card.loaded = undefined;
      this.busy(card, false, (e as Error).message || "The passkey could not be used");
      return false;
    }
  }

  /** Refuses a request: the page gets NotAllowedError, as when a person closes a passkey prompt. */
  async declinePasskey(id: string): Promise<boolean> {
    const card = this.passkeys.get(id);
    if (card) this.busy(card, true, "");
    const res = await this.postPasskey(id, { decline: true }).catch(() => null);
    if (res && (res.ok || res.status === 410)) {
      this.endPasskey(id);
      return true;
    }
    if (card) this.busy(card, false, "Could not send the answer; try again");
    return false;
  }

  private postPasskey(id: string, body: unknown): Promise<Response> {
    return fetch(this.url("/passkeys/" + encodeURIComponent(id)), {
      method: "POST",
      headers: { ...this.auth(), "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  }

  private busy(card: PasskeyCard, on: boolean, text: string): void {
    card.busy = on;
    card.yes.disabled = card.no.disabled = on;
    card.status.textContent = text;
  }

  private endPasskey(id: string): void {
    this.passkeys.get(id)?.box.remove();
    this.passkeys.delete(id);
  }

  private clearPasskeys(): void {
    for (const id of [...this.passkeys.keys()]) this.endPasskey(id);
  }

  private renderPasskeys(): void {
    for (const [id, c] of this.passkeys) {
      const left = Math.ceil((Date.parse(c.req.expiresAt) - Date.now()) / 1000);
      if (left <= 0) this.endPasskey(id);
      else c.count.textContent = left + " s left";
    }
  }

  /** The text of the banners showing now, top first. */
  get bannerTexts(): string[] {
    return [...this.bannerBox.children].map((b) => b.textContent ?? "");
  }

  private step(e: Extract<OpenBaseEvent, { type: "step.started" | "step.finished" }>): void {
    let row = this.steps.get(e.data.stepId);
    if (!row) {
      row = el("li", "step");
      row.append(el("span", "tool", e.data.tool), el("span", "ms"), el("span", "args", argText(e.data.args)));
      this.steps.set(e.data.stepId, row);
      this.stepList.append(row);
      while (this.steps.size > 200) {
        const [first, r] = this.steps.entries().next().value as [string, HTMLElement];
        r.remove();
        this.steps.delete(first);
      }
    }
    if (e.type === "step.started") {
      row.dataset.state = "running";
    } else {
      row.dataset.state = e.data.ok ? "ok" : "failed";
      (row.children[1] as HTMLElement).textContent = e.data.ok ? e.data.durationMs + " ms" : e.data.errorCode === "human_in_control" ? "paused" : "failed";
      if (!e.data.ok && e.data.error) row.title = e.data.error;
    }
    this.stepList.scrollTop = this.stepList.scrollHeight;
  }

  private renderTabs(): void {
    this.tabsEl.replaceChildren();
    for (const t of this.tabs.values()) {
      const b = el("button", "tab");
      b.type = "button";
      b.setAttribute("role", "tab");
      b.setAttribute("aria-selected", String(t.id === this.activeTab));
      b.title = t.url;
      const name = el("span", "name", t.title || t.url || "New tab");
      b.append(name);
      if (t.owner) {
        const who = el("span", "owner", ownerLabel(t.owner));
        who.dataset.owner = t.owner === "human" ? "human" : "agent";
        b.append(who);
        b.title = t.url + " (" + (t.owner === "human" ? "your tab" : "owned by " + ownerLabel(t.owner)) + (t.private ? ", private" : "") + ")";
      }
      b.addEventListener("click", () => {
        this.activeTab = t.id;
        this.renderTabs();
        this.watchTab();
      });
      this.tabsEl.append(b);
    }
    const t = this.tabs.get(this.activeTab);
    this.urlEl.textContent = t?.url ?? "";
    this.titleEl.textContent = t?.title ?? "";
    this.renderControl();
  }

  /** Maps a point in page CSS pixels to the element, as the screencast is drawn. */
  pagePoint(x: number, y: number): { left: number; top: number } | undefined {
    const m = this.meta;
    if (!m?.deviceWidth || !m.deviceHeight) return undefined;
    const r = this.stage.getBoundingClientRect();
    const scale = Math.min(r.width / m.deviceWidth, r.height / m.deviceHeight);
    const ox = (r.width - m.deviceWidth * scale) / 2;
    const oy = (r.height - m.deviceHeight * scale) / 2;
    return { left: ox + x * scale, top: oy + y * scale };
  }

  private pointer(action: string, x: number, y: number): void {
    const p = this.pagePoint(x, y);
    if (!p || this.ended) return;
    this.cursor.hidden = false;
    this.cursor.style.left = p.left + "px";
    this.cursor.style.top = p.top + "px";
    if (action === "down") this.cursor.classList.add("down");
    if (action === "up" || action === "click") this.cursor.classList.remove("down");
    if (action === "click") {
      const r = el("div", "ripple");
      r.style.left = p.left + "px";
      r.style.top = p.top + "px";
      this.overlay.append(r);
      setTimeout(() => r.remove(), 650);
    }
  }

  private showEmpty(text: string): void {
    this.empty.textContent = text;
    this.empty.hidden = false;
  }

  private closeSocket(): void {
    if (this.ws) {
      this.ws.onclose = null;
      this.ws.close();
      this.ws = undefined;
    }
    this.wsTab = "";
  }

  private watchTab(): void {
    if (!this.viewer || this.ended || !this.activeTab || this.wsTab === this.activeTab) return;
    this.closeSocket();
    const tab = this.activeTab;
    this.wsTab = tab;
    // The token rides as a WebSocket subprotocol, since a browser socket
    // cannot send headers.
    const ws = new WebSocket(this.url("/ws?pageId=" + encodeURIComponent(tab)).replace(/^http/, "ws"), [
      "openbase.live",
      "openbase.token." + (this.viewer as Viewer).token,
    ]);
    this.ws = ws;
    ws.onopen = () => this.send("Page.startScreencast", { format: "jpeg", quality: 70, everyNthFrame: 1 });
    ws.onmessage = (m) => {
      let msg: { method?: string; params?: { data: string; sessionId: number; metadata: Meta } };
      try {
        msg = JSON.parse(String(m.data));
      } catch {
        return;
      }
      if (msg.method === "Page.screencastFrame" && msg.params) {
        this.meta = msg.params.metadata;
        this.img.src = "data:image/jpeg;base64," + msg.params.data;
        this.img.hidden = false;
        this.empty.hidden = true;
        this.send("Page.screencastFrameAck", { sessionId: msg.params.sessionId });
      }
    };
    ws.onclose = (e) => {
      if (this.ws !== ws) return;
      this.ws = undefined;
      this.wsTab = "";
      if (e.code === 4001) {
        this.end("This link has ended");
        return;
      }
      if (!this.ended) setTimeout(() => this.watchTab(), 1500);
    };
  }

  private send(method: string, params: Record<string, unknown>): void {
    if (this.ws && this.ws.readyState === 1) this.ws.send(JSON.stringify({ id: ++this.wsSeq, method, params }));
  }

  /** Maps a mouse event to page CSS pixels, or undefined outside the page. */
  private toPage(e: MouseEvent): { x: number; y: number } | undefined {
    const m = this.meta;
    if (!m) return undefined;
    const r = this.stage.getBoundingClientRect();
    const scale = Math.min(r.width / m.deviceWidth, r.height / m.deviceHeight);
    const x = (e.clientX - r.left - (r.width - m.deviceWidth * scale) / 2) / scale;
    const y = (e.clientY - r.top - (r.height - m.deviceHeight * scale) / 2) / scale;
    if (x < 0 || y < 0 || x > m.deviceWidth || y > m.deviceHeight) return undefined;
    return { x: Math.round(x), y: Math.round(y) };
  }

  private bindInput(): void {
    const s = this.stage;
    // Point mode: a click points at an element, a drag draws a box; then
    // the note form asks for an optional note.
    s.addEventListener("mousedown", (e) => {
      if (!this.pointing || this.noteForm.contains(e.target as Node)) return;
      e.preventDefault();
      e.stopImmediatePropagation();
      const p = this.toPage(e);
      if (!p) return;
      this.dragFrom = p;
      this.region = { x: p.x, y: p.y };
      this.noteForm.hidden = true;
      this.drawRegion(this.region);
    });
    s.addEventListener("mousemove", (e) => {
      if (!this.pointing || !this.dragFrom) return;
      e.stopImmediatePropagation();
      const p = this.toPage(e);
      if (!p) return;
      const f = this.dragFrom;
      const w = Math.abs(p.x - f.x);
      const h = Math.abs(p.y - f.y);
      this.region = w < 4 && h < 4 ? { x: f.x, y: f.y } : { x: Math.min(p.x, f.x), y: Math.min(p.y, f.y), width: w, height: h };
      this.drawRegion(this.region);
    });
    s.addEventListener("mouseup", (e) => {
      if (!this.pointing || !this.dragFrom) return;
      e.stopImmediatePropagation();
      this.dragFrom = undefined;
      this.noteForm.hidden = false;
      this.noteInput.focus();
    });
    s.addEventListener("keydown", (e) => {
      if (!this.pointing || e.key !== "Escape") return;
      e.stopImmediatePropagation();
      this.setPointing(false);
    });
    const mouse = (type: string, e: MouseEvent, extra: Record<string, unknown> = {}) => {
      if (!this.inputOn) return;
      const p = this.toPage(e);
      if (p) this.send("Input.dispatchMouseEvent", { type, ...p, modifiers: modifiers(e), ...extra });
    };
    s.addEventListener("mousedown", (e) => {
      if (!this.inputOn) return;
      e.preventDefault();
      s.focus();
      mouse("mousePressed", e, { button: BUTTONS[e.button] ?? "left", clickCount: e.detail || 1 });
    });
    s.addEventListener("mouseup", (e) => mouse("mouseReleased", e, { button: BUTTONS[e.button] ?? "left", clickCount: e.detail || 1 }));
    s.addEventListener("mousemove", (e) => {
      const now = Date.now();
      if (now - this.lastMove < 40) return;
      this.lastMove = now;
      mouse("mouseMoved", e);
    });
    s.addEventListener(
      "wheel",
      (e) => {
        if (!this.inputOn) return;
        e.preventDefault();
        mouse("mouseWheel", e, { deltaX: e.deltaX, deltaY: e.deltaY });
      },
      { passive: false },
    );
    s.addEventListener("contextmenu", (e) => this.inputOn && e.preventDefault());
    s.addEventListener("keydown", (e) => {
      if (!this.inputOn) return;
      e.preventDefault();
      const base = { modifiers: modifiers(e), key: e.key, code: e.code, windowsVirtualKeyCode: e.keyCode, nativeVirtualKeyCode: e.keyCode };
      const printable = e.key.length === 1 && !e.ctrlKey && !e.metaKey;
      this.send("Input.dispatchKeyEvent", printable ? { type: "keyDown", text: e.key, ...base } : { type: "rawKeyDown", ...base });
      if (e.key === "Enter") this.send("Input.dispatchKeyEvent", { type: "char", text: "\r", ...base });
    });
    s.addEventListener("keyup", (e) => {
      if (!this.inputOn) return;
      this.send("Input.dispatchKeyEvent", { type: "keyUp", modifiers: modifiers(e), key: e.key, code: e.code, windowsVirtualKeyCode: e.keyCode, nativeVirtualKeyCode: e.keyCode });
    });
    s.addEventListener("paste", (e) => {
      if (!this.inputOn) return;
      const t = e.clipboardData?.getData("text");
      if (t) this.send("Input.insertText", { text: t });
    });
  }
}

export function defineBrowser(tag = "openbase-browser"): void {
  if (typeof customElements !== "undefined" && !customElements.get(tag)) customElements.define(tag, class extends OpenBaseBrowser {});
}

declare global {
  interface HTMLElementTagNameMap {
    "openbase-browser": OpenBaseBrowser;
  }
}
