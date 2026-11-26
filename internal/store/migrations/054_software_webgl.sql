-- SPDX-FileCopyrightText: 2026 Afterfault
-- SPDX-License-Identifier: AGPL-3.0-only

-- browserSettings.softwareWebGL: Chromium's SwiftShader WebGL fallback, on unless a session turns it off.
ALTER TABLE sessions ADD COLUMN software_webgl boolean NOT NULL DEFAULT true;
