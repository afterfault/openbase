// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package doccheck

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	routeRe      = regexp.MustCompile(`"(?:(GET|HEAD|POST|PUT|PATCH|DELETE) )?(/(?:v1/|llms)[^"\s]*)"`)
	inlineHTTPRe = regexp.MustCompile(`^(GET|HEAD|POST|PUT|PATCH|DELETE) (/(?:v1/|llms)[^\s]*)$`)
	commentRe    = regexp.MustCompile(`//\s+(GET|HEAD|POST|PUT|PATCH|DELETE)\s+(/v1/[^\s"?\[]*)`)
	urlPathRe    = regexp.MustCompile(`^(?:https?://[^/\s]+|\$\{?[A-Z_]+\}?)(/(?:v1/|llms)[^\s]*)$`)
)

// apiRoutes collects the "METHOD /path" patterns the server's handlers are
// registered with, and the bare /v1/... paths the code names (handlers for
// every method, the agent API's path constants), from internal/ and cmd/,
// tests left out. Routes built at run time count when a comment names them
// (// POST /v1/actions/{id}).
func apiRoutes(t *testing.T) map[string][][]string {
	t.Helper()
	routes := map[string][][]string{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range commentRe.FindAllStringSubmatch(string(b), -1) {
				routes[m[1]] = append(routes[m[1]], strings.Split(strings.Trim(m[2], "/"), "/"))
			}
			for _, m := range routeRe.FindAllStringSubmatch(string(b), -1) {
				method := m[1]
				if method == "" {
					method = "*" // a path constant or a handler for every method
				}
				routes[method] = append(routes[method], strings.Split(strings.Trim(m[2], "/"), "/"))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return routes
}

// placeholder reports whether a path segment in the docs stands for a value:
// $SESSION, {id}, <id>, :id, ID or SESSION_ID.
func placeholder(s string) bool {
	return strings.ContainsAny(s, "<{$:") || s == strings.ToUpper(s) && strings.ToLower(s) != s
}

func routeMatches(pattern, path []string) bool {
	for i, p := range pattern {
		if strings.HasSuffix(p, "...}") {
			return true
		}
		if i >= len(path) {
			return false
		}
		if p != path[i] && !strings.HasPrefix(p, "{") && !placeholder(path[i]) {
			return false
		}
	}
	return len(path) == len(pattern)
}

func routeExists(routes map[string][][]string, method, path string) bool {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	segs := strings.Split(strings.Trim(path, "/"), "/")
	methods := []string{method, "*"}
	if method == "HEAD" {
		methods = append(methods, "GET")
	}
	for _, m := range methods {
		for _, p := range routes[m] {
			if routeMatches(p, segs) {
				return true
			}
		}
	}
	return false
}

// TestDocAPIRoutes checks that every API call the docs show, as a curl
// command in a shell block or as inline code such as `POST /v1/sessions`,
// names a method and path the server has a handler for.
func TestDocAPIRoutes(t *testing.T) {
	routes := apiRoutes(t)
	if len(routes["GET"]) < 20 {
		t.Fatalf("found only %d GET routes in internal/; the route scan is broken", len(routes["GET"]))
	}
	n := 0
	check := func(where, method, path string) {
		n++
		if !routeExists(routes, method, path) {
			t.Errorf("%s: the server has no handler for %s %s", where, method, path)
		}
	}
	for _, f := range docFiles(t) {
		if historical(f) {
			continue
		}
		d := parseDoc(t, f)
		for _, b := range d.blocks {
			if !isShell(b.lang) {
				continue
			}
			for _, l := range logicalLines(b.body) {
				for _, sc := range simpleCommands(shellTokens(l)) {
					if sc[0].s != "curl" {
						continue
					}
					method, path, data := "", "", false
					for i := 1; i < len(sc); i++ {
						a := sc[i].s
						switch {
						case (a == "-X" || a == "--request") && i+1 < len(sc):
							method = sc[i+1].s
							i++
						case a == "-d" || a == "--data" || a == "--data-raw" || a == "--data-binary" || a == "-F" || a == "--form":
							data = true
							i++
						case a == "-I" || a == "--head":
							method = "HEAD"
						case a == "-H" || a == "-o" || a == "--header" || a == "--output" || a == "-u":
							i++
						default:
							if m := urlPathRe.FindStringSubmatch(a); m != nil {
								path = m[1]
							}
						}
					}
					if path == "" {
						continue
					}
					if method == "" {
						method = "GET"
						if data {
							method = "POST"
						}
					}
					check(f+":"+strconv.Itoa(b.line)+" ("+l+")", method, path)
				}
			}
		}
		for i, l := range d.lines {
			if d.inCode[i] {
				continue
			}
			for _, m := range inlineCodeRe.FindAllStringSubmatch(l, -1) {
				if h := inlineHTTPRe.FindStringSubmatch(strings.TrimSpace(m[1])); h != nil {
					check(f+":"+strconv.Itoa(i+1)+" ("+m[1]+")", h[1], h[2])
				}
			}
		}
	}
	t.Logf("checked %d API calls", n)
}
