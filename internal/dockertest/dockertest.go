// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package dockertest removes the Docker containers and networks tests
// create, treating "already gone" as success. On a busy host a container
// started with --rm, or one the control plane is reaping, is often being
// removed at the moment a cleanup removes it too: Docker then answers
// "removal of container ... is already in progress" or "No such container",
// and tests that read that as a failure flaked (bug class 10). Use it for
// every Docker cleanup in tests; see docs/guardrails.md.
package dockertest

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
)

// Outcome is how a removal's output reads.
type Outcome int

const (
	// Failed is a real error.
	Failed Outcome = iota
	// Removed means removed now, or already gone.
	Removed
	// Retry means another removal is in progress, or a network still has
	// endpoints that are going away; wait and try again.
	Retry
)

// Classify reads docker's output and error for a "docker rm" or "docker
// network rm".
func Classify(out string, err error) Outcome {
	if err == nil {
		return Removed
	}
	switch o := strings.ToLower(out); {
	// Only docker's own "already gone" forms: a bare "not found" is also a
	// daemon 404 (an API version mismatch), which must not read as removed.
	case strings.Contains(o, "no such container"), strings.Contains(o, "no such network"), networkNotFound.MatchString(o):
		return Removed
	case strings.Contains(o, "already in progress"), strings.Contains(o, "has active endpoints"):
		return Retry
	}
	return Failed
}

// networkNotFound is docker's "network NAME not found".
var networkNotFound = regexp.MustCompile(`(?m)\bnetwork [^\s]+ not found\b`)

// RunEnv names the variable CI sets to a value unique to one job of one run
// (run id, attempt and job name). When it is set, the containers and networks
// tests and test stacks create carry the label RunLabelKey=<value>, and the
// job's last step removes everything with that label
// (scripts/ci-test-run-cleanup.sh). That also covers what a test binary
// killed by go test's -timeout leaves behind: its t.Cleanup never runs.
const RunEnv = "OPENBASE_TEST_RUN"

// RunLabelKey is the label RunEnv's value is written under.
const RunLabelKey = "openbase.test-run"

// RunLabel returns "openbase.test-run=<value>", or "" when RunEnv is unset.
func RunLabel() string {
	if v := os.Getenv(RunEnv); v != "" {
		return RunLabelKey + "=" + v
	}
	return ""
}

// LabelArgs returns the docker CLI flags that put RunLabel on a container or
// network, or nil when RunEnv is unset.
func LabelArgs() []string {
	if l := RunLabel(); l != "" {
		return []string{"--label", l}
	}
	return nil
}

// Wait is how long a removal keeps retrying.
const Wait = 2 * time.Minute

// RemoveContainers force-removes containers and their volumes, waiting out
// removals already in progress. Failures are reported with t.Errorf, so it
// can run inside t.Cleanup.
func RemoveContainers(t testing.TB, ids ...string) {
	t.Helper()
	for _, id := range ids {
		remove(t, "container "+id, "rm", "-fv", id)
	}
}

// RemoveNetworks removes networks, waiting for their endpoints to go.
func RemoveNetworks(t testing.TB, names ...string) {
	t.Helper()
	for _, n := range names {
		remove(t, "network "+n, "network", "rm", n)
	}
}

func remove(t testing.TB, what string, args ...string) {
	t.Helper()
	docker, err := safeexec.DevTool("docker")
	if err != nil {
		t.Errorf("remove %s: %v", what, err)
		return
	}
	deadline := time.Now().Add(Wait)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		out, err := docker.Command(ctx, args...).CombinedOutput()
		cancel()
		switch Classify(string(out), err) {
		case Removed:
			return
		case Failed:
			t.Errorf("remove %s: %v: %s", what, err, out)
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("remove %s: still in progress after %s: %s", what, Wait, out)
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}
