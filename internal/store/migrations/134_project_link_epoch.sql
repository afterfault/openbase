-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- projects.link_epoch: a session's links are signed for the sum of its own
-- and its project's link epochs. Both only grow, so revoking a project's
-- links (POST /v1/x/links/revoke) stops every link it issued before, in all
-- of its sessions.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS link_epoch bigint NOT NULL DEFAULT 0;
