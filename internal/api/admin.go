// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

type adminEndpoint func(http.ResponseWriter, *http.Request) error

// adminRoutes are OpenBase extras for operators and the dashboard: projects,
// their concurrency and API keys. They authenticate with OPENBASE_ADMIN_KEY
// and are disabled when it is unset.
func (a *API) adminRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]adminEndpoint{
		"GET /v1/x/admin/projects": a.adminProjects, "POST /v1/x/admin/projects": a.adminCreateProject,
		"PATCH /v1/x/admin/projects/{id}":     a.adminUpdateProject,
		"DELETE /v1/x/admin/projects/{id}":    a.adminDeleteProject,
		"GET /v1/x/admin/projects/{id}/keys":  a.adminKeys,
		"POST /v1/x/admin/projects/{id}/keys": a.adminCreateKey,
		"DELETE /v1/x/admin/keys/{keyId}":     a.adminRevokeKey,
		// A project's minimum hold policy: only the admin key sets it,
		// never the project API key the agent usually holds.
		"GET /v1/x/admin/projects/{id}/safe-actions":    a.adminSafeActions,
		"PUT /v1/x/admin/projects/{id}/safe-actions":    a.adminSafeActions,
		"DELETE /v1/x/admin/projects/{id}/safe-actions": a.adminSafeActions,
		// Mandate signers the operator vouches for: under a minimum hold
		// policy, only their mandates approve payments.
		"POST /v1/x/admin/projects/{id}/mandates/signers": a.adminAddMandateSigner,
	} {
		m.HandleFunc(pattern, a.admin(fn))
	}
}

func (a *API) admin(fn adminEndpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.AdminKey == "" {
			fail(w, problem{http.StatusForbidden, "the admin API is disabled; set OPENBASE_ADMIN_KEY"})
			return
		}
		if !a.isAdmin(r) {
			fail(w, contract.ErrUnauthorized)
			return
		}
		if err := fn(w, r); err != nil {
			fail(w, err)
		}
	}
}

type projectSettings struct {
	Name           *string
	Concurrency    *int
	DefaultTimeout *int
}

func (v projectSettings) validate() error {
	if v.Name != nil && (strings.TrimSpace(*v.Name) == "" || utf8.RuneCountInString(*v.Name) > 100) {
		return bad("name must be 1 to 100 characters")
	}
	if v.Concurrency != nil && (*v.Concurrency < 1 || *v.Concurrency > 100000) {
		return bad("concurrency must be between 1 and 100000")
	}
	if v.DefaultTimeout != nil && (*v.DefaultTimeout < 60 || *v.DefaultTimeout > 21600) {
		return bad("defaultTimeout must be between 60 and 21600 seconds")
	}
	return nil
}

func (a *API) adminProjects(w http.ResponseWriter, r *http.Request) error {
	list, err := a.db.AdminProjects(r.Context())
	if err != nil {
		return err
	}
	write(w, 200, list)
	return nil
}
func (a *API) adminCreateProject(w http.ResponseWriter, r *http.Request) error {
	var v projectSettings
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if v.Name == nil {
		return bad("name is required")
	}
	if err := v.validate(); err != nil {
		return err
	}
	concurrency := a.cfg.DefaultConcurrency
	if v.Concurrency != nil {
		concurrency = *v.Concurrency
	}
	id, err := a.db.CreateProject(r.Context(), *v.Name, concurrency)
	if err != nil {
		return err
	}
	p, err := a.db.UpdateProject(r.Context(), id, nil, nil, v.DefaultTimeout)
	if err != nil {
		return err
	}
	write(w, 201, p)
	return nil
}
func (a *API) adminUpdateProject(w http.ResponseWriter, r *http.Request) error {
	var v projectSettings
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if err := v.validate(); err != nil {
		return err
	}
	p, err := a.db.UpdateProject(r.Context(), r.PathValue("id"), v.Name, v.Concurrency, v.DefaultTimeout)
	if err != nil {
		return err
	}
	write(w, 200, p)
	return nil
}

// adminDeleteProject deletes a project and everything it owns
// (session.Service.DeleteProject). force=true ends its live sessions first;
// without it a project with live sessions is a 409. Repeating a deletion
// resumes it, and one that finished is a 204 again.
func (a *API) adminDeleteProject(w http.ResponseWriter, r *http.Request) error {
	force := false
	if v := r.URL.Query().Get("force"); v != "" {
		var err error
		if force, err = strconv.ParseBool(v); err != nil {
			return bad("force must be true or false")
		}
	}
	if _, err := a.service.DeleteProject(r.Context(), r.PathValue("id"), force, "admin key from "+r.RemoteAddr); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
func (a *API) adminKeys(w http.ResponseWriter, r *http.Request) error {
	list, err := a.db.Keys(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, list)
	return nil
}
func (a *API) adminCreateKey(w http.ResponseWriter, r *http.Request) error {
	var v struct{ Name *string }
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	name := "api"
	if v.Name != nil {
		name = *v.Name
	}
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 100 {
		return bad("name must be 1 to 100 characters")
	}
	key, err := auth.NewAPIKey()
	if err != nil {
		return err
	}
	k, err := a.db.CreateKey(r.Context(), r.PathValue("id"), name, auth.Digest(key))
	if err != nil {
		return err
	}
	// The plaintext key is returned once and never stored.
	write(w, 201, struct {
		store.APIKey
		Key string `json:"key"`
	}{k, key})
	return nil
}
func (a *API) adminRevokeKey(w http.ResponseWriter, r *http.Request) error {
	if err := a.db.RevokeKey(r.Context(), r.PathValue("keyId")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// isAdmin reports whether the request carries the operator's admin key.
func (a *API) isAdmin(r *http.Request) bool {
	if a.cfg.AdminKey == "" {
		return false
	}
	want := sha256.Sum256([]byte(a.cfg.AdminKey))
	got := sha256.Sum256([]byte(bearer(r)))
	return subtle.ConstantTimeCompare(want[:], got[:]) == 1
}
