// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useRef, useState } from "react";
import { type Run, runsApi, type Step } from "./api";
import { Empty, ErrorLine, useData, when } from "./ui";

const runTones: Record<string, string> = { running: "live", passed: "live", failed: "bad", error: "bad", aborted: "wait" };

function RunStatus({ value }: { value: string }) {
  return <span className={"status " + (runTones[value] ?? "")}>{value}</span>;
}

const ms = (iso: string) => new Date(iso).getTime();

function span(msec: number) {
  if (msec < 1000) return Math.round(msec) + " ms";
  if (msec < 60_000) return (msec / 1000).toFixed(1) + " s";
  return Math.floor(msec / 60_000) + "m " + Math.round((msec % 60_000) / 1000) + "s";
}

function money(c: Run["cost"]) {
  if (!c) return "";
  const parts: string[] = [];
  if (c.usd !== undefined) parts.push("$" + c.usd.toFixed(c.usd < 1 ? 4 : 2));
  if (c.inputTokens !== undefined || c.outputTokens !== undefined)
    parts.push((c.inputTokens ?? 0).toLocaleString() + " in / " + (c.outputTokens ?? 0).toLocaleString() + " out");
  return parts.join(" · ");
}

// RunsPanel lists the eval runs attached to a session and shows the selected
// run's steps as a timeline. onSeek receives a step's start time (epoch ms).
export function RunsPanel({
  project,
  session,
  sessionLive,
  onSeek,
}: {
  project: string;
  session: string;
  sessionLive: boolean;
  onSeek?: (atMs: number) => void;
}) {
  const [poll, setPoll] = useState(3000);
  const { data, error } = useData(() => runsApi.list(project, session), [project, session, poll], poll);
  const [picked, setPicked] = useState<string>();
  const runs = data?.runs ?? [];
  const active = runs.some((r) => r.status === "running");
  useEffect(() => {
    if (data) setPoll(active || sessionLive ? 3000 : 0);
  }, [data, active, sessionLive]);
  const current = runs.find((r) => r.id === picked) ?? runs[0];
  return (
    <div className="panel runs">
      <h2>Runs</h2>
      <ErrorLine error={error} />
      {data && runs.length === 0 && (
        <Empty>No runs. Agents and eval harnesses attach one with POST /v1/x/runs and sessionId set to this session.</Empty>
      )}
      {runs.length > 1 && (
        <ul className="run-list">
          {runs.map((r) => (
            <li key={r.id}>
              <button type="button" aria-current={current?.id === r.id ? "true" : undefined} onClick={() => setPicked(r.id)}>
                <span className="run-task">{r.task || r.id.slice(0, 8)}</span>
                <RunStatus value={r.status} />
              </button>
            </li>
          ))}
        </ul>
      )}
      {current && <RunDetail key={current.id} project={project} id={current.id} onSeek={onSeek} />}
    </div>
  );
}

function RunDetail({ project, id, onSeek }: { project: string; id: string; onSeek?: (atMs: number) => void }) {
  const [poll, setPoll] = useState(3000);
  const { data: run, error } = useData(() => runsApi.get(project, id), [project, id, poll], poll);
  const running = run ? run.status === "running" : true;
  useEffect(() => {
    if (run) setPoll(run.status === "running" ? 3000 : 0);
  }, [run]);
  const { steps, error: stepsError } = useSteps(project, id, running);
  if (!run) return <ErrorLine error={error} />;
  // Steps may be reported with start times before the run was created.
  const start = steps.reduce((m, s) => Math.min(m, ms(s.startedAt)), ms(run.startedAt));
  const lastEnd = steps.reduce((m, s) => Math.max(m, ms(s.startedAt) + s.durationMs), start);
  const end = Math.max(run.endedAt ? ms(run.endedAt) : Date.now(), lastEnd, start + 1);
  return (
    <>
      <ErrorLine error={error ?? stepsError} />
      <div className="run-head">
        <p className="run-title">{run.task || <span className="muted">No task given</span>}</p>
        <RunStatus value={run.status} />
      </div>
      <dl className="run-facts">
        {run.model && <Fact label="Model" value={run.model} />}
        <Fact label="Started" value={when(run.startedAt)} />
        <Fact label="Duration" value={span(end - start)} />
        <Fact label="Steps" value={String(run.stepCount)} />
        {run.score !== undefined && <Fact label="Score" value={run.score.toFixed(2)} />}
        {run.cost && <Fact label="Cost" value={money(run.cost)} />}
      </dl>
      {run.outcome && <p className="run-outcome">{run.outcome}</p>}
      {run.verdicts && run.verdicts.length > 0 && (
        <div className="verdicts">
          <h3>Verdicts</h3>
          <ul>
            {run.verdicts.map((v) => (
              <li key={v.id}>
                <span className={"status " + (v.passed === undefined ? "" : v.passed ? "live" : "bad")}>
                  {v.passed === undefined ? "scored" : v.passed ? "pass" : "fail"}
                </span>
                {v.score !== undefined && <span className="mono">{v.score.toFixed(2)}</span>}
                <span className="muted">{v.grader || "grader"}</span>
                {v.reason && <span className="verdict-reason">{v.reason}</span>}
              </li>
            ))}
          </ul>
        </div>
      )}
      {steps.length === 0 ? (
        <p className="muted">{running ? "Waiting for steps…" : "This run recorded no steps."}</p>
      ) : (
        <ol className="timeline">
          {steps.map((s) => (
            <StepRow key={s.seq} project={project} step={s} start={start} total={end - start} onSeek={onSeek} />
          ))}
        </ol>
      )}
    </>
  );
}

function Fact({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt>{label}</dt>
      <dd>{value}</dd>
    </div>
  );
}

function StepRow({
  project,
  step,
  start,
  total,
  onSeek,
}: {
  project: string;
  step: Step;
  start: number;
  total: number;
  onSeek?: (atMs: number) => void;
}) {
  const left = Math.min(100, Math.max(0, ((ms(step.startedAt) - start) / total) * 100));
  const width = Math.max(0.75, Math.min(100 - left, (step.durationMs / total) * 100));
  const at = ms(step.startedAt);
  return (
    <li className={step.error ? "step failed" : "step"}>
      <button
        type="button"
        className="step-main"
        disabled={!onSeek}
        title={onSeek ? "Show this moment in the recording" : "The recording is available after the session ends"}
        onClick={() => onSeek?.(at)}
      >
        <span className="step-line">
          <span className="seq mono">{step.seq}</span>
          <span className="step-name mono">{step.name}</span>
          <span className="step-kind muted">{step.kind}</span>
          <span className="step-time mono muted">{span(step.durationMs)}</span>
        </span>
        <span className="bar" aria-hidden="true">
          <span style={{ left: left + "%", width: width + "%" }} />
        </span>
        {step.error && <span className="step-error">{step.error}</span>}
      </button>
      {step.screenshotId && <Shot project={project} id={step.screenshotId} label={"Step " + step.seq + " screenshot"} />}
    </li>
  );
}

// Shot loads a screenshot artifact with the API key and shows it as a
// thumbnail that opens larger on click.
function Shot({ project, id, label }: { project: string; id: string; label: string }) {
  const [src, setSrc] = useState<string>();
  const [failed, setFailed] = useState(false);
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    let live = true;
    // The dashboard's CSP allows data: images but not blob: URLs.
    runsApi
      .artifact(project, id)
      .then(
        (b) =>
          new Promise<string>((resolve, reject) => {
            const r = new FileReader();
            r.onload = () => resolve(String(r.result));
            r.onerror = () => reject(r.error);
            r.readAsDataURL(b);
          }),
      )
      .then((url) => live && setSrc(url))
      .catch(() => live && setFailed(true));
    return () => {
      live = false;
    };
  }, [project, id]);
  if (failed) return <span className="shot missing">no image</span>;
  if (!src) return <span className="shot" />;
  return (
    <>
      <button type="button" className="shot" onClick={() => dialog.current?.showModal()} aria-label={"Open " + label}>
        <img src={src} alt={label} />
      </button>
      <dialog ref={dialog} className="shot-view" onClick={() => dialog.current?.close()}>
        <img src={src} alt={label} />
      </dialog>
    </>
  );
}

// useSteps loads every step of a run, then polls for new ones while it runs.
function useSteps(project: string, id: string, running: boolean) {
  const [steps, setSteps] = useState<Step[]>([]);
  const [error, setError] = useState<string>();
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let all: Step[] = [];
    const tick = async () => {
      try {
        for (;;) {
          const page = await runsApi.steps(project, id, all.length ? all[all.length - 1].seq : 0);
          if (!live) return;
          all = all.concat(page.steps);
          if (page.nextAfter === undefined) break;
        }
        setSteps(all);
        setError(undefined);
      } catch (e) {
        if (live) setError(e instanceof Error ? e.message : String(e));
      }
      if (live && running) timer = setTimeout(tick, 3000);
    };
    tick();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [project, id, running]);
  return { steps, error };
}