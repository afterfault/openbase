-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- browserSettings.blockResources: resource types (image, font, media, stylesheet)
-- Chromium blocks in a session. Empty, the default, blocks nothing.
ALTER TABLE sessions ADD COLUMN block_resources text[] NOT NULL DEFAULT '{}';
