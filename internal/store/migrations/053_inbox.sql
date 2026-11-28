-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

CREATE TABLE inboxes (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    address text NOT NULL UNIQUE CHECK (address = lower(address) AND address LIKE '%_@_%'),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX inboxes_project ON inboxes (project_id,created_at);
CREATE INDEX inboxes_expires ON inboxes (expires_at);
CREATE TABLE inbox_messages (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    inbox_id text NOT NULL REFERENCES inboxes ON DELETE CASCADE,
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    sender text NOT NULL,
    recipients text[] NOT NULL DEFAULT '{}',
    subject text NOT NULL,
    text_body text NOT NULL,
    html_body text NOT NULL,
    links text[] NOT NULL DEFAULT '{}',
    size bigint NOT NULL CHECK (size >= 0)
);
CREATE INDEX inbox_messages_inbox ON inbox_messages (inbox_id,received_at,id);
