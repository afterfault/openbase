-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE runs (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    session_id text,
    source text NOT NULL CHECK (source IN ('api','mcp')),
    task text NOT NULL DEFAULT '',
    model text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'running' CHECK (status IN ('running','completed','passed','failed','error','aborted')),
    outcome text NOT NULL DEFAULT '',
    score double precision CHECK (score BETWEEN 0 AND 1),
    cost_usd double precision CHECK (cost_usd >= 0),
    input_tokens bigint CHECK (input_tokens >= 0),
    output_tokens bigint CHECK (output_tokens >= 0),
    metadata jsonb CHECK (metadata IS NULL OR jsonb_typeof(metadata) = 'object'),
    step_count integer NOT NULL DEFAULT 0 CHECK (step_count >= 0),
    started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ended_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((status = 'running') = (ended_at IS NULL))
);
CREATE INDEX runs_project_started ON runs (project_id,started_at DESC,id DESC);
CREATE INDEX runs_session_started ON runs (project_id,session_id,started_at DESC,id DESC) WHERE session_id IS NOT NULL;
CREATE TABLE run_steps (
    run_id text NOT NULL REFERENCES runs ON DELETE CASCADE,
    seq integer NOT NULL CHECK (seq > 0),
    kind text NOT NULL CHECK (kind IN ('tool','cdp','note')),
    name text NOT NULL CHECK (name <> ''),
    session_id text,
    input json,
    output json,
    error text NOT NULL DEFAULT '',
    started_at timestamptz NOT NULL,
    duration_ms bigint NOT NULL CHECK (duration_ms >= 0),
    screenshot_id text,
    PRIMARY KEY (run_id,seq)
);
CREATE TABLE run_verdicts (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    run_id text NOT NULL REFERENCES runs ON DELETE CASCADE,
    grader text NOT NULL DEFAULT '',
    passed boolean,
    score double precision CHECK (score BETWEEN 0 AND 1),
    reason text NOT NULL DEFAULT '',
    details json,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX run_verdicts_run ON run_verdicts (run_id,created_at,id);
