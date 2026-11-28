// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package botauth implements Web Bot Auth for OpenBase: Ed25519 keys named
// by their JWK thumbprint, HTTP Message Signatures (RFC 9421) over a
// request's @authority and Signature-Agent, the signed key directory, and
// the host scope a session signs for. It is pure: it takes a request's
// components and returns headers, with no CDP or network code, so any
// interception point can call it.
package botauth
