// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Thin client for the OpenBase API. The admin key authenticates everything;
// X-OpenBase-Project scopes the public /v1 endpoints to one project.

const KEY = "openbase.adminKey";

export const auth = {
  get: () => sessionStorage.getItem(KEY) ?? "",
  set: (key: string) => sessionStorage.setItem(KEY, key),
  clear: () => sessionStorage.removeItem(KEY),
};

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

async function request(path: string, init: RequestInit & { project?: string } = {}) {
  const headers = new Headers(init.headers);
  headers.set("Authorization", "Bearer " + auth.get());
  if (init.project) headers.set("X-OpenBase-Project", init.project);
  if (init.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
  const res = await fetch(path, { ...init, headers });
  if (!res.ok) {
    let message = res.statusText;
    try {
      message = (await res.json()).message ?? message;
    } catch {
      // Non-JSON error body: keep the status text.
    }
    if (res.status === 401) window.dispatchEvent(new Event("openbase:unauthorized"));
    throw new ApiError(res.status, message);
  }
  return res;
}

export async function json<T>(path: string, init: RequestInit & { project?: string } = {}): Promise<T> {
  const res = await request(path, init);
  return res.status === 204 ? (undefined as T) : res.json();
}

export async function blob(path: string, project: string) {
  return (await request(path, { project, headers: { Accept: "application/octet-stream" } })).blob();
}

export type Project = {
  id: string;
  name: string;
  concurrency: number;
  defaultTimeout: number;
  createdAt: string;
  liveSessions?: number;
};
export type Key = { id: string; name: string; createdAt: string; key?: string };
export type Session = {
  id: string;
  status: string;
  createdAt: string;
  startedAt: string;
  endedAt?: string;
  expiresAt: string;
  region: string;
  keepAlive: boolean;
  proxyBytes: number;
  userMetadata?: Record<string, unknown>;
};
export type Usage = { browserMinutes: number; proxyBytes: number };
export type ReplayPage = { pageId: string; url: string; startTimeMs: number; endTimeMs: number };
export type Download = { pageId: string; status: string; downloadUrl?: string; completedAt?: string };
export type ConsoleEntry = { pageId: string; level: string; text: string; timestamp: number; source?: { url: string; line: number } };
export type NetworkEntry = {
  pageId: string;
  url: string;
  method: string;
  status?: number;
  resourceType?: string;
  durationMs?: number;
  encodedBytes?: number;
  errorText?: string;
};
export type NavigationViolation = { at: string; kind: string; source: string; target: string; rule?: string };
export type ExitUsage = {
  sessionId: string;
  bytesSent: number;
  bytesReceived: number;
  connections: number;
  refused: number;
  activeConnections: number;
  lastUsedAt: string;
};
export type Exit = {
  id: string;
  name: string;
  paired: boolean;
  online: boolean;
  paused: boolean;
  pausedOnMachine: boolean;
  maxConnections: number;
  maxBytesPerSec: number;
  activeConnections: number;
  address?: string;
  connectedAt?: string;
  createdAt: string;
  pairedAt?: string;
  pairingExpiresAt?: string;
  usage: ExitUsage[];
  pairingCode?: string;
};
export type ExitChange = { paused?: boolean; maxConnections?: number; maxBytesPerSec?: number };
export type FileDownload = { id: string; filename: string; size: number; sessionId: string; createdAt: string };

export type Fn = { id: string; name: string; createdAt: string; updatedAt: string };
export type Invocation = {
  id: string;
  functionId: string;
  sessionId: string;
  status: string;
  createdAt: string;
  startedAt?: string;
  endedAt?: string;
  cause?: { code: string; message: string };
};

export const api = {
  projects: () => json<Project[]>("/v1/x/admin/projects"),
  createProject: (name: string, concurrency?: number) =>
    json<Project>("/v1/x/admin/projects", { method: "POST", body: JSON.stringify({ name, concurrency }) }),
  updateProject: (id: string, v: Partial<Pick<Project, "name" | "concurrency" | "defaultTimeout">>) =>
    json<Project>("/v1/x/admin/projects/" + id, { method: "PATCH", body: JSON.stringify(v) }),
  keys: (project: string) => json<Key[]>("/v1/x/admin/projects/" + project + "/keys"),
  createKey: (project: string, name: string) =>
    json<Key>("/v1/x/admin/projects/" + project + "/keys", { method: "POST", body: JSON.stringify({ name }) }),
  revokeKey: (id: string) => json<void>("/v1/x/admin/keys/" + id, { method: "DELETE" }),
  sessions: (project: string, status?: string) =>
    json<Session[]>("/v1/sessions" + (status ? "?status=" + status : ""), { project }),
  session: (project: string, id: string) => json<Session>("/v1/sessions/" + id, { project }),
  release: (project: string, id: string) =>
    json<Session>("/v1/sessions/" + id, { project, method: "POST", body: JSON.stringify({ status: "REQUEST_RELEASE" }) }),
  debug: (project: string, id: string) => json<{ debuggerFullscreenUrl: string }>("/v1/sessions/" + id + "/debug", { project }),
  usage: (project: string) => json<Usage>("/v1/projects/" + project + "/usage", { project }),
  replays: (project: string, id: string) => json<{ pages: ReplayPage[]; pageCount: number }>("/v1/sessions/" + id + "/replays", { project }),
  playlist: (project: string, id: string, page: string) =>
    request("/v1/sessions/" + id + "/replays/" + page, { project }).then((r) => r.text()),
  downloadsMp4: (project: string, id: string) => json<{ downloads: Download[] }>("/v1/sessions/" + id + "/recording/downloads", { project }),
  requestMp4: (project: string, id: string) =>
    json<{ downloads: Download[] }>("/v1/sessions/" + id + "/recording/downloads", { project, method: "POST" }),
  console: (project: string, id: string) => json<{ entries: ConsoleEntry[]; dropped: number }>("/v1/x/sessions/" + id + "/console", { project }),
  stats: (project: string, id: string) =>
    json<{ enabled: boolean; samples: { t: number; wall: number; event?: string; rssBytes?: number; cpuPercent?: number; jsHeapBytes?: number; targets?: number }[]; dropped: number }>(
      "/v1/x/sessions/" + id + "/stats",
      { project },
    ),
  network: (project: string, id: string) => json<{ entries: NetworkEntry[]; dropped: number }>("/v1/x/sessions/" + id + "/network", { project }),
  violations: (project: string, id: string) =>
    json<{ violations: NavigationViolation[]; dropped: number }>("/v1/x/sessions/" + id + "/navigation-violations", { project }),
  functions: (project: string) => json<{ data: Fn[]; total: number }>("/v1/functions?limit=100", { project }),
  invocations: (project: string) => json<{ results: Invocation[]; total: number }>("/v1/x/functions/invocations?limit=50", { project }),
  exits: (project: string) => json<Exit[]>("/v1/x/exits", { project }),
  createExit: (project: string, name: string) => json<Exit>("/v1/x/exits", { project, method: "POST", body: JSON.stringify({ name }) }),
  updateExit: (project: string, id: string, v: ExitChange) =>
    json<Exit>("/v1/x/exits/" + id, { project, method: "PATCH", body: JSON.stringify(v) }),
  exitPairingCode: (project: string, id: string) => json<Exit>("/v1/x/exits/" + id + "/pairing-code", { project, method: "POST" }),
  deleteExit: (project: string, id: string) => json<void>("/v1/x/exits/" + id, { project, method: "DELETE" }),
  files: (project: string, id: string) => json<{ data: FileDownload[] } | FileDownload[]>("/v1/downloads?sessionId=" + id, { project }),
};
export type RunCost = { usd?: number; inputTokens?: number; outputTokens?: number };
export type Verdict = {
  id: string;
  runId: string;
  grader?: string;
  passed?: boolean;
  score?: number;
  reason?: string;
  details?: unknown;
  createdAt: string;
};
export type Run = {
  id: string;
  projectId: string;
  sessionId?: string;
  source: string;
  task: string;
  model: string;
  status: string;
  outcome?: string;
  score?: number;
  cost?: RunCost;
  metadata?: Record<string, unknown>;
  stepCount: number;
  startedAt: string;
  endedAt?: string;
  updatedAt: string;
  graderUrl?: string;
  verdicts?: Verdict[];
};
export type Step = {
  runId: string;
  seq: number;
  kind: string;
  name: string;
  sessionId?: string;
  input?: unknown;
  output?: unknown;
  error?: string;
  startedAt: string;
  durationMs: number;
  screenshotId?: string;
};

export const runsApi = {
  list: (project: string, sessionId: string) =>
    json<{ runs: Run[]; nextCursor?: string }>("/v1/x/runs?limit=200&sessionId=" + encodeURIComponent(sessionId), { project }),
  get: (project: string, id: string) => json<Run>("/v1/x/runs/" + id, { project }),
  steps: (project: string, id: string, after: number) =>
    json<{ steps: Step[]; nextAfter?: number }>("/v1/x/runs/" + id + "/steps?limit=1000&after=" + after, { project }),
  artifact: (project: string, id: string) => blob("/v1/x/artifacts/" + encodeURIComponent(id), project),
};
