-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Receipts of confirmed safe actions (docs/receipts.md), one per action.
--   choice        the sealed choice record (receipt.SealedChoice), signed
--                 before the request was released
--   confirmation  the control plane's own record of the approval, written
--                 before the decision reached the agent; a receipt is
--                 issued only for an action that has one
--   request_salt  the salt of the receipt's request digest; never shown
--   envelope      the signed receipt file, once the response arrived
-- Receipts are kept past the observe retention window (they are proof of
-- an order) and go with the project.
CREATE TABLE receipts (
    session_id text NOT NULL REFERENCES sessions,
    action_id text NOT NULL CHECK (action_id ~ '^act_[0-9a-f]{12}$'),
    seq bigserial,
    choice jsonb CHECK (choice IS NULL OR jsonb_typeof(choice) = 'object'),
    confirmation jsonb CHECK (confirmation IS NULL OR jsonb_typeof(confirmation) = 'object'),
    request_salt bytea CHECK (request_salt IS NULL OR length(request_salt) = 32),
    id text UNIQUE CHECK (id IS NULL OR id ~ '^rcp_[0-9a-f]{32}$'),
    envelope jsonb CHECK (envelope IS NULL OR jsonb_typeof(envelope) = 'object'),
    issued_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, action_id),
    CHECK ((id IS NULL) = (envelope IS NULL) AND (id IS NULL) = (issued_at IS NULL)),
    CHECK (id IS NULL OR (confirmation IS NOT NULL AND choice IS NOT NULL))
);
CREATE INDEX receipts_order ON receipts (session_id, seq) WHERE id IS NOT NULL;
