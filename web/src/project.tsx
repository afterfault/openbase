// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { type FormEvent, useState } from "react";
import { api, type Fn, type Key, type Project } from "./api";
import { bytes, Copy, duration, Empty, ErrorLine, Status, useData, when } from "./ui";

const tabs = [
  ["sessions", "Sessions"],
  ["functions", "Functions"],
  ["keys", "API keys"],
  ["usage", "Usage"],
  ["settings", "Settings"],
] as const;

export function ProjectView({ id, tab }: { id: string; tab: string }) {
  const { data: projects, error } = useData(api.projects, [id]);
  const project = projects?.find((p) => p.id === id);
  return (
    <section>
      <p className="crumbs">
        <a href="#/">Projects</a> / <span>{project?.name ?? id}</span>
      </p>
      <nav className="tabs">
        {tabs.map(([key, label]) => (
          <a key={key} href={"#/p/" + id + "/" + key} aria-current={tab === key ? "page" : undefined}>
            {label}
          </a>
        ))}
      </nav>
      <ErrorLine error={error} />
      {projects && !project && <Empty>This project does not exist.</Empty>}
      {project && tab === "sessions" && <Sessions project={id} />}
      {project && tab === "functions" && <Functions project={id} />}
      {project && tab === "keys" && <Keys project={id} />}
      {project && tab === "usage" && <UsageView project={id} />}
      {project && tab === "settings" && <Settings project={project} />}
    </section>
  );
}

const filters = ["", "RUNNING", "PENDING", "COMPLETED", "ERROR", "TIMED_OUT"];

function Sessions({ project }: { project: string }) {
  const [status, setStatus] = useState("");
  const { data, error } = useData(() => api.sessions(project, status), [project, status], 5000);
  const sorted = data ? [...data].sort((a, b) => b.createdAt.localeCompare(a.createdAt)) : undefined;
  return (
    <>
      <div className="head">
        <h2>Sessions</h2>
        <select value={status} onChange={(e) => setStatus(e.target.value)} aria-label="Status">
          {filters.map((f) => (
            <option key={f} value={f}>
              {f ? f.replace("_", " ").toLowerCase() : "All statuses"}
            </option>
          ))}
        </select>
      </div>
      <ErrorLine error={error} />
      {sorted && sorted.length === 0 && <Empty>No sessions{status ? " with this status" : " yet. Create one with this project's API key"}.</Empty>}
      {sorted && sorted.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Status</th>
              <th>Session</th>
              <th>Started</th>
              <th>Duration</th>
              <th>Region</th>
              <th>Proxy</th>
            </tr>
          </thead>
          <tbody>
            {sorted.map((s) => (
              <tr key={s.id} className="link" onClick={() => (location.hash = "#/p/" + project + "/s/" + s.id)}>
                <td>
                  <Status value={s.status} />
                </td>
                <td className="mono">
                  <a href={"#/p/" + project + "/s/" + s.id}>{s.id.slice(0, 8)}</a>
                </td>
                <td>{when(s.startedAt)}</td>
                <td className="num">{duration(s.startedAt, s.endedAt)}</td>
                <td>{s.region}</td>
                <td className="num">{bytes(s.proxyBytes)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function Functions({ project }: { project: string }) {
  const fns = useData(() => api.functions(project), [project], 10000);
  const runs = useData(() => api.invocations(project), [project], 5000);
  const names = new Map((fns.data?.data ?? []).map((f: Fn) => [f.id, f.name]));
  return (
    <>
      <div className="head">
        <h2>Functions</h2>
      </div>
      <ErrorLine error={fns.error} />
      {fns.data && fns.data.data.length === 0 && (
        <Empty>
          No functions yet. Deploy with <code>openbase functions deploy</code>.
        </Empty>
      )}
      {fns.data && fns.data.data.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>Function</th>
              <th>Updated</th>
            </tr>
          </thead>
          <tbody>
            {fns.data.data.map((f) => (
              <tr key={f.id}>
                <td>{f.name}</td>
                <td className="mono">
                  {f.id.slice(0, 8)} <Copy text={f.id} />
                </td>
                <td>{when(f.updatedAt)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <div className="head">
        <h2>Recent invocations</h2>
      </div>
      <ErrorLine error={runs.error} />
      {runs.data && runs.data.results.length === 0 && <Empty>No invocations yet.</Empty>}
      {runs.data && runs.data.results.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Status</th>
              <th>Function</th>
              <th>Session</th>
              <th>Started</th>
              <th>Duration</th>
              <th>Cause</th>
            </tr>
          </thead>
          <tbody>
            {runs.data.results.map((r) => (
              <tr key={r.id}>
                <td>
                  <Status value={r.status} />
                </td>
                <td>{names.get(r.functionId) ?? r.functionId.slice(0, 8)}</td>
                <td className="mono">
                  <a href={"#/p/" + project + "/s/" + r.sessionId}>{r.sessionId.slice(0, 8)}</a>
                </td>
                <td>{when(r.startedAt ?? r.createdAt)}</td>
                <td className="num">{duration(r.startedAt, r.endedAt)}</td>
                <td>{r.cause ? r.cause.code + ": " + r.cause.message : ""}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function Keys({ project }: { project: string }) {
  const { data, error, reload } = useData(() => api.keys(project), [project]);
  const [name, setName] = useState("");
  const [created, setCreated] = useState<Key>();
  const [failed, setFailed] = useState<string>();
  const create = async (e: FormEvent) => {
    e.preventDefault();
    try {
      setCreated(await api.createKey(project, name.trim()));
      setName("");
      await reload();
    } catch (err) {
      setFailed(err instanceof Error ? err.message : String(err));
    }
  };
  const revoke = async (k: Key) => {
    if (!confirm("Revoke " + k.name + "? Clients using it stop working at once.")) return;
    try {
      await api.revokeKey(k.id);
      await reload();
    } catch (err) {
      setFailed(err instanceof Error ? err.message : String(err));
    }
  };
  return (
    <>
      <div className="head">
        <h2>API keys</h2>
        <form className="inline" onSubmit={create}>
          <input placeholder="Key name, e.g. production" value={name} onChange={(e) => setName(e.target.value)} maxLength={100} />
          <button type="submit" disabled={!name.trim()}>
            Create key
          </button>
        </form>
      </div>
      {created?.key && (
        <div className="notice">
          <p>Copy this key now. It is not shown again.</p>
          <p className="secret">
            <code>{created.key}</code> <Copy text={created.key} />
          </p>
          <p className="muted">
            Use it as <code>X-BB-API-Key</code> with any Browserbase SDK pointed at this server.
          </p>
        </div>
      )}
      <ErrorLine error={error ?? failed} />
      {data && data.length === 0 && <Empty>No keys. Create one to start sessions in this project.</Empty>}
      {data && data.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>Created</th>
              <th>ID</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {data.map((k) => (
              <tr key={k.id}>
                <td>{k.name}</td>
                <td>{when(k.createdAt)}</td>
                <td className="mono muted">{k.id}</td>
                <td className="right">
                  <button type="button" className="quiet danger" onClick={() => revoke(k)}>
                    Revoke
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function UsageView({ project }: { project: string }) {
  const { data, error } = useData(() => api.usage(project), [project], 15_000);
  return (
    <>
      <h2>Usage</h2>
      <ErrorLine error={error} />
      {data && (
        <dl className="figures">
          <div>
            <dt>Browser minutes</dt>
            <dd>{data.browserMinutes.toLocaleString()}</dd>
          </div>
          <div>
            <dt>Proxy traffic</dt>
            <dd>{bytes(data.proxyBytes)}</dd>
          </div>
        </dl>
      )}
    </>
  );
}

function Settings({ project }: { project: Project }) {
  const [name, setName] = useState(project.name);
  const [concurrency, setConcurrency] = useState(String(project.concurrency));
  const [timeout, setTimeoutValue] = useState(String(project.defaultTimeout));
  const [message, setMessage] = useState<string>();
  const [failed, setFailed] = useState<string>();
  const save = async (e: FormEvent) => {
    e.preventDefault();
    setMessage(undefined);
    setFailed(undefined);
    try {
      await api.updateProject(project.id, { name: name.trim(), concurrency: Number(concurrency), defaultTimeout: Number(timeout) });
      setMessage("Saved");
    } catch (err) {
      setFailed(err instanceof Error ? err.message : String(err));
    }
  };
  return (
    <form className="stack" onSubmit={save}>
      <h2>Settings</h2>
      <label>
        Name
        <input value={name} onChange={(e) => setName(e.target.value)} maxLength={100} />
      </label>
      <label>
        Concurrent sessions
        <input type="number" min={1} max={100000} value={concurrency} onChange={(e) => setConcurrency(e.target.value)} />
      </label>
      <label>
        Default timeout (seconds)
        <input type="number" min={60} max={21600} value={timeout} onChange={(e) => setTimeoutValue(e.target.value)} />
      </label>
      <p className="mono muted">Project ID {project.id}</p>
      <ErrorLine error={failed} />
      {message && <p className="ok">{message}</p>}
      <div>
        <button type="submit">Save</button>
      </div>
    </form>
  );
}
