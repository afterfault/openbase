// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package llms embeds the files the control plane serves at /llms.txt and
// /llms-full.txt (see https://llmstxt.org). llms.txt is written by hand;
// llms-full.txt is generated from it and the documents it lists by
// TestLLMSFullIsCurrent (run it with OPENBASE_UPDATE_LLMS=1, or make llms).
package llms

import _ "embed"

// Index is llms.txt: a short summary and links.
//
//go:embed llms.txt
var Index []byte

// Full is llms-full.txt: llms.txt followed by the full text of the documents
// it links under Setup and Using it.
//
//go:embed llms-full.txt
var Full []byte
