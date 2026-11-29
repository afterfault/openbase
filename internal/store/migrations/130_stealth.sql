-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Stealth mode (docs/stealth.md).
--   contexts.personal   the context holds a person's own logins (openbase
--                       login, or created with personal: true); sessions
--                       that use it run in stealth by default
--   contexts.locale,    the person's locale and IANA timezone, which a
--   contexts.timezone   stealth session uses when its proxy's exit is unknown
--   stealth_settings    a project's stealth default (personal: personal
--                       sessions only, on: every session, off: none) and its
--                       default upstream proxies, sealed with a key derived
--                       from OPENBASE_SECRET_KEY; a session's own proxies win
ALTER TABLE contexts ADD COLUMN personal boolean NOT NULL DEFAULT false;
ALTER TABLE contexts ADD COLUMN locale text CHECK (locale IS NULL OR length(locale) BETWEEN 2 AND 35);
ALTER TABLE contexts ADD COLUMN timezone text CHECK (timezone IS NULL OR length(timezone) BETWEEN 1 AND 64);
CREATE TABLE stealth_settings (
    project_id text PRIMARY KEY REFERENCES projects ON DELETE CASCADE,
    default_mode text NOT NULL DEFAULT 'personal' CHECK (default_mode IN ('personal','on','off')),
    proxies bytea,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
-- The refuse_deleting_project trigger (096) for the new table, as 111 does.
DO $$
DECLARE t text;
BEGIN
    FOR t IN SELECT DISTINCT c.conrelid::regclass::text FROM pg_constraint c
        WHERE c.contype = 'f' AND c.confrelid = 'projects'::regclass
            AND NOT EXISTS (SELECT FROM pg_trigger g
                WHERE g.tgrelid = c.conrelid AND g.tgname = 'refuse_deleting_project')
    LOOP
        EXECUTE format('CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON %s FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project()', t);
    END LOOP;
END
$$;
