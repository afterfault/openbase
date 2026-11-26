-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Phase 2b: control-plane replicas, leader leases, cross-replica session
-- signalling and warm sandbox pools.

-- One row per running control-plane process. id is the replica name (the pod
-- or host name); nonce tells two processes with the same name apart.
CREATE TABLE control_replicas (
    id text PRIMARY KEY,
    nonce text NOT NULL,
    started_at timestamptz NOT NULL DEFAULT now(),
    heartbeat_at timestamptz NOT NULL DEFAULT now()
);

-- owner is the replica running the session's lifecycle loop; NULL means
-- unowned (its replica shut down) and any replica adopts it.
ALTER TABLE sessions
    ADD COLUMN owner text,
    ADD COLUMN release_requested boolean NOT NULL DEFAULT false,
    ADD COLUMN start_path text NOT NULL DEFAULT '';
CREATE INDEX sessions_live_owner ON sessions (owner) WHERE status IN ('PENDING','RUNNING');

-- Clients connected through a replica that does not own the session.
CREATE TABLE session_clients (
    session_id text NOT NULL REFERENCES sessions ON DELETE CASCADE,
    conn_id text NOT NULL,
    replica text NOT NULL,
    PRIMARY KEY (session_id, conn_id)
);

-- Leases elect one replica for installation-wide work.
CREATE TABLE leader_leases (
    name text PRIMARY KEY,
    holder text NOT NULL,
    expires_at timestamptz NOT NULL
);

-- Pre-started sandboxes. A row is deleted when its sandbox is claimed by a
-- session (after the runtime relabels it) or retired.
CREATE TABLE warm_sandboxes (
    id text PRIMARY KEY,
    pool text NOT NULL,
    runtime_id text NOT NULL DEFAULT '',
    agent_url text NOT NULL DEFAULT '',
    -- spec fingerprints the sandbox settings; a sandbox started under other
    -- settings (image, runtime class, limits, pool shape) is never claimed.
    spec text NOT NULL DEFAULT '',
    state text NOT NULL DEFAULT 'starting' CHECK (state IN ('starting','ready','claimed')),
    session_id text,
    created_at timestamptz NOT NULL DEFAULT now(),
    ready_at timestamptz,
    claimed_at timestamptz
);
CREATE INDEX warm_sandboxes_ready ON warm_sandboxes (pool, ready_at) WHERE state = 'ready';

-- Claims feed the pool scaler.
CREATE TABLE warm_claims (
    pool text NOT NULL,
    claimed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX warm_claims_time ON warm_claims (pool, claimed_at);
