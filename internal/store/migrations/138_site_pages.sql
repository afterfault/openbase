-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Site memory: the pages a project's agents reached on each site, so an
-- agent that lands on a missing page or a block is offered pages that
-- worked. Only the host and path are kept (a query string or fragment can
-- carry tokens). Rows are purged with their project and expire with
-- OPENBASE_RETENTION_DAYS.
CREATE TABLE site_pages (
    project_id text NOT NULL REFERENCES projects,
    host text NOT NULL,
    path text NOT NULL,
    title text NOT NULL DEFAULT '',
    hits integer NOT NULL DEFAULT 1,
    seen_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, host, path)
);
CREATE INDEX site_pages_seen ON site_pages (seen_at);
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON site_pages
    FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();
