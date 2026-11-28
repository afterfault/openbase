// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
)

func archiveWith(t *testing.T, build func(*zip.Writer)) []byte {
	t.Helper()
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	build(z)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestArchiveBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []string
		mode    fs.FileMode
	}{
		{"parent", []string{"../outside"}, 0600}, {"absolute", []string{"/outside"}, 0600},
		{"windows volume", []string{"C:/outside"}, 0600}, {"backslash", []string{`..\outside`}, 0600},
		{"symbolic link", []string{"link"}, os.ModeSymlink | 0777}, {"special file", []string{"pipe"}, os.ModeNamedPipe | 0600},
		{"duplicate", []string{"asset", "asset"}, 0600}, {"multiple roots", []string{"a/manifest.json", "b/manifest.json"}, 0600},
		{"no manifest", []string{"README.md"}, 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := archiveWith(t, func(w *zip.Writer) {
				for _, name := range tc.entries {
					h := &zip.FileHeader{Name: name, Method: zip.Store}
					h.SetMode(tc.mode)
					f, err := w.CreateHeader(h)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = f.Write([]byte("fixture")); err != nil {
						t.Fatal(err)
					}
				}
			})
			parent := t.TempDir()
			dir := filepath.Join(parent, "extension")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := unpack(data, dir); err == nil {
				t.Fatal("invalid archive accepted")
			}
			if _, err := os.Stat(filepath.Join(parent, "outside")); !os.IsNotExist(err) {
				t.Fatal("file written outside extraction root")
			}
		})
	}
}

func TestArchiveLimits(t *testing.T) {
	dir := t.TempDir()
	if _, err := unpack(make([]byte, archiveLimit+1), dir); err == nil {
		t.Fatal("oversized download accepted")
	}
	data := archiveWith(t, func(w *zip.Writer) {
		if _, err := w.CreateRaw(&zip.FileHeader{Name: "huge", UncompressedSize64: archiveLimit + 1}); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := unpack(data, dir); err == nil {
		t.Fatal("oversized expansion accepted")
	}
	data = archiveWith(t, func(w *zip.Writer) {
		for range entryLimit + 1 {
			if _, err := w.CreateHeader(&zip.FileHeader{Name: "same"}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := unpack(data, dir); err == nil || !strings.Contains(err.Error(), "5000") {
		t.Fatal("entry limit missing")
	}
}

func TestDownloadRedirectKeepsTokenPrivate(t *testing.T) {
	var followed atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer other.Close()
	s := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer s.Close()
	if _, err := fetchArchive(context.Background(), s.URL, rand.Text()); err == nil || followed.Load() {
		t.Fatal("archive redirect followed")
	}
}

func TestConfigAndChildEnvironment(t *testing.T) {
	t.Setenv(contract.EnvSessionID, "fixture")
	token := rand.Text()
	t.Setenv(contract.EnvAgentToken, token)
	t.Setenv(contract.EnvControlURL, "http://control.test:8080")
	for _, tc := range []string{"null", "{", "{}", `{"viewport":{"width":1,"height":-1}}`,
		`{"viewport":{"width":100,"height":100},"timezone":"missing/timezone"}`,
		`{"viewport":{"width":100,"height":100},"userAgent":"line\r\nheader"}`,
		`{"viewport":{"width":100,"height":100},"startTimeoutMs":-1}`,
		`{"viewport":{"width":100,"height":100},"context":{}}`} {
		t.Setenv(contract.EnvSessionConfig, tc)
		if _, err := config.ReadAgent(nil); err == nil {
			t.Fatalf("accepted invalid config %q", tc)
		}
	}
	// A context with only a cookie checkpoint (its session was killed
	// before it ever saved) is valid.
	t.Setenv(contract.EnvSessionConfig, `{"viewport":{"width":100,"height":100},"context":{"cookiesUrl":"http://control.test:8080/c"}}`)
	if _, err := config.ReadAgent(nil); err != nil {
		t.Fatalf("cookie-only context refused: %v", err)
	}
	t.Setenv(contract.EnvSessionConfig, `{"viewport":{"width":1280,"height":720},"futureField":true}`)
	cfg, err := config.ReadAgent(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := startupTimeout(cfg.Browser); got != 20*time.Second {
		t.Fatalf("default startup timeout = %v", got)
	}
	if got := startupTimeout(contract.SessionConfig{StartTimeoutMS: 45000}); got != 45*time.Second {
		t.Fatalf("startup timeout from the control plane = %v", got)
	}
	if strings.Contains(strings.Join(childEnv(cfg, "/tmp/profile"), " "), token) {
		t.Fatal("token passed to browser")
	}
	t.Setenv(contract.EnvAgentToken, "")
	if _, err := config.ReadAgent(nil); err == nil {
		t.Fatal("missing token accepted")
	}
}
