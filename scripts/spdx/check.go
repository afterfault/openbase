// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// License identifiers used in this repository.
const (
	AGPL   = "AGPL-3.0-only"
	Apache = "Apache-2.0"
)

// thirdParty lists trees that are not Afterfault's work. They keep their own
// license files and are never given an OpenBase header.
var thirdParty = []string{
	"internal/agent/rrweb/", // rrweb recorder bundle, MIT (its LICENSE file)
	"spec/browserbase/",     // structural copy of Browserbase's published API reference
}

// apacheTrees are the parts of the repository licensed under Apache-2.0.
// Everything else that is Afterfault's work is AGPL-3.0-only.
var apacheTrees = []string{
	"examples/",              // sample code people copy into their own programs
	"images/functions/shim/", // the Functions SDK that user function code imports
}

// LicenseFor returns the license a repository path is under, or ok=false for
// third-party trees.
func LicenseFor(p string) (license string, ok bool) {
	for _, t := range thirdParty {
		if strings.HasPrefix(p, t) {
			return "", false
		}
	}
	for _, t := range apacheTrees {
		if strings.HasPrefix(p, t) {
			return Apache, true
		}
	}
	return AGPL, true
}

// commentStyle is how a header line is written in a file type.
type commentStyle struct{ open, close string }

func (c commentStyle) line(s string) string {
	if c.close == "" {
		return c.open + s
	}
	return c.open + s + c.close
}

var (
	slashes = commentStyle{open: "// "}
	hashes  = commentStyle{open: "# "}
	dashes  = commentStyle{open: "-- "}
	block   = commentStyle{open: "/* ", close: " */"}
	markup  = commentStyle{open: "<!-- ", close: " -->"}
)

// StyleFor reports whether a file is a source file that must carry a header,
// and how its comments are written. Data, lock, media, generated YAML and
// minified bundles are not covered.
func StyleFor(p string) (commentStyle, bool) {
	base := path.Base(p)
	switch {
	case base == "Makefile":
		return hashes, true
	case base == "Dockerfile" || (strings.HasPrefix(base, "Dockerfile.") && !strings.HasSuffix(base, ".dockerignore")):
		return hashes, true
	case strings.HasSuffix(base, ".min.js"):
		return commentStyle{}, false
	}
	switch path.Ext(base) {
	case ".go", ".ts", ".tsx", ".js", ".mjs", ".cjs":
		return slashes, true
	case ".py", ".sh", ".rb", ".ps1":
		return hashes, true
	case ".sql":
		return dashes, true
	case ".css":
		return block, true
	case ".html":
		return markup, true
	}
	return commentStyle{}, false
}

// headerScanLines is how far into a file the identifier is looked for.
const headerScanLines = 15

var spdxLine = regexp.MustCompile(`SPDX-License-Identifier:\s*(.*?)\s*(?:\*/|-->)?\s*$`)

// FindLicense returns the SPDX expressions declared near the top of a file.
func FindLicense(src []byte) []string {
	var ids []string
	for i, l := range strings.SplitN(string(src), "\n", headerScanLines+1) {
		if i == headerScanLines {
			break
		}
		if m := spdxLine.FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			ids = append(ids, m[1])
		}
	}
	return ids
}

var (
	dockerDirective = regexp.MustCompile(`(?i)^#\s*(syntax|escape|check)\s*=`)
	pyCoding        = regexp.MustCompile(`^#.*coding[:=]`)
	doctype         = regexp.MustCompile(`(?i)^\s*<!doctype\b`)
)

// AddHeader returns src with the copyright and license lines inserted where
// the file type allows: after a shebang (and a Python coding line), after
// Dockerfile parser directives, after an HTML doctype, otherwise first. A
// blank line always follows, so in Go the header never becomes the package
// documentation.
func AddHeader(p string, src []byte, license string, year int) ([]byte, error) {
	style, ok := StyleFor(p)
	if !ok {
		return nil, fmt.Errorf("%s: not a covered source file", p)
	}
	text := string(src)
	nl := "\n"
	if i := strings.Index(text, "\n"); i > 0 && text[i-1] == '\r' {
		nl = "\r\n"
	}
	lines := strings.Split(text, nl)
	at := 0
	base := path.Base(p)
	switch {
	case len(lines) > 0 && strings.HasPrefix(lines[0], "#!"):
		at = 1
		if path.Ext(base) == ".py" && len(lines) > 1 && pyCoding.MatchString(lines[1]) {
			at = 2
		}
	case style == hashes && strings.HasPrefix(base, "Dockerfile"):
		for at < len(lines) && dockerDirective.MatchString(lines[at]) {
			at++
		}
	case style == markup && len(lines) > 0 && doctype.MatchString(lines[0]):
		at = 1
	}
	header := []string{
		style.line("SPDX-FileCopyrightText: " + strconv.Itoa(year) + " Afterfault"),
		style.line("SPDX-License-Identifier: " + license),
	}
	if at < len(lines) && strings.TrimSpace(lines[at]) != "" {
		header = append(header, "")
	}
	out := make([]string, 0, len(lines)+len(header))
	out = append(out, lines[:at]...)
	out = append(out, header...)
	out = append(out, lines[at:]...)
	return []byte(strings.Join(out, nl)), nil
}

// Options control Check.
type Options struct {
	Fix  bool // add missing headers
	Year int  // year written in new copyright lines
}

// Result is what Check found.
type Result struct {
	Sources   int
	Manifests int
	Fixed     []string
	Problems  []string
}

// Check verifies the given repository-relative files under root.
func Check(root string, files []string, opt Options) (*Result, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	module := modulePath(r)
	res := &Result{}
	problem := func(p, format string, args ...any) {
		res.Problems = append(res.Problems, p+": "+fmt.Sprintf(format, args...))
	}
	sort.Strings(files)
	for _, p := range files {
		if strings.Contains("/"+p, "/node_modules/") {
			continue
		}
		want, ours := LicenseFor(p)
		if !ours {
			continue
		}
		base := path.Base(p)
		if base == "package.json" || base == "pyproject.toml" {
			src, err := r.ReadFile(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
			res.Manifests++
			if msg := checkManifest(base, src, want); msg != "" {
				problem(p, "%s", msg)
			}
			continue
		}
		if _, covered := StyleFor(p); !covered {
			continue
		}
		src, err := r.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted in the working tree
		} else if err != nil {
			return nil, err
		}
		res.Sources++
		switch ids := FindLicense(src); {
		case len(ids) == 0 && opt.Fix:
			fixed, err := AddHeader(p, src, want, opt.Year)
			if err != nil {
				return nil, err
			}
			info, err := r.Stat(p)
			if err != nil {
				return nil, err
			}
			if err := r.WriteFile(p, fixed, info.Mode().Perm()); err != nil {
				return nil, err
			}
			res.Fixed = append(res.Fixed, p)
			src = fixed
		case len(ids) == 0:
			problem(p, "missing SPDX-License-Identifier (want %s)", want)
		case len(ids) > 1:
			problem(p, "%d SPDX-License-Identifier lines; keep exactly one (%s)", len(ids), want)
		case ids[0] != want:
			problem(p, "SPDX-License-Identifier is %q, but files here are %s", ids[0], want)
		}
		if want != AGPL {
			for _, msg := range crossImports(p, src, module) {
				problem(p, "%s", msg)
			}
		}
	}
	return res, nil
}

func modulePath(r *os.Root) string {
	b, err := r.ReadFile("go.mod")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "module" {
			return f[1]
		}
	}
	return ""
}

var relImport = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(?\s*|\brequire\s*\(\s*)["'](\.\.?/[^"']*)["']`)

// crossImports lists imports from a permissively licensed file into AGPL
// code. Such an import would make the program a combined work under the AGPL
// while its files claim Apache-2.0.
func crossImports(p string, src []byte, module string) []string {
	var out []string
	agpl := func(target, what string) {
		if lic, ours := LicenseFor(target); ours && lic == AGPL {
			out = append(out, fmt.Sprintf("imports AGPL-3.0 code (%s) from an Apache-2.0 file", what))
		}
	}
	switch path.Ext(p) {
	case ".go":
		f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.ImportsOnly)
		if err != nil {
			return []string{"cannot parse imports: " + err.Error()}
		}
		for _, imp := range f.Imports {
			ip, err := strconv.Unquote(imp.Path.Value)
			if err != nil || module == "" {
				continue
			}
			if ip == module || strings.HasPrefix(ip, module+"/") {
				agpl(strings.TrimPrefix(strings.TrimPrefix(ip, module), "/")+"/", ip)
			}
		}
	case ".ts", ".tsx", ".js", ".mjs", ".cjs":
		for _, m := range relImport.FindAllStringSubmatch(string(src), -1) {
			target := path.Clean(path.Join(path.Dir(p), m[1]))
			if target == ".." || strings.HasPrefix(target, "../") {
				out = append(out, fmt.Sprintf("imports %q from outside the repository", m[1]))
				continue
			}
			agpl(target, m[1])
		}
	}
	return out
}

var pyLicense = regexp.MustCompile(`^license\s*=\s*"([^"]*)"\s*$`)

func checkManifest(base string, src []byte, want string) string {
	switch base {
	case "package.json":
		var m struct {
			License *string `json:"license"`
		}
		if err := json.Unmarshal(src, &m); err != nil {
			return "invalid package.json: " + err.Error()
		}
		if m.License == nil {
			return fmt.Sprintf("package.json has no \"license\" field (want %q)", want)
		}
		if *m.License != want {
			return fmt.Sprintf("package.json license is %q, but this directory is %s", *m.License, want)
		}
	case "pyproject.toml":
		inProject, found := false, ""
		for _, l := range strings.Split(string(src), "\n") {
			l = strings.TrimSpace(strings.TrimRight(l, "\r"))
			if strings.HasPrefix(l, "[") {
				inProject = l == "[project]"
				continue
			}
			if m := pyLicense.FindStringSubmatch(l); inProject && m != nil {
				found = m[1]
			}
		}
		if !strings.Contains(string(src), "[project]") {
			return ""
		}
		if found == "" {
			return fmt.Sprintf("pyproject.toml [project] has no license = %q", want)
		}
		if found != want {
			return fmt.Sprintf("pyproject.toml license is %q, but this directory is %s", found, want)
		}
	}
	return ""
}
