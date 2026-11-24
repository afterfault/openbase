-- Existing archives were fully written before their metadata was inserted.
ALTER TABLE extensions ADD COLUMN published boolean NOT NULL DEFAULT true;
