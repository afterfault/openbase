-- browserSettings.blockResources: resource types (image, font, media, stylesheet)
-- Chromium blocks in a session. Empty, the default, blocks nothing.
ALTER TABLE sessions ADD COLUMN block_resources text[] NOT NULL DEFAULT '{}';
