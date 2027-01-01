// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/afterfault/openbase/internal/store"
)

// ClientHeader carries an MCP client's label: the stdio bridge sends the
// local client's name and an id it picks once per process, so the client
// keeps its sessions when the bridge reconnects. Without it a connection is
// labelled with its client name and MCP session id.
const ClientHeader = "X-OpenBase-Client"

// ExitHeader names the home exit a client wants every session it does not
// configure itself to use: the sessions navigate and the page tools start on
// their own. The stdio bridge sends OPENBASE_EXIT (openbase mcp --exit) in it.
const ExitHeader = "X-OpenBase-Exit"

// clientLabel cleans a label: printable characters only, at most 80.
func clientLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 80 {
		s = strings.TrimSpace(string(r[:80]))
	}
	return s
}

// owns reports whether a session belongs to the caller: started with the
// same API key and, when it was started by an MCP client, by the same client.
// Sessions with no recorded key (the control plane's own, or older than the
// record) belong to every key holder.
func owns(r store.Session, key, client string) bool {
	if r.CreatorKey == "" {
		return true
	}
	return r.CreatorKey == key && (r.CreatorClient == "" || r.CreatorClient == client)
}

// ownerName says who started a session, for lists and errors. Key ids are
// shown by their first 8 hex digits, which is enough to tell keys apart.
func ownerName(r store.Session) string {
	if grant := store.OAuthMCPKey(""); strings.HasPrefix(r.CreatorKey, grant) {
		return fmt.Sprintf("%s (an assistant that signed in, %.8s)", r.CreatorClient, r.CreatorKey[len(grant):])
	}
	key := r.CreatorKey
	if len(key) > 8 {
		key = key[:8]
	}
	switch {
	case r.CreatorClient != "":
		return fmt.Sprintf("%s (API key %s)", r.CreatorClient, key)
	case key != "":
		return "a REST client with API key " + key
	}
	return "the project"
}

// notYours is the error for driving another owner's session without force.
func notYours(r store.Session, tool string) error {
	return fmt.Errorf("session %s was started by %s, not this client; to use it anyway, call %s with sessionId=%s and force=true", r.ID, ownerName(r), tool, r.ID)
}
