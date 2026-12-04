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

// Media sends a request to one of a running session's agent camera or
// permission endpoints (contract.AgentPathCamera, contract.AgentPathPermissions).
func (s *Service) Media(ctx context.Context, r store.Session, method, path string, query url.Values, body io.Reader) (*http.Response, error) {
	if r.Status != store.Running || r.AgentURL == "" {
		return nil, contract.ErrNotRunning
	}
	return s.agentRequest(ctx, r, method, path+"?"+query.Encode(), body)
}
