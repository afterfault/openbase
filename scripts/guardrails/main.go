// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command guardrails checks the rules golangci-lint cannot express (see
// docs/guardrails.md):
//
//   - hostsuffix: a host compared with strings.HasSuffix, CutSuffix or
//     TrimSuffix (or the bytes versions) matches "evilexample.com", ignores
//     case, a trailing dot and punycode, and was the root of bug classes 3
//     and 7. Hosts are matched with internal/hostmatch (Under, ParseRule,
//     List). A call is flagged when an argument is named like a host
//     (host, domain, origin, ...) or the suffix is a DNS suffix literal
//     (".example.com"; on a host-named value also ".com"). Taking one of
//     these functions as a value is flagged too, since its calls can no
//     longer be checked.
//   - execcmd: an exec.Cmd composite literal starts a program without
//     internal/safeexec (bug class 1); forbidigo cannot see literals.
//   - devtool: safeexec.DevTool finds a developer tool on PATH, so it is
//     for repository scripts (scripts/) and test helper packages (a
//     directory ending in "test") only, never shipped code.
//
// A finding that is not what the rule is about is kept with a comment, with
// a reason, on the same line or the line above:
//
//	//guardrails:allow <rule> <why>
//
// Usage: go run ./scripts/guardrails [dir] (default: the current directory).
package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func main() {
	dir := "."
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	n, err := run(dir, os.Stdout)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if n > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "guardrails: %d problems; see docs/guardrails.md\n", n)
		os.Exit(1)
	}
}

func run(dir string, out io.Writer) (int, error) {
	n := 0
	// dir is the tree the developer asked to check; nothing here writes.
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error { //nolint:gosec // a read-only walk of the developer's own checkout
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, filepath.Clean(dir)+string(filepath.Separator)))
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "vendor", "testdata", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p) //nolint:gosec // a source file under the checked tree
		if err != nil {
			return err
		}
		found, err := Check(rel, src)
		if err != nil {
			return err
		}
		for _, f := range found {
			_, _ = fmt.Fprintln(out, f)
		}
		n += len(found)
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("guardrails: %w", err)
	}
	return n, err
}

// hostWord matches identifiers that name a host.
var hostWord = regexp.MustCompile(`(?i)(host|domain|origin|authority|hostname|fqdn|server[_]?name|sni)`)

// suffixLit is a dot-led DNS suffix such as ".example.com" or ".localhost".
var suffixLit = regexp.MustCompile(`^\.[a-z0-9-]+(\.[a-z0-9-]+)*\.?$`)

// suffixFuncs are the strings and bytes functions that test or strip a suffix.
var suffixFuncs = map[string]bool{"HasSuffix": true, "CutSuffix": true, "TrimSuffix": true}

// Check returns the problems in one file's source; name is its slash path
// relative to the repository root.
func Check(name string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	imports := map[string]string{} // local name -> import path
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		local := path.Base(p)
		if im.Name != nil {
			local = im.Name.Name
		}
		if local != "_" && local != "." {
			imports[local] = p
		}
	}
	allowed := map[string]bool{} // "rule:line"
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			rest, ok := strings.CutPrefix(c.Text, "//guardrails:allow ")
			if !ok {
				continue
			}
			rule, why, _ := strings.Cut(strings.TrimSpace(rest), " ")
			if strings.TrimSpace(why) == "" {
				continue
			}
			l := fset.Position(c.Slash).Line
			allowed[rule+":"+strconv.Itoa(l)], allowed[rule+":"+strconv.Itoa(l+1)] = true, true
		}
	}
	var out []string
	report := func(rule string, n ast.Node, msg string) {
		pos := fset.Position(n.Pos())
		if allowed[rule+":"+strconv.Itoa(pos.Line)] {
			return
		}
		out = append(out, fmt.Sprintf("%s:%d:%d: %s: %s (or //guardrails:allow %s <why>)", name, pos.Line, pos.Column, rule, msg, rule))
	}
	// pkgFunc reports the import path and name of a pkg.Func selector.
	pkgFunc := func(e ast.Expr) (string, string) {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return "", ""
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return "", ""
		}
		return imports[id.Name], sel.Sel.Name
	}
	checkHosts := !strings.HasPrefix(name, "internal/hostmatch/")
	checkExec := !strings.HasPrefix(name, "internal/safeexec/")
	devOK := strings.HasPrefix(name, "scripts/") || strings.HasSuffix(path.Dir(name), "test")
	calls := map[ast.Expr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			calls[v.Fun] = true
			pkg, fn := pkgFunc(v.Fun)
			if checkHosts && (pkg == "strings" || pkg == "bytes") && suffixFuncs[fn] && len(v.Args) == 2 && hostSuffix(v.Args[0], v.Args[1]) {
				report("hostsuffix", v, pkg+"."+fn+" on a host; use hostmatch.Under or a hostmatch.List")
			}
			if !devOK && pkg == "github.com/afterfault/openbase/internal/safeexec" && fn == "DevTool" {
				report("devtool", v, "safeexec.DevTool is for scripts/ and test helper packages; shipped code uses Fixed, Abs or OptIn")
			}
		case *ast.SelectorExpr:
			if calls[v] {
				return true
			}
			if pkg, fn := pkgFunc(v); checkHosts && (pkg == "strings" || pkg == "bytes") && suffixFuncs[fn] {
				report("hostsuffix", v, pkg+"."+fn+" taken as a value can no longer be checked; call it directly")
			}
		case *ast.CompositeLit:
			if pkg, typ := pkgFunc(v.Type); checkExec && pkg == "os/exec" && typ == "Cmd" {
				report("execcmd", v, "an exec.Cmd literal starts a program without internal/safeexec")
			}
		case *ast.UnaryExpr:
			// &exec.Cmd{...} is reached through its CompositeLit.
		}
		return true
	})
	return out, nil
}

// hostSuffix reports whether a suffix test of subject against suffix is
// about hosts. A literal suffix counts when it is a DNS suffix
// (".example.com"), or any dot-led label (".com") on a value named like a
// host; ":443", "*", "/" and file extensions on paths do not.
func hostSuffix(subject, suffix ast.Expr) bool {
	named := namedHost(subject)
	if lit, ok := suffix.(*ast.BasicLit); ok {
		s, err := strconv.Unquote(lit.Value)
		if lit.Kind != token.STRING || err != nil || !suffixLit.MatchString(strings.ToLower(s)) {
			return false
		}
		return named || !fileExt(s)
	}
	return named || namedHost(suffix) || dnsLiteral(suffix)
}

// namedHost reports whether e contains an identifier, field or call named
// like a host.
func namedHost(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && hostWord.MatchString(id.Name) {
			found = true
		}
		return !found
	})
	return found
}

// dnsLiteral reports whether e contains a DNS suffix literal (".corp.example").
func dnsLiteral(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if v, ok := n.(*ast.BasicLit); ok && v.Kind == token.STRING {
			if s, err := strconv.Unquote(v.Value); err == nil && suffixLit.MatchString(strings.ToLower(s)) && !fileExt(s) {
				found = true
			}
		}
		return !found
	})
	return found
}

// fileExt reports whether s looks like a file extension (".go", ".tar.gz")
// rather than a DNS suffix.
func fileExt(s string) bool {
	switch strings.ToLower(s) {
	case ".localhost", ".local", ".internal", ".test", ".example", ".invalid", ".home.arpa", ".onion":
		return false
	}
	labels := strings.Split(strings.TrimPrefix(strings.ToLower(s), "."), ".")
	if len(labels) >= 2 {
		// ".example.com", ".co.uk": two or more labels is a domain, except
		// well-known multi-part extensions.
		switch strings.Join(labels, ".") {
		case "tar.gz", "tar.xz", "tar.bz2", "tar.zst", "d.ts", "min.js", "spec.ts", "test.ts":
			return true
		}
		return false
	}
	return true
}
