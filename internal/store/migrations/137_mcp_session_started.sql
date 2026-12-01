-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- The sessions an MCP connection created with session_create. When the
-- connection ends (DELETE /mcp, or it idles out), those still running are
-- released; sessions it only chose with session_use are left alone.
ALTER TABLE mcp_sessions ADD COLUMN started text[] NOT NULL DEFAULT '{}';
