// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLicenseFiles(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"LICENSE", "LICENSE.md", "COPYING", "NOTICE.txt", "PATENTS", "license-mit", "README.md", "licenses.go"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "LICENSES"), 0o750); err != nil {
		t.Fatal(err)
	}
	got, err := licenseFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "COPYING LICENSE LICENSE.md NOTICE.txt PATENTS license-mit"
	if strings.Join(got, " ") != want {
		t.Errorf("licenseFiles = %v, want %s", got, want)
	}
}

// TestAgentNotices builds the notices for openbase-agent from this
// repository: they must carry the Go license, rrweb's MIT notice and a
// license text for every module the agent links.
func TestAgentNotices(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not installed")
	}
	root, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Skip("not in the module")
	}
	t.Chdir(filepath.Dir(strings.TrimSpace(string(root))))
	var buf bytes.Buffer
	if err := run(t.Context(), &buf, []string{"./cmd/openbase-agent"}, []string{"linux"}, ""); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Go standard library and runtime",
		"Copyright 2009 The Go Authors",
		"rrweb 1.1.3 record bundle",
		"Copyright (c) 2018 Contributors (https://github.com/rrweb-io/rrweb/graphs/contributors) and SmartX Inc.",
		"Go module ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("notices are missing %q", want)
		}
	}
	if strings.Contains(out, "Dashboard bundle") {
		t.Error("dashboard section written without -web")
	}
	if err := run(t.Context(), &buf, []string{"./cmd/openbase-agent"}, []string{"linux"}, "does-not-exist/license.md"); err == nil {
		t.Error("a missing -web file was accepted")
	}
}
