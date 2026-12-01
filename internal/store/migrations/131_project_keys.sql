-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Per-project data encryption keys. Each project's stored objects are sealed
-- under its own data key, which is kept here only wrapped by a key-encryption
-- key: the installation's local key, or the project's Vault transit key.
-- Deleting a project's rows here makes everything sealed under them
-- unreadable (crypto-shred).
CREATE TABLE IF NOT EXISTS project_key_providers (
    project_id text PRIMARY KEY REFERENCES projects ON DELETE CASCADE,
    provider text NOT NULL CHECK (provider IN ('local', 'vault')),
    kek_id text NOT NULL CHECK (length(kek_id) BETWEEN 1 AND 1024),
    address text NOT NULL DEFAULT '',
    mount text NOT NULL DEFAULT '',
    key_name text NOT NULL DEFAULT '',
    namespace text NOT NULL DEFAULT '',
    -- The Vault token, sealed with a key derived from OPENBASE_SECRET_KEY.
    sealed_token bytea,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((provider = 'vault') = (sealed_token IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS project_keys (
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    version integer NOT NULL CHECK (version > 0),
    wrapped bytea NOT NULL CHECK (length(wrapped) BETWEEN 1 AND 8192),
    kek_id text NOT NULL CHECK (length(kek_id) BETWEEN 1 AND 1024),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, version)
);

-- Neither table may gain rows for a project whose deletion has started (096).
DO $$
DECLARE t text;
BEGIN
    FOR t IN SELECT DISTINCT c.conrelid::regclass::text FROM pg_constraint c
        WHERE c.contype = 'f' AND c.confrelid = 'projects'::regclass
            AND NOT EXISTS (SELECT FROM pg_trigger g
                WHERE g.tgrelid = c.conrelid AND g.tgname = 'refuse_deleting_project')
    LOOP
        EXECUTE format('CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON %s FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project()', t);
    END LOOP;
END
$$;
