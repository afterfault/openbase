// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command guardrails checks the rules golangci-lint cannot express (see
// docs/guardrails.md). Today that is one rule, hostsuffix: a host compared
// with strings.HasSuffix (or a ".example.com" suffix literal) matches
// "evilexample.com", ignores case, a trailing dot and punycode, and was the
// root of bug classes 3 and 7. Hosts are matched with internal/hostmatch
// (Under, ParseRule, List). A call that is not about hosts after all is kept
// with a comment on the same line or the line above:
//
//	//guardrails:allow hostsuffix <why>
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

// exempt holds the package that implements host matching itself.
var exempt = []string{"internal/hostmatch/"}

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
		for _, e := range exempt {
			if strings.HasPrefix(rel, e) {
				return nil
			}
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

// Check returns the problems in one file's source.
func Check(name string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	strs := ""
	for _, im := range f.Imports {
		if path, _ := strconv.Unquote(im.Path.Value); path == "strings" {
			strs = "strings"
			if im.Name != nil {
				strs = im.Name.Name
			}
		}
	}
	if strs == "" || strs == "_" {
		return nil, nil
	}
	allowed := map[int]bool{}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if rest, ok := strings.CutPrefix(c.Text, "//guardrails:allow hostsuffix"); ok && strings.TrimSpace(rest) != "" {
				l := fset.Position(c.Slash).Line
				allowed[l], allowed[l+1] = true, true
			}
		}
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "HasSuffix" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != strs {
			return true
		}
		// A literal suffix is about hosts only when it is a DNS suffix
		// (".example.com"); ":443" or "*" on a host is a port or wildcard
		// check, not host matching.
		if lit, ok := call.Args[1].(*ast.BasicLit); ok {
			if !aboutHost(lit) {
				return true
			}
		} else if !aboutHost(call.Args[0]) && !aboutHost(call.Args[1]) {
			return true
		}
		pos := fset.Position(call.Pos())
		if allowed[pos.Line] {
			return true
		}
		out = append(out, fmt.Sprintf("%s:%d:%d: hostsuffix: strings.HasSuffix on a host; use hostmatch.Under or a hostmatch.List (or //guardrails:allow hostsuffix <why>)", name, pos.Line, pos.Column))
		return true
	})
	return out, nil
}

// aboutHost reports whether e names a host: an identifier, field or call
// whose name says so, or a dot-led DNS suffix literal.
func aboutHost(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			if hostWord.MatchString(v.Name) {
				found = true
			}
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				if s, err := strconv.Unquote(v.Value); err == nil && suffixLit.MatchString(strings.ToLower(s)) && strings.Count(s, ".") >= 1 && !fileExt(s) {
					found = true
				}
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
