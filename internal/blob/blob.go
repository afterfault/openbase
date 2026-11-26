// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package blob defines the binary object storage used by the control plane.
package blob

import (
	"context"
	"io"
)

// Store holds extension archives under opaque, server-generated IDs.
type Store interface {
	Put(context.Context, string, io.Reader) error
	Open(context.Context, string) (io.ReadCloser, error)
	Remove(context.Context, string) error
}
