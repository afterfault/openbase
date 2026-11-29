// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

import { GlobalRegistrator } from "@happy-dom/global-registrator";

// Keep Bun's own fetch and streams: the client reads real byte streams.
const keep = { Response, Request, Headers, ReadableStream, TextDecoderStream, URL, fetch, AbortController };
GlobalRegistrator.register({ url: "https://app.example.com/" });
Object.assign(globalThis, keep);
