// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package storetest

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/dockertest"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/google/uuid"
)

// TestPostgresCarriesTestRunLabel: with the CI job's test-run variable set,
// the disposable Postgres carries the label the job's last step removes by.
func TestPostgresCarriesTestRunLabel(t *testing.T) {
	t.Setenv(dockertest.RunEnv, "storetest-"+uuid.NewString())
	s, _ := Postgres(t)
	if err := s.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	docker, err := safeexec.DevTool("docker")
	if err != nil {
		t.Fatal(err)
	}
	out, err := docker.Command(t.Context(), "ps", "--filter", "label="+dockertest.RunLabel(), "--format", "{{.Names}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	if names := strings.Fields(string(out)); len(names) != 1 || !strings.HasPrefix(names[0], "openbase-a-pg-") {
		t.Fatalf("containers labelled %s: %q, want one openbase-a-pg-*", dockertest.RunLabel(), names)
	}
}
