-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

ALTER TABLE observe_chunks DROP CONSTRAINT IF EXISTS observe_chunks_kind_check;
ALTER TABLE observe_chunks ADD CONSTRAINT observe_chunks_kind_check CHECK (kind IN ('recording','console','network','frames'));
ALTER TABLE sessions
    ADD COLUMN replay_status text CHECK (replay_status IN ('pending','rendering','done','failed')),
    ADD COLUMN mp4_requested boolean NOT NULL DEFAULT false;
CREATE INDEX sessions_replay_queue ON sessions (ended_at) WHERE replay_status IN ('pending','rendering');
CREATE TABLE replay_pages (
    session_id text NOT NULL REFERENCES sessions,
    idx int NOT NULL CHECK (idx >= 0 AND idx < 1000),
    target_id text NOT NULL,
    url text NOT NULL DEFAULT '',
    start_ms bigint NOT NULL,
    end_ms bigint NOT NULL,
    playlist text NOT NULL,
    segments text[] NOT NULL,
    mp4_status text NOT NULL DEFAULT 'NOT_REQUESTED' CHECK (mp4_status IN ('NOT_REQUESTED','PENDING','COMPLETED','FAILED')),
    mp4_blob text,
    mp4_completed_at timestamptz,
    PRIMARY KEY (session_id, idx)
);
CREATE INDEX replay_pages_mp4_queue ON replay_pages (session_id) WHERE mp4_status = 'PENDING';
