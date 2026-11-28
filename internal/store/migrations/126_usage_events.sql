-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Append-only metering ledger (no billing here). Rows are only ever
-- inserted: a trigger refuses UPDATE, DELETE and TRUNCATE, so a bug or a
-- stray statement cannot rewrite what was metered. The table's owner (or a
-- superuser) can still drop the triggers; with OPENBASE_DATABASE_MIGRATE_URL
-- the control plane runs as a separate role that may only SELECT and INSERT
-- here (store.GrantApp), which it cannot undo.
--   session_claimed       the session's browser became usable (at = running_at)
--   active_heartbeat_1s   quantity whole seconds of running, unpaused time,
--                         covering [period_start, period_end)
--   idle_paused / idle_resumed   idleTimeoutSec froze / thawed the sandbox
--   session_stopped       the session ended (at = ended_at)
--   proxy_bytes_upstream       bytes carried by the session's upstream proxy
--   proxy_bytes_saved_by_diet  upstream bytes the diet kept from being fetched (lower bound)
-- Byte rows are deltas of the agent's running counters.
CREATE TABLE usage_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    session_id text NOT NULL,
    project_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('session_claimed','active_heartbeat_1s','idle_paused','idle_resumed',
        'session_stopped','proxy_bytes_upstream','proxy_bytes_saved_by_diet')),
    at timestamptz NOT NULL DEFAULT now(),
    quantity bigint NOT NULL DEFAULT 0 CHECK (quantity >= 0),
    period_start timestamptz,
    period_end timestamptz,
    CHECK ((kind = 'active_heartbeat_1s') = (period_start IS NOT NULL)),
    CHECK ((period_start IS NULL) = (period_end IS NULL)),
    CHECK (period_end IS NULL OR (quantity > 0 AND period_end = period_start + quantity * interval '1 second'))
);
CREATE INDEX usage_events_session ON usage_events (session_id, id);
CREATE INDEX usage_events_project_at ON usage_events (project_id, at);
-- One claim and one stop per session; two heartbeats never start at the same
-- instant, so a heartbeat raced by a second writer is dropped, not doubled.
CREATE UNIQUE INDEX usage_events_once ON usage_events (session_id, kind) WHERE kind IN ('session_claimed','session_stopped');
CREATE UNIQUE INDEX usage_events_active ON usage_events (session_id, period_start) WHERE kind = 'active_heartbeat_1s';

CREATE FUNCTION usage_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'usage_events is append-only';
END
$$;
CREATE TRIGGER usage_events_no_change BEFORE UPDATE OR DELETE ON usage_events
    FOR EACH ROW EXECUTE FUNCTION usage_events_append_only();
CREATE TRIGGER usage_events_no_truncate BEFORE TRUNCATE ON usage_events
    FOR EACH STATEMENT EXECUTE FUNCTION usage_events_append_only();

-- idleTimeoutSec (0 = off) and when idle sleep froze the sandbox (NULL = not paused).
ALTER TABLE sessions ADD COLUMN idle_timeout_sec integer NOT NULL DEFAULT 0 CHECK (idle_timeout_sec >= 0);
ALTER TABLE sessions ADD COLUMN paused_at timestamptz;
