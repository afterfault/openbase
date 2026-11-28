-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Observe track: resource maps, crash reports and the opt-in streams.
ALTER TABLE observe_chunks DROP CONSTRAINT IF EXISTS observe_chunks_kind_check;
ALTER TABLE observe_chunks ADD CONSTRAINT observe_chunks_kind_check
    CHECK (kind IN ('recording','console','network','frames','mapevents','mapcapture','stats','cdptiming'));

CREATE TABLE resource_maps (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    created_at timestamptz NOT NULL DEFAULT now(),
    name text NOT NULL DEFAULT '',
    source text NOT NULL CHECK (source IN ('har','manifest','directory','session')),
    entries integer NOT NULL CHECK (entries >= 0),
    bytes bigint NOT NULL CHECK (bytes >= 0),
    blob_id text NOT NULL
);
CREATE INDEX resource_maps_project ON resource_maps(project_id, created_at DESC);

CREATE TABLE crash_reports (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    session_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    report jsonb NOT NULL
);
CREATE INDEX crash_reports_project ON crash_reports(project_id, created_at DESC);
CREATE INDEX crash_reports_session ON crash_reports(session_id, created_at DESC);

ALTER TABLE sessions ADD COLUMN observe_options jsonb NOT NULL DEFAULT '{}';
ALTER TABLE sessions ADD COLUMN crash_report_id text;
