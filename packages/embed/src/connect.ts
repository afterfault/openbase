// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

import { defineBrowser, type OpenBaseBrowser } from "./browser";
import type { OpenBaseEvent } from "./events";
import { css } from "./style";

export type ConnectStatus = "pending" | "saving" | "connected" | "failed" | "cancelled";

/** What POST /v1/x/accounts/connect returns, as the component needs it. */
export interface ConnectStart {
  connectId: string;
  viewerUrl: string;
  eventsUrl: string;
  doneUrl: string;
  url?: string;
}

/**
 * <openbase-connect viewer-url="…" events-url="…" done-url="…" [site="…"]
 *   [theme="…"]>
 *
 * Lets a person sign in to a site inside the embedded browser and press
 * Done; OpenBase saves the sign-in to a context of the project. Its
 * attributes are the links POST /v1/x/accounts/connect returns (a control
 * token), so the page never holds an API key.
 *
 * Events: "openbase-connected" (detail: {connectId, contextId, domains}),
 * "openbase-failed" (detail: {connectId, contextId, error}),
 * "openbase-cancelled" (detail: {connectId, contextId}).
 */
export class OpenBaseConnect extends HTMLElement {
  static observedAttributes = ["viewer-url", "events-url", "done-url", "site", "theme"];

  status: ConnectStatus = "pending";
  readonly browser: OpenBaseBrowser;
  private readonly heading: HTMLElement;
  private readonly note: HTMLElement;
  private readonly statusEl: HTMLElement;
  private readonly done: HTMLButtonElement;
  private readonly cancel: HTMLButtonElement;

  constructor() {
    super();
    defineBrowser();
    const root = this.attachShadow({ mode: "open" });
    const style = document.createElement("style");
    style.textContent = css;
    const wrap = document.createElement("div");
    wrap.className = "root";
    const head = document.createElement("div");
    head.className = "connect-head";
    const what = document.createElement("div");
    what.className = "what";
    this.heading = document.createElement("strong");
    this.note = document.createElement("span");
    this.note.textContent = "Sign in below, then press Done. The sign-in is saved for this project only.";
    what.append(this.heading, this.note);
    this.statusEl = document.createElement("span");
    this.statusEl.className = "status";
    this.statusEl.setAttribute("role", "status");
    this.cancel = document.createElement("button");
    this.cancel.type = "button";
    this.cancel.className = "act quiet";
    this.cancel.textContent = "Cancel";
    this.cancel.addEventListener("click", () => void this.step("cancel"));
    this.done = document.createElement("button");
    this.done.type = "button";
    this.done.className = "act";
    this.done.textContent = "Done";
    this.done.addEventListener("click", () => void this.step("done"));
    head.append(what, this.statusEl, this.cancel, this.done);
    const body = document.createElement("div");
    body.className = "connect-body";
    this.browser = document.createElement("openbase-browser") as OpenBaseBrowser;
    this.browser.setAttribute("control", "");
    this.browser.setAttribute("person", "you");
    this.browser.addEventListener("openbase-event", (e) => this.onEvent((e as CustomEvent<OpenBaseEvent>).detail));
    this.browser.addEventListener("openbase-control", (e) => {
      // The person signs in, so they hold control for the whole sign-in.
      const d = (e as CustomEvent<{ holder: string }>).detail;
      if (d.holder !== "human" && this.status === "pending") void this.browser.setControl("human");
    });
    body.append(this.browser);
    wrap.append(head, body);
    root.append(style, wrap);
  }

  connectedCallback(): void {
    this.sync();
  }

  attributeChangedCallback(): void {
    this.sync();
  }

  private sync(): void {
    const site = this.getAttribute("site");
    let host = site ?? "";
    if (!host) {
      try {
        host = new URL(this.getAttribute("url") ?? "").host;
      } catch {
        host = "";
      }
    }
    this.heading.textContent = host ? "Sign in to " + host : "Sign in";
    for (const a of ["viewer-url", "events-url", "theme"]) {
      const v = this.getAttribute(a);
      if (v !== null && this.browser.getAttribute(a) !== v) this.browser.setAttribute(a, v);
    }
    if (this.isConnected && this.status === "pending") {
      setTimeout(() => {
        if (this.browser.holder !== "human") void this.browser.setControl("human");
      }, 0);
    }
  }

  private setStatus(s: ConnectStatus, text: string): void {
    this.status = s;
    this.statusEl.textContent = text;
    this.statusEl.dataset.kind = s;
    const final = s === "connected" || s === "failed" || s === "cancelled";
    this.done.disabled = s !== "pending";
    this.cancel.disabled = s !== "pending";
    this.done.hidden = final;
    this.cancel.hidden = final;
  }

  /** Presses Done or Cancel. */
  async step(which: "done" | "cancel"): Promise<void> {
    const doneURL = this.getAttribute("done-url");
    if (!doneURL || this.status !== "pending") return;
    const link = which === "done" ? doneURL : doneURL.replace(/\/done(\?|$)/, "/cancel$1");
    this.setStatus(which === "done" ? "saving" : this.status, which === "done" ? "Saving the sign-in" : "Cancelling");
    try {
      const res = await fetch(link, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
      const body = (await res.json().catch(() => ({}))) as { status?: ConnectStatus; error?: string; message?: string };
      if (!res.ok) {
        this.setStatus("pending", body.message ?? "That did not work; try again");
        return;
      }
      if (body.status === "cancelled") this.setStatus("cancelled", "Cancelled; nothing was saved");
      else if (body.status === "failed") this.setStatus("failed", body.error ?? "The sign-in was not saved");
      else if (body.status === "connected") this.setStatus("connected", "Connected");
    } catch {
      this.setStatus("pending", "Could not reach OpenBase; try again");
    }
  }

  private onEvent(e: OpenBaseEvent): void {
    switch (e.type) {
      case "account.connected":
        this.setStatus("connected", "Connected: " + e.data.domains.join(", "));
        this.dispatchEvent(new CustomEvent("openbase-connected", { detail: e.data }));
        break;
      case "account.failed":
        this.setStatus("failed", e.data.error);
        this.dispatchEvent(new CustomEvent("openbase-failed", { detail: e.data }));
        break;
      case "account.cancelled":
        this.setStatus("cancelled", "Cancelled; nothing was saved");
        this.dispatchEvent(new CustomEvent("openbase-cancelled", { detail: e.data }));
        break;
    }
  }
}

export function defineConnect(tag = "openbase-connect"): void {
  if (typeof customElements !== "undefined" && !customElements.get(tag)) customElements.define(tag, class extends OpenBaseConnect {});
}

declare global {
  interface HTMLElementTagNameMap {
    "openbase-connect": OpenBaseConnect;
  }
}
