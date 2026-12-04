-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- A project's minimum hold policy (contract.SafeActionsMinimum), set only
-- with the admin key. NULL: the server's OPENBASE_SAFE_ACTIONS_MINIMUM, if
-- any, applies; with neither, sessions choose their own holds as before.
ALTER TABLE projects ADD COLUMN safe_actions_minimum jsonb
    CHECK (safe_actions_minimum IS NULL OR jsonb_typeof(safe_actions_minimum) = 'object');
