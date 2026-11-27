// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLicenseFor(t *testing.T) {
	for p, want := range map[string]string{
		"cmd/openbase/main.go":            AGPL,
		"internal/api/api.go":             AGPL,
		"web/src/main.tsx":                AGPL,
		"examples/node/playwright.mjs":    Apache,
		"examples/anthropic/main.py":      Apache,
		"images/functions/shim/index.js":  Apache,
		"images/functions/runner.mjs":     AGPL,
		"examplesx/a.go":                  AGPL,
		"internal/agent/rrweb/wrapper.go": AGPL,
	} {
		if got, ok := LicenseFor(p); !ok || got != want {
			t.Errorf("LicenseFor(%q) = %q, %v; want %q", p, got, ok, want)
		}
	}
	for _, p := range []string{"internal/agent/rrweb/rrweb-record.min.js", "internal/agent/rrweb/LICENSE", "spec/browserbase/openapi.yaml"} {
		if _, ok := LicenseFor(p); ok {
			t.Errorf("LicenseFor(%q) claims a third-party file", p)
		}
	}
}

func TestAddHeader(t *testing.T) {
	cases := []struct{ path, in, want string }{
		{"a.go", "//go:build linux\n\npackage a\n",
			"// SPDX-FileCopyrightText: 2026 Afterfault\n// SPDX-License-Identifier: AGPL-3.0-only\n\n//go:build linux\n\npackage a\n"},
		{"s.sh", "#!/usr/bin/env bash\nset -eu\n",
			"#!/usr/bin/env bash\n# SPDX-FileCopyrightText: 2026 Afterfault\n# SPDX-License-Identifier: AGPL-3.0-only\n\nset -eu\n"},
		{"p.py", "#!/usr/bin/env python3\n# -*- coding: utf-8 -*-\nimport os\n",
			"#!/usr/bin/env python3\n# -*- coding: utf-8 -*-\n# SPDX-FileCopyrightText: 2026 Afterfault\n# SPDX-License-Identifier: AGPL-3.0-only\n\nimport os\n"},
		{"images/x/Dockerfile", "# syntax=docker/dockerfile:1\nFROM scratch\n",
			"# syntax=docker/dockerfile:1\n# SPDX-FileCopyrightText: 2026 Afterfault\n# SPDX-License-Identifier: AGPL-3.0-only\n\nFROM scratch\n"},
		{"v.html", "<!doctype html>\n<html></html>\n",
			"<!doctype html>\n<!-- SPDX-FileCopyrightText: 2026 Afterfault -->\n<!-- SPDX-License-Identifier: AGPL-3.0-only -->\n\n<html></html>\n"},
		{"s.css", "body {}\n",
			"/* SPDX-FileCopyrightText: 2026 Afterfault */\n/* SPDX-License-Identifier: AGPL-3.0-only */\n\nbody {}\n"},
		{"m.sql", "CREATE TABLE t ();\n",
			"-- SPDX-FileCopyrightText: 2026 Afterfault\n-- SPDX-License-Identifier: AGPL-3.0-only\n\nCREATE TABLE t ();\n"},
		{"w.ps1", "Write-Host hi\r\n",
			"# SPDX-FileCopyrightText: 2026 Afterfault\r\n# SPDX-License-Identifier: AGPL-3.0-only\r\n\r\nWrite-Host hi\r\n"},
		{"e.ts", "", "// SPDX-FileCopyrightText: 2026 Afterfault\n// SPDX-License-Identifier: AGPL-3.0-only\n"},
		{"deploy/helm/x/templates/_helpers.tpl", "{{- define \"x\" -}}\n",
			"{{/* SPDX-FileCopyrightText: 2026 Afterfault */}}\n{{/* SPDX-License-Identifier: AGPL-3.0-only */}}\n\n{{- define \"x\" -}}\n"},
		{"images/browser/entrypoint", "#!/bin/bash\nexec x\n",
			"#!/bin/bash\n# SPDX-FileCopyrightText: 2026 Afterfault\n# SPDX-License-Identifier: AGPL-3.0-only\n\nexec x\n"},
		{"a.scss", "a {}\n",
			"/* SPDX-FileCopyrightText: 2026 Afterfault */\n/* SPDX-License-Identifier: AGPL-3.0-only */\n\na {}\n"},
	}
	for _, c := range cases {
		got, err := AddHeader(c.path, []byte(c.in), AGPL, 2026)
		if err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		if string(got) != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.path, got, c.want)
		}
		if ids := FindLicense(got); len(ids) != 1 || ids[0] != AGPL {
			t.Errorf("%s: FindLicense after AddHeader = %v", c.path, ids)
		}
	}
	if _, err := AddHeader("data.json", []byte("{}"), AGPL, 2026); err == nil {
		t.Error("AddHeader accepted a file type that takes no header")
	}
}

// The header must not turn into the package's documentation, and a build
// constraint after it must still apply.
func TestAddHeaderKeepsGoSemantics(t *testing.T) {
	src := "//go:build integration\n\n// Package a does things.\npackage a\n"
	got, err := AddHeader("a.go", []byte(src), AGPL, 2026)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "a.go", got, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if doc := f.Doc.Text(); doc != "Package a does things.\n" {
		t.Errorf("package doc = %q", doc)
	}
	if !strings.Contains(string(got), "\n\n//go:build integration\n") {
		t.Errorf("build constraint moved: %q", got)
	}
}

func TestFindLicense(t *testing.T) {
	for src, want := range map[string]string{
		"/* SPDX-License-Identifier: Apache-2.0 */\n":      Apache,
		"<!-- SPDX-License-Identifier: AGPL-3.0-only -->":  AGPL,
		"# SPDX-License-Identifier: MIT OR Apache-2.0\r\n": "MIT OR Apache-2.0",
	} {
		if ids := FindLicense([]byte(src)); len(ids) != 1 || ids[0] != want {
			t.Errorf("FindLicense(%q) = %v, want %q", src, ids, want)
		}
	}
	late := strings.Repeat("x\n", headerScanLines) + "// SPDX-License-Identifier: AGPL-3.0-only\n"
	if ids := FindLicense([]byte(late)); len(ids) != 0 {
		t.Errorf("an identifier past the header area counted: %v", ids)
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, s := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestCheckFindsProblems(t *testing.T) {
	const agplHeader = "// SPDX-License-Identifier: AGPL-3.0-only\n\n"
	const apacheHeader = "// SPDX-License-Identifier: Apache-2.0\n\n"
	files := map[string]string{
		"go.mod":                                   "module example.com/ob\n\ngo 1.27\n",
		"internal/a/a.go":                          agplHeader + "package a\n",
		"internal/b/b.go":                          "package b\n",
		"internal/c/c.go":                          apacheHeader + "package c\n",
		"internal/d/d.go":                          agplHeader + "// SPDX-License-Identifier: AGPL-3.0-only\npackage d\n",
		"examples/go/main.go":                      apacheHeader + "package main\n\nimport _ \"example.com/ob/internal/a\"\n",
		"examples/go/ok.go":                        apacheHeader + "package main\n\nimport (\n\t_ \"fmt\"\n\t_ \"example.com/ob/examples/lib\"\n)\n",
		"examples/node/x.ts":                       apacheHeader + "import { y } from '../../internal/web/y'\nimport z from './z'\n",
		"examples/node/package.json":               `{"name": "x", "license": "MIT"}`,
		"web/package.json":                         `{"name": "w"}`,
		"tasks/pyproject.toml":                     "[project]\nname = \"t\"\nlicense = \"AGPL-3.0-only\"\n",
		"examples/py/pyproject.toml":               "[project]\nname = \"e\"\n",
		"internal/agent/rrweb/rrweb-record.min.js": "minified();\n",
		"web/node_modules/q/i.js":                  "x();\n",
		"docs/readme.md":                           "# no header needed\n",
	}
	root := writeTree(t, files)
	res, err := Check(root, append(keys(files), "internal/gone/gone.go"), Options{Year: 2026})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(res.Problems, "\n")
	for _, want := range []string{
		"internal/b/b.go: missing SPDX-License-Identifier (want AGPL-3.0-only)",
		"internal/c/c.go: SPDX-License-Identifier is \"Apache-2.0\", but files here are AGPL-3.0-only",
		"internal/d/d.go: 2 SPDX-License-Identifier lines",
		"examples/go/main.go: imports AGPL-3.0 code (example.com/ob/internal/a)",
		"examples/node/x.ts: imports AGPL-3.0 code (../../internal/web/y)",
		"examples/node/package.json: package.json license is \"MIT\", but this directory is Apache-2.0",
		"web/package.json: package.json has no \"license\" field",
		"examples/py/pyproject.toml: pyproject.toml [project] has no license = \"Apache-2.0\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing problem %q in:\n%s", want, got)
		}
	}
	if n := len(res.Problems); n != 8 {
		t.Errorf("%d problems, want 8:\n%s", n, got)
	}
	if res.Sources != 7 || res.Manifests != 4 {
		t.Errorf("checked %d sources and %d manifests, want 7 and 4", res.Sources, res.Manifests)
	}
}

func TestCheckFixAddsOnlyMissingHeaders(t *testing.T) {
	files := map[string]string{
		"internal/b/b.go":  "package b\n",
		"examples/n/x.mjs": "console.log(1)\n",
		"internal/c/c.go":  "// SPDX-License-Identifier: Apache-2.0\n\npackage c\n",
		"scripts/run.sh":   "#!/bin/sh\necho hi\n",
	}
	root := writeTree(t, files)
	if err := os.Chmod(filepath.Join(root, "scripts", "run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := Check(root, keys(files), Options{Fix: true, Year: 2031})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fixed) != 3 {
		t.Errorf("fixed %v, want 3 files", res.Fixed)
	}
	if len(res.Problems) != 1 || !strings.HasPrefix(res.Problems[0], "internal/c/c.go:") {
		t.Errorf("problems = %v; a wrong license must be reported, not rewritten", res.Problems)
	}
	b, _ := os.ReadFile(filepath.Join(root, "examples", "n", "x.mjs"))
	if !strings.HasPrefix(string(b), "// SPDX-FileCopyrightText: 2031 Afterfault\n// SPDX-License-Identifier: Apache-2.0\n") {
		t.Errorf("examples file got %q", b)
	}
	if info, _ := os.Stat(filepath.Join(root, "scripts", "run.sh")); runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("fix changed the file mode to %v", info.Mode().Perm())
	}
	again, err := Check(root, keys(files), Options{Fix: true, Year: 2031})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Fixed) != 0 {
		t.Errorf("second fix run changed %v; fix must be idempotent", again.Fixed)
	}
}

// TestCheckClosesGaps plants files the check once let through: source types
// it did not know, an extensionless script, an Afterfault file next to a
// third-party one, a hand-written .min.js, an unclassified type, and imports
// across the Apache-2.0 boundary that are not Go or relative TS/JS.
func TestCheckClosesGaps(t *testing.T) {
	const apacheTS = "// SPDX-License-Identifier: Apache-2.0\n\n"
	const apachePy = "# SPDX-License-Identifier: Apache-2.0\n\n"
	missing := []string{
		"scripts/neg/runme", "web/a.jsx", "web/a.mts", "web/a.cts", "web/a.scss", "web/a.less",
		"scripts/a.bash", "scripts/a.zsh", "scripts/a.psm1", "web/a.htm", "images/x/server.Dockerfile",
		"images/x/Containerfile", "GNUmakefile", "rules.mk", "deploy/helm/openbase/templates/_neg.tpl",
		"internal/agent/rrweb/wrapper.go", "web/src/neg/hand.min.js", "scripts/demos/x.conf",
	}
	files := map[string]string{
		"go.mod":            "module example.com/ob\n\ngo 1.27\n",
		"scripts/neg/runme": "#!/bin/bash\necho hi\n",
		"internal/agent/rrweb/rrweb-record.min.js": "minified();\n",
		"internal/agent/rrweb/LICENSE":             "MIT\n",
		"LICENSE":                                  "layout\n",
		"docs/x.png":                               "\x89PNG",
		"web/thing.vue":                            "<template></template>\n",
		"web/package.json":                         `{"name": "openbase-dashboard", "license": "AGPL-3.0-only"}`,
		"conformance/python/harness.py":            "# SPDX-License-Identifier: AGPL-3.0-only\n\nX = 1\n",
		"examples/neg/agpl_import.py":              apachePy + "from conformance.python import harness\n",
		"examples/neg/agpl_import2.py":             apachePy + "import os, tasks.runner as r\n",
		"examples/neg/rel.py":                      apachePy + "from ...internal import x\n",
		"examples/neg/alias.ts":                    apacheTS + "import { x } from \"@/lib/server\"\nconst m = await import(`../../internal/web/${n}`)\n",
		"examples/neg/ws.ts":                       apacheTS + "import d from \"openbase-dashboard/src\"\n",
		"examples/neg/pyproject.toml":              "[tool.poetry]\nname = \"n\"\nlicense = \"MIT\"\n",
		"examples/ok/ok.py":                        apachePy + "import os, json\nfrom . import util\nfrom .lib.x import y\nfrom browserbase import Browserbase\n",
		"examples/ok/ok.ts":                        apacheTS + "import { chromium } from \"playwright\"\nimport u from \"./u.js\"\nimport s from \"@scope/pkg/x\"\n",
		"examples/ok/pyproject.toml":               "[project]\nname = \"o\"\nlicense = { text = \"Apache-2.0\" }\n",
		"tasks/runner.py":                          "# SPDX-License-Identifier: AGPL-3.0-only\n\nX = 1\n",
	}
	for _, p := range missing {
		if _, ok := files[p]; !ok {
			files[p] = "x\n"
		}
	}
	root := writeTree(t, files)
	res, err := Check(root, keys(files), Options{Year: 2026})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(res.Problems, "\n")
	want := []string{
		"web/thing.vue: file type is not classified",
		"examples/neg/agpl_import.py: imports AGPL-3.0 code (Python package conformance.python)",
		"examples/neg/agpl_import2.py: imports AGPL-3.0 code (Python package tasks.runner)",
		"examples/neg/rel.py: imports AGPL-3.0 code (...internal)",
		"examples/neg/alias.ts: imports \"@/lib/server\" through a path alias",
		"examples/neg/alias.ts: has a dynamic import with a template literal",
		"examples/neg/ws.ts: imports AGPL-3.0 code (workspace package openbase-dashboard/src)",
		"examples/neg/pyproject.toml: pyproject.toml [tool.poetry] license is \"MIT\", but this directory is Apache-2.0",
	}
	for _, p := range missing {
		want = append(want, p+": missing SPDX-License-Identifier")
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing problem %q", w)
		}
	}
	if len(res.Problems) != len(want) {
		t.Errorf("%d problems, want %d:\n%s", len(res.Problems), len(want), got)
	}
}

// TestRepository runs the real check on this repository, so go test fails on
// a source file without the right header.
func TestRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skip("not in a git checkout")
	}
	root := strings.TrimSpace(string(top))
	files, err := listFiles(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Check(root, files, Options{Year: 2026})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Problems) > 0 {
		t.Fatalf("license layout problems (run make license-fix for missing headers):\n%s", strings.Join(res.Problems, "\n"))
	}
	if res.Sources < 100 || res.Manifests < 5 {
		t.Fatalf("checked only %d sources and %d manifests; the file walk is broken", res.Sources, res.Manifests)
	}
}
