-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Who started each session: the API key (an id derived from its digest) and,
-- for MCP clients, a client label. MCP lists and drives a client's own
-- sessions by default; another client's need an explicit force. Sessions from
-- before this migration have no creator and stay open to every key holder.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS creator_key text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS creator_client text NOT NULL DEFAULT '';
