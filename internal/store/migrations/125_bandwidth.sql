-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Bandwidth telemetry: every byte a session's egress proxy carried (TLS
-- included, direct or upstream) and the bandwidth diet's counters as the
-- agent last reported them ({"mode","blocked":{reason:n},"abortedBytes"}).
ALTER TABLE sessions ADD COLUMN egress_bytes bigint NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN diet_stats jsonb;
