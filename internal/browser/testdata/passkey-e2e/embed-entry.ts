// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// The embed's passkey code, for the end-to-end test's embedding page.
import * as passkey from "../../../../packages/embed/src/passkey";

(globalThis as unknown as { OBPasskey: typeof passkey }).OBPasskey = passkey;
