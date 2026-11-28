// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/store"
)

// CountNavigationViolation is called once for each navigation violation the
// API stores, with its kind. Replace it to feed a metrics system.
var CountNavigationViolation = func(string) {}

const (
	// violationBatch is the most violations one agent report may carry.
	violationBatch = 100
	// violationLimit is the most violations stored per session; later ones
	// are only counted.
	violationLimit = 1000
)

type navigationPolicyResponse struct {
	contract.NavigationRules
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (a *API) navigationRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/navigation-policy":                   a.getNavigationPolicy,
		"PUT /v1/x/navigation-policy":                   a.putNavigationPolicy,
		"DELETE /v1/x/navigation-policy":                a.deleteNavigationPolicy,
		"GET /v1/x/sessions/{id}/navigation-violations": a.navigationViolations,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
}

func (a *API) getNavigationPolicy(w http.ResponseWriter, r *http.Request, p store.Project) error {
	rules, err := a.db.NavigationPolicy(r.Context(), p.ID)
	if err != nil {
		return err
	}
	if rules == nil {
		return problem{http.StatusNotFound, "this project has no navigation policy"}
	}
	write(w, 200, rules)
	return nil
}

func (a *API) putNavigationPolicy(w http.ResponseWriter, r *http.Request, p store.Project) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		return problem{http.StatusRequestEntityTooLarge, "navigation policy body is larger than 1 MiB"}
	}
	rules, err := navpolicy.Decode(raw)
	if err != nil {
		return bad("navigation policy " + err.Error())
	}
	if a.cfg.EgressDisabled && !navpolicy.Empty(rules) {
		return bad("navigation policies need the egress proxy, which this server disables")
	}
	created, updated, err := a.db.SetNavigationPolicy(r.Context(), p.ID, rules)
	if err != nil {
		return err
	}
	write(w, 200, navigationPolicyResponse{NavigationRules: rules, CreatedAt: created.UTC(), UpdatedAt: updated.UTC()})
	return nil
}

func (a *API) deleteNavigationPolicy(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.db.DeleteNavigationPolicy(r.Context(), p.ID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) navigationViolations(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, dropped, err := a.db.NavigationViolations(r.Context(), record.ID)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"violations": list, "dropped": dropped})
	return nil
}

// navigationParams reads browserSettings.navigationPolicy and layers it on
// the project's policy. A session override can only add restrictions.
func navigationParams(project *contract.NavigationRules, raw json.RawMessage) (*contract.NavigationPolicy, error) {
	if project != nil {
		// A policy saved before a stricter release (for example one that
		// allows "*.co.uk" or "*.localhost") would fail inside the session
		// with an opaque "browser failed to start"; name the entry instead.
		if _, err := navpolicy.Validate(*project); err != nil {
			return nil, problem{http.StatusConflict, "the project's navigation policy no longer validates, so sessions cannot start: " + err.Error() + ". Save a corrected policy with PUT /v1/x/navigation-policy, or remove it with DELETE"}
		}
	}
	var session *contract.NavigationRules
	if len(raw) > 0 && string(raw) != "null" {
		rules, err := navpolicy.Decode(raw)
		if err != nil {
			return nil, bad("browserSettings.navigationPolicy " + err.Error())
		}
		session = &rules
	}
	return navpolicy.Effective(project, session), nil
}

// receiveViolations stores navigation violations an agent reports.
func (a *API) receiveViolations(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if !record.Live() && (record.EndedAt == nil || time.Since(*record.EndedAt) > downloadWindow) {
		fail(w, contract.ErrNotFound)
		return
	}
	var v struct {
		Violations []contract.NavigationViolation `json:"violations"`
		Dropped    int64                          `json:"dropped"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(&v); err != nil || len(v.Violations) > violationBatch || v.Dropped < 0 || v.Dropped > 1<<40 {
		fail(w, bad("invalid navigation violation report"))
		return
	}
	for _, x := range v.Violations {
		if err := checkViolation(x); err != nil {
			fail(w, err)
			return
		}
	}
	stored, err := a.db.AddNavigationViolations(r.Context(), id, v.Violations, v.Dropped, violationLimit)
	if err != nil {
		fail(w, err)
		return
	}
	for _, x := range v.Violations[:stored] {
		CountNavigationViolation(x.Kind)
	}
	w.WriteHeader(http.StatusNoContent)
}

var errViolation = errors.New("invalid navigation violation")

func checkViolation(x contract.NavigationViolation) error {
	switch x.Kind {
	case contract.ViolationDomain, contract.ViolationURL, contract.ViolationPrivateNetwork, contract.ViolationDownload, contract.ViolationExit:
	default:
		return bad(errViolation.Error() + ": unknown kind")
	}
	switch x.Source {
	case contract.SourceProxy, contract.SourceBrowser, contract.SourceDownload:
	default:
		return bad(errViolation.Error() + ": unknown source")
	}
	if x.At.IsZero() || len(x.Target) > 2048 || len(x.Rule) > 2048 {
		return bad(errViolation.Error())
	}
	return nil
}
