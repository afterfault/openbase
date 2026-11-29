-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- MCP connection state, so any replica serves an MCP client's next request
-- (docs/mcp.md, "Replicas"). One row per Mcp-Session-Id the server issued:
--   client           the client's name and version from initialize
--   current_session  the OpenBase session tools act on without a sessionId
--   run_id           the eval run its tool calls are recorded into
--   screenshots      screenshot the page after each browser step
--   version          bumped by every change, so a replica's cached copy
--                    knows whether it is stale
--   last_seen_at     the last request; idle rows are removed and their
--                    runs ended
CREATE TABLE mcp_sessions (
    id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects,
    client text NOT NULL DEFAULT '',
    current_session text NOT NULL DEFAULT '',
    run_id text NOT NULL DEFAULT '',
    screenshots boolean NOT NULL DEFAULT true,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mcp_sessions_idle ON mcp_sessions (last_seen_at);
CREATE INDEX mcp_sessions_project ON mcp_sessions (project_id);
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON mcp_sessions
    FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();
