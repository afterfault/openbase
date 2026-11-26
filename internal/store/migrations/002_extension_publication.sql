-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Existing archives were fully written before their metadata was inserted.
ALTER TABLE extensions ADD COLUMN published boolean NOT NULL DEFAULT true;
