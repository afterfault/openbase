-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- browserSettings.context.confirmSave: a persisting session saves its
-- context only once its client confirms (openbase login after Done).
ALTER TABLE sessions
    ADD COLUMN context_confirm boolean NOT NULL DEFAULT false,
    ADD COLUMN context_confirmed boolean NOT NULL DEFAULT false;
-- Context names are unique per project. Earlier duplicates keep their data
-- and get their ID appended to the name.
UPDATE contexts c SET name = left(c.name, 89) || ' (' || c.id || ')'
WHERE NOT c.deleted AND c.name IS NOT NULL AND EXISTS (
    SELECT FROM contexts o WHERE o.project_id = c.project_id AND o.name = c.name AND NOT o.deleted
        AND (o.created_at, o.id) < (c.created_at, c.id));
CREATE UNIQUE INDEX contexts_project_name ON contexts (project_id, name) WHERE name IS NOT NULL AND NOT deleted;
