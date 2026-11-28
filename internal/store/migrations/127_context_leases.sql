-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Context write leases and cookie checkpoints.
--   lease_expires_at  a persisting session holds locked_by only until then;
--                     its replica renews it with every replica heartbeat;
--                     NULL (a lock from an older replica) is held while
--                     its session is live
--   journal_blob_id   the sealed cookie jar a persisting session last
--                     checkpointed, newer than blob_id; a clean save clears it
ALTER TABLE contexts ADD COLUMN lease_expires_at timestamptz;
ALTER TABLE contexts ADD COLUMN journal_blob_id text;
ALTER TABLE contexts ADD COLUMN journal_at timestamptz;
