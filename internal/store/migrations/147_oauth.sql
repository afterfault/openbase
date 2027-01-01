-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Assistants a person let use the MCP endpoint through the built-in sign-in
-- (docs/guides/assistants.md). A grant belongs to the API key that approved
-- it and goes with it, so revoking the key cuts the assistant off too.
--   client_digest  SHA-256 of the client_id, which is itself signed and not
--                  stored
--   connected_at   when the client exchanged its code; null while pending
--   expires_at     the code's expiry while pending, then the latest refresh
--                  token's
CREATE TABLE oauth_grants (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects,
    key_id text NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
    client text NOT NULL,
    client_digest bytea NOT NULL CHECK (octet_length(client_digest) = 32),
    redirect_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    connected_at timestamptz,
    last_used_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX oauth_grants_project ON oauth_grants (project_id);
CREATE INDEX oauth_grants_key ON oauth_grants (key_id);
CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON oauth_grants
    FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project();

-- Only digests of codes and tokens are stored. A used refresh token stays
-- until it expires, so presenting it again is recognised as a replay.
CREATE TABLE oauth_tokens (
    digest bytea PRIMARY KEY CHECK (octet_length(digest) = 32),
    grant_id text NOT NULL REFERENCES oauth_grants ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('code', 'access', 'refresh')),
    challenge text NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL,
    used_at timestamptz
);
CREATE INDEX oauth_tokens_grant ON oauth_tokens (grant_id);
CREATE INDEX oauth_tokens_expiry ON oauth_tokens (expires_at);
