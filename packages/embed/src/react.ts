// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Thin React wrappers. They render the custom elements and pass callbacks
// through their DOM events.

import { createElement, useEffect, useRef, type CSSProperties } from "react";
import "./index";
import type { ConnectStatus } from "./connect";
import type { Holder, OpenBaseEvent } from "./events";

export interface BrowserProps {
  /** viewerUrl of an embed token. */
  viewerUrl: string;
  /** eventsUrl of the same token; derived from viewerUrl when left out. */
  eventsUrl?: string;
  /** Show Take control / Give back (needs a control token). */
  control?: boolean;
  /** Show the agent's step list. */
  steps?: boolean;
  theme?: "light" | "dark" | "auto";
  /** The name control.changed reports when this person takes control. */
  person?: string;
  onEvent?: (e: OpenBaseEvent) => void;
  onControl?: (c: { holder: Holder; by: string }) => void;
  className?: string;
  style?: CSSProperties;
}

function useDomEvent<T>(ref: { current: HTMLElement | null }, name: string, fn?: (d: T) => void): void {
  const latest = useRef(fn);
  latest.current = fn;
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const h = (e: Event) => latest.current?.((e as CustomEvent<T>).detail);
    el.addEventListener(name, h);
    return () => el.removeEventListener(name, h);
  }, [ref, name]);
}

const flag = (on?: boolean) => (on ? "" : undefined);

export function OpenBaseBrowser(p: BrowserProps) {
  const ref = useRef<HTMLElement>(null);
  useDomEvent(ref, "openbase-event", p.onEvent);
  useDomEvent(ref, "openbase-control", p.onControl);
  return createElement("openbase-browser", {
    ref,
    "viewer-url": p.viewerUrl,
    "events-url": p.eventsUrl,
    control: flag(p.control),
    steps: flag(p.steps),
    theme: p.theme,
    person: p.person,
    class: p.className,
    style: p.style,
  });
}

export interface ConnectProps {
  viewerUrl: string;
  eventsUrl: string;
  doneUrl: string;
  /** The site's name or host for the heading. */
  site?: string;
  theme?: "light" | "dark" | "auto";
  onConnected?: (d: { connectId: string; contextId: string; domains: string[] }) => void;
  onFailed?: (d: { connectId: string; contextId: string; error: string }) => void;
  onCancelled?: (d: { connectId: string; contextId: string }) => void;
  className?: string;
  style?: CSSProperties;
}

export function OpenBaseConnect(p: ConnectProps) {
  const ref = useRef<HTMLElement>(null);
  useDomEvent(ref, "openbase-connected", p.onConnected);
  useDomEvent(ref, "openbase-failed", p.onFailed);
  useDomEvent(ref, "openbase-cancelled", p.onCancelled);
  return createElement("openbase-connect", {
    ref,
    "viewer-url": p.viewerUrl,
    "events-url": p.eventsUrl,
    "done-url": p.doneUrl,
    site: p.site,
    theme: p.theme,
    class: p.className,
    style: p.style,
  });
}

export type { ConnectStatus, Holder, OpenBaseEvent };
