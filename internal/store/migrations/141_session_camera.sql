-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- browserSettings.camera: the session's Chromium has a camera the agent
-- feeds (docs/camera.md). Off by default.
ALTER TABLE sessions ADD COLUMN camera boolean NOT NULL DEFAULT false;
