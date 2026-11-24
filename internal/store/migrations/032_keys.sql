ALTER TABLE api_keys
    ADD COLUMN id text NOT NULL DEFAULT gen_random_uuid()::text UNIQUE,
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();
