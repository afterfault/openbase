-- Sealed per-session proxy settings; cleared when the session ends.
ALTER TABLE sessions ADD COLUMN egress bytea;
