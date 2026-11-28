// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"

	"github.com/afterfault/openbase/internal/store"
)

func (a *API) bandwidthRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/x/sessions/{id}/bandwidth", a.secured(a.bandwidth))
}

// bandwidth reports a session's bytes on the wire, its upstream proxy bytes
// and what its bandwidth diet refused, as the agent last reported them
// (every 10 seconds and when the session ends).
func (a *API) bandwidth(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	b, err := a.db.SessionBandwidth(r.Context(), record.ID)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"sessionId": record.ID, "egressBytes": b.EgressBytes, "proxyBytes": b.ProxyBytes, "diet": b.Diet})
	return nil
}
