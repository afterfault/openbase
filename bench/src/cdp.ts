// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// A small raw CDP client over Node's built-in WebSocket. The perf harness uses
// it instead of Playwright so round-trip numbers measure the transport, not a
// client library.

type Pending = { resolve: (v: unknown) => void; reject: (e: Error) => void };
export type CdpEvent = { method: string; params: Record<string, unknown>; sessionId?: string };

export class CdpError extends Error {}

export class Cdp {
  private next = 1;
  private pending = new Map<number, Pending>();
  private listeners = new Set<(e: CdpEvent) => void>();
  closed: Promise<{ code: number; at: number }>;

  private constructor(private ws: WebSocket) {
    this.closed = new Promise((resolve) => {
      ws.addEventListener("close", (e) => {
        for (const p of this.pending.values()) p.reject(new CdpError("CDP connection closed"));
        this.pending.clear();
        resolve({ code: e.code, at: Date.now() });
      });
    });
    ws.addEventListener("message", (msg) => {
      const data = JSON.parse(String(msg.data)) as {
        id?: number;
        result?: unknown;
        error?: { message: string };
        method?: string;
        params?: Record<string, unknown>;
        sessionId?: string;
      };
      if (data.id !== undefined) {
        const p = this.pending.get(data.id);
        if (!p) return;
        this.pending.delete(data.id);
        if (data.error) p.reject(new CdpError(data.error.message));
        else p.resolve(data.result);
        return;
      }
      if (data.method)
        for (const l of this.listeners)
          l({ method: data.method, params: data.params ?? {}, sessionId: data.sessionId });
    });
  }

  static connect(url: string, timeoutMs = 20_000): Promise<Cdp> {
    return new Promise((resolve, reject) => {
      const ws = new WebSocket(url);
      const timer = setTimeout(() => {
        ws.close();
        reject(new CdpError("CDP connect timed out"));
      }, timeoutMs);
      ws.addEventListener("open", () => {
        clearTimeout(timer);
        resolve(new Cdp(ws));
      });
      ws.addEventListener("error", () => {
        clearTimeout(timer);
        reject(new CdpError("CDP connect failed"));
      });
    });
  }

  send<T = Record<string, unknown>>(
    method: string,
    params: Record<string, unknown> = {},
    sessionId?: string,
    timeoutMs = 30_000,
  ): Promise<T> {
    const id = this.next++;
    return new Promise<T>((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new CdpError(method + " timed out"));
      }, timeoutMs);
      this.pending.set(id, {
        resolve: (v) => {
          clearTimeout(timer);
          resolve(v as T);
        },
        reject: (e) => {
          clearTimeout(timer);
          reject(e);
        },
      });
      try {
        this.ws.send(JSON.stringify({ id, method, params, ...(sessionId && { sessionId }) }));
      } catch (error) {
        this.pending.delete(id);
        clearTimeout(timer);
        reject(error instanceof Error ? error : new CdpError("send failed"));
      }
    });
  }

  on(listener: (e: CdpEvent) => void): () => void {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  }

  waitFor(
    method: string,
    predicate: (e: CdpEvent) => boolean = () => true,
    timeoutMs = 30_000,
  ): Promise<CdpEvent> {
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        off();
        reject(new CdpError("timed out waiting for " + method));
      }, timeoutMs);
      const off = this.on((e) => {
        if (e.method === method && predicate(e)) {
          clearTimeout(timer);
          off();
          resolve(e);
        }
      });
    });
  }

  /** Attaches to the first page target (creating one if none) and returns its flat session id. */
  async attachPage(): Promise<{ sessionId: string; targetId: string }> {
    const { targetInfos } = await this.send<{ targetInfos: { targetId: string; type: string }[] }>(
      "Target.getTargets",
    );
    let target = targetInfos.find((t) => t.type === "page")?.targetId;
    if (!target)
      target = (
        await this.send<{ targetId: string }>("Target.createTarget", { url: "about:blank" })
      ).targetId;
    const { sessionId } = await this.send<{ sessionId: string }>("Target.attachToTarget", {
      targetId: target,
      flatten: true,
    });
    return { sessionId, targetId: target };
  }

  close() {
    try {
      this.ws.close();
    } catch {
      // already closed
    }
  }
}
