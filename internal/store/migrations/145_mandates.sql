-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Mandates (docs/mandates.md): bounded permissions to pay that a person
-- signs with their own Ed25519 key, which a project registers as a signer
-- (only its public key). A session that names a mandate has the held
-- payments within its bounds approved, each charged to the mandate first.
--   mandate_signers  the public keys a project accepts mandates from
--   mandates         the signed mandate file and its bounds, as columns so
--                    the charge can check them in one statement; spent and
--                    uses can never pass the bounds (the CHECKs)
--   mandate_charges  one row per charged action: a replayed approval finds
--                    its charge instead of making a second one
CREATE TABLE mandate_signers (
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    key_id text NOT NULL CHECK (key_id ~ '^[A-Za-z0-9_-]{43}$'),
    public_key bytea NOT NULL CHECK (length(public_key) = 32),
    label text NOT NULL DEFAULT '' CHECK (length(label) <= 200),
    -- by_operator: registered with the admin key; in a project with a
    -- minimum hold policy only these signers' mandates approve payments
    by_operator boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    PRIMARY KEY (project_id, key_id)
);
CREATE TABLE mandates (
    id text PRIMARY KEY CHECK (id ~ '^mdt_[0-9a-f]{32}$'),
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    signer text NOT NULL,
    envelope jsonb NOT NULL CHECK (jsonb_typeof(envelope) = 'object'),
    currency text NOT NULL CHECK (currency ~ '^[A-Z]{3,4}$'),
    max_minor bigint NOT NULL CHECK (max_minor > 0),
    per_minor bigint NOT NULL CHECK (per_minor > 0 AND per_minor <= max_minor),
    max_count integer NOT NULL CHECK (max_count > 0),
    not_before timestamptz NOT NULL,
    not_after timestamptz NOT NULL CHECK (not_after > not_before),
    spent_minor bigint NOT NULL DEFAULT 0 CHECK (spent_minor >= 0 AND spent_minor <= max_minor),
    uses integer NOT NULL DEFAULT 0 CHECK (uses >= 0 AND uses <= max_count),
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    FOREIGN KEY (project_id, signer) REFERENCES mandate_signers (project_id, key_id) ON DELETE CASCADE
);
CREATE INDEX mandates_project ON mandates (project_id, created_at);
CREATE TABLE mandate_charges (
    session_id text NOT NULL REFERENCES sessions,
    action_id text NOT NULL CHECK (action_id ~ '^act_[0-9a-f]{12}$'),
    mandate_id text NOT NULL REFERENCES mandates ON DELETE CASCADE,
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    spent_before bigint NOT NULL CHECK (spent_before >= 0),
    use_no integer NOT NULL CHECK (use_no > 0),
    request_digest text NOT NULL CHECK (request_digest ~ '^sha256:[0-9a-f]{64}$'),
    charged_at timestamptz NOT NULL,
    PRIMARY KEY (session_id, action_id)
);
CREATE INDEX mandate_charges_mandate ON mandate_charges (mandate_id);

-- None of them may gain rows for a project whose deletion has started (096).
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
