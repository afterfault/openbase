-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Who an MCP connection acts as, shared by every replica like the rest of
-- its state (128_mcp_sessions), so a client keeps to the sessions it started
-- on whichever replica serves it:
--   key_id    the API key id the connection started with
--   label     its owner label (the X-OpenBase-Client header, else its client
--             name and MCP session id)
--   labelled  the first tool call has settled label
--   owned     the sessions it created or chose to use
ALTER TABLE mcp_sessions
    ADD COLUMN key_id text NOT NULL DEFAULT '',
    ADD COLUMN label text NOT NULL DEFAULT '',
    ADD COLUMN labelled boolean NOT NULL DEFAULT false,
    ADD COLUMN owned text[] NOT NULL DEFAULT '{}';
