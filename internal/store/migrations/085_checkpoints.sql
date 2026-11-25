-- Experimental checkpoint/fork (Modal runtime, off by default). A checkpoint
-- is a memory snapshot of a session's sandbox, plus an optional filesystem
-- snapshot kept longer for data recovery; forks are sessions started from it.
CREATE TABLE x_checkpoints (
    id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id text NOT NULL,
    snapshot_id text NOT NULL,
    image_id text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    image_expires_at timestamptz
);
CREATE INDEX x_checkpoints_project ON x_checkpoints (project_id, created_at DESC);
CREATE TABLE x_checkpoint_forks (
    session_id text PRIMARY KEY,
    checkpoint_id text NOT NULL REFERENCES x_checkpoints(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX x_checkpoint_forks_checkpoint ON x_checkpoint_forks (checkpoint_id);
