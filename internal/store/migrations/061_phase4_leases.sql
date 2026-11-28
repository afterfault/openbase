-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Phase 4 review fixes: owner leases on function work, log ownership with
-- cascading deletes, bundle tracking for collection, delivery claims and
-- paused deliveries, and indexes for the retention sweeps.

-- A replica owns the builds and invocations it runs and renews lease_until
-- while it runs them. Another replica fails the work only once the lease lapses.
ALTER TABLE function_builds ADD COLUMN owner text NOT NULL DEFAULT '',
    ADD COLUMN lease_until timestamptz NOT NULL DEFAULT now();
ALTER TABLE function_invocations ADD COLUMN owner text NOT NULL DEFAULT '',
    ADD COLUMN lease_until timestamptz NOT NULL DEFAULT now();
DROP INDEX function_invocations_live;
CREATE INDEX function_invocations_live ON function_invocations (lease_until) WHERE status IN ('PENDING','RUNNING');
CREATE INDEX function_builds_live ON function_builds (lease_until) WHERE status IN ('PENDING','RUNNING');
CREATE INDEX function_invocations_expiry ON function_invocations (expires_at);
CREATE INDEX function_builds_expiry ON function_builds (expires_at);

-- Each log line belongs to exactly one build or invocation and goes with it.
ALTER TABLE function_logs ADD COLUMN build_id text REFERENCES function_builds ON DELETE CASCADE,
    ADD COLUMN invocation_id text REFERENCES function_invocations ON DELETE CASCADE;
UPDATE function_logs l SET build_id = l.owner_id WHERE EXISTS (SELECT FROM function_builds b WHERE b.id = l.owner_id);
UPDATE function_logs l SET invocation_id = l.owner_id WHERE EXISTS (SELECT FROM function_invocations i WHERE i.id = l.owner_id);
DELETE FROM function_logs WHERE build_id IS NULL AND invocation_id IS NULL;
ALTER TABLE function_logs ADD CONSTRAINT function_logs_one_owner CHECK (num_nonnulls(build_id, invocation_id) = 1);
CREATE INDEX function_logs_build ON function_logs (build_id) WHERE build_id IS NOT NULL;
CREATE INDEX function_logs_invocation ON function_logs (invocation_id) WHERE invocation_id IS NOT NULL;

-- Every archive and bundle blob is recorded before it is written, so blobs no
-- build or version references any more can be found and removed.
CREATE TABLE function_blobs (
    id text PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO function_blobs (id) SELECT DISTINCT bundle_blob FROM function_versions ON CONFLICT DO NOTHING;
INSERT INTO function_blobs (id) SELECT archive_blob FROM function_builds
    WHERE archive_blob <> '' AND status IN ('PENDING','RUNNING') ON CONFLICT DO NOTHING;

-- A claim token ties an attempt's outcome to the claim that made it. Deliveries
-- of a disabled endpoint are paused, so claims never scan them.
ALTER TABLE webhook_deliveries ADD COLUMN claim_token text;
ALTER TABLE webhook_deliveries DROP CONSTRAINT webhook_deliveries_status_check;
ALTER TABLE webhook_deliveries ADD CONSTRAINT webhook_deliveries_status_check
    CHECK (status IN ('pending','paused','delivered','failed'));
UPDATE webhook_deliveries d SET status = 'paused' FROM webhooks w
    WHERE w.id = d.webhook_id AND NOT w.enabled AND d.status = 'pending';
CREATE INDEX webhook_deliveries_hook_due ON webhook_deliveries (webhook_id, next_attempt_at) WHERE status = 'pending';
CREATE INDEX webhook_deliveries_inflight ON webhook_deliveries (webhook_id) WHERE status = 'pending' AND claim_token IS NOT NULL;
CREATE INDEX webhook_deliveries_done ON webhook_deliveries (updated_at) WHERE status IN ('delivered','failed');
