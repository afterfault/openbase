// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
)

// Where a project's minimum hold policy comes from (GET .../safe-actions).
const (
	minimumFromProject = "project" // set for the project with the admin key
	minimumFromServer  = "server"  // OPENBASE_SAFE_ACTIONS_MINIMUM
	minimumFromNone    = "none"    // sessions choose their own holds
)

// holdMinimum is the minimum hold policy of the project's new sessions,
// normalized: the project's own, else the server's, else nil (sessions
// choose their own holds, as before the setting existed).
func (a *API) holdMinimum(ctx context.Context, project string) (*contract.SafeActionsMinimum, error) {
	m, _, err := a.holdMinimumSource(ctx, project)
	return m, err
}

func (a *API) holdMinimumSource(ctx context.Context, project string) (*contract.SafeActionsMinimum, string, error) {
	own, err := a.db.SafeActionsMinimum(ctx, project)
	if err != nil {
		return nil, "", err
	}
	if own != nil {
		m, err := safeaction.NormalizeMinimum(own)
		if err != nil {
			// Fail closed: a minimum this release cannot read stops new
			// sessions rather than letting them start without it.
			return nil, "", problem{http.StatusConflict, "the project's minimum hold policy no longer validates, so sessions cannot start: " + err.Error() + ". Save a corrected one with PUT /v1/x/admin/projects/{id}/safe-actions, or remove it with DELETE"}
		}
		return m, minimumFromProject, nil
	}
	if a.cfg.SafeActionsMinimum != nil {
		return a.cfg.SafeActionsMinimum, minimumFromServer, nil
	}
	return nil, minimumFromNone, nil
}

type safeMinimumResponse struct {
	ProjectID string                       `json:"projectId"`
	Minimum   *contract.SafeActionsMinimum `json:"minimum"`
	Source    string                       `json:"source"`
}

// adminSafeActions reads (GET), sets (PUT, a contract.SafeActionsMinimum)
// or removes (DELETE) a project's minimum hold policy
// (docs/safe-actions.md, "Project minimum"). It is an admin route: the
// project API key, which the agent usually holds, can neither read nor
// change it. GET and PUT answer the minimum now in force for new sessions
// and its source; DELETE answers 204, after which the server's minimum, if
// any, applies. Sessions already running keep the policy they started with.
func (a *API) adminSafeActions(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	if _, err := a.db.ProjectByID(r.Context(), id); err != nil {
		return err
	}
	switch r.Method {
	case http.MethodPut:
		var raw json.RawMessage
		if err := body(w, r, &raw, false); err != nil {
			return err
		}
		var v contract.SafeActionsMinimum
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			return bad("the minimum hold policy accepts mode, rules, allowMcpApprove and allowOnTimeoutApprove")
		}
		m, err := safeaction.NormalizeMinimum(&v)
		if err != nil {
			return bad(err.Error())
		}
		if err := a.db.SetSafeActionsMinimum(r.Context(), id, m); err != nil {
			return err
		}
	case http.MethodDelete:
		if err := a.db.SetSafeActionsMinimum(r.Context(), id, nil); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	m, source, err := a.holdMinimumSource(r.Context(), id)
	if err != nil {
		return err
	}
	write(w, 200, safeMinimumResponse{ProjectID: id, Minimum: m, Source: source})
	return nil
}
