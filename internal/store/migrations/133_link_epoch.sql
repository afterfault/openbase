-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- link_epoch: live-view and recording links are signed for the session's
-- current epoch; revoking a session's links increments it, so every link
-- signed before stops working.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS link_epoch bigint NOT NULL DEFAULT 0;
