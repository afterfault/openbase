-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Embedding a session: its activity events for viewers, who holds its
-- browser (the agent or a person), and connected-account sign-ins.
ALTER TABLE sessions
    ADD COLUMN event_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN expiring_notified timestamptz,
    ADD COLUMN ended_notified boolean NOT NULL DEFAULT false;

CREATE TABLE session_events (
    session_id text NOT NULL REFERENCES sessions,
    seq bigint NOT NULL,
    at timestamptz NOT NULL DEFAULT now(),
    type text NOT NULL CHECK (type ~ '^[a-z]+(\.[a-z]+)?$'),
    data jsonb NOT NULL CHECK (jsonb_typeof(data) = 'object'),
    PRIMARY KEY (session_id, seq)
);

CREATE TABLE session_control (
    session_id text PRIMARY KEY REFERENCES sessions,
    holder text NOT NULL CHECK (holder IN ('agent', 'human')),
    by_name text NOT NULL DEFAULT '' CHECK (length(by_name) <= 64),
    since timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE account_connects (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    session_id text NOT NULL REFERENCES sessions,
    context_id text NOT NULL,
    handoff_id text NOT NULL,
    url text NOT NULL,
    created_context boolean NOT NULL DEFAULT false,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'saving', 'connected', 'failed', 'cancelled')),
    error text NOT NULL DEFAULT '',
    domains text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX account_connects_session ON account_connects (session_id);
CREATE INDEX account_connects_context ON account_connects (project_id, context_id);
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON account_connects FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();
