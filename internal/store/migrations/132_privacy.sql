-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- A project's privacy setting: what its sessions may store of the pages they
-- see. Sessions run at the stricter of this and their own setting.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS privacy text NOT NULL DEFAULT 'standard'
    CHECK (privacy IN ('standard', 'strict'));
