// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"

	"github.com/afterfault/openbase/internal/store"
)

// stateParams reads browserSettings.context and proxySettings.caCertificates.
func stateParams(in *store.CreateParams, ctx json.RawMessage, certs []string) error {
	if len(ctx) > 0 && string(ctx) != "null" {
		var c struct {
			ID          string
			Persist     *bool
			ConfirmSave *bool
		}
		if json.Unmarshal(ctx, &c) != nil || c.ID == "" {
			return bad("browserSettings.context requires an id")
		}
		in.ContextID = c.ID
		in.ContextPersist = c.Persist != nil && *c.Persist
		// OpenBase extension: save only after POST /v1/x/sessions/{id}/context/confirm.
		in.ContextConfirm = c.ConfirmSave != nil && *c.ConfirmSave
		if in.ContextConfirm && !in.ContextPersist {
			return bad("browserSettings.context.confirmSave requires persist: true")
		}
	}
	if len(certs) > 20 {
		return bad("proxySettings.caCertificates accepts at most 20 certificates")
	}
	seen := map[string]bool{}
	for _, id := range certs {
		if id == "" || seen[id] {
			return bad("proxySettings.caCertificates must list distinct certificate IDs")
		}
		seen[id] = true
	}
	in.CACertificates = certs
	return nil
}
