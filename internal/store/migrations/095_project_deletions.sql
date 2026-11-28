-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Project deletion (DELETE /v1/x/admin/projects/{id}). A row is written
-- when a deletion starts and kept afterwards as its audit record, so it has
-- no foreign key to projects. blobs holds the blob IDs still to remove after
-- the project's rows are gone; a repeated DELETE finishes them.
CREATE TABLE project_deletions (
    project_id text PRIMARY KEY,
    name text NOT NULL,
    forced boolean NOT NULL,
    live_sessions integer NOT NULL DEFAULT 0,
    started_at timestamptz NOT NULL DEFAULT now(),
    purged_at timestamptz,
    finished_at timestamptz,
    blobs text[] NOT NULL DEFAULT '{}',
    removed_rows bigint NOT NULL DEFAULT 0
);
