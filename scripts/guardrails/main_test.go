// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"strings"
	"testing"
)

func TestHostSuffix(t *testing.T) {
	bad := map[string]string{
		"host ident":   "if strings.HasSuffix(host, \".example.com\") {}",
		"field":        "if strings.HasSuffix(u.Hostname(), allowed) {}",
		"domain var":   "if strings.HasSuffix(name, \".\"+domain) {}",
		"literal only": "if strings.HasSuffix(name, \".corp.example\") {}",
		"localhost":    "if strings.HasSuffix(name, \".localhost\") {}",
		"origin var":   "if strings.HasSuffix(name, origin) {}",
		"co.uk":        "if strings.HasSuffix(name, \".co.uk\") {}",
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
		"test file":     "if strings.HasSuffix(p, \"_test.go\") {}",
	}
	for name, body := range bad {
		if got := check(t, body); len(got) != 1 {
			t.Errorf("%s: want one problem, got %v", name, got)
		}
	}
	for name, body := range good {
		if got := check(t, body); len(got) != 0 {
			t.Errorf("%s: want none, got %v", name, got)
		}
	}
	// An allow comment without a reason does not count.
	if got := check(t, "if strings.HasSuffix(host, \".example.com\") {} //guardrails:allow hostsuffix"); len(got) != 1 {
		t.Errorf("an allow comment without a reason must not suppress: %v", got)
	}
	// A renamed import is still strings.
	src := "package p\nimport s \"strings\"\nfunc f(host string) bool { return s.HasSuffix(host, \".example.com\") }\n"
	if got, err := Check("x.go", []byte(src)); err != nil || len(got) != 1 {
		t.Errorf("renamed import: %v %v", got, err)
	}
}

func check(t *testing.T, body string) []string {
	t.Helper()
	src := "package p\nimport \"strings\"\nfunc f(host, name, domain, origin, allowed, p string, u interface{ Hostname() string }) {\n\t" + body + "\n}\n"
	got, err := Check("x.go", []byte(src))
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	for _, g := range got {
		if !strings.Contains(g, "hostsuffix") {
			t.Fatal(g)
		}
	}
	return got
}
