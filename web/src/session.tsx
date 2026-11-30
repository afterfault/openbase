// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import type Hls from "hls.js";
import { type MouseEvent, useEffect, useRef, useState } from "react";
import { api, type ConsoleEntry, type FileDownload, type NavigationViolation, type NetworkEntry, type ReplayPage, blob } from "./api";
import { RunsPanel } from "./runs";
import { bytes, duration, Empty, ErrorLine, Status, useData, when } from "./ui";

const live = (s?: string) => s === "RUNNING" || s === "PENDING";

// sameOrigin keeps the path and query of a URL the server built with its
// public base, so the dashboard works under any host name.
const sameOrigin = (u: string) => {
  const url = new URL(u, location.origin);
  return location.origin + url.pathname + url.search;
};

export function SessionView({ project, id }: { project: string; id: string }) {
  const { data: s, error, reload } = useData(() => api.session(project, id), [project, id], 4000);
  const [tab, setTab] = useState("console");
  const [failed, setFailed] = useState<string>();
  const [seek, setSeek] = useState<Seek>();
  const release = async () => {
    try {
      await api.release(project, id);
      await reload();
    } catch (err) {
      setFailed(err instanceof Error ? err.message : String(err));
    }
  };
  return (
    <section>
      <p className="crumbs">
        <a href="#/">Projects</a> / <a href={"#/p/" + project + "/sessions"}>Sessions</a> / <span className="mono">{id.slice(0, 8)}</span>
      </p>
      <ErrorLine error={error ?? failed} />
      {s && (
        <>
          <div className="head">
            <div className="title-row">
              <h1>
                Session <span className="mono">{s.id.slice(0, 8)}</span>
              </h1>
              <Status value={s.status} />
            </div>
            {live(s.status) && (
              <button type="button" onClick={release}>
                End session
              </button>
            )}
          </div>
          <dl className="facts inline">
            <div>
              <dt>ID</dt>
              <dd className="mono">{s.id}</dd>
            </div>
            <div>
              <dt>Started</dt>
              <dd>{when(s.startedAt)}</dd>
            </div>
            <div>
              <dt>Duration</dt>
              <dd>{duration(s.startedAt, s.endedAt)}</dd>
            </div>
            <div>
              <dt>Region</dt>
              <dd>{s.region}</dd>
            </div>
            <div>
              <dt>Proxy traffic</dt>
              <dd>{bytes(s.proxyBytes)}</dd>
            </div>
            <div>
              <dt>Keep alive</dt>
              <dd>{s.keepAlive ? "Yes" : "No"}</dd>
            </div>
          </dl>
          {s.userMetadata && Object.keys(s.userMetadata).length > 0 && <pre className="meta">{JSON.stringify(s.userMetadata, null, 2)}</pre>}
          <div className="split">
            <div className="split-main">
              {s.status === "RUNNING" ? <LiveView project={project} id={id} /> : !live(s.status) && <Replay project={project} id={id} seek={seek} />}
            </div>
            <RunsPanel
              project={project}
              session={id}
              sessionLive={live(s.status)}
              onSeek={live(s.status) ? undefined : (at) => setSeek({ at, n: (seek?.n ?? 0) + 1 })}
            />
          </div>
          <nav className="tabs">
            {[
              ["console", "Console"],
              ["network", "Network"],
              ["files", "Downloads"],
              ["blocked", "Blocked"],
              ["stats", "Stats"],
            ].map(([key, label]) => (
              <button type="button" key={key} aria-current={tab === key ? "page" : undefined} onClick={() => setTab(key)}>
                {label}
              </button>
            ))}
          </nav>
          {tab === "console" && <Console project={project} id={id} running={live(s.status)} />}
          {tab === "network" && <Network project={project} id={id} running={live(s.status)} />}
          {tab === "files" && <Files project={project} id={id} />}
          {tab === "blocked" && <Blocked project={project} id={id} running={live(s.status)} />}
          {tab === "stats" && <Stats project={project} id={id} running={live(s.status)} />}
        </>
      )}
    </section>
  );
}

function LiveView({ project, id }: { project: string; id: string }) {
  const { data, error } = useData(() => api.debug(project, id), [project, id]);
  return (
    <div className="panel">
      <div className="head">
        <h2>Live view</h2>
        <p className="muted hint">Click or type in the page to take over. Watching does not keep the session alive.</p>
      </div>
      <ErrorLine error={error} />
      {data && <iframe className="viewer" title="Live view" src={sameOrigin(data.debuggerFullscreenUrl)} />}
    </div>
  );
}

// Seek asks the replay to show a moment, in epoch milliseconds; n makes
// repeated requests for the same moment distinct.
type Seek = { at: number; n: number };

// pageAt picks the replay page showing a moment and the offset into it, in seconds.
function pageAt(pages: ReplayPage[], at: number): [ReplayPage, number] | undefined {
  let found: ReplayPage | undefined;
  for (const p of pages) if (p.startTimeMs <= at && (!found || p.startTimeMs >= found.startTimeMs)) found = p;
  found ??= pages[0];
  if (!found) return undefined;
  const offset = Math.min(Math.max(0, at - found.startTimeMs), Math.max(0, found.endTimeMs - found.startTimeMs));
  return [found, offset / 1000];
}

function Replay({ project, id, seek }: { project: string; id: string; seek?: Seek }) {
  const { data, error } = useData(() => api.replays(project, id), [project, id], 10_000);
  const [page, setPage] = useState<ReplayPage>();
  const [jump, setJump] = useState<{ t: number; n: number }>();
  const pages = data?.pages;
  useEffect(() => {
    if (!seek || !pages) return;
    const hit = pageAt(pages, seek.at);
    if (!hit) return;
    setPage(hit[0]);
    setJump({ t: hit[1], n: seek.n });
  }, [seek, pages]);
  const current = page ?? data?.pages[0];
  return (
    <div className="panel">
      <div className="head">
        <h2>Recording</h2>
        {data && data.pageCount > 1 && (
          <nav className="pills">
            {data.pages.map((p) => (
              <button type="button" key={p.pageId} aria-current={current?.pageId === p.pageId ? "page" : undefined} onClick={() => {
                    setPage(p);
                    setJump(undefined);
                  }}
                >
                Page {Number(p.pageId) + 1}
              </button>
            ))}
          </nav>
        )}
      </div>
      <ErrorLine error={error} />
      {data && data.pageCount === 0 && <Empty>No recording. Sessions record when created with browserSettings.recordSession; rendering takes a few seconds after the session ends.</Empty>}
      {current && (
        <>
          <p className="muted url">{current.url}</p>
          <Player key={current.pageId} project={project} id={id} page={current.pageId} jump={jump} />
          <Mp4 project={project} id={id} page={current.pageId} />
        </>
      )}
    </div>
  );
}

function Player({ project, id, page, jump }: { project: string; id: string; page: string; jump?: { t: number; n: number } }) {
  const video = useRef<HTMLVideoElement>(null);
  const [failed, setFailed] = useState<string>();
  useEffect(() => {
    const v = video.current;
    if (!v || !jump) return;
    const go = () => {
      v.currentTime = jump.t;
      v.scrollIntoView({ block: "nearest" });
    };
    if (v.readyState >= 1) {
      go();
      return;
    }
    v.addEventListener("loadedmetadata", go, { once: true });
    return () => v.removeEventListener("loadedmetadata", go);
  }, [jump]);
  useEffect(() => {
    let hls: Hls | undefined;
    let url: string | undefined;
    (async () => {
      try {
        const text = await api.playlist(project, id, page);
        const local = text
          .split("\n")
          .map((l) => (l && !l.startsWith("#") ? sameOrigin(l) : l))
          .join("\n");
        url = URL.createObjectURL(new Blob([local], { type: "application/vnd.apple.mpegurl" }));
        if (!video.current) return;
        // hls.js is most of the bundle, so it loads only when a replay plays.
        const { default: HlsPlayer } = await import("hls.js");
        if (!video.current) return;
        if (HlsPlayer.isSupported()) {
          hls = new HlsPlayer();
          hls.loadSource(url);
          hls.attachMedia(video.current);
        } else {
          setFailed("This browser cannot play HLS here. Download the MP4 instead.");
        }
      } catch (err) {
        setFailed(err instanceof Error ? err.message : String(err));
      }
    })();
    return () => {
      hls?.destroy();
      if (url) URL.revokeObjectURL(url);
    };
  }, [project, id, page]);
  return (
    <>
      <ErrorLine error={failed} />
      {/* biome-ignore lint/a11y/useMediaCaption: screen recordings have no audio */}
      <video ref={video} className="viewer" controls playsInline />
    </>
  );
}

function Mp4({ project, id, page }: { project: string; id: string; page: string }) {
  const { data, reload } = useData(() => api.downloadsMp4(project, id), [project, id], 3000);
  const [failed, setFailed] = useState<string>();
  const d = data?.downloads.find((x) => x.pageId === page);
  const request = async () => {
    try {
      await api.requestMp4(project, id);
      await reload();
    } catch (err) {
      setFailed(err instanceof Error ? err.message : String(err));
    }
  };
  return (
    <p className="row">
      {d?.status === "COMPLETED" && d.downloadUrl ? (
        <a className="button" href={d.downloadUrl} download>
          Download MP4
        </a>
      ) : d?.status === "PENDING" ? (
        <span className="muted">Preparing MP4…</span>
      ) : (
        <button type="button" className="quiet" onClick={request}>
          {d?.status === "FAILED" ? "Retry MP4" : "Prepare MP4"}
        </button>
      )}
      <ErrorLine error={failed} />
    </p>
  );
}

function Console({ project, id, running }: { project: string; id: string; running: boolean }) {
  const [level, setLevel] = useState("");
  const { data, error } = useData(() => api.console(project, id), [project, id], running ? 3000 : 0);
  const rows = (data?.entries ?? []).filter((e: ConsoleEntry) => !level || e.level === level);
  return (
    <>
      <div className="head">
        <select value={level} onChange={(e) => setLevel(e.target.value)} aria-label="Level">
          <option value="">All levels</option>
          {["log", "info", "warning", "error", "debug"].map((l) => (
            <option key={l}>{l}</option>
          ))}
        </select>
        {!!data?.dropped && <span className="muted">{data.dropped} events dropped</span>}
      </div>
      <ErrorLine error={error} />
      {data && rows.length === 0 && <Empty>No console messages.</Empty>}
      {rows.length > 0 && (
        <table className="log">
          <tbody>
            {rows.map((e, i) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: log lines have no ID
              <tr key={i} className={"level-" + e.level}>
                <td className="mono muted">{new Date(e.timestamp).toLocaleTimeString()}</td>
                <td>{e.level}</td>
                <td className="mono wrap">{e.text}</td>
                <td className="mono muted wrap">{e.source?.url ? e.source.url.split("/").pop() + ":" + e.source.line : ""}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function Network({ project, id, running }: { project: string; id: string; running: boolean }) {
  const { data, error } = useData(() => api.network(project, id), [project, id], running ? 3000 : 0);
  const rows: NetworkEntry[] = data?.entries ?? [];
  return (
    <>
      <ErrorLine error={error} />
      {!!data?.dropped && <p className="muted">{data.dropped} requests dropped</p>}
      {data && rows.length === 0 && <Empty>No network requests.</Empty>}
      {rows.length > 0 && (
        <table className="log">
          <thead>
            <tr>
              <th>Status</th>
              <th>Method</th>
              <th>URL</th>
              <th>Type</th>
              <th>Size</th>
              <th>Time</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r, i) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: request IDs repeat across pages
              <tr key={i} className={r.errorText || (r.status ?? 0) >= 400 ? "level-error" : ""}>
                <td className="num">{r.errorText ? "failed" : r.status}</td>
                <td>{r.method}</td>
                <td className="mono wrap" title={r.errorText}>
                  {r.url}
                </td>
                <td>{r.resourceType}</td>
                <td className="num">{bytes(r.encodedBytes)}</td>
                <td className="num">{r.durationMs ? Math.round(r.durationMs) + " ms" : ""}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

const kindLabel: Record<string, string> = {
  domain: "Domain",
  url: "URL",
  private_network: "Private network",
  exit: "Home exit",
  download: "Download",
};
const sourceLabel: Record<string, string> = { proxy: "Proxy", browser: "Browser", download: "Download check" };

// Blocked lists what the session's navigation policy refused.
function Blocked({ project, id, running }: { project: string; id: string; running: boolean }) {
  const { data, error } = useData(() => api.violations(project, id), [project, id], running ? 3000 : 0);
  const rows: NavigationViolation[] = data?.violations ?? [];
  return (
    <>
      <ErrorLine error={error} />
      {!!data?.dropped && <p className="muted">{data.dropped} more not stored</p>}
      {data && rows.length === 0 && <Empty>Nothing was blocked in this session.</Empty>}
      {rows.length > 0 && (
        <table className="log">
          <thead>
            <tr>
              <th>Time</th>
              <th>Kind</th>
              <th>Where</th>
              <th>Destination</th>
              <th>Rule</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((v, i) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: violations have no ID
              <tr key={i}>
                <td className="mono muted">{new Date(v.at).toLocaleTimeString()}</td>
                <td>{kindLabel[v.kind] ?? v.kind}</td>
                <td>{sourceLabel[v.source] ?? v.source}</td>
                <td className="mono wrap">{v.target}</td>
                <td className="mono muted wrap">{v.rule}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function Files({ project, id }: { project: string; id: string }) {
  const { data, error } = useData(() => api.files(project, id), [project, id]);
  const list: FileDownload[] = Array.isArray(data) ? data : (data?.data ?? []);
  const save = async (f: FileDownload) => {
    const b = await blob("/v1/downloads/" + f.id, project);
    const a = document.createElement("a");
    a.href = URL.createObjectURL(b);
    a.download = f.filename;
    a.click();
    URL.revokeObjectURL(a.href);
  };
  return (
    <>
      <ErrorLine error={error} />
      {data && list.length === 0 && <Empty>No files were downloaded in this session.</Empty>}
      {list.length > 0 && (
        <table>
          <tbody>
            {list.map((f) => (
              <tr key={f.id}>
                <td>{f.filename}</td>
                <td className="num">{bytes(f.size)}</td>
                <td>{when(f.createdAt)}</td>
                <td className="right">
                  <button type="button" className="quiet" onClick={() => save(f)}>
                    Save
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

type StatSample = { t: number; wall: number; event?: string; rssBytes?: number; cpuPercent?: number; jsHeapBytes?: number; targets?: number };

// Series of the stats timeline, drawn as small multiples on one time axis.
const statSeries: { key: "rssBytes" | "jsHeapBytes" | "cpuPercent" | "targets"; label: string; fmt: (v: number) => string }[] = [
  { key: "rssBytes", label: "Browser memory", fmt: (v) => bytes(v) },
  { key: "jsHeapBytes", label: "JS heap", fmt: (v) => bytes(v) },
  { key: "cpuPercent", label: "CPU", fmt: (v) => Math.round(v) + "%" },
  { key: "targets", label: "Open targets", fmt: (v) => String(v) },
];

// Stats draws the session stats timeline (browserSettings.statsTimeline).
function Stats({ project, id, running }: { project: string; id: string; running: boolean }) {
  const { data, error } = useData(() => api.stats(project, id), [project, id], running ? 5000 : 0);
  const [at, setAt] = useState<number>();
  const all: StatSample[] = data?.samples ?? [];
  const samples = all.filter((s) => !s.event);
  const events = all.filter((s) => s.event);
  const end = Math.max(1, ...all.map((s) => s.t));
  const w = 720;
  const h = 64;
  const x = (t: number) => (t / end) * w;
  const near = at === undefined ? undefined : samples.reduce<StatSample | undefined>((b, s) => (!b || Math.abs(s.t - at) < Math.abs(b.t - at) ? s : b), undefined);
  const move = (e: MouseEvent<SVGSVGElement>) => {
    const r = e.currentTarget.getBoundingClientRect();
    setAt(((e.clientX - r.left) / r.width) * end);
  };
  return (
    <>
      <ErrorLine error={error} />
      {data && !data.enabled && <Empty>The stats timeline is off for this session. Create it with browserSettings.statsTimeline: true.</Empty>}
      {data?.enabled && samples.length === 0 && <Empty>No samples yet.</Empty>}
      {!!data?.dropped && <p className="muted">{data.dropped} samples dropped</p>}
      {samples.length > 0 && (
        <div className="stats">
          <p className="muted stats-readout">
            {near ? (
              <>
                <span className="mono">{(near.t / 1000).toFixed(1)} s</span>
                {statSeries.map((s) => <span key={s.key}>{s.label} {s.fmt(near[s.key] ?? 0)}</span>)}
              </>
            ) : (
              <>
                {samples.length} samples over {(end / 1000).toFixed(0)} s, one a second. {events.length > 0 && events.length + " agent events marked."}
              </>
            )}
          </p>
          {statSeries.map((s) => {
            // A missing value is a zero: older agents left zeros out of samples.
            if (!samples.some((p) => p[s.key] !== undefined)) return null;
            const pts = samples;
            const top = Math.max(1, ...pts.map((p) => p[s.key] ?? 0));
            const y = (v: number) => h - 4 - (v / top) * (h - 8);
            return (
              <figure key={s.key} className="stat">
                <figcaption>
                  <span>{s.label}</span>
                  <span className="muted">peak {s.fmt(top)}</span>
                </figcaption>
                <svg viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" role="img" aria-label={s.label + " over time"} onMouseMove={move} onMouseLeave={() => setAt(undefined)}>
                  {events.map((e, i) => (
                    // biome-ignore lint/suspicious/noArrayIndexKey: events can share a time
                    <line key={i} className="stat-event" x1={x(e.t)} x2={x(e.t)} y1={0} y2={h}>
                      <title>{e.event}</title>
                    </line>
                  ))}
                  <polyline className="stat-line" points={pts.map((p) => x(p.t) + "," + y(p[s.key] ?? 0)).join(" ")} vectorEffect="non-scaling-stroke" />
                  {near && <line className="stat-cursor" x1={x(near.t)} x2={x(near.t)} y1={0} y2={h} vectorEffect="non-scaling-stroke" />}
                </svg>
              </figure>
            );
          })}
          {events.length > 0 && (
            <ul className="stat-events">
              {events.map((e, i) => (
                // biome-ignore lint/suspicious/noArrayIndexKey: events can share a time
                <li key={i}>
                  <span className="mono">{(e.t / 1000).toFixed(1)} s</span> {e.event}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </>
  );
}
