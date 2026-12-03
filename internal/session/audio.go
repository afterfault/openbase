// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Audio sends a request to one of a running session's agent audio
// endpoints (contract.AgentPathAudioRecord, contract.AgentPathAudioPlay).
func (s *Service) Audio(ctx context.Context, r store.Session, method, path string, query url.Values, body io.Reader) (*http.Response, error) {
	if r.Status != store.Running || r.AgentURL == "" {
		return nil, contract.ErrNotRunning
	}
	return s.agentRequest(ctx, r, method, path+"?"+query.Encode(), body)
}
