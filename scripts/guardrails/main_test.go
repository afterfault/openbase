// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"strings"
	"testing"
)

func TestHostSuffix(t *testing.T) {
	bad := map[string]string{
		"host ident":       "if strings.HasSuffix(host, \".example.com\") {}",
		"field":            "if strings.HasSuffix(u.Hostname(), allowed) {}",
		"domain var":       "if strings.HasSuffix(name, \".\"+domain) {}",
		"literal only":     "if strings.HasSuffix(name, \".corp.example\") {}",
		"localhost":        "if strings.HasSuffix(name, \".localhost\") {}",
		"origin var":       "if strings.HasSuffix(name, origin) {}",
		"co.uk":            "if strings.HasSuffix(name, \".co.uk\") {}",
		"one label, host":  "if strings.HasSuffix(host, \".com\") {}",
		"CutSuffix":        "if _, ok := strings.CutSuffix(host, \".\"+allowed); ok {}",
		"TrimSuffix":       "if strings.TrimSuffix(host, \".\"+domain) != host {}",
		"bytes.HasSuffix":  "if bytes.HasSuffix([]byte(host), []byte(\".example.com\")) {}",
		"function value":   "hs := strings.HasSuffix; _ = hs",
		"bytes value":      "_ = bytes.TrimSuffix",
		"exec.Cmd literal": "c := &exec.Cmd{Path: name}; _ = c.Run()",
		"exec.Cmd value":   "var c = exec.Cmd{Path: name}; _ = c",
	}
	good := map[string]string{
		"file ext":      "if strings.HasSuffix(name, \".go\") {}",
		"tarball":       "if strings.HasSuffix(name, \".tar.gz\") {}",
		"path":          "if strings.HasSuffix(p, \"/\") {}",
		"allowed":       "if strings.HasSuffix(host, \".example.com\") {} //guardrails:allow hostsuffix fixed test domain",
		"allowed above": "//guardrails:allow hostsuffix a fixed suffix in a comparison table\n\tif strings.HasSuffix(host, \".example.com\") {}",
		"prefix":        "if strings.HasPrefix(host, \"www.\") {}",
		"port":          "if strings.HasSuffix(host, \":443\") {}",
		"wildcard":      "if strings.HasSuffix(host, \"*\") {}",
		"trailing dot":  "_ = strings.TrimSuffix(host, \".\")",
		"test file":     "if strings.HasSuffix(p, \"_test.go\") {}",
		"trim ext":      "_ = strings.TrimSuffix(name, \".json\")",
		"exec allowed":  "_ = exec.Cmd{} //guardrails:allow execcmd only a type check",
		"other rule ok": "_ = exec.Cmd{} //guardrails:allow hostsuffix wrong rule\n\t_ = 1",
	}
	for name, body := range bad {
		if got := check(t, "x.go", body); len(got) != 1 {
			t.Errorf("%s: want one problem, got %v", name, got)
		}
	}
	for name, body := range good {
		want := 0
		if name == "other rule ok" {
			want = 1 // an allow for one rule does not cover another
		}
		if got := check(t, "x.go", body); len(got) != want {
			t.Errorf("%s: want %d, got %v", name, want, got)
		}
	}
	// An allow comment without a reason does not count.
	if got := check(t, "x.go", "if strings.HasSuffix(host, \".example.com\") {} //guardrails:allow hostsuffix"); len(got) != 1 {
		t.Errorf("an allow comment without a reason must not suppress: %v", got)
	}
	// A renamed import is still strings.
	src := "package p\nimport s \"strings\"\nfunc f(host string) bool { return s.HasSuffix(host, \".example.com\") }\n"
	if got, err := Check("x.go", []byte(src)); err != nil || len(got) != 1 {
		t.Errorf("renamed import: %v %v", got, err)
	}
	// The packages that implement the guarded thing are exempt from its rule.
	if got := check(t, "internal/hostmatch/x.go", "if strings.HasSuffix(host, \".example.com\") {}"); len(got) != 0 {
		t.Errorf("hostmatch is exempt: %v", got)
	}
	if got := check(t, "internal/safeexec/x.go", "_ = &exec.Cmd{}"); len(got) != 0 {
		t.Errorf("safeexec is exempt: %v", got)
	}
}

func TestDevTool(t *testing.T) {
	body := "_, _ = safeexec.DevTool(\"go\")"
	for _, name := range []string{"cmd/openbase/x.go", "internal/agent/x.go"} {
		if got := check(t, name, body); len(got) != 1 {
			t.Errorf("%s: DevTool in shipped code must be flagged, got %v", name, got)
		}
	}
	for _, name := range []string{"scripts/spdx/main.go", "internal/dockertest/x.go", "internal/store/storetest/x.go"} {
		if got := check(t, name, body); len(got) != 0 {
			t.Errorf("%s: DevTool is allowed here, got %v", name, got)
		}
	}
}

func check(t *testing.T, file, body string) []string {
	t.Helper()
	src := "package p\nimport (\n\"bytes\"\n\"os/exec\"\n\"strings\"\n\"github.com/afterfault/openbase/internal/safeexec\"\n)\n" +
		"var _, _, _, _ = bytes.Equal, exec.LookPath, strings.Cut, safeexec.Abs\n" +
		"func f(host, name, domain, origin, allowed, p string, u interface{ Hostname() string }) {\n\t" + body + "\n}\n"
	got, err := Check(file, []byte(src))
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	for _, g := range got {
		if !strings.Contains(g, "guardrails:allow") {
			t.Errorf("finding without the escape hatch: %s", g)
		}
	}
	return got
}
