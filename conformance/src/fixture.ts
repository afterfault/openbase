// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { performance } from "node:perf_hooks";
import Browserbase, { type ClientOptions } from "@browserbasehq/sdk";
import type { Config } from "./config";
import { type Exchange, shape } from "./report";
import {
  createValidator,
  escapePath,
  operationEntries,
  readSpec,
  sdkOperations,
} from "./schema";

export const sessionCreate = "POST /v1/sessions";
export const sessionGet = "GET /v1/sessions/{id}";
export const sessionRelease = "POST /v1/sessions/{id}";
export const sessionList = "GET /v1/sessions";
export const projectList = "GET /v1/projects";
export const projectGet = "GET /v1/projects/{id}";
export const extensionCreate = "POST /v1/extensions";
export const extensionGet = "GET /v1/extensions/{id}";
export const extensionDelete = "DELETE /v1/extensions/{id}";
export const contextDelete = "DELETE /v1/contexts/{id}";
export const labelDelete = "DELETE /v1/labels/{labelId}";
export const downloadDelete = "DELETE /v1/downloads/{id}";
export const debug = "GET /v1/sessions/{id}/debug";
export const logs = "GET /v1/sessions/{id}/logs";

const spec = readSpec();
const validate = createValidator(spec);
const routes = [
  ...operationEntries(spec).map(([operation]) => operation),
  ...Object.keys(sdkOperations),
]
  .sort((a, b) => Number(a.includes("{")) - Number(b.includes("{")))
  .map((operation) => {
    const [method, path] = operation.split(" ");
    return {
      operation,
      method,
      path,
      pattern: new RegExp(
        `^${path
          .split("/")
          .map((segment) =>
            segment.startsWith("{")
              ? "([^/]+)"
              : segment.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
          )
          .join("/")}$`,
      ),
    };
  });

function matchRoute(method: string, pathname: string) {
  for (const route of routes) {
    if (route.method !== method) continue;
    const match = route.pattern.exec(pathname);
    if (match)
      return {
        ...route,
        id: match[1] ? decodeURIComponent(match[1]) : undefined,
      };
  }
  throw new TestFailure("Unexpected API route in client request");
}

export class TestFailure extends Error {}
export function check(condition: unknown, message: string): asserts condition {
  if (!condition) throw new TestFailure(message);
}

type RequestOptions = {
  id?: string;
  query?: Record<string, string>;
  key?: "none" | "wrong" | "second" | "bearer";
  body?: unknown;
  accept?: string;
};
type Resource = { remove: string; id: string; key?: "second" };
type Lifetime = {
  seenAt: number;
  startedAt?: number;
  endedAt?: number;
  terminal?: boolean;
};
const terminalStatuses = new Set(["COMPLETED", "ERROR", "TIMED_OUT"]);
const creates = new Map([
  [sessionCreate, sessionRelease],
  [extensionCreate, extensionDelete],
  ["POST /v1/contexts", contextDelete],
  ["POST /v1/labels", labelDelete],
]);
const objectBody = (body: unknown): Record<string, unknown> | undefined =>
  typeof body === "object" && body !== null && !Array.isArray(body)
    ? (body as Record<string, unknown>)
    : undefined;

export class Fixture {
  readonly api: Browserbase;
  readonly exchanges: Exchange[] = [];
  readonly observations: Record<string, number> = {};
  readonly violations = new Set<string>();
  private readonly resources: Resource[] = [];
  private readonly sessions = new Map<string, Lifetime>();
  private readonly secrets: Set<string>;
  private readonly pending = new Set<Promise<Response>>();
  private closing = false;

  constructor(
    readonly config: Config,
    private readonly operations: readonly string[],
  ) {
    this.api = new Browserbase({
      apiKey: config.key,
      baseURL: config.base.origin,
      maxRetries: 0,
      timeout: 15_000,
      fetch: this.fetch,
    });
    this.secrets = new Set(
      [config.key, config.keyB].filter((key): key is string => !!key),
    );
  }

  timing(name: string, since: number) {
    this.observations[name] = Math.round(performance.now() - since);
  }

  private redact = (value: string) => {
    for (const secret of this.secrets) {
      value = value
        .replaceAll(secret, "[redacted]")
        .replaceAll(escapePath(secret), "[redacted]");
    }
    return value;
  };

  track(remove: string, id: string, key?: "second") {
    if (
      !this.resources.some(
        (resource) => resource.remove === remove && resource.id === id,
      )
    ) {
      this.resources.push({ remove, id, key });
    }
  }

  observe(
    method: string,
    path: string,
    status: number,
    media: string,
    body: unknown,
    second = false,
  ) {
    const route = matchRoute(method, path);
    const { operation, id } = route;
    if (!this.operations.includes(operation))
      this.violations.add(`Undeclared operation ${operation}`);
    const object = objectBody(body);
    if (typeof object?.signingKey === "string" && object.signingKey)
      this.secrets.add(object.signingKey);
    if (status >= 200 && status < 300) {
      const deletion = creates.get(operation);
      if (deletion && typeof object?.id === "string" && object.id) {
        this.track(deletion, object.id, second ? "second" : undefined);
        if (operation === sessionCreate)
          this.sessions.set(object.id, { seenAt: Date.now() });
      }
      this.updateLifetime(object);
      if (route.method === "DELETE" && id) this.forget(operation, id);
    }
    const result = validate(operation, status, media, body, this.config.target);
    this.exchanges.push({
      method,
      path: route.path,
      status,
      shape: shape(body, this.redact),
      ...(result.extras.length
        ? { extras: result.extras.map(this.redact) }
        : {}),
    });
    for (const error of result.errors)
      this.violations.add(`${operation} HTTP ${status}: ${this.redact(error)}`);
  }

  private updateLifetime(body: Record<string, unknown> | undefined) {
    if (typeof body?.id !== "string") return;
    const lifetime = this.sessions.get(body.id);
    if (!lifetime) return;
    if (
      typeof body.startedAt === "string" &&
      Number.isFinite(Date.parse(body.startedAt))
    ) {
      lifetime.startedAt = Date.parse(body.startedAt);
    }
    if (typeof body.status === "string" && terminalStatuses.has(body.status)) {
      lifetime.terminal = true;
      const endedAt =
        typeof body.endedAt === "string" ? Date.parse(body.endedAt) : NaN;
      lifetime.endedAt = Number.isFinite(endedAt)
        ? endedAt
        : (lifetime.endedAt ?? Date.now());
    }
  }

  private forget(operation: string, id: string) {
    const index = this.resources.findIndex(
      (resource) => resource.remove === operation && resource.id === id,
    );
    if (index !== -1) this.resources.splice(index, 1);
  }

  upgrade(status: number, legacy: boolean, body?: unknown) {
    this.exchanges.push({
      method: "GET",
      path: legacy ? "Legacy connect" : "connectUrl",
      status,
      shape: shape(body, this.redact),
    });
  }

  private async send(
    input: URL | string | Request,
    init?: RequestInit,
  ): Promise<Response> {
    const url = new URL(input instanceof Request ? input.url : input);
    check(
      url.origin === this.config.base.origin,
      "Client attempted an HTTP request outside the conformance API origin",
    );
    const method = (
      init?.method ?? (input instanceof Request ? input.method : "GET")
    ).toUpperCase();
    const route = matchRoute(method, url.pathname);
    const requestHeaders = new Headers(
      init?.headers ?? (input instanceof Request ? input.headers : undefined),
    );
    const signal = AbortSignal.any([
      AbortSignal.timeout(15_000),
      ...(init?.signal ? [init.signal] : []),
    ]);
    const options = {
      ...init,
      redirect: "manual" as const,
      signal,
      duplex: "half" as const,
    };
    const response = await fetch(input, options).catch(() => {
      throw new TestFailure(`${route.operation} transport failed or timed out`);
    });
    const media = (response.headers.get("content-type") ?? "")
      .split(";")[0]
      .trim()
      .toLowerCase();
    let body: unknown;
    if (response.body) {
      const bytes = new Uint8Array(
        await response
          .clone()
          .arrayBuffer()
          .catch(() => {
            this.violations.add(
              `${route.operation} HTTP ${response.status}: Could not read response body`,
            );
            return new ArrayBuffer(0);
          }),
      );
      if (
        bytes.length &&
        (media === "application/json" || media.endsWith("+json"))
      ) {
        try {
          body = JSON.parse(new TextDecoder().decode(bytes));
        } catch {
          this.violations.add(
            `${route.operation} HTTP ${response.status}: Invalid JSON`,
          );
          body = bytes;
        }
      } else if (
        bytes.length ||
        media === "application/zip" ||
        media === "application/octet-stream"
      ) {
        body = media.startsWith("text/")
          ? new TextDecoder().decode(bytes)
          : bytes;
      }
    }
    this.observe(
      method,
      url.pathname,
      response.status,
      media,
      body,
      !!this.config.keyB &&
        requestHeaders.get("x-bb-api-key") === this.config.keyB,
    );
    return response;
  }

  private record(
    input: URL | string | Request,
    init?: RequestInit,
    cleaning = false,
  ) {
    check(
      cleaning || !this.closing,
      "Test attempted an API request after cleanup began",
    );
    const pending = this.send(input, init);
    this.pending.add(pending);
    const done = () => {
      this.pending.delete(pending);
    };
    void pending.then(done, done);
    return pending;
  }

  readonly fetch: NonNullable<ClientOptions["fetch"]> = (input, init) =>
    this.record(
      input as string | URL | Request,
      init as RequestInit,
    ) as ReturnType<NonNullable<ClientOptions["fetch"]>>;

  async request<T = unknown>(
    operation: string,
    expected: number | number[],
    opts: RequestOptions = {},
    cleaning = false,
  ): Promise<T> {
    const [method, path] = operation.split(" ");
    const url = new URL(
      opts.id === undefined
        ? path
        : path.replace(/\{[^}]+\}/, encodeURIComponent(opts.id)),
      this.config.base,
    );
    const headers = new Headers({ Accept: opts.accept ?? "application/json" });
    for (const [key, value] of Object.entries(opts.query ?? {}))
      url.searchParams.set(key, value);
    if (opts.key === "bearer")
      headers.set("Authorization", `Bearer ${this.config.key}`);
    else if (opts.key !== "none") {
      const key =
        opts.key === "second"
          ? this.config.keyB
          : opts.key === "wrong"
            ? "unrecognized-conformance-key"
            : this.config.key;
      check(key, "Test API key is missing");
      headers.set("X-BB-API-Key", key);
    }
    const form = opts.body instanceof FormData ? opts.body : undefined;
    if (opts.body !== undefined && !form)
      headers.set("Content-Type", "application/json");
    const response = await this.record(
      url,
      { method, headers, body: form ?? JSON.stringify(opts.body) },
      cleaning,
    );
    const statuses = Array.isArray(expected) ? expected : [expected];
    if (!statuses.includes(response.status)) {
      await response.body?.cancel();
      throw new TestFailure(
        `${operation} expected HTTP ${statuses.join(" or ")}, received HTTP ${response.status}`,
      );
    }
    const media = response.headers.get("content-type") ?? "";
    if (media.startsWith("application/json"))
      return (await response.json()) as T;
    if (!response.body) return undefined as T;
    return new Uint8Array(await response.arrayBuffer()) as T;
  }

  release(id: string) {
    return this.request<Browserbase.Session>(sessionRelease, 200, {
      id,
      body: { status: "REQUEST_RELEASE" },
    });
  }

  async cleanup() {
    this.closing = true;
    await Promise.allSettled(this.pending);
    const resources = [...this.resources].sort(
      (a, b) =>
        Number(b.remove === sessionRelease) -
        Number(a.remove === sessionRelease),
    );
    for (const resource of resources) {
      if (
        resource.remove === sessionRelease &&
        this.sessions.get(resource.id)?.terminal
      )
        continue;
      try {
        if (resource.remove === sessionRelease) {
          const released = await this.request<Browserbase.Session>(
            sessionRelease,
            200,
            {
              id: resource.id,
              key: resource.key,
              body: { status: "REQUEST_RELEASE" },
            },
            true,
          );
          check(
            released.status === "COMPLETED",
            "cleanup release did not return COMPLETED",
          );
        } else {
          await this.request(
            resource.remove,
            204,
            { id: resource.id, key: resource.key },
            true,
          );
        }
      } catch (error) {
        this.violations.add(
          `Cleanup ${resource.remove}: ${error instanceof TestFailure ? error.message : "request failed"}`,
        );
      }
    }
  }

  browserMinutes() {
    const duration = [...this.sessions.values()].reduce(
      (total, session) =>
        total +
        Math.max(
          0,
          (session.endedAt ?? Date.now()) -
            (session.startedAt ?? session.seenAt),
        ),
      0,
    );
    return duration / 60_000;
  }
}
