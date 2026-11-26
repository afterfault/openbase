-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Experimental checkpoint/fork (Modal runtime, off by default). A checkpoint
-- is a memory snapshot of a session's sandbox; forks are sessions started
-- from it. policy digests the runtime settings the snapshot was taken under,
-- which a restored sandbox keeps, so a fork is refused once they change.
CREATE TABLE x_checkpoints (
    id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id text NOT NULL,
    snapshot_id text NOT NULL,
    policy text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX x_checkpoints_project ON x_checkpoints (project_id, created_at DESC);
CREATE INDEX x_checkpoints_expires ON x_checkpoints (expires_at);
CREATE TABLE x_checkpoint_forks (
    session_id text PRIMARY KEY,
    checkpoint_id text NOT NULL REFERENCES x_checkpoints(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX x_checkpoint_forks_checkpoint ON x_checkpoint_forks (checkpoint_id);
