-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE safe_actions (
    session_id text NOT NULL REFERENCES sessions,
    id text NOT NULL CHECK (id ~ '^act_[0-9a-f]{12}$'),
    seq bigserial,
    status text NOT NULL CHECK (status IN ('pending','approved','rejected','blocked','gone')),
    record jsonb NOT NULL CHECK (jsonb_typeof(record) = 'object'),
    screenshot bytea CHECK (screenshot IS NULL OR length(screenshot) <= 1048576),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, id)
);
CREATE INDEX safe_actions_order ON safe_actions (session_id, seq);
CREATE INDEX safe_actions_pending ON safe_actions (session_id) WHERE status = 'pending';
