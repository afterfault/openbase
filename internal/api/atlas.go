// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/atlas"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// The site atlas (docs/site-atlas.md): what a project's agents learned
// about each origin. Agents read it through MCP; these endpoints list it,
// forget parts of it, turn sharing on and register compiled skills.
func (a *API) atlasRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/site-atlas":                a.getAtlas,
		"DELETE /v1/x/site-atlas":             a.forgetAtlas,
		"GET /v1/x/site-atlas/origins":        a.atlasOrigins,
		"GET /v1/x/site-atlas/sharing":        a.getAtlasSharing,
		"PUT /v1/x/site-atlas/skills":         a.putAtlasSkill,
		"POST /v1/x/site-atlas/skills/verify": a.verifyAtlasSkill,
		"DELETE /v1/x/site-atlas/skills":      a.deleteAtlasSkill,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	// Sharing across projects is the server admin's call: projects in one
	// share group read each other's entries.
	m.HandleFunc("GET /v1/x/admin/projects/{id}/site-atlas", a.admin(a.adminAtlasSharing))
	m.HandleFunc("PUT /v1/x/admin/projects/{id}/site-atlas", a.admin(a.adminAtlasSharing))
}

var shareGroupRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func (a *API) adminAtlasSharing(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	if _, err := a.db.ProjectByID(r.Context(), id); err != nil {
		return err
	}
	if r.Method == http.MethodPut {
		var v struct {
			ShareGroup *string `json:"shareGroup"`
		}
		if err := body(w, r, &v, false); err != nil {
			return err
		}
		if v.ShareGroup == nil || (*v.ShareGroup != "" && !shareGroupRe.MatchString(*v.ShareGroup)) {
			return bad(`send {"shareGroup": "name"} (lower-case letters, digits, _ and -) or {"shareGroup": ""} to stop sharing`)
		}
		if err := a.db.SetSiteAtlasShareGroup(r.Context(), id, *v.ShareGroup); err != nil {
			return err
		}
	}
	group, err := a.db.SiteAtlasShareGroup(r.Context(), id)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"projectId": id, "shareGroup": group})
	return nil
}

func atlasOrigin(r *http.Request) (string, error) {
	raw := r.URL.Query().Get("origin")
	if raw == "" {
		raw = r.URL.Query().Get("url")
	}
	o, ok := atlas.Origin(raw)
	if !ok {
		return "", bad("origin must be an http or https origin or URL, like https://shop.example.com")
	}
	return o, nil
}

func atlasKind(r *http.Request) (string, error) {
	k := r.URL.Query().Get("kind")
	if k != "" && !atlas.ValidKind(k) {
		return "", bad("kind must be affordance, endpoint, limit or skill")
	}
	return k, nil
}

func (a *API) getAtlas(w http.ResponseWriter, r *http.Request, p store.Project) error {
	origin, err := atlasOrigin(r)
	if err != nil {
		return err
	}
	kind, err := atlasKind(r)
	if err != nil {
		return err
	}
	list, err := a.db.SiteAtlas(r.Context(), p.ID, origin, kind)
	if err != nil {
		return err
	}
	if list == nil {
		list = []store.AtlasEntry{}
	}
	write(w, 200, map[string]any{"origin": origin, "entries": list})
	return nil
}

func (a *API) forgetAtlas(w http.ResponseWriter, r *http.Request, p store.Project) error {
	origin, err := atlasOrigin(r)
	if err != nil {
		return err
	}
	kind, err := atlasKind(r)
	if err != nil {
		return err
	}
	key := r.URL.Query().Get("key")
	if key != "" && kind == "" {
		return bad("key needs kind")
	}
	n, err := a.db.ForgetAtlas(r.Context(), p.ID, origin, kind, key)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"deleted": n})
	return nil
}

func (a *API) atlasOrigins(w http.ResponseWriter, r *http.Request, p store.Project) error {
	list, err := a.db.AtlasOrigins(r.Context(), p.ID)
	if err != nil {
		return err
	}
	if list == nil {
		list = []store.AtlasOrigin{}
	}
	write(w, 200, map[string]any{"origins": list})
	return nil
}

func (a *API) getAtlasSharing(w http.ResponseWriter, r *http.Request, p store.Project) error {
	group, err := a.db.SiteAtlasShareGroup(r.Context(), p.ID)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"shareGroup": group})
	return nil
}

type atlasSkillIn struct {
	Origin    string `json:"origin"`
	SessionID string `json:"sessionId"`
	atlas.Skill
}

func (a *API) putAtlasSkill(w http.ResponseWriter, r *http.Request, p store.Project) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, atlas.MaxProgram+8<<10))
	if err != nil {
		return bad("the body is over 40 KiB")
	}
	var in atlasSkillIn
	if err := json.Unmarshal(raw, &in); err != nil {
		return bad("the body must be a JSON skill registration: origin, name, ref, version, params, hash, program")
	}
	if err := atlas.CheckSkill(in.Origin, in.Skill); err != nil {
		return bad(err.Error())
	}
	if in.SessionID != "" {
		if _, err := a.db.Get(r.Context(), p.ID, in.SessionID); err != nil {
			return bad("sessionId is not a session of this project")
		}
	}
	err = a.db.RegisterSiteSkill(r.Context(), p.ID, in.Origin, in.Skill, in.SessionID)
	if errors.Is(err, store.ErrOlderSkill) {
		return problem{http.StatusConflict, "a newer version of this skill is registered for this origin"}
	}
	if err != nil {
		return err
	}
	e, err := a.db.AtlasEntryFor(r.Context(), p.ID, in.Origin, atlas.KindSkill, in.Name)
	if err != nil {
		return err
	}
	write(w, 200, e)
	return nil
}

func (a *API) verifyAtlasSkill(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct {
		Origin string
		Name   string
		OK     *bool `json:"ok"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err != nil || json.Unmarshal(raw, &v) != nil || v.OK == nil {
		return bad(`send {"origin": "https://...", "name": "login", "ok": true}`)
	}
	o, ok := atlas.Origin(v.Origin)
	if !ok || o != v.Origin {
		return bad("origin must be scheme://host[:port]")
	}
	if err := a.db.VerifySiteSkill(r.Context(), p.ID, o, v.Name, *v.OK); err != nil {
		if errors.Is(err, contract.ErrNotFound) {
			return problem{http.StatusNotFound, "no skill with that name is registered for this origin"}
		}
		return err
	}
	e, err := a.db.AtlasEntryFor(r.Context(), p.ID, o, atlas.KindSkill, v.Name)
	if errors.Is(err, contract.ErrNotFound) {
		write(w, 200, map[string]any{"deleted": true})
		return nil
	}
	if err != nil {
		return err
	}
	write(w, 200, e)
	return nil
}

func (a *API) deleteAtlasSkill(w http.ResponseWriter, r *http.Request, p store.Project) error {
	origin, err := atlasOrigin(r)
	if err != nil {
		return err
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		return bad("name is required")
	}
	n, err := a.db.ForgetAtlas(r.Context(), p.ID, origin, atlas.KindSkill, name)
	if err != nil {
		return err
	}
	if n == 0 {
		return problem{http.StatusNotFound, "no skill with that name is registered for this origin"}
	}
	write(w, 200, map[string]any{"deleted": n})
	return nil
}
