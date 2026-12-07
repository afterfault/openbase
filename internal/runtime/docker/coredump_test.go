// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// resourcesWithoutCoreLimit lists every container.Resources literal in src
// that does not set Ulimits.
func resourcesWithoutCoreLimit(t *testing.T, name, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Resources" {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "container" {
			return true
		}
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Ulimits" {
					return true
				}
			}
		}
		bad = append(bad, fset.Position(lit.Pos()).String())
		return true
	})
	return bad
}

// Every container the driver creates must have core dumps off (noCoreDumps):
// a crashed process in it otherwise waits for the host's core dump handler
// and leaves its memory on the host's disk.
func TestEveryContainerHasCoreDumpsOff(t *testing.T) {
	planted := "package docker\nvar _ = container.Resources{Memory: 1}\n"
	if got := resourcesWithoutCoreLimit(t, "planted.go", planted); len(got) != 1 {
		t.Fatalf("the check missed a container.Resources without Ulimits: %v", got)
	}
	good := "package docker\nvar _ = container.Resources{Memory: 1, Ulimits: noCoreDumps()}\n"
	if got := resourcesWithoutCoreLimit(t, "good.go", good); len(got) != 0 {
		t.Fatalf("the check flagged a literal that sets Ulimits: %v", got)
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name) // #nosec G304 -- this package's own source files
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "container.Resources{") {
			continue
		}
		checked++
		for _, at := range resourcesWithoutCoreLimit(t, name, string(src)) {
			t.Errorf("%s: container.Resources without Ulimits: set Ulimits: noCoreDumps() so a crash in the container is not dumped to the host", at)
		}
	}
	if checked == 0 {
		t.Fatal("found no container.Resources literal to check; the check is looking in the wrong place")
	}
}
