// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// The activity events of a session, as the events stream sends them. The
// JSON Schemas in spec/events are the reference; these types follow them.

export const EVENT_VERSION = 1;

export interface PageVerdict {
  verdict?: string;
  status?: number;
  [field: string]: unknown;
}

export interface EventData {
  "step.started": { stepId: string; tool: string; args: Record<string, unknown> };
  "step.finished": {
    stepId: string;
    tool: string;
    args: Record<string, unknown>;
    durationMs: number;
    ok: boolean;
    error?: string;
    errorCode?: string;
    page?: PageVerdict;
  };
  pointer: { tab: string; pageId?: string; action: "move" | "down" | "up" | "click" | "drag" | "scroll"; x: number; y: number };
  navigation: { tab: string; pageId?: string; url: string; title: string; status?: number };
  "tab.opened": { tab: string; pageId?: string; url: string; title: string };
  "tab.closed": { tab: string; pageId?: string };
  "tab.activated": { tab: string; pageId?: string; url: string; title: string };
  "dialog.opened": { tab: string; pageId?: string; kind: string; message: string };
  "dialog.closed": { tab: string; pageId?: string; accepted: boolean };
  "hold.pending": { actionId: string; status: string; method: string; host: string; summary: string; rule?: string; expiresAt?: string };
  "hold.resolved": { actionId: string; status: string; method: string; host: string; summary: string; rule?: string; decidedBy?: string };
  "control.changed": { holder: Holder; previous: Holder; by?: string };
  /** A tab's owner changed. owner "" is unowned; "human" or "agent:<name>" otherwise. */
  "tab.owner": { pageId: string; owner: string; previous: string; private?: boolean; by?: string; via: string; forced?: boolean };
  /** A person pointed at an element and sent it to the agents. */
  "annotation.created": { id: number; pageId: string; by?: string; note?: string; ref?: string; role?: string; name?: string; path?: string };
  "session.expiring": { expiresInMs: number; expiresAt: string };
  "session.ended": { reason: string; status: string };
  "account.connected": { connectId: string; contextId: string; domains: string[] };
  "account.failed": { connectId: string; contextId: string; error: string };
  "account.cancelled": { connectId: string; contextId: string };
  "passkey.requested": {
    requestId: string;
    kind: "create" | "get";
    rpId: string;
    origin: string;
    crossOrigin: boolean;
    pageId?: string;
    tab?: string;
    expiresAt: string;
  };
  "passkey.ended": {
    requestId: string;
    kind?: "create" | "get";
    rpId?: string;
    origin?: string;
    outcome: "completed" | "declined" | "refused" | "expired" | "canceled" | "unanswered" | "failed";
  };
}

export type Holder = "agent" | "human";
export type EventType = keyof EventData;

export interface Envelope<K extends EventType = EventType> {
  v: number;
  seq: number;
  type: K;
  time: string;
  sessionId: string;
  data: EventData[K];
}

/** Any activity event; switch on type to narrow data. */
export type OpenBaseEvent = { [K in EventType]: Envelope<K> }[EventType];

export const EVENT_TYPES: readonly EventType[] = [
  "step.started", "step.finished", "pointer", "navigation", "tab.opened", "tab.closed", "tab.activated",
  "dialog.opened", "dialog.closed", "hold.pending", "hold.resolved", "control.changed",
  "session.expiring", "session.ended", "account.connected", "account.failed", "account.cancelled",
  "passkey.requested", "passkey.ended", "tab.owner", "annotation.created",
];
