// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestProfileRoundTrip(t *testing.T) {
	src := t.TempDir()
	files := map[string]string{"Default/Cookies": "cookies", "Default/Local Storage/leveldb/000003.log": "ls", "Local State": "{}",
		"Default/Network/Cookies": "net-cookies", "Default/IndexedDB/https_a.test_0.indexeddb.leveldb/LOG.old": "idb",
		"Default/Login Data": "logins", "Default/Preferences": "{}", sessionCookies: "[]", "Default/TransportSecurity": "hsts",
		"Default/Service Worker/Database/000003.log": "registrations", "Default/Service Worker/ScriptCache/index": "scripts"}
	for name, body := range files {
		p := filepath.Join(src, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0700)
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, skipped := range []string{"Default/Cache/data_0", "Default/Code Cache/js/x", "Default/GPUCache/y", "Default/Service Worker/CacheStorage/a/index",
		// Not on the keep-list: component downloads and shader caches.
		"WidevineCdm/4.10/manifest.json", "OptimizationGuidePredictionModels/1/model.tflite", "GrShaderCache/data_0",
		"Default/Feature Engagement Tracker/db", "Default/Shortcuts", "Variations"} {
		p := filepath.Join(src, filepath.FromSlash(skipped))
		_ = os.MkdirAll(filepath.Dir(p), 0700)
		_ = os.WriteFile(p, []byte("cache"), 0600)
	}
	_ = os.Symlink("/etc/passwd", filepath.Join(src, "SingletonLock"))
	var buf bytes.Buffer
	if err := writeProfile(&buf, src); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := untar(&buf, dst); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		b, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(name)))
		if err != nil || string(b) != body {
			t.Errorf("%s not restored: %v", name, err)
		}
	}
	for _, gone := range []string{"Default/Cache", "Default/Code Cache", "Default/GPUCache", "Default/Service Worker/CacheStorage", "SingletonLock",
		"WidevineCdm", "OptimizationGuidePredictionModels", "GrShaderCache", "Default/Feature Engagement Tracker", "Default/Shortcuts", "Variations"} {
		if _, err := os.Lstat(filepath.Join(dst, filepath.FromSlash(gone))); err == nil {
			t.Errorf("%s should not be saved", gone)
		}
	}
}

func TestUntarRejectsUnsafeEntries(t *testing.T) {
	for _, h := range []tar.Header{
		{Name: "../escape", Typeflag: tar.TypeReg},
		{Name: "/abs", Typeflag: tar.TypeReg},
		{Name: "a\\b", Typeflag: tar.TypeReg},
	} {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&h)
		_ = tw.Close()
		if err := untar(&buf, t.TempDir()); err == nil {
			t.Errorf("accepted %q", h.Name)
		}
	}
	// Links are dropped rather than followed.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"})
	_ = tw.Close()
	dst := t.TempDir()
	if err := untar(&buf, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "link")); err == nil {
		t.Error("symlink was created")
	}
}
