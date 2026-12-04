// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"

	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// Experimental checkpoint/fork (docs/runtimes/modal.md). Off unless the
// server runs sessions on Modal with OPENBASE_MODAL_SNAPSHOTS=true.
func (a *API) checkpointRoutes() map[string]endpoint {
	return map[string]endpoint{
		"POST /v1/x/sessions/{id}/checkpoint": a.checkpoint,
		"GET /v1/x/checkpoints/{id}":          a.getCheckpoint,
		"DELETE /v1/x/checkpoints/{id}":       a.deleteCheckpoint,
		"POST /v1/x/checkpoints/{id}/fork":    a.fork,
		"POST /v1/sessions/{id}/fork":         a.forkLive,
	}
}

type checkpointView struct {
	store.Checkpoint
	// SourceEnded is always true: a memory snapshot ends the source sandbox.
	SourceEnded bool     `json:"sourceEnded"`
	Forks       []string `json:"forks"`
}

func (a *API) checkpoint(w http.ResponseWriter, r *http.Request, p store.Project) error {
	c, err := a.service.Checkpoint(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 201, checkpointView{Checkpoint: c, SourceEnded: true, Forks: []string{}})
	return nil
}

func (a *API) getCheckpoint(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if !a.service.CheckpointsEnabled() {
		return session.ErrCheckpointsOff
	}
	c, err := a.db.GetCheckpoint(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	forks, err := a.db.Forks(r.Context(), c.ID)
	if err != nil {
		return err
	}
	write(w, 200, checkpointView{Checkpoint: c, SourceEnded: true, Forks: forks})
	return nil
}

func (a *API) deleteCheckpoint(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.service.DeleteCheckpoint(r.Context(), p.ID, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type forkRequest struct {
	Count *int `json:"count"`
}

type forkResponse struct {
	CheckpointID string `json:"checkpointId"`
	Sessions     []any  `json:"sessions"`
	// Failed counts forks that did not start; Error is the first reason.
	Failed int    `json:"failed"`
	Error  string `json:"error,omitempty"`
}

func (a *API) fork(w http.ResponseWriter, r *http.Request, p store.Project) error {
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
	if !a.service.CheckpointsEnabled() {
		return session.ErrCheckpointsOff
	}
	c, err := a.db.GetCheckpoint(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	src, err := a.db.Get(r.Context(), p.ID, c.SessionID)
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
	// A fork keeps its source's browser: its viewport, lifetime settings and
	// region come from the source session.
	in.Viewport, in.KeepAlive, in.Region, in.SoftwareWebGL, in.Audio, in.Camera = src.Viewport, src.KeepAlive, src.Region, src.SoftwareWebGL, src.Audio, src.Camera
	in.Timeout = int(src.ExpiresAt.Sub(src.CreatedAt).Seconds())
	// Its recording could not start with a full snapshot, so a fork never records.
	in.RecordSession = false
	in.PublicBase, in.ConnectBase = a.cfg.PublicURL, a.cfg.ConnectURL
	started, err := a.service.Fork(r.Context(), p.ID, id, n, in)
	if len(started) == 0 {
		return err
	}
	out := forkResponse{CheckpointID: id, Sessions: make([]any, 0, len(started)), Failed: n - len(started)}
	for _, s := range started {
		out.Sessions = append(out.Sessions, a.response(s, true))
	}
	if err != nil {
		_, out.Error = Problem(err)
	}
	write(w, 201, out)
	return nil
}
