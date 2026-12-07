// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"
)

// sessionHostConfigsWithoutOOMOrder lists every container.HostConfig literal
// in the driver's start function (the one that creates session containers)
// that does not set OomScoreAdj to sessionOOMScoreAdj.
func sessionHostConfigsWithoutOOMOrder(t *testing.T, name, src string) (bad []string, seen int) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name.Name != "start" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if sel, ok := lit.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "HostConfig" {
				return true
			}
			seen++
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					k, kok := kv.Key.(*ast.Ident)
					v, vok := kv.Value.(*ast.Ident)
					if kok && vok && k.Name == "OomScoreAdj" && v.Name == "sessionOOMScoreAdj" {
						return true
					}
				}
			}
			bad = append(bad, fset.Position(lit.Pos()).String())
			return true
		})
	}
	return bad, seen
}

// Every session container starts its processes at sessionOOMScoreAdj, at
// least 1000 below the 200 and 300 Chromium raises its utility and renderer
// processes to, so the kernel's OOM killer takes those before the browser,
// the agent or the display server (cmd/openbase/oomorder_test.go checks the
// order in a running sandbox).
func TestSessionContainersRankBelowTabs(t *testing.T) {
	const chromiumLowestRaised = 200
	if sessionOOMScoreAdj > chromiumLowestRaised-1000 || sessionOOMScoreAdj <= -1000 {
		t.Fatalf("sessionOOMScoreAdj is %d: want at most %d (1000 below Chromium's utility processes) and above -1000 (which the kernel never kills)",
			sessionOOMScoreAdj, chromiumLowestRaised-1000)
	}
	planted := "package docker\nfunc (d *Driver) start() { _ = container.HostConfig{ReadonlyRootfs: true} }\n"
	if got, _ := sessionHostConfigsWithoutOOMOrder(t, "planted.go", planted); len(got) != 1 {
		t.Fatalf("the check missed a session HostConfig without OomScoreAdj: %v", got)
	}
	good := "package docker\nfunc (d *Driver) start() { _ = container.HostConfig{OomScoreAdj: sessionOOMScoreAdj} }\n"
	if got, _ := sessionHostConfigsWithoutOOMOrder(t, "good.go", good); len(got) != 0 {
		t.Fatalf("the check flagged a HostConfig that sets OomScoreAdj: %v", got)
	}
	src, err := os.ReadFile("docker.go")
	if err != nil {
		t.Fatal(err)
	}
	bad, seen := sessionHostConfigsWithoutOOMOrder(t, "docker.go", string(src))
	if seen == 0 {
		t.Fatal("found no HostConfig in the driver's start function; the check is looking in the wrong place")
	}
	for _, at := range bad {
		t.Errorf("%s: a session container.HostConfig without OomScoreAdj: sessionOOMScoreAdj: a page that runs out of memory can then kill the browser instead of only its tab", at)
	}
}
