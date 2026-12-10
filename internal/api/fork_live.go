// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"

	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// liveForkResponse answers POST /v1/sessions/{id}/fork.
type liveForkResponse struct {
	SourceID string `json:"sourceId"`
	Sessions []any  `json:"sessions"`
	// Failed counts forks that did not start; Error is the first reason.
	Failed int    `json:"failed"`
	Error  string `json:"error,omitempty"`
}

// forkLive starts up to session.MaxForks sessions that begin with a running
// session's cookies and open tabs, with each tab's top-frame localStorage
// and sessionStorage (Docker runtime), or with a copy of its whole running
// machine (Firecracker: a live checkpoint and forks of it). The source keeps
// running. Forks take
// the source's settings (forkParams) and never persist a context or record.
func (a *API) forkLive(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v forkRequest
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	n := 1
	if v.Count != nil {
		n = *v.Count
	}
	if n < 1 || n > session.MaxForks {
		return session.ErrForkCount
	}
	id := r.PathValue("id")
	src, err := a.db.Get(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	nav, err := a.db.NavigationPolicy(r.Context(), p.ID)
	if err != nil {
		return err
	}
	// A fork gets the project's minimum hold policy like any new session.
	hold, err := a.holdMinimum(r.Context(), p.ID)
	if err != nil {
		return err
	}
	var req createRequest
	in, err := req.params(a.cfg, p, nav, hold)
	if err != nil {
		return err
	}
	in = forkParams(src, in)
	in.PublicBase, in.ConnectBase = a.cfg.PublicURL, a.cfg.ConnectURL
	started, err := a.service.ForkLive(r.Context(), p.ID, id, n, in)
	if len(started) == 0 {
		return err
	}
	out := liveForkResponse{SourceID: id, Sessions: make([]any, 0, len(started)), Failed: n - len(started)}
	for _, s := range started {
		out.Sessions = append(out.Sessions, a.response(s, true))
	}
	if err != nil {
		_, out.Error = Problem(err)
	}
	write(w, 201, out)
	return nil
}

// forkParams gives a fork the source's browser and network settings (so its
// cookies are not replayed from another IP or proxy). Fingerprint settings
// and logSession are not stored per session, so a fork has the defaults.
func forkParams(src store.Session, in store.CreateParams) store.CreateParams {
	in.Viewport, in.KeepAlive, in.Region, in.SoftwareWebGL = src.Viewport, src.KeepAlive, src.Region, src.SoftwareWebGL
	in.Timeout = int(src.ExpiresAt.Sub(src.CreatedAt).Seconds())
	in.Egress, in.BlockResources, in.CACertificates, in.ExtensionID = src.Egress, src.BlockResources, src.CACertificates, src.ExtensionID
	in.RecordSession, in.ContextID, in.ContextPersist = false, "", false
	in.Audio, in.Camera = src.Audio, src.Camera
	return in
}
