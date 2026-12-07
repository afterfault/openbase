// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// @afterfault/openbase-embed: show a live OpenBase browser inside your app. Importing
// this module defines <openbase-browser> and <openbase-connect>.

import { defineBrowser } from "./browser";
import { defineConnect } from "./connect";

export { OpenBaseBrowser, defineBrowser, parseViewerURL, type Viewer } from "./browser";
export { connect, SSEParser, TOKEN_HEADER, type CloseReason, type Connection, type ConnectionState, type ConnectOptions } from "./client";
export { OpenBaseConnect, defineConnect, type ConnectStart, type ConnectStatus } from "./connect";
export * from "./events";
export { answerPasskey, overrideRefused, PasskeyError, type AnswerOptions, type PasskeyRequest, type PasskeyRoute } from "./passkey";

defineBrowser();
defineConnect();
