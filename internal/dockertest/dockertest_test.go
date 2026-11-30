// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package dockertest

import (
	"errors"
	"testing"
)

func TestRunLabel(t *testing.T) {
	t.Setenv(RunEnv, "")
	if RunLabel() != "" || LabelArgs() != nil {
		t.Fatalf("unset: got %q %q", RunLabel(), LabelArgs())
	}
	t.Setenv(RunEnv, "12-1-integration")
	if got := LabelArgs(); len(got) != 2 || got[0] != "--label" || got[1] != "openbase.test-run=12-1-integration" {
		t.Fatalf("set: got %q", got)
	}
}

func TestClassify(t *testing.T) {
	fail := errors.New("exit status 1")
	for _, c := range []struct {
		out  string
		err  error
		want Outcome
	}{
		{"abc123\n", nil, Removed},
		{"Error response from daemon: No such container: openbase-x", fail, Removed},
		{"Error: No such container: openbase-x", fail, Removed},
		{"Error response from daemon: removal of container openbase-x is already in progress", fail, Retry},
		{"Error response from daemon: No such network: openbase-net", fail, Removed},
		{"Error response from daemon: network openbase-net not found", fail, Removed},
		{"Error response from daemon: error while removing network: network openbase-net id 1 has active endpoints", fail, Retry},
		{"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", fail, Failed},
		{"permission denied while trying to connect to the Docker daemon socket", fail, Failed},
		{"", fail, Failed},
		// A daemon 404 is not "already removed": it would hide a leak.
		{"Error response from daemon: page not found", fail, Failed},
		{"Error response from daemon: 404 page not found", fail, Failed},
		{"Error: image not found", fail, Failed},
	} {
		if got := Classify(c.out, c.err); got != c.want {
			t.Errorf("Classify(%q) = %v, want %v", c.out, got, c.want)
		}
	}
}
