-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Tab ownership (docs/tab-ownership.md): who may drive each tab of a
-- session. A session with no tab_owners rows keeps whole-session control
-- only, as before.
CREATE TABLE tab_owners (
    session_id text NOT NULL REFERENCES sessions,
    page_id text NOT NULL CHECK (page_id ~ '^[A-Za-z0-9_-]{1,128}$'),
    owner text NOT NULL CHECK (owner = 'human' OR (owner ~ '^agent:.' AND length(owner) <= 90)),
    private boolean NOT NULL DEFAULT false,
    by_name text NOT NULL DEFAULT '' CHECK (length(by_name) <= 90),
    since timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, page_id)
);

-- Every change of a tab's owner, for audit.
CREATE TABLE tab_owner_log (
    id bigserial PRIMARY KEY,
    session_id text NOT NULL REFERENCES sessions,
    page_id text NOT NULL,
    previous text NOT NULL DEFAULT '',
    owner text NOT NULL DEFAULT '',
    private boolean NOT NULL DEFAULT false,
    by_name text NOT NULL DEFAULT '',
    via text NOT NULL CHECK (via IN ('api', 'live', 'mcp', 'closed')),
    forced boolean NOT NULL DEFAULT false,
    at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tab_owner_log_session ON tab_owner_log (session_id, id);

-- Elements a person pointed at in the live view, for the agent.
CREATE TABLE tab_annotations (
    id bigserial PRIMARY KEY,
    session_id text NOT NULL REFERENCES sessions,
    page_id text NOT NULL,
    by_name text NOT NULL DEFAULT '',
    data jsonb NOT NULL CHECK (jsonb_typeof(data) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tab_annotations_session ON tab_annotations (session_id, id);
