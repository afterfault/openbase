// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/afterfault/openbase/internal/privacy"
	"github.com/afterfault/openbase/internal/resmap"
	"github.com/afterfault/openbase/internal/store"
)

func (a *API) privacyRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/x/privacy", a.secured(a.getPrivacy))
	m.HandleFunc("PUT /v1/x/privacy", a.secured(a.putPrivacy))
}

func (a *API) getPrivacy(w http.ResponseWriter, _ *http.Request, p store.Project) error {
	level, err := privacy.Parse(p.Privacy)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"privacy": level})
	return nil
}

func (a *API) putPrivacy(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct{ Privacy *string }
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err != nil || json.Unmarshal(raw, &v) != nil || v.Privacy == nil {
		return bad(`send {"privacy": "standard"} or {"privacy": "strict"}`)
	}
	level, err := privacy.Parse(*v.Privacy)
	if err != nil || *v.Privacy == "" {
		return bad("privacy must be standard or strict")
	}
	if err := a.db.SetPrivacy(r.Context(), p.ID, string(level)); err != nil {
		return err
	}
	write(w, 200, map[string]any{"privacy": level})
	return nil
}

// privacyParams applies a new session's privacy setting: the stricter of the
// project's and browserSettings.privacy. Strict turns the recording off.
// Resource-map record mode stores response bodies, so it is refused under
// strict and on a saved context, whose pages are signed in.
func privacyParams(p store.Project, setting string, in *store.CreateParams) error {
	session, err := privacy.Parse(setting)
	if err != nil {
		return bad("browserSettings.privacy must be standard or strict")
	}
	project, err := privacy.Parse(p.Privacy)
	if err != nil {
		project = privacy.Strict // a value this release does not know: the strictest reading
	}
	level := privacy.Effective(project, session)
	in.Observe.Privacy = string(level)
	if in.Observe.ResourceMapMode == resmap.ModeRecord {
		if level == privacy.Strict {
			return bad("browserSettings.resourceMap: record mode stores page contents, which the strict privacy setting does not allow")
		}
		if in.ContextID != "" {
			return bad("browserSettings.resourceMap: record mode stores response bodies, so it cannot run on a saved context, whose pages are signed in")
		}
	}
	if level == privacy.Strict {
		in.RecordSession = false
	}
	return nil
}
