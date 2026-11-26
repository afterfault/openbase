// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package resmap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Manifest URLs are canonicalised the way Chromium reports request URLs
// (host case, default port, empty path), patterns included.
func TestKeyCanonical(t *testing.T) {
	body := "<p>hi</p>"
	m, err := FromManifest(SourceManifest{Entries: []SourceEntry{
		{URL: "https://shop.example", BodyText: &body},
		{URL: "https://Shop.Example/a", BodyText: &body},
		{URL: "https://shop.example:443/b", BodyText: &body},
		{URL: "HTTP://CDN.Example:80/lib/*", Pattern: true, BodyText: &body},
		{URL: "http://[::FFFF:7f00:1]:8080?q=1", BodyText: &body},
	}}, nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	x := NewMatcher(m, nil)
	for _, u := range []string{"https://shop.example/", "https://shop.example/a", "https://shop.example/b", "http://cdn.example/lib/x.js", "http://127.0.0.1:8080/?q=1"} {
		if _, _, ok := x.Match("GET", u, nil); !ok {
			t.Errorf("Chromium request URL %s: no match (stored %+v)", u, m.Entries)
		}
	}
	for in, want := range map[string]string{
		"https://A.Test":         "https://a.test/",
		"https://a.test:443/x#f": "https://a.test/x",
		"http://a.test:8080":     "http://a.test:8080/",
		"https://a.test.:443/":   "https://a.test/",
	} {
		if got, err := Key(in); err != nil || got != want {
			t.Errorf("Key(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// 304 and 206 responses carry no full body: storing them would serve an
// empty or partial resource as the whole.
func TestPartialAndNotModifiedSkipped(t *testing.T) {
	list := []Captured{
		{Method: "GET", URL: "https://a.test/", Status: 200, Body: "aGk="},
		{Method: "GET", URL: "https://a.test/c", Status: 304},
		{Method: "GET", URL: "https://a.test/v", Status: 206, Body: "aGk="},
	}
	m, skipped, err := FromCaptured(each(list), Options{Limit: 1 << 20})
	if err != nil || skipped != 2 || len(m.Entries) != 1 {
		t.Fatalf("FromCaptured = %+v, %d, %v", m, skipped, err)
	}
	har := `{"log":{"entries":[
 {"request":{"method":"GET","url":"https://a.test/"},"response":{"status":200,"headers":[],"content":{"text":"x"}}},
 {"request":{"method":"GET","url":"https://a.test/c"},"response":{"status":304,"headers":[],"content":{}}},
 {"request":{"method":"GET","url":"https://a.test/v"},"response":{"status":206,"headers":[],"content":{"text":"x"}}}]}}`
	m, skipped, err = FromHAR(strings.NewReader(har), Options{Limit: 1 << 20})
	if err != nil || skipped != 2 || len(m.Entries) != 1 {
		t.Fatalf("FromHAR = %+v, %d, %v", m, skipped, err)
	}
}

func each(list []Captured) func(func(Captured) error) error {
	return func(add func(Captured) error) error {
		for _, c := range list {
			if err := add(c); err != nil {
				return err
			}
		}
		return nil
	}
}

// Recorded sources drop credential headers unless the upload keeps them.
func TestRecordedCredentialsDropped(t *testing.T) {
	headers := []Header{{"Set-Cookie", "sid=1"}, {"Content-Type", "text/html"}, {"WWW-Authenticate", "Basic"}, {"X-Api-Key", "k"}}
	list := []Captured{{Method: "GET", URL: "https://a.test/", Status: 200, Headers: headers, Body: "aGk="}}
	m, _, err := FromCaptured(each(list), Options{Limit: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Entries[0].Headers; len(got) != 2 || Get(got, "set-cookie") != "" || Get(got, "x-api-key") != "" || Get(got, "www-authenticate") == "" {
		t.Errorf("default headers = %+v", got)
	}
	m, _, err = FromCaptured(each(list), Options{Limit: 1 << 20, KeepCredentials: true})
	if err != nil || Get(m.Entries[0].Headers, "set-cookie") != "sid=1" {
		t.Errorf("keepCredentials headers = %+v, %v", m.Entries[0].Headers, err)
	}
	har := `{"log":{"entries":[{"request":{"method":"GET","url":"https://a.test/"},"response":{"status":200,"headers":[{"name":"Set-Cookie","value":"sid=1"}],"content":{"text":"x"}}}]}}`
	u, err := ParseUpload(strings.NewReader(har), Options{Limit: 1 << 20})
	if err != nil || Get(u.Map.Entries[0].Headers, "set-cookie") != "" {
		t.Errorf("HAR default = %+v, %v", u, err)
	}
	u, err = ParseUpload(strings.NewReader(`{"keepCredentials":true,"har":`+har+`}`), Options{Limit: 1 << 20})
	if err != nil || Get(u.Map.Entries[0].Headers, "set-cookie") != "sid=1" {
		t.Errorf("HAR keepCredentials = %+v, %v", u, err)
	}
}

// HAR imports store a keyed digest of request bodies, never a plain hash,
// and the matcher answers with the same key only.
func TestBodyHMAC(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	har := `{"log":{"entries":[{"request":{"method":"POST","url":"https://a.test/api","postData":{"text":"{\"q\":1}"}},"response":{"status":200,"headers":[],"content":{"text":"ok"}}}]}}`
	m, _, err := FromHAR(strings.NewReader(har), Options{Limit: 1 << 20, BodyKey: key})
	if err != nil {
		t.Fatal(err)
	}
	e := m.Entries[0]
	if e.BodySHA256 != "" || e.BodyHMAC != BodyDigest(key, []byte(`{"q":1}`)) {
		t.Fatalf("entry digests = %q, %q", e.BodySHA256, e.BodyHMAC)
	}
	raw, err := m.Archive()
	if err != nil || bytes.Contains(raw, []byte(sum(`{"q":1}`))) {
		t.Fatalf("archive holds the plain digest: %v", err)
	}
	back, err := ReadArchive(bytes.NewReader(raw), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := NewMatcher(back, key).Match("POST", "https://a.test/api", []byte(`{"q":1}`)); !ok {
		t.Error("keyed entry did not match")
	}
	if _, _, ok := NewMatcher(back, []byte("another key, another project....")).Match("POST", "https://a.test/api", []byte(`{"q":1}`)); ok {
		t.Error("keyed entry matched with another key")
	}
}

// A small gzip upload may not expand without bound.
func TestDirectoryGzipRatio(t *testing.T) {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	tw := tar.NewWriter(gz)
	man := SourceManifest{}
	zero := make([]byte, MaxBodyBytes)
	for i := range 6 {
		name := fmt.Sprintf("b%d", i)
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(zero)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(zero)
		man.Entries = append(man.Entries, SourceEntry{URL: "https://a.test/" + name, BodyFile: name})
	}
	raw, _ := json.Marshal(man)
	_ = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(raw)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(raw)
	_ = tw.Close()
	_ = gz.Close()
	_, err := FromDirectory(bytes.NewReader(buf.Bytes()), 64<<20)
	if err == nil || !strings.Contains(err.Error(), "expands more than") {
		t.Fatalf("a %d-byte gzip expanding to %d MiB: err = %v", buf.Len(), 6*MaxBodyBytes>>20, err)
	}
	// An ordinary compressed directory still loads.
	if _, err := FromDirectory(bytes.NewReader(gzipped(t, tarOf(t, map[string]string{"manifest.json": `{"entries":[{"url":"https://a.test/","bodyFile":"i.html"}]}`, "i.html": "<p>ok</p>"}))), 1<<20); err != nil {
		t.Fatal(err)
	}
}

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write(b)
	_ = gz.Close()
	return buf.Bytes()
}

// Uploads are parsed as they stream: errors name the problem, and only one
// source is accepted.
func TestParseUpload(t *testing.T) {
	u, err := ParseUpload(strings.NewReader(`{"name":"n","entries":[{"url":"https://a.test/","bodyText":"hi"}],"extra":{"x":[1,2]}}`), Options{Limit: 1 << 20})
	if err != nil || u.Name != "n" || u.Source != "manifest" || len(u.Map.Entries) != 1 {
		t.Fatalf("manifest upload = %+v, %v", u, err)
	}
	u, err = ParseUpload(strings.NewReader(`{"sessionId":"s","keepCredentials":true}`), Options{Limit: 1 << 20})
	if err != nil || u.SessionID != "s" || !u.KeepCredentials || u.Map != nil {
		t.Fatalf("session upload = %+v, %v", u, err)
	}
	for _, in := range []string{`[]`, `{"sessionId":"s","entries":[]}`, `{}`, `{"entries":{}}`, `{"entries":[{"url":"ftp://x"}]}`, `{"log":{"entries":[{"request":{"method":"GET","url":"https://a.test/"},"response":{"status":200,"content":{"text":"x"}}}]}`} {
		if _, err := ParseUpload(strings.NewReader(in), Options{Limit: 1 << 20}); err == nil {
			t.Errorf("%s accepted", in)
		} else if !errors.As(err, new(Error)) {
			t.Errorf("%s: %T %v is not a map error", in, err, err)
		}
	}
}

// A stored archive is read back whatever its compression ratio: a recorded
// body of repeated bytes compresses far past the upload cap. Uploads keep it.
func TestReadArchiveCompressible(t *testing.T) {
	body := strings.Repeat("a", 4<<20)
	m, err := FromManifest(SourceManifest{Entries: []SourceEntry{{URL: "https://shop.example/big", BodyText: &body}}}, nil, 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := m.Archive()
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw))*maxRatio >= int64(len(body)) {
		t.Fatalf("archive of %d bytes does not exceed the ratio cap", len(raw))
	}
	back, err := ReadArchive(bytes.NewReader(raw), 16<<20)
	if err != nil {
		t.Fatalf("stored archive refused: %v", err)
	}
	if len(back.Entries) != 1 {
		t.Fatalf("entries %d", len(back.Entries))
	}
	if _, err := FromDirectory(bytes.NewReader(raw), 16<<20); err == nil || !strings.Contains(err.Error(), "expands more than") {
		t.Fatalf("upload with the same ratio: %v", err)
	}
}
