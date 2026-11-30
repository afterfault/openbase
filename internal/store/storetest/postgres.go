// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

// Package storetest starts an isolated Postgres for control-plane integration tests.
package storetest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/dockertest"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/store"
	"github.com/google/uuid"
)

// Postgres starts a disposable Postgres 17 container and returns its migrated store and DSN.
func Postgres(t *testing.T) (*store.Store, string) {
	t.Helper()
	ctx := t.Context()
	name := "openbase-a-pg-" + uuid.NewString()
	docker, err := safeexec.DevTool("docker")
	if err != nil {
		t.Fatal(err)
	}
	// The CI job's test-run label (dockertest.RunEnv) lets the job remove the
	// container even when a timed-out test binary never runs its cleanups.
	args := append([]string{"run", "--detach", "--rm", "--name", name}, dockertest.LabelArgs()...)
	args = append(args, "-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "postgres:17")
	cmd := docker.Command(ctx, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start disposable Postgres: %v: %s", err, out)
	}
	// The container runs with --rm, so Docker may already be removing it;
	// dockertest waits that out instead of failing.
	t.Cleanup(func() { dockertest.RemoveContainers(t, name) })
	out, err := docker.Command(ctx, "port", name, "5432/tcp").Output()
	if err != nil {
		t.Fatal(err)
	}
	dsn := fmt.Sprintf("postgres://postgres@%s/postgres?sslmode=disable", strings.TrimSpace(string(out)))
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for s.Ping(wait) != nil {
		select {
		case <-wait.Done():
			t.Fatal("disposable Postgres did not become ready")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s, dsn
}
