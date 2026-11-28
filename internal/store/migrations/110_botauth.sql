-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Web Bot Auth: per-project Ed25519 signing keys, the project's signing
-- settings, and each session's signing options.
CREATE TABLE botauth_keys (
    -- The key's RFC 8037 JWK thumbprint, its keyid on the wire.
    id text PRIMARY KEY CHECK (length(id) = 43),
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    public_key bytea NOT NULL CHECK (length(public_key) = 32),
    -- The 32-byte seed, sealed with a key derived from OPENBASE_SECRET_KEY.
    sealed_seed bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    activates_at timestamptz NOT NULL,
    retires_at timestamptz,
    revoked_at timestamptz,
    CHECK (retires_at IS NULL OR retires_at >= activates_at)
);
CREATE INDEX botauth_keys_project ON botauth_keys (project_id, activates_at DESC);
CREATE TABLE botauth_settings (
    project_id text PRIMARY KEY REFERENCES projects ON DELETE CASCADE,
    signature_agent text NOT NULL CHECK (length(signature_agent) BETWEEN 1 AND 2048),
    format text NOT NULL CHECK (format IN ('cloudflare','ietf')),
    sign_all boolean NOT NULL DEFAULT false,
    hosts text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (NOT sign_all OR cardinality(hosts) = 0)
);
ALTER TABLE sessions ADD COLUMN bot_auth jsonb CHECK (bot_auth IS NULL OR jsonb_typeof(bot_auth) = 'object');
