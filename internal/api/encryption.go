// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/store"
)

// SetKeys gives the API the project key manager behind /v1/x/encryption.
func (a *API) SetKeys(k *keys.Manager) { a.keys = k }

func (a *API) encryptionRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/x/encryption", a.secured(a.getEncryption))
	m.HandleFunc("PUT /v1/x/encryption", a.secured(a.putEncryption))
	m.HandleFunc("POST /v1/x/encryption/rotate", a.secured(a.rotateEncryption))
}

var errNoKeys = problem{http.StatusNotImplemented, "encryption at rest is not set up on this server"}

func (a *API) getEncryption(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if a.keys == nil {
		return errNoKeys
	}
	s, err := a.keys.Describe(r.Context(), p.ID)
	if err != nil {
		return err
	}
	write(w, 200, s)
	return nil
}

func (a *API) putEncryption(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if a.keys == nil {
		return errNoKeys
	}
	var v struct {
		Provider string
		Vault    *struct{ Address, Mount, KeyName, Namespace, Token string }
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil || json.Unmarshal(raw, &v) != nil {
		return bad(`send {"provider": "local"} or {"provider": "vault", "vault": {"address", "keyName", "token", "mount", "namespace"}}`)
	}
	switch {
	case v.Provider == keys.Local && v.Vault == nil:
		err = a.keys.UseLocal(r.Context(), p.ID)
	case v.Provider == keys.Vault && v.Vault != nil:
		err = a.keys.UseVault(r.Context(), p.ID, keys.VaultConfig{Address: v.Vault.Address, Mount: v.Vault.Mount,
			KeyName: v.Vault.KeyName, Namespace: v.Vault.Namespace, Token: v.Vault.Token})
	default:
		return bad(`provider must be "local", or "vault" with a vault object`)
	}
	if errors.Is(err, store.ErrKeysChanged) {
		return problem{http.StatusConflict, err.Error()}
	}
	if err != nil {
		return err
	}
	return a.getEncryption(w, r, p)
}

func (a *API) rotateEncryption(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if a.keys == nil {
		return errNoKeys
	}
	v, err := a.keys.Rotate(r.Context(), p.ID)
	if errors.Is(err, store.ErrKeysChanged) {
		return problem{http.StatusConflict, err.Error()}
	}
	if err != nil {
		return err
	}
	write(w, 200, map[string]int{"version": v})
	return nil
}
