-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Compiled functions: a recorded run turned into a typed program that
-- repeats it without a model (docs/compile.md). Each repair that works
-- adds a version; a repair made by the server's repair command is kept as a
-- candidate version until someone promotes it. Runs record which version
-- ran, where one paused for a repair, and the answer. Values the run was
-- called with are not kept.
CREATE TABLE compiled_functions (
    id text PRIMARY KEY DEFAULT 'cfn_' || substr(md5(gen_random_uuid()::text), 1, 16),
    project_id text NOT NULL REFERENCES projects,
    name text NOT NULL,
    origin text NOT NULL,
    source_run text NOT NULL,
    latest integer NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON compiled_functions
    FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();

CREATE TABLE compiled_versions (
    function_id text NOT NULL REFERENCES compiled_functions ON DELETE CASCADE,
    version integer NOT NULL,
    manifest jsonb NOT NULL,
    hash text NOT NULL,
    reason text NOT NULL DEFAULT '',
    candidate boolean NOT NULL DEFAULT false,
    base integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (function_id, version)
);

CREATE TABLE compiled_runs (
    id text PRIMARY KEY DEFAULT 'crun_' || substr(md5(gen_random_uuid()::text), 1, 16),
    project_id text NOT NULL REFERENCES projects,
    function_id text NOT NULL REFERENCES compiled_functions ON DELETE CASCADE,
    version integer NOT NULL,
    session_id text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'running',
    step text NOT NULL DEFAULT '',
    need jsonb,
    answer jsonb,
    output jsonb,
    error text NOT NULL DEFAULT '',
    promoted integer NOT NULL DEFAULT 0,
    candidate integer NOT NULL DEFAULT 0,
    steps jsonb,
    started_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);
CREATE INDEX compiled_runs_function ON compiled_runs (function_id, started_at DESC);
CREATE INDEX compiled_runs_started ON compiled_runs (started_at);
-- capture: the MCP connection's current run records calls for compile
-- with their values (run_start compile:true); otherwise only their shapes.
ALTER TABLE mcp_sessions ADD COLUMN capture boolean NOT NULL DEFAULT false;

CREATE INDEX compiled_runs_live ON compiled_runs (updated_at) WHERE status IN ('running', 'paused');
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON compiled_runs
    FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();
