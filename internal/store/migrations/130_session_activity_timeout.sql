-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Idle-based session lifetime: a session with activity_timeout_sec > 0 ends
-- that many seconds after its last tool call; each call (and session_extend)
-- moves expires_at forward. 0 keeps the fixed lifetime set at create.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS activity_timeout_sec integer NOT NULL DEFAULT 0;
