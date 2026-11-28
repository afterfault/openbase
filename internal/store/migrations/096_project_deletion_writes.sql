-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- Once a project's deletion has started (a project_deletions row exists),
-- nothing may add rows to it: not a session (Admit checks this too), not an
-- API key, context or any other record. A write that read the project before
-- the deletion committed would otherwise slip in behind it. The trigger waits
-- for the project row (a deletion holds it FOR UPDATE while it starts), then
-- re-reads project_deletions with a fresh snapshot. Every table with a
-- foreign key to projects gets it; TestProjectPurgeCoversSchema
-- checks that new tables do too.
CREATE FUNCTION refuse_deleting_project() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM projects WHERE id = NEW.project_id FOR KEY SHARE;
    IF EXISTS (SELECT FROM project_deletions WHERE project_id = NEW.project_id) THEN
        RAISE EXCEPTION 'project % is being deleted', NEW.project_id USING ERRCODE = 'OB001';
    END IF;
    RETURN NEW;
END
$$;

DO $$
DECLARE t text;
BEGIN
    FOR t IN SELECT DISTINCT c.conrelid::regclass::text FROM pg_constraint c
        WHERE c.contype = 'f' AND c.confrelid = 'projects'::regclass
    LOOP
        EXECUTE format('CREATE TRIGGER refuse_deleting_project BEFORE INSERT ON %s FOR EACH ROW EXECUTE FUNCTION refuse_deleting_project()', t);
    END LOOP;
END
$$;
