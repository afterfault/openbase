-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Home exits: a machine the project's user runs (openbase exit) that carries
-- the web traffic of the sessions that choose it, so pages see that machine's
-- address. Credentials and pairing codes are stored as SHA-256 digests only.
CREATE TABLE exits (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    name text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    -- The exit's credential, set when a pairing code is redeemed; NULL until then.
    credential_digest bytea UNIQUE CHECK (credential_digest IS NULL OR length(credential_digest) = 32),
    -- A single-use pairing code; NULL once redeemed or never issued.
    pairing_digest bytea UNIQUE CHECK (pairing_digest IS NULL OR length(pairing_digest) = 32),
    pairing_expires_at timestamptz,
    paused boolean NOT NULL DEFAULT false,
    max_connections integer NOT NULL DEFAULT 64 CHECK (max_connections BETWEEN 1 AND 1024),
    -- 0: no bandwidth cap.
    max_bytes_per_sec bigint NOT NULL DEFAULT 0 CHECK (max_bytes_per_sec >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    paired_at timestamptz,
    UNIQUE (project_id, name),
    CHECK ((pairing_digest IS NULL) = (pairing_expires_at IS NULL))
);

-- A session whose home exit could not carry a connection records it as a
-- navigation violation of kind exit.
ALTER TABLE navigation_violations DROP CONSTRAINT navigation_violations_kind_check;
ALTER TABLE navigation_violations ADD CONSTRAINT navigation_violations_kind_check
    CHECK (kind IN ('domain','url','private_network','download','exit'));

-- The refuse_deleting_project trigger for every table with a foreign key to
-- projects that lacks it (see 111).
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
