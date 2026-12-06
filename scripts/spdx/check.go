// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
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

// thirdParty lists the files that are not Afterfault's work. They keep their
// own license and are never given an OpenBase header. Exact paths, not
// directories, so a new Afterfault file next to them is still checked.
var thirdParty = map[string]bool{
	"internal/agent/rrweb/rrweb-record.min.js": true, // rrweb recorder bundle, MIT
	"internal/agent/rrweb/LICENSE":             true, // rrweb's license text
	"spec/browserbase/openapi.yaml":            true, // structural copy of Browserbase's published API reference
}

// apacheTrees are the parts of the repository licensed under Apache-2.0.
// Everything else that is Afterfault's work is AGPL-3.0-only.
var apacheTrees = []string{
	"examples/",              // sample code people copy into their own programs
	"images/functions/shim/", // the Functions SDK that user function code imports
	"packages/embed/",        // the embed kit apps ship in their own pages
	"skills/",                // Agent Skills people copy into their own agent setups
}

// LicenseFor returns the license a repository path is under, or ok=false for
// third-party files.
func LicenseFor(p string) (license string, ok bool) {
	if thirdParty[p] {
		return "", false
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
	helm    = commentStyle{open: "{{/* ", close: " */}}"}
	tla     = commentStyle{open: `\* `}
)

// Coverage says whether a file must carry a header.
type Coverage int

const (
	// Unclassified files fail the check until someone adds their type to
	// one of the lists below, so a new kind of source file cannot slip past.
	Unclassified Coverage = iota
	// Exempt files (data, docs, media, lock files) carry no header and
	// follow the license of their directory.
	Exempt
	// Covered files must carry exactly one SPDX-License-Identifier.
	Covered
)

var styleByExt = map[string]commentStyle{
	".go": slashes, ".ts": slashes, ".tsx": slashes, ".mts": slashes, ".cts": slashes,
	".js": slashes, ".jsx": slashes, ".mjs": slashes, ".cjs": slashes,
	".py": hashes, ".sh": hashes, ".bash": hashes, ".zsh": hashes, ".rb": hashes,
	".ps1": hashes, ".psm1": hashes, ".mk": hashes, ".conf": hashes,
	".sql": dashes,
	".css": block, ".scss": block, ".less": block,
	".html": markup, ".htm": markup,
	".tpl": helm,
	".tla": tla, ".cfg": tla, // TLA+ specs and their TLC model configs
}

// exemptExt are file types that take no header.
var exemptExt = map[string]bool{
	".md": true, ".txt": true, ".yaml": true, ".yml": true, ".json": true, ".jsonl": true,
	".toml": true, ".lock": true, ".sum": true, ".mod": true, ".golden": true, ".tmpl": true,
	".example": true, ".png": true, ".gif": true, ".jpg": true, ".jpeg": true, ".svg": true,
	".ico": true, ".webp": true, ".mp4": true, ".webm": true, ".woff": true, ".woff2": true,
	".gitignore": true, ".gitattributes": true, ".gitkeep": true, ".dockerignore": true,
	".helmignore": true,
	".patch":      true, // diffs; the files they add carry their own headers
}

// exemptName are extensionless files that take no header.
var exemptName = regexp.MustCompile(`^(LICENSE(-.*)?|NOTICE|COPYING|CODEOWNERS)$`)

// Classify reports whether a file must carry a header and how its comments
// are written. first is the start of the file; a "#!" line makes any file a
// hash-comment script, so extensionless scripts are covered.
func Classify(p string, first []byte) (commentStyle, Coverage) {
	base := path.Base(p)
	ext := path.Ext(base)
	switch {
	case ext == ".dockerignore":
		return commentStyle{}, Exempt
	case base == "Makefile" || base == "GNUmakefile" || base == "makefile",
		base == "Dockerfile" || base == "Containerfile",
		strings.HasPrefix(base, "Dockerfile.") || strings.HasPrefix(base, "Containerfile."),
		strings.HasSuffix(base, ".Dockerfile") || strings.HasSuffix(base, ".Containerfile"):
		return hashes, Covered
	}
	if s, ok := styleByExt[ext]; ok {
		return s, Covered
	}
	if bytes.HasPrefix(first, []byte("#!")) {
		return hashes, Covered
	}
	if exemptExt[ext] || exemptName.MatchString(base) {
		return commentStyle{}, Exempt
	}
	return commentStyle{}, Unclassified
}

// headerScanLines is how far into a file the identifier is looked for.
const headerScanLines = 15

var spdxLine = regexp.MustCompile(`SPDX-License-Identifier:\s*(.*?)\s*(?:\*/\s*-?\}\}|\*/|-->)?\s*$`)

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
	style, cov := Classify(p, src)
	if cov != Covered {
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
	b := newBoundary(r, files)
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
		if _, cov := Classify(p, nil); cov == Exempt {
			continue
		}
		src, err := r.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted in the working tree
		} else if err != nil {
			return nil, err
		}
		if _, cov := Classify(p, src); cov == Exempt {
			continue
		} else if cov == Unclassified {
			problem(p, "file type is not classified; add it to the covered or exempt lists in scripts/spdx/check.go")
			continue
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
			for _, msg := range b.crossImports(p, src) {
				problem(p, "%s", msg)
			}
		}
	}
	return res, nil
}

// boundary knows what an Apache-2.0 file must not import.
type boundary struct {
	module   string          // Go module path
	agplTop  map[string]bool // top-level AGPL directories (Python packages there)
	agplPkgs map[string]bool // npm package names declared in AGPL directories
}

func newBoundary(r *os.Root, files []string) *boundary {
	b := &boundary{agplTop: map[string]bool{}, agplPkgs: map[string]bool{}}
	if src, err := r.ReadFile("go.mod"); err == nil {
		for _, l := range strings.Split(string(src), "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[0] == "module" {
				b.module = f[1]
			}
		}
	}
	for _, p := range files {
		if strings.Contains("/"+p, "/node_modules/") {
			continue
		}
		if top, _, nested := strings.Cut(p, "/"); nested && !b.apache(top+"/") {
			b.agplTop[top] = true
		}
		if path.Base(p) != "package.json" || b.apache(p) {
			continue
		}
		var m struct {
			Name string `json:"name"`
		}
		if src, err := r.ReadFile(p); err == nil && json.Unmarshal(src, &m) == nil && m.Name != "" {
			b.agplPkgs[m.Name] = true
		}
	}
	return b
}

func (b *boundary) apache(p string) bool {
	lic, ours := LicenseFor(p)
	return ours && lic == Apache
}

var (
	jsSpecifier = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(?\s*|\brequire\s*\(\s*)["']([^"']+)["']`)
	jsTemplate  = regexp.MustCompile(`\b(?:import|require)\s*\(\s*\x60`)
)

// crossImports lists imports from a permissively licensed file into AGPL
// code. Such an import would make the program a combined work under the AGPL
// while its files claim Apache-2.0.
func (b *boundary) crossImports(p string, src []byte) []string {
	var out []string
	agpl := func(target, what string) {
		if lic, ours := LicenseFor(strings.TrimSuffix(target, "/") + "/"); ours && lic == AGPL {
			out = append(out, fmt.Sprintf("imports AGPL-3.0 code (%s) from an Apache-2.0 file", what))
		}
	}
	relative := func(target, spec string) {
		if target == ".." || strings.HasPrefix(target, "../") {
			out = append(out, fmt.Sprintf("imports %q from outside the repository", spec))
			return
		}
		agpl(target, spec)
	}
	switch ext := path.Ext(p); ext {
	case ".go":
		f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.ImportsOnly)
		if err != nil {
			return []string{"cannot parse imports: " + err.Error()}
		}
		for _, imp := range f.Imports {
			ip, err := strconv.Unquote(imp.Path.Value)
			if err != nil || b.module == "" {
				continue
			}
			if ip == b.module || strings.HasPrefix(ip, b.module+"/") {
				agpl(strings.TrimPrefix(strings.TrimPrefix(ip, b.module), "/"), ip)
			}
		}
	case ".py":
		for _, mod := range pythonImports(src) {
			dots := len(mod) - len(strings.TrimLeft(mod, "."))
			name := mod[dots:]
			if dots == 0 {
				if top, _, _ := strings.Cut(name, "."); b.agplTop[top] {
					out = append(out, fmt.Sprintf("imports AGPL-3.0 code (Python package %s) from an Apache-2.0 file", name))
				}
				continue
			}
			dir := path.Dir(p)
			for i := 1; i < dots; i++ {
				dir = path.Dir(dir)
			}
			relative(path.Clean(path.Join(dir, strings.ReplaceAll(name, ".", "/"))), mod)
		}
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		for _, m := range jsSpecifier.FindAllStringSubmatch(string(src), -1) {
			spec := m[1]
			switch {
			case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || spec == "." || spec == "..":
				relative(path.Clean(path.Join(path.Dir(p), spec)), spec)
			case strings.HasPrefix(spec, "@/") || strings.HasPrefix(spec, "~/") || strings.HasPrefix(spec, "#"):
				out = append(out, fmt.Sprintf("imports %q through a path alias the check cannot resolve; use a relative import", spec))
			default:
				if b.agplPkgs[npmName(spec)] {
					out = append(out, fmt.Sprintf("imports AGPL-3.0 code (workspace package %s) from an Apache-2.0 file", spec))
				}
			}
		}
		if jsTemplate.Match(src) {
			out = append(out, "has a dynamic import with a template literal; the check cannot see its target, use a string literal")
		}
	}
	return out
}

// npmName is the package part of a bare specifier ("@s/p/x" -> "@s/p").
func npmName(spec string) string {
	parts := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") && len(parts) > 1 {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

// pythonImports returns the modules a Python file imports, with leading dots
// for relative imports.
func pythonImports(src []byte) []string {
	var out []string
	for _, l := range strings.Split(string(src), "\n") {
		l = strings.TrimSpace(strings.TrimRight(l, "\r"))
		if rest, ok := strings.CutPrefix(l, "from "); ok {
			if f := strings.Fields(rest); len(f) >= 2 && f[1] == "import" {
				out = append(out, f[0])
			}
		} else if rest, ok := strings.CutPrefix(l, "import "); ok {
			if i := strings.Index(rest, "#"); i >= 0 {
				rest = rest[:i]
			}
			for _, m := range strings.Split(rest, ",") {
				if f := strings.Fields(m); len(f) > 0 {
					out = append(out, f[0])
				}
			}
		}
	}
	return out
}

var (
	tomlLicense = regexp.MustCompile(`^license\s*=\s*(.*?)\s*$`)
	tomlString  = regexp.MustCompile(`^"([^"]*)"$`)
	tomlText    = regexp.MustCompile(`^\{\s*text\s*=\s*"([^"]*)"\s*\}$`)
)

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
		// Any table may declare a license ([project], [tool.poetry], ...);
		// every one of them must match. [project] must declare one.
		table, hasProject, projectLicense := "", false, false
		for _, l := range strings.Split(string(src), "\n") {
			l = strings.TrimSpace(strings.TrimRight(l, "\r"))
			if strings.HasPrefix(l, "[") {
				table = l
				hasProject = hasProject || l == "[project]"
				continue
			}
			m := tomlLicense.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			value := ""
			if s := tomlString.FindStringSubmatch(m[1]); s != nil {
				value = s[1]
			} else if s := tomlText.FindStringSubmatch(m[1]); s != nil {
				value = s[1]
			} else {
				return fmt.Sprintf("pyproject.toml %s license = %s is not an SPDX string (want %q)", table, m[1], want)
			}
			if value != want {
				return fmt.Sprintf("pyproject.toml %s license is %q, but this directory is %s", table, value, want)
			}
			if table == "[project]" {
				projectLicense = true
			}
		}
		if hasProject && !projectLicense {
			return fmt.Sprintf("pyproject.toml [project] has no license = %q", want)
		}
	}
	return ""
}
