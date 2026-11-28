// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"encoding/json"
	"testing"
)

func TestDebugProfileAddsTheLogFlag(t *testing.T) {
	got, err := debugProfile([]byte(`{"defaultAction":"SCMP_ACT_ERRNO","syscalls":[{"names":["read"],"action":"SCMP_ACT_ALLOW"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		DefaultAction string
		Flags         []string
		Syscalls      []json.RawMessage
	}
	if err := json.Unmarshal([]byte(got), &p); err != nil || p.DefaultAction != "SCMP_ACT_ERRNO" || len(p.Syscalls) != 1 || len(p.Flags) != 1 || p.Flags[0] != "SECCOMP_FILTER_FLAG_LOG" {
		t.Fatalf("%s %v", got, err)
	}
	// Existing flags are kept, and the flag is not added twice.
	got, err = debugProfile([]byte(`{"defaultAction":"SCMP_ACT_ERRNO","flags":["SECCOMP_FILTER_FLAG_SPEC_ALLOW"]}`))
	if err != nil {
		t.Fatal(err)
	}
	again, err := debugProfile([]byte(got))
	if err != nil || again != got {
		t.Fatalf("%s %v", again, err)
	}
	if err := json.Unmarshal([]byte(got), &p); err != nil || len(p.Flags) != 2 {
		t.Fatalf("%s", got)
	}
	for _, bad := range []string{`[]`, `{"flags":"x"}`, `{`} {
		if _, err := debugProfile([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestDebugRuntime(t *testing.T) {
	for _, c := range []struct {
		configured, daemon string
		want               bool
	}{
		{"", "runc", true}, {"runc", "runsc", true}, {"", "", true}, {"/usr/bin/runc", "", true},
		{"runsc", "runc", false}, {"", "runsc", false}, {"kata", "", false}, {"io.containerd.runsc.v1", "", false},
	} {
		if got := debugRuntime(c.configured, c.daemon); got != c.want {
			t.Errorf("%q/%q: %v", c.configured, c.daemon, got)
		}
	}
}
