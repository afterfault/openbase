-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- MCP server: per-project evaluate gate, agent artifacts, visual baselines and
-- human handoff links.
ALTER TABLE projects ADD COLUMN mcp_evaluate boolean NOT NULL DEFAULT false;

-- Files produced for agents: screenshots, flow videos, diff images, HAR files.
CREATE TABLE mcp_artifacts (
    id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects,
    session_id text,
    kind text NOT NULL CHECK (kind IN ('screenshot','video','gif','diff','har','trace')),
    name text NOT NULL,
    content_type text NOT NULL,
    size bigint NOT NULL CHECK (size >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mcp_artifacts_project ON mcp_artifacts (project_id,created_at DESC);
CREATE INDEX mcp_artifacts_session ON mcp_artifacts (session_id) WHERE session_id IS NOT NULL;

-- A named baseline is a set of shots (one per viewport or label).
CREATE TABLE visual_baselines (
    project_id text NOT NULL REFERENCES projects,
    name text NOT NULL CHECK (name <> ''),
    shot text NOT NULL CHECK (shot <> ''),
    artifact_id text NOT NULL REFERENCES mcp_artifacts,
    width integer NOT NULL,
    height integer NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id,name,shot)
);

CREATE TABLE handoffs (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    session_id text NOT NULL,
    digest bytea NOT NULL UNIQUE CHECK (octet_length(digest) = 32),
    message text NOT NULL DEFAULT '',
    allow_input boolean NOT NULL DEFAULT true,
    expires_at timestamptz NOT NULL,
    done_at timestamptz,
    note text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX handoffs_session ON handoffs (session_id);
