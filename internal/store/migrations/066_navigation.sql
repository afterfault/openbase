-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE navigation_policies (
    project_id text PRIMARY KEY REFERENCES projects,
    policy jsonb NOT NULL CHECK (jsonb_typeof(policy) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE navigation_violations (
    session_id text NOT NULL REFERENCES sessions,
    seq bigserial,
    occurred_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    kind text NOT NULL CHECK (kind IN ('domain','url','private_network','download')),
    source text NOT NULL CHECK (source IN ('proxy','browser','download')),
    target text NOT NULL CHECK (length(target) <= 2048),
    rule text NOT NULL DEFAULT '' CHECK (length(rule) <= 2048),
    PRIMARY KEY (session_id, seq)
);
CREATE TABLE navigation_violation_drops (
    session_id text PRIMARY KEY REFERENCES sessions,
    dropped bigint NOT NULL CHECK (dropped >= 0)
);
