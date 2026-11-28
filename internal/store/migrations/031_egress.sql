-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Sealed per-session proxy settings; cleared when the session ends.
ALTER TABLE sessions ADD COLUMN egress bytea;
