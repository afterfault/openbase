// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package agent supervises Chromium and serves the private session endpoints.
package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

const archiveLimit = 50 << 20
const entryLimit = 5000

func extensions(ctx context.Context, cfg config.Agent, dir string) ([]string, error) {
	paths := make([]string, 0, len(cfg.Browser.Extensions))
	for i, ext := range cfg.Browser.Extensions {
		u, err := cfg.Control.Parse(ext.ArchiveURL)
		if err != nil || ext.ArchiveURL == "" || u.Scheme != cfg.Control.Scheme || !strings.EqualFold(u.Host, cfg.Control.Host) || u.User != nil {
			return nil, errors.New("extension URL must belong to the control plane")
		}
		body, err := fetchArchive(ctx, u.String(), cfg.Token)
		if err != nil {
			return nil, err
		}
		dest := filepath.Join(dir, "extension-"+strconv.Itoa(i))
		if err := os.Mkdir(dest, 0700); err != nil {
			return nil, err
		}
		root, err := unpack(body, dest)
		if err != nil {
			return nil, err
		}
		// A private numeric path also permits commas in archive filenames.
		loadPath := filepath.Join(dir, "load-"+strconv.Itoa(i))
		if err := os.Rename(root, loadPath); err != nil {
			return nil, err
		}
		paths = append(paths, loadPath)
	}
	return paths, nil
}

func fetchArchive(ctx context.Context, url, token string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("invalid archive request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return nil, errors.New("extension download failed")
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("extension download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > archiveLimit {
		return nil, errors.New("archive exceeds 50 MiB")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, archiveLimit+1))
	if err != nil || len(b) > archiveLimit {
		return nil, errors.New("incomplete or oversized extension archive")
	}
	return b, nil
}

func unpack(data []byte, dest string) (string, error) {
	if len(data) > archiveLimit {
		return "", errors.New("archive exceeds 50 MiB")
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > entryLimit {
		return "", errors.New("invalid archive or more than 5000 entries")
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return "", err
	}
	defer root.Close() //nolint:errcheck // read-only directory handle
	var total uint64
	var manifest string
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\x00") ||
			(!f.Mode().IsRegular() && !f.Mode().IsDir()) {
			return "", errors.New("unsafe extension archive entry")
		}
		if f.UncompressedSize64 > archiveLimit-total {
			return "", errors.New("expanded archive exceeds 50 MiB")
		}
		total += f.UncompressedSize64
		if f.FileInfo().IsDir() {
			if err := root.MkdirAll(name, 0700); err != nil {
				return "", err
			}
			continue
		}
		if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
			return "", err
		}
		if err := extractFile(root, name, f); err != nil {
			return "", err
		}
		if path.Base(name) == "manifest.json" {
			if manifest != "" {
				return "", errors.New("ambiguous extension manifests")
			}
			manifest = path.Dir(name)
		}
	}
	if manifest == "" {
		return "", errors.New("extension manifest missing")
	}
	return filepath.Join(dest, manifest), nil
}

func extractFile(root *os.Root, name string, f *zip.File) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close() //nolint:errcheck // CRC checked on read
	w, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(w, io.LimitReader(r, int64(f.UncompressedSize64)+1)) //nolint:gosec // checked against archiveLimit
	closeErr := w.Close()
	if copyErr != nil || n != int64(f.UncompressedSize64) { //nolint:gosec // size was checked before extraction.
		return errors.New("invalid extension entry data")
	}
	return closeErr
}
