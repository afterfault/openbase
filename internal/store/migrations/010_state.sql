-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE contexts (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    name text,
    blob_id text,
    locked_by text,
    deleted boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX contexts_locked ON contexts (locked_by) WHERE locked_by IS NOT NULL;
ALTER TABLE sessions
    ADD COLUMN context_id text,
    ADD COLUMN context_persist boolean NOT NULL DEFAULT false,
    ADD COLUMN ca_certificates text[] NOT NULL DEFAULT '{}';
CREATE TABLE downloads (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    session_id text NOT NULL REFERENCES sessions,
    filename text NOT NULL,
    mime_type text NOT NULL,
    size bigint NOT NULL CHECK (size >= 0),
    checksum text NOT NULL,
    blob_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (session_id, filename)
);
CREATE INDEX downloads_project_session ON downloads (project_id, session_id, created_at DESC);
CREATE TABLE certificates (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    pem text NOT NULL,
    deleted boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX certificates_project ON certificates (project_id) WHERE NOT deleted;

