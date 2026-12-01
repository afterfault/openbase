// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package keys

import (
	"context"
	"errors"
	"fmt"

	"github.com/afterfault/openbase/internal/store"
)

// Setting is what a project's encryption looks like from outside: never the
// keys themselves, nor the Vault token.
type Setting struct {
	Provider string        `json:"provider"`
	KeyID    string        `json:"keyId"`
	Vault    *VaultSetting `json:"vault,omitempty"`
	Keys     []KeyVersion  `json:"keys"`
}

// VaultSetting is a project's Vault transit key, without its token.
type VaultSetting struct {
	Address   string `json:"address"`
	Mount     string `json:"mount"`
	KeyName   string `json:"keyName"`
	Namespace string `json:"namespace,omitempty"`
}

// KeyVersion is one version of a project's data key.
type KeyVersion struct {
	Version   int    `json:"version"`
	KeyID     string `json:"keyId"`
	CreatedAt string `json:"createdAt"`
}

// Describe returns a project's encryption setting.
func (m *Manager) Describe(ctx context.Context, project string) (Setting, error) {
	p, err := m.db.KeyProvider(ctx, project)
	if err != nil {
		return Setting{}, err
	}
	s := Setting{Provider: Local, KeyID: m.local.ID(), Keys: []KeyVersion{}}
	if p != nil && p.Provider == Vault {
		s.Provider, s.KeyID = Vault, p.KEKID
		s.Vault = &VaultSetting{Address: p.Address, Mount: p.Mount, KeyName: p.KeyName, Namespace: p.Namespace}
	}
	list, err := m.db.ProjectKeys(ctx, project)
	if err != nil {
		return Setting{}, err
	}
	for _, k := range list {
		s.Keys = append(s.Keys, KeyVersion{Version: k.Version, KeyID: k.KEKID, CreatedAt: k.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z")})
	}
	return s, nil
}

// UseLocal makes the installation's local key wrap the project's data keys.
func (m *Manager) UseLocal(ctx context.Context, project string) error {
	return m.switchTo(ctx, store.KeyProvider{ProjectID: project, Provider: Local, KEKID: m.local.ID()}, m.local)
}

// UseVault makes a Vault transit key wrap the project's data keys. It checks
// the key wraps and unwraps before switching, and rewraps every existing
// data key version, so data sealed before stays readable. Errors from the
// setting itself are ErrInvalid; errors from Vault are ErrUnavailable.
func (m *Manager) UseVault(ctx context.Context, project string, c VaultConfig) error {
	c, err := CheckVault(c, m.allowHTTP)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	v, err := newVault(c, m.allowHTTP, m.client)
	if err != nil {
		return err
	}
	sealed, err := m.sealToken(project, c.Token)
	if err != nil {
		return err
	}
	return m.switchTo(ctx, store.KeyProvider{ProjectID: project, Provider: Vault, KEKID: v.ID(), Address: c.Address, Mount: c.Mount,
		KeyName: c.KeyName, Namespace: c.Namespace, SealedToken: sealed}, v)
}

// ErrInvalid is a key setting that cannot be used as given.
var ErrInvalid = errors.New("invalid encryption setting")

// probe is a data key used only to check a provider wraps and unwraps.
var probe = make([]byte, dekSize)

func (m *Manager) switchTo(ctx context.Context, next store.KeyProvider, p Provider) error {
	// The new key must work before anything is moved to it.
	w, err := wrapWith(ctx, p, next.ProjectID, 0, probe)
	if err == nil {
		_, err = unwrapWith(ctx, p, next.ProjectID, 0, w)
	}
	if err != nil {
		if errors.Is(err, ErrUnavailable) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	for range 3 {
		list, err := m.db.ProjectKeys(ctx, next.ProjectID)
		if err != nil {
			return err
		}
		rewrapped := make([]store.ProjectKey, 0, len(list))
		for _, k := range list {
			dek, err := m.unwrapped(ctx, k)
			if err != nil {
				return err
			}
			w, err := wrapWith(ctx, p, k.ProjectID, k.Version, dek)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
			k.Wrapped, k.KEKID = w, p.ID()
			rewrapped = append(rewrapped, k)
		}
		err = m.db.SwitchKeyProvider(ctx, next, rewrapped)
		if errors.Is(err, store.ErrKeysChanged) {
			continue
		}
		if err == nil {
			m.Forget(next.ProjectID)
		}
		return err
	}
	return store.ErrKeysChanged
}
