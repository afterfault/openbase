// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safefile"
)

// versionsURL lists the current Chrome for Testing builds.
var versionsURL = "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"

// cftPlatform is Chrome for Testing's name for this platform.
func cftPlatform(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "linux/amd64":
		return "linux64", nil
	case "darwin/arm64":
		return "mac-arm64", nil
	case "darwin/amd64":
		return "mac-x64", nil
	case "windows/amd64", "windows/arm64":
		return "win64", nil
	case "windows/386":
		return "win32", nil
	}
	return "", fmt.Errorf("Chrome for Testing has no build for %s/%s: install Chromium from your package manager, or set OPENBASE_CHROME", goos, goarch)
}

// Install downloads the current stable Chrome for Testing into dir (default
// BrowsersDir) and returns the browser's path. A version already there is
// kept.
func Install(ctx context.Context, dir string, out io.Writer) (string, error) {
	if dir == "" {
		var err error
		if dir, err = BrowsersDir(); err != nil {
			return "", err
		}
	}
	platform, err := cftPlatform(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	version, url, err := latest(ctx, platform)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(dir, version)
	if p, ok := installed(dest); ok {
		_, _ = fmt.Fprintf(out, "Chrome for Testing %s is already installed: %s\n", version, p)
		warnLibs(ctx, out, p)
		return p, nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(out, "Downloading Chrome for Testing %s (%s)...\n", version, platform)
	tmp, err := os.CreateTemp(dir, "download-*.zip")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := download(ctx, url, tmp); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(dir, "unpack-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := unzip(tmp.Name(), stage); err != nil {
		return "", fmt.Errorf("unpack: %w", err)
	}
	if err := os.Rename(stage, dest); err != nil {
		return "", err
	}
	p, ok := installed(dest)
	if !ok {
		return "", fmt.Errorf("the download has no browser executable where expected under %s", dest)
	}
	_, _ = fmt.Fprintf(out, "Installed: %s\n", p)
	warnLibs(ctx, out, p)
	return p, nil
}

// installed finds the browser in an unpacked Chrome for Testing.
func installed(dest string) (string, bool) {
	for _, pattern := range []string{
		filepath.Join(dest, "chrome-linux*", "chrome"),
		filepath.Join(dest, "chrome-win*", "chrome.exe"),
		filepath.Join(dest, "chrome-mac*", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"),
	} {
		if m, _ := filepath.Glob(pattern); len(m) > 0 {
			return m[0], true
		}
	}
	return "", false
}

func latest(ctx context.Context, platform string) (version, url string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, versionsURL, nil)
	if err != nil {
		return "", "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("list Chrome for Testing versions: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("list Chrome for Testing versions: %s", res.Status)
	}
	var v struct {
		Channels map[string]struct {
			Version   string `json:"version"`
			Downloads map[string][]struct {
				Platform string `json:"platform"`
				URL      string `json:"url"`
			} `json:"downloads"`
		} `json:"channels"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&v); err != nil {
		return "", "", fmt.Errorf("read Chrome for Testing versions: %w", err)
	}
	stable := v.Channels["Stable"]
	for _, d := range stable.Downloads["chrome"] {
		if d.Platform == platform && strings.HasPrefix(d.URL, "https://") && stable.Version != "" && !strings.ContainsAny(stable.Version, "/\\") {
			return stable.Version, d.URL, nil
		}
	}
	return "", "", fmt.Errorf("no stable Chrome for Testing download for %s", platform)
}

func download(ctx context.Context, url string, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, res.Status)
	}
	_, err = io.Copy(w, io.LimitReader(res.Body, 1<<30))
	return err
}

// unzip extracts an archive into dir, refusing entries that would land
// outside it, and keeps the executable bits and the symbolic links a macOS
// app bundle has.
func unzip(archive, dir string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		name := filepath.FromSlash(f.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("entry %q leaves the archive", f.Name)
		}
		dest := filepath.Join(dir, name)
		mode := f.Mode()
		switch {
		case mode.IsDir():
			if err := os.MkdirAll(dest, 0o750); err != nil {
				return err
			}
			continue
		case mode&os.ModeSymlink != 0:
			target, err := readAll(f)
			if err != nil {
				return err
			}
			// A link must stay inside the archive too.
			if filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), target)) {
				return fmt.Errorf("link %q points outside the archive", f.Name)
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
				return err
			}
			if err := os.Symlink(target, dest); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			return err
		}
		if err := extract(f, dest, mode.Perm()|0o600); err != nil {
			return err
		}
	}
	return nil
}

func readAll(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, 4096))
	return string(b), err
}

func extract(f *zip.File, dest string, perm os.FileMode) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	w, err := safefile.CreateFile(dest, perm) // checked to be inside dir
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, io.LimitReader(rc, 1<<30)); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}
