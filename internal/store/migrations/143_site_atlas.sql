-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Site atlas: what a project's agents learned about each origin, so the next
-- run there is faster: affordances (search box, login form, pagination,
-- filters) with locators built from trusted attributes, verified endpoints
-- (method, path template, auth kind, response shape hash), observed rate
-- limits and blocks, and compiled micro-skills registered over the API.
-- data holds structure only (package atlas checks it): no page text, no
-- values, no header values, nothing that looks like a secret or personal
-- data. Entries expire at expires_at unless seen again, expire with
-- OPENBASE_RETENTION_DAYS and are purged with their project.
CREATE TABLE site_atlas (
    project_id text NOT NULL REFERENCES projects,
    origin text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('affordance', 'endpoint', 'limit', 'skill')),
    key text NOT NULL,
    data jsonb NOT NULL,
    source text NOT NULL CHECK (source IN ('observed', 'used', 'registered')),
    session_id text NOT NULL DEFAULT '',
    confidence real NOT NULL CHECK (confidence >= 0 AND confidence <= 1),
    hits integer NOT NULL DEFAULT 1,
    misses integer NOT NULL DEFAULT 0,
    first_seen timestamptz NOT NULL DEFAULT now(),
    verified_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (project_id, origin, kind, key)
);
CREATE INDEX site_atlas_origin ON site_atlas (origin);
CREATE INDEX site_atlas_expires ON site_atlas (expires_at);
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON site_atlas
    FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();

-- Sharing across projects is opt-in: the server admin puts projects in a
-- share group, and projects in the same group read each other's entries.
-- A project in no group (no row, or '') reads only its own.
CREATE TABLE site_atlas_sharing (
    project_id text PRIMARY KEY REFERENCES projects,
    share_group text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX site_atlas_sharing_group ON site_atlas_sharing (share_group) WHERE share_group <> '';
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON site_atlas_sharing
    FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();
