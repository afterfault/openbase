-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE labels (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);
CREATE INDEX labels_project_order ON labels (project_id, created_at, id);
CREATE TABLE session_labels (
    session_id text NOT NULL REFERENCES sessions ON DELETE CASCADE,
    label_id text NOT NULL REFERENCES labels ON DELETE CASCADE,
    PRIMARY KEY (session_id, label_id)
);
CREATE INDEX session_labels_label ON session_labels (label_id);
-- Labels given at create time before this migration become real labels.
INSERT INTO labels (project_id, name)
    SELECT DISTINCT project_id, unnest(labels) FROM sessions WHERE cardinality(labels) > 0
    ON CONFLICT DO NOTHING;
INSERT INTO session_labels (session_id, label_id)
    SELECT s.id, l.id FROM sessions s JOIN labels l ON l.project_id = s.project_id AND l.name = ANY (s.labels)
    ON CONFLICT DO NOTHING;
ALTER TABLE sessions ADD COLUMN proxy_bytes bigint NOT NULL DEFAULT 0 CHECK (proxy_bytes >= 0);
CREATE INDEX sessions_metadata ON sessions USING gin (metadata jsonb_path_ops);
