// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

import type { EventType, OpenBaseEvent } from "./events";

export const TOKEN_HEADER = "X-OpenBase-Embed-Token";

/** Why a connection stopped for good. */
export type CloseReason = "ended" | "revoked" | "unauthorized" | "closed";
export type ConnectionState = "connecting" | "open" | "reconnecting" | CloseReason;

export interface ConnectOptions {
  /** Start after this seq (resume); 0 reads the session's kept events from the start. */
  after?: number;
  /** The fetch to use (tests, proxies). */
  fetch?: (url: string, init: RequestInit) => Promise<Response>;
  /** First reconnect delay in ms; the server's retry: line overrides it. */
  retryMs?: number;
  /** Longest reconnect delay in ms. */
  maxRetryMs?: number;
}

type Handler<K extends EventType> = (e: Extract<OpenBaseEvent, { type: K }>) => void;

export interface Connection {
  /** The seq of the last event delivered. */
  readonly lastSeq: number;
  readonly state: ConnectionState;
  /** Calls fn for each event of a type, or every event with "*". Returns an unsubscribe. */
  on<K extends EventType>(type: K, fn: Handler<K>): () => void;
  on(type: "*", fn: (e: OpenBaseEvent) => void): () => void;
  onState(fn: (s: ConnectionState) => void): () => void;
  /** Resolves once the stream has stopped for good. */
  readonly closed: Promise<CloseReason>;
  close(): void;
}

/** Splits an SSE byte stream into messages. */
export class SSEParser {
  private buf = "";
  private id = "";
  private event = "";
  private data: string[] = [];
  constructor(private readonly emit: (m: { id: string; event: string; data: string; retry?: number }) => void) {}

  push(chunk: string): void {
    this.buf += chunk;
    for (;;) {
      const nl = this.buf.search(/\r\n|\n|\r/);
      if (nl < 0) return;
      const line = this.buf.slice(0, nl);
      this.buf = this.buf.slice(nl + (this.buf.startsWith("\r\n", nl) ? 2 : 1));
      this.line(line);
    }
  }

  private line(line: string): void {
    if (line === "") {
      if (this.data.length > 0 || this.event !== "") this.emit({ id: this.id, event: this.event, data: this.data.join("\n") });
      this.event = "";
      this.data = [];
      return;
    }
    if (line.startsWith(":")) return;
    const colon = line.indexOf(":");
    const field = colon < 0 ? line : line.slice(0, colon);
    let value = colon < 0 ? "" : line.slice(colon + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    switch (field) {
      case "id":
        this.id = value;
        break;
      case "event":
        this.event = value;
        break;
      case "data":
        this.data.push(value);
        break;
      case "retry": {
        const n = Number(value);
        if (Number.isInteger(n) && n >= 0) this.emit({ id: this.id, event: "", data: "", retry: n });
        break;
      }
    }
  }
}

function withAfter(url: string, after: number): string {
  const u = new URL(url);
  u.searchParams.delete("after");
  if (after > 0) u.searchParams.set("after", String(after));
  return u.toString();
}

/**
 * Opens a session's activity stream (the eventsUrl of an embed token) and
 * keeps it open: on a dropped connection it reconnects with backoff and
 * resumes after the last event it delivered, so no event is lost or
 * delivered twice while the server still keeps it. token is only needed
 * when eventsUrl does not carry one; a function is read on each reconnect,
 * so a renewed token is picked up. A token given here is sent in the
 * X-OpenBase-Embed-Token header, and replaces any token in eventsUrl.
 */
export function connect(eventsUrl: string, token?: string | (() => string), opts: ConnectOptions = {}): Connection {
  const doFetch = opts.fetch ?? globalThis.fetch.bind(globalThis);
  const handlers = new Map<string, Set<(e: OpenBaseEvent) => void>>();
  const stateFns = new Set<(s: ConnectionState) => void>();
  let lastSeq = opts.after ?? 0;
  let state: ConnectionState = "connecting";
  let retry = opts.retryMs ?? 1000;
  const maxRetry = opts.maxRetryMs ?? 15000;
  let abort: AbortController | undefined;
  let finish!: (r: CloseReason) => void;
  const closed = new Promise<CloseReason>((r) => {
    finish = r;
  });
  let done = false;

  const setState = (s: ConnectionState) => {
    if (state === s) return;
    state = s;
    for (const fn of stateFns) fn(s);
  };
  const stop = (r: CloseReason) => {
    if (done) return;
    done = true;
    abort?.abort();
    setState(r);
    finish(r);
  };
  const deliver = (e: OpenBaseEvent) => {
    if (e.seq <= lastSeq) return;
    lastSeq = e.seq;
    for (const key of [e.type, "*"]) for (const fn of handlers.get(key) ?? []) fn(e);
  };

  const once = async (): Promise<CloseReason | undefined> => {
    abort = new AbortController();
    const headers: Record<string, string> = { Accept: "text/event-stream" };
    const tok = typeof token === "function" ? token() : token;
    let url = eventsUrl;
    if (tok) {
      // The latest token goes in the header, never a stale one in the URL.
      const u = new URL(eventsUrl);
      u.searchParams.delete("token");
      url = u.toString();
      headers[TOKEN_HEADER] = tok;
    }
    const res = await doFetch(withAfter(url, lastSeq), { headers, signal: abort.signal, cache: "no-store" });
    if (res.status === 401 || res.status === 403 || res.status === 404) return "unauthorized";
    if (!res.ok || !res.body) throw new Error("events: HTTP " + res.status);
    setState("open");
    let end: CloseReason | undefined;
    const parser = new SSEParser((m) => {
      if (m.retry !== undefined) {
        retry = m.retry;
        return;
      }
      if (m.event === "end") end = "ended";
      else if (m.event === "revoked") end = "revoked";
      else if (m.event === "expired") end = "unauthorized";
      else if (m.event === "" && m.data) {
        try {
          deliver(JSON.parse(m.data) as OpenBaseEvent);
          retry = opts.retryMs ?? Math.min(retry, 1000);
        } catch {
          // A frame that is not an event is skipped.
        }
      }
    });
    const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
    for (;;) {
      const { value, done: eof } = await reader.read();
      if (eof) break;
      parser.push(value);
      if (end) {
        void reader.cancel().catch(() => {});
        return end;
      }
    }
    return undefined;
  };

  void (async () => {
    let wait = retry;
    while (!done) {
      try {
        const r = await once();
        if (r) {
          stop(r);
          return;
        }
        wait = retry;
      } catch {
        if (done) return;
        wait = Math.min(Math.max(wait * 2, retry), maxRetry);
      }
      if (done) return;
      setState("reconnecting");
      await new Promise((r) => setTimeout(r, wait));
    }
  })();

  return {
    get lastSeq() {
      return lastSeq;
    },
    get state() {
      return state;
    },
    on(type: string, fn: (e: never) => void) {
      let set = handlers.get(type);
      if (!set) {
        set = new Set();
        handlers.set(type, set);
      }
      set.add(fn as (e: OpenBaseEvent) => void);
      return () => set.delete(fn as (e: OpenBaseEvent) => void);
    },
    onState(fn) {
      stateFns.add(fn);
      return () => stateFns.delete(fn);
    },
    closed,
    close: () => stop("closed"),
  } as Connection;
}
