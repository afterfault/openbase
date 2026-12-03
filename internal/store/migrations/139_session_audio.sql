-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- browserSettings.audio: the session runs an audio server with a virtual
-- speaker and microphone (docs/audio.md). Off by default.
ALTER TABLE sessions ADD COLUMN audio boolean NOT NULL DEFAULT false;

-- audio_record saves the speaker as a WAV artifact.
ALTER TABLE mcp_artifacts DROP CONSTRAINT mcp_artifacts_kind_check;
ALTER TABLE mcp_artifacts ADD CONSTRAINT mcp_artifacts_kind_check CHECK (kind IN ('screenshot','video','gif','diff','har','trace','audio'));
