// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// A fake OpenBase server for component tests: an events stream the test
// writes to, the pages and control endpoints, and a screencast socket.

export interface Stream {
  url: string;
  headers: Record<string, string>;
  write(s: string): void;
  close(): void;
}

export class Server {
  streams: Stream[] = [];
  requests: { method: string; url: string; body?: string; token?: string }[] = [];
  pages = [{ id: "T1", url: "https://site.test/", title: "Site" }];
  control = { holder: "agent", by: "" };
  /** Passkey requests waiting, by id, with their options. */
  passkeys = new Map<string, Record<string, unknown>>();
  /** Tab owners; null is a server without tab ownership (404). */
  owners: { pageId: string; owner?: string; private?: boolean }[] | null = null;
  annotations: Record<string, unknown>[] = [];
  eventsStatus = 200;
  private waiters: (() => void)[] = [];

  fetch = async (input: string | URL | Request, init: RequestInit = {}): Promise<Response> => {
    const url = String(input instanceof Request ? input.url : input);
    const method = init.method ?? "GET";
    const token = (init.headers as Record<string, string> | undefined)?.["X-OpenBase-Embed-Token"];
    this.requests.push({ method, url, body: init.body ? String(init.body) : undefined, token });
    const path = new URL(url).pathname;
    if (path.endsWith("/events")) {
      if (this.eventsStatus !== 200) return new Response("{}", { status: this.eventsStatus });
      let ctl!: ReadableStreamDefaultController<Uint8Array>;
      const body = new ReadableStream<Uint8Array>({
        start(c) {
          ctl = c;
        },
      });
      const enc = new TextEncoder();
      let open = true;
      init.signal?.addEventListener("abort", () => {
        if (open) {
          open = false;
          ctl.error(new DOMException("aborted", "AbortError"));
        }
      });
      this.streams.push({
        url,
        headers: (init.headers ?? {}) as Record<string, string>,
        write: (s) => open && ctl.enqueue(enc.encode(s)),
        close: () => {
          if (open) {
            open = false;
            ctl.close();
          }
        },
      });
      for (const w of this.waiters.splice(0)) w();
      return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
    }
    if (path.endsWith("/pages")) return Response.json(this.pages, { headers: { "X-OpenBase-Live": "renewed" } });
    if (path.endsWith("/control")) {
      if (method === "POST") {
        const v = JSON.parse(String(init.body));
        this.control = { holder: v.holder, by: v.by ?? "viewer" };
      }
      return Response.json(this.control);
    }
    const pk = path.match(/\/passkeys(?:\/([^/]+))?$/);
    if (pk) {
      if (this.control.holder !== "human") return Response.json({ message: "take control first" }, { status: 409 });
      if (!pk[1]) return Response.json({ requests: [...this.passkeys.values()].map(({ options, ...r }) => r) });
      const r = this.passkeys.get(decodeURIComponent(pk[1]));
      if (!r) return Response.json({ message: "the passkey request has ended" }, { status: 410 });
      if (method === "POST") {
        this.passkeys.delete(String(r.requestId));
        return Response.json({ requestId: r.requestId, outcome: JSON.parse(String(init.body)).decline ? "declined" : "completed" });
      }
      return Response.json(r);
    }
    if (path.endsWith("/tabs")) {
      if (!this.owners) return new Response("{}", { status: 404 });
      return Response.json({ tabs: this.owners });
    }
    if (path.endsWith("/owner") && method === "POST") {
      if (!this.owners) return new Response("{}", { status: 404 });
      const pageId = decodeURIComponent(path.split("/").at(-2) ?? "");
      const v = JSON.parse(String(init.body));
      this.owners = this.owners.filter((o) => o.pageId !== pageId);
      if (v.owner) this.owners.push({ pageId, owner: v.owner });
      return Response.json({ pageId, owner: v.owner });
    }
    if (path.endsWith("/annotations") && method === "POST") {
      const a = { id: this.annotations.length + 1, ...JSON.parse(String(init.body)) };
      this.annotations.push(a);
      return Response.json(a, { status: 201 });
    }
    if (path.endsWith("/done")) return Response.json({ status: "saving" });
    if (path.endsWith("/cancel")) return Response.json({ status: "cancelled" });
    return new Response("{}", { status: 404 });
  };

  /** Waits until n event streams have been opened. */
  async stream(n: number): Promise<Stream> {
    while (this.streams.length < n) await new Promise<void>((r) => this.waiters.push(r));
    return this.streams[n - 1] as Stream;
  }
}

export function frame(seq: number, type: string, data: Record<string, unknown>): string {
  return "id: " + seq + "\ndata: " + JSON.stringify({ v: 1, seq, type, time: "2026-01-01T00:00:00Z", sessionId: "S1", data }) + "\n\n";
}

export class FakeSocket {
  static all: FakeSocket[] = [];
  readyState = 0;
  sent: { method: string; params: Record<string, unknown> }[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((m: { data: string }) => void) | null = null;
  onclose: ((e: { code: number }) => void) | null = null;
  constructor(
    readonly url: string,
    readonly protocols: string[] = [],
  ) {
    FakeSocket.all.push(this);
    queueMicrotask(() => {
      this.readyState = 1;
      this.onopen?.();
    });
  }
  send(s: string) {
    const { method, params } = JSON.parse(s);
    this.sent.push({ method, params });
  }
  close() {
    this.readyState = 3;
  }
  frame(width: number, height: number) {
    this.onmessage?.({ data: JSON.stringify({ method: "Page.screencastFrame", params: { data: "AAAA", sessionId: 7, metadata: { deviceWidth: width, deviceHeight: height } } }) });
  }
}

export const tick = (ms = 0) => new Promise((r) => setTimeout(r, ms));

export async function until(ok: () => boolean, what: string, ms = 2000): Promise<void> {
  const end = Date.now() + ms;
  while (!ok()) {
    if (Date.now() > end) throw new Error("timed out waiting for " + what);
    await tick(5);
  }
}
