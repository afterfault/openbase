-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Whether an MCP connection's client draws MCP Apps views (the
-- io.modelcontextprotocol/ui extension), read from its initialize request.
-- The HTTP server is stateless, so later requests read it from here.
ALTER TABLE mcp_sessions ADD COLUMN apps boolean NOT NULL DEFAULT false;
