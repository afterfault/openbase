// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package fs stores blobs as private, atomically published files.
package fs

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/google/uuid"
)

// Store restricts filesystem operations to the configured directory.
type Store struct{ root *os.Root }

// New creates or opens the local blob directory.
func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Store{r}, nil
}

// Close releases the directory handle.
func (s *Store) Close() error { return s.root.Close() }
func valid(id string) bool    { u, err := uuid.Parse(id); return err == nil && u.String() == id }

// Put publishes a complete archive or removes the temporary file.
func (s *Store) Put(ctx context.Context, id string, src io.Reader) error {
	if !valid(id) {
		return os.ErrInvalid
	}
	f, err := s.root.OpenFile(id+".upload", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = s.root.Remove(id + ".upload") }()
	_, err = io.Copy(f, src)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.root.Rename(id+".upload", id)
}

// Open reads a published blob.
func (s *Store) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !valid(id) {
		return nil, os.ErrInvalid
	}
	return s.root.Open(id)
}

// Remove is safe to retry after a partially completed deletion.
func (s *Store) Remove(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !valid(id) {
		return os.ErrInvalid
	}
	if err := s.root.Remove(id + ".upload"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	err := s.root.Remove(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
