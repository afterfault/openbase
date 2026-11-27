// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

// Package storetest starts an isolated Postgres for control-plane integration tests.
package storetest

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
	"github.com/google/uuid"
)

// Postgres starts a disposable Postgres 17 container and returns its migrated store and DSN.
func Postgres(t *testing.T) (*store.Store, string) {
	t.Helper()
	ctx := t.Context()
	name := "openbase-a-pg-" + uuid.NewString()
	cmd := exec.CommandContext(ctx, "docker", "run", "--detach", "--rm", "--name", name, // #nosec G204 -- fixture name is a generated UUID.
		"-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "postgres:17")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start disposable Postgres: %v: %s", err, out)
	}
	t.Cleanup(func() {
		// A shared, busy Docker host can take well over 15 s to remove a
		// container; a removal cut short fails the test and leaks the fixture.
		c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if out, err := exec.CommandContext(c, "docker", "rm", "-fv", name).CombinedOutput(); err != nil { // #nosec G204 -- removes this test fixture only.
			t.Errorf("remove fixture: %v: %s", err, out)
		}
	})
	out, err := exec.CommandContext(ctx, "docker", "port", name, "5432/tcp").Output() // #nosec G204 -- queries this test fixture only.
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
