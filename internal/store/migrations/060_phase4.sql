-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Phase 4: secrets, webhooks, functions.
ALTER TABLE sessions ADD COLUMN function_bridge boolean NOT NULL DEFAULT false;

-- One HPKE keypair per project; the private key is sealed with the server key.
CREATE TABLE secret_keypairs (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL UNIQUE REFERENCES projects ON DELETE CASCADE,
    public_key bytea NOT NULL,
    sealed_private bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE secrets (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    secret_key text NOT NULL,
    sealed_value bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, secret_key)
);
CREATE INDEX secrets_project_order ON secrets (project_id, created_at, id);

CREATE TABLE webhooks (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    endpoint text NOT NULL,
    event_types text[] NOT NULL,
    sealed_secret bytea NOT NULL,
    -- The previous secret keeps signing until previous_until during a rotation.
    sealed_previous bytea,
    previous_until timestamptz,
    rotated_at timestamptz,
    enabled boolean NOT NULL DEFAULT true,
    consecutive_failures integer NOT NULL DEFAULT 0,
    disabled_reason text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX webhooks_project_order ON webhooks (project_id, created_at, id);
CREATE TABLE webhook_deliveries (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    webhook_id text NOT NULL REFERENCES webhooks ON DELETE CASCADE,
    -- event_id is the webhook-id header: stable across retries and redeliveries.
    event_id text NOT NULL,
    event_type text NOT NULL,
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivered','failed')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_status integer,
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    delivered_at timestamptz
);
CREATE INDEX webhook_deliveries_due ON webhook_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX webhook_deliveries_hook ON webhook_deliveries (webhook_id, created_at DESC, id DESC);

CREATE TABLE functions (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);
CREATE INDEX functions_project_order ON functions (project_id, created_at DESC, id DESC);
CREATE TABLE function_builds (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    entrypoint text NOT NULL,
    function_names text[] NOT NULL DEFAULT '{}',
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','RUNNING','COMPLETED','FAILED')),
    archive_blob text NOT NULL DEFAULT '',
    cause_code text NOT NULL DEFAULT '',
    cause_message text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    ended_at timestamptz,
    expires_at timestamptz NOT NULL DEFAULT now() + interval '30 days'
);
CREATE INDEX function_builds_project_order ON function_builds (project_id, created_at DESC, id DESC);
CREATE TABLE function_versions (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    function_id text NOT NULL REFERENCES functions ON DELETE CASCADE,
    build_id text NOT NULL REFERENCES function_builds ON DELETE CASCADE,
    session_create_params jsonb NOT NULL DEFAULT '{}',
    user_params_schema jsonb,
    bundle_blob text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX function_versions_function ON function_versions (function_id, created_at DESC, id DESC);
CREATE TABLE function_invocations (
    id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    project_id text NOT NULL REFERENCES projects ON DELETE CASCADE,
    function_id text NOT NULL REFERENCES functions ON DELETE CASCADE,
    version_id text NOT NULL REFERENCES function_versions ON DELETE CASCADE,
    session_id text NOT NULL,
    region text NOT NULL,
    params jsonb NOT NULL DEFAULT '{}',
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','RUNNING','COMPLETED','FAILED')),
    results jsonb,
    cause_code text NOT NULL DEFAULT '',
    cause_message text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    ended_at timestamptz,
    expires_at timestamptz NOT NULL
);
CREATE INDEX function_invocations_version ON function_invocations (version_id, created_at DESC, id DESC);
CREATE INDEX function_invocations_project ON function_invocations (project_id, created_at DESC, id DESC);
CREATE INDEX function_invocations_live ON function_invocations (status) WHERE status IN ('PENDING','RUNNING');
-- Build and invocation logs share one table, keyed by the owning record.
CREATE TABLE function_logs (
    seq bigserial PRIMARY KEY,
    owner_id text NOT NULL,
    message text NOT NULL,
    logged_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX function_logs_owner ON function_logs (owner_id, seq);
CREATE TABLE function_secrets (
    function_id text NOT NULL REFERENCES functions ON DELETE CASCADE,
    secret_id text NOT NULL REFERENCES secrets ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (function_id, secret_id)
);
