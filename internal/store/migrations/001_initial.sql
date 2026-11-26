-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE projects (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    name text NOT NULL CHECK (name <> ''),
    owner_id text NOT NULL DEFAULT gen_random_uuid()::text,
    default_timeout integer NOT NULL DEFAULT 300 CHECK (default_timeout BETWEEN 60 AND 21600),
    concurrency integer NOT NULL CHECK (concurrency > 0),
    is_default boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX projects_one_default ON projects (is_default) WHERE is_default;
CREATE TABLE api_keys (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    project_id text NOT NULL REFERENCES projects,
    name text NOT NULL
);
CREATE TABLE extensions (
    id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects,
    file_name text NOT NULL,
    deleted boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE sessions (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    ended_at timestamptz,
    running_at timestamptz,
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','RUNNING','COMPLETED','TIMED_OUT','ERROR')),
    region text NOT NULL,
    keep_alive boolean NOT NULL,
    metadata jsonb,
    labels text[] NOT NULL DEFAULT '{}',
    extension_id text,
    viewport_width integer NOT NULL,
    viewport_height integer NOT NULL,
    record_session boolean NOT NULL,
    log_session boolean NOT NULL,
    agent_url text NOT NULL DEFAULT '',
    failure_reason text NOT NULL DEFAULT '',
    failure_detail text NOT NULL DEFAULT '',
    idempotency_key text,
    log_sequence bigint NOT NULL DEFAULT 0,
    logs_dropped bigint NOT NULL DEFAULT 0
);
CREATE INDEX sessions_project_created ON sessions (project_id,created_at DESC,id DESC);
CREATE INDEX sessions_live ON sessions (project_id) WHERE status IN ('PENDING','RUNNING');
CREATE INDEX sessions_idempotency ON sessions (project_id,idempotency_key,created_at DESC) WHERE idempotency_key IS NOT NULL;
CREATE TABLE cdp_logs (
    session_id text NOT NULL REFERENCES sessions,
    seq bigint NOT NULL,
    entry jsonb NOT NULL,
    PRIMARY KEY (session_id,seq)
);
