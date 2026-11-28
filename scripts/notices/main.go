// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command notices writes THIRD_PARTY_NOTICES for a release artifact: the
// license and notice files of every Go module compiled into the given
// packages, the Go standard library's, those of third-party files vendored in
// this repository, and, when given, the license file Vite writes for the
// dashboard bundle. It fails when a module ships no license file, so a
// release never goes out with a notice missing.
//
//	go run ./scripts/notices -pkgs ./cmd/openbase -goos linux,darwin,windows \
//	    -web internal/web/dist/.vite/license.md -o THIRD_PARTY_NOTICES
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/safefile"
)

// vendored are third-party files kept in this repository. Each is included
// when the package that embeds it is part of the build.
var vendored = []struct{ pkg, name, license string }{
	{"internal/agent", "rrweb 1.1.3 record bundle (https://github.com/rrweb-io/rrweb), embedded in openbase-agent", "internal/agent/rrweb/LICENSE"},
}

// licenseFile matches the files a module's license and notices live in.
var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents|unlicense)([.\-_].*)?$`)

type module struct{ path, version, dir string }

func main() {
	out := flag.String("o", "-", "output file (- for stdout)")
	pkgs := flag.String("pkgs", "./cmd/openbase,./cmd/openbase-agent,./cmd/openbase-operator", "comma-separated Go packages that are built")
	goos := flag.String("goos", "linux,darwin,windows", "comma-separated GOOS values the packages are built for")
	web := flag.String("web", "", "license file Vite wrote for the dashboard bundle (required to exist when set)")
	flag.Parse()
	var buf bytes.Buffer
	if err := run(context.Background(), &buf, split(*pkgs), split(*goos), *web); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
	if *out == "-" {
		_, _ = os.Stdout.Write(buf.Bytes())
		return
	}
	if err := safefile.WriteAtomic(*out, buf.Bytes(), 0o644); err != nil { // a notices file is public
		_, _ = fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func split(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func run(ctx context.Context, w io.Writer, pkgs, goos []string, web string) error {
	if len(pkgs) == 0 || len(goos) == 0 {
		return errors.New("-pkgs and -goos must not be empty")
	}
	mods := map[string]module{}
	imports := map[string]bool{}
	mainModule := ""
	for _, os := range goos {
		ms, main, ips, err := listDeps(ctx, pkgs, os)
		if err != nil {
			return err
		}
		mainModule = main
		for _, m := range ms {
			mods[m.path+"@"+m.version] = m
		}
		for _, ip := range ips {
			imports[ip] = true
		}
	}
	goroot, err := goEnv(ctx, "GOROOT")
	if err != nil {
		return err
	}
	goversion, err := goEnv(ctx, "GOVERSION")
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintln(w, "THIRD-PARTY NOTICES")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "OpenBase is Copyright 2026 Afterfault and licensed as described in LICENSE and")
	_, _ = fmt.Fprintln(w, "NOTICE. This artifact also contains the third-party software listed below, each")
	_, _ = fmt.Fprintln(w, "under its own license, whose text and notices follow.")
	_, _ = fmt.Fprintf(w, "Built packages: %s (GOOS %s).\n", strings.Join(pkgs, ", "), strings.Join(goos, ", "))

	if err := section(w, "Go standard library and runtime ("+goversion+")", goroot, []string{"LICENSE", "PATENTS"}); err != nil {
		return err
	}
	for _, v := range vendored {
		if !imports[mainModule+"/"+v.pkg] {
			continue
		}
		if err := section(w, v.name, ".", []string{v.license}); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(mods))
	for k := range mods {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		m := mods[k]
		files, err := licenseFiles(m.dir)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			return fmt.Errorf("module %s %s has no license file in %s", m.path, m.version, m.dir)
		}
		if err := section(w, "Go module "+m.path+" "+m.version, m.dir, files); err != nil {
			return err
		}
	}
	if web != "" {
		b, err := os.ReadFile(web) //nolint:gosec // path given by the build
		if err != nil {
			return fmt.Errorf("dashboard license file: %w", err)
		}
		rule(w, "Dashboard bundle (web/): npm packages bundled by Vite, from "+filepath.ToSlash(web))
		_, _ = w.Write(b)
	}
	return nil
}

func rule(w io.Writer, title string) {
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, strings.Repeat("=", 79))
	_, _ = fmt.Fprintln(w, title)
	_, _ = fmt.Fprintln(w, strings.Repeat("=", 79))
}

func section(w io.Writer, title, dir string, files []string) error {
	rule(w, title)
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f)) //nolint:gosec // module cache and repository files
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(w, "\n--- %s ---\n\n", f)
		_, _ = w.Write(bytes.TrimRight(b, "\n"))
		_, _ = fmt.Fprintln(w)
	}
	return nil
}

// licenseFiles lists the license and notice files at the root of dir.
func licenseFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && licenseFile.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// listDeps returns the non-main modules and all import paths the packages
// depend on when built for goos.
func listDeps(ctx context.Context, pkgs []string, goos string) ([]module, string, []string, error) {
	const format = `{{.ImportPath}}{{with .Module}}{{"\t"}}{{.Path}}{{"\t"}}{{.Version}}{{"\t"}}{{.Dir}}{{"\t"}}{{.Main}}{{with .Replace}}{{"\t"}}{{.Path}}{{"\t"}}{{.Version}}{{"\t"}}{{.Dir}}{{end}}{{end}}`
	args := append([]string{"list", "-deps", "-f", format}, pkgs...)
	goTool, err := safeexec.DevTool("go")
	if err != nil {
		return nil, "", nil, err
	}
	cmd := goTool.Command(ctx, args...)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, "", nil, fmt.Errorf("go list (GOOS=%s): %w: %s", goos, err, strings.TrimSpace(stderr.String()))
	}
	var mods []module
	var imports []string
	main := ""
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		imports = append(imports, f[0])
		if len(f) < 5 {
			continue // standard library
		}
		if f[4] == "true" {
			main = f[1]
			continue
		}
		m := module{path: f[1], version: f[2], dir: f[3]}
		if len(f) == 8 {
			m = module{path: f[1], version: f[2] + " => " + f[5] + " " + f[6], dir: f[7]}
		}
		if m.dir == "" {
			return nil, "", nil, fmt.Errorf("module %s %s is not downloaded (run go mod download)", m.path, m.version)
		}
		mods = append(mods, m)
	}
	return mods, main, imports, sc.Err()
}

func goEnv(ctx context.Context, key string) (string, error) {
	goTool, err := safeexec.DevTool("go")
	if err != nil {
		return "", err
	}
	b, err := goTool.Command(ctx, "env", key).Output()
	if err != nil {
		return "", fmt.Errorf("go env %s: %w", key, err)
	}
	return strings.TrimSpace(string(b)), nil
}
