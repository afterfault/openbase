-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE observe_chunks (
    session_id text NOT NULL REFERENCES sessions,
    kind text NOT NULL CHECK (kind IN ('recording','console','network')),
    seq bigserial,
    blob_id text NOT NULL,
    size bigint NOT NULL CHECK (size >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, kind, seq)
);
ALTER TABLE sessions
    ADD COLUMN observe_bytes bigint NOT NULL DEFAULT 0,
    ADD COLUMN observe_dropped bigint NOT NULL DEFAULT 0,
    ADD COLUMN purged boolean NOT NULL DEFAULT false;
CREATE INDEX sessions_retention ON sessions (ended_at) WHERE NOT purged AND ended_at IS NOT NULL;
