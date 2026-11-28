-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Gives the refuse_deleting_project trigger (096) to the tables that 110 added
-- with a foreign key to projects (botauth_keys, botauth_settings), so no key or
-- setting can be added to a project whose deletion has started. It covers
-- every such table that lacks the trigger, so a later migration that adds one
-- can repeat this block as it is; TestProjectPurgeCoversSchema checks that.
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
