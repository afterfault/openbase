// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package keys

import (
	"context"
	"io"

	"github.com/afterfault/openbase/internal/blob"
)

type projectKey struct{}

// ForProject marks ctx as acting for a project: objects Blobs stores under it
// are sealed with that project's data key.
func ForProject(ctx context.Context, project string) context.Context {
	return context.WithValue(ctx, projectKey{}, project)
}

// ProjectOf is the project ctx acts for, or "".
func ProjectOf(ctx context.Context) string {
	p, _ := ctx.Value(projectKey{}).(string)
	return p
}

// Blobs is a blob store that encrypts every object at rest.
type Blobs struct {
	inner blob.Store
	keys  *Manager
}

var _ blob.Store = (*Blobs)(nil)

// NewBlobs wraps a blob store.
func NewBlobs(inner blob.Store, m *Manager) *Blobs { return &Blobs{inner: inner, keys: m} }

// Put seals src under the data key of the project ctx acts for, or the
// installation's blob key when it acts for none, and stores it.
func (b *Blobs) Put(ctx context.Context, id string, src io.Reader) error {
	var sealed io.Reader
	var err error
	if p := ProjectOf(ctx); p != "" {
		sealed, err = b.keys.Seal(ctx, p, id, src)
	} else {
		sealed, err = b.keys.sealInstallation(id, src)
	}
	if err != nil {
		return err
	}
	return b.inner.Put(ctx, id, sealed)
}

// Open returns an object's plaintext. Reading it fails with blob.ErrSealed if
// it was altered or copied from another id, and opening it fails with
// ErrDestroyed or ErrUnavailable if its data key was destroyed or cannot be
// used, ErrOtherProject if ctx acts for another project than the object's,
// and ErrUnsealed if it is not encrypted.
func (b *Blobs) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	f, err := b.inner.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	plain, _, err := b.keys.Open(ctx, id, f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return readCloser{plain, f}, nil
}

// Remove removes an object.
func (b *Blobs) Remove(ctx context.Context, id string) error { return b.inner.Remove(ctx, id) }

type readCloser struct {
	io.Reader
	io.Closer
}
