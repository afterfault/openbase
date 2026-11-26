// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package resmap

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func sum(s string) string {
	d := sha256.Sum256([]byte(s))
	return hex.EncodeToString(d[:])
}

const testHAR = `{"log":{"version":"1.2","entries":[
 {"request":{"method":"GET","url":"https://example.test/#top"},
  "response":{"status":200,"headers":[{"name":"Content-Type","value":"text/html"},{"name":"Content-Encoding","value":"gzip"},{"name":"Content-Length","value":"999"}],
   "content":{"mimeType":"text/html","text":"<h1>hi</h1>"}}},
 {"request":{"method":"GET","url":"https://example.test/logo.png"},
  "response":{"status":200,"headers":[],"content":{"mimeType":"image/png","text":"iVBORw0KGgo=","encoding":"base64"}}},
 {"request":{"method":"POST","url":"https://example.test/api","postData":{"text":"{\"q\":1}"}},
  "response":{"status":200,"headers":[],"content":{"mimeType":"application/json","text":"{\"a\":1}"}}},
 {"request":{"method":"GET","url":"https://example.test/old"},
  "response":{"status":302,"headers":[],"redirectURL":"https://example.test/","content":{"text":""}}},
 {"request":{"method":"GET","url":"https://example.test/aborted"},"response":{"status":0,"headers":[],"content":{}}}
]}}`

func TestHARArchiveMatch(t *testing.T) {
	m, skipped, err := FromHAR(strings.NewReader(testHAR), Options{Limit: 1 << 20})
	if err != nil || skipped != 1 || len(m.Entries) != 4 {
		t.Fatalf("FromHAR = %v entries, %d skipped, %v", m, skipped, err)
	}
	raw, err := m.Archive()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ReadArchive(bytes.NewReader(raw), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	x := NewMatcher(back, nil)
	e, body, ok := x.Match("GET", "https://example.test/#other", nil)
	if !ok || string(body) != "<h1>hi</h1>" || e.Status != 200 {
		t.Fatalf("document = %v %q %v", e, body, ok)
	}
	if Get(e.Headers, "content-encoding") != "" || Get(e.Headers, "content-length") != "" {
		t.Fatalf("transfer headers kept: %v", e.Headers)
	}
	if _, body, ok := x.Match("GET", "https://example.test/logo.png", nil); !ok || !bytes.HasPrefix(body, []byte("\x89PNG")) {
		t.Fatalf("png = %q %v", body, ok)
	}
	if _, body, ok := x.Match("POST", "https://example.test/api", []byte(`{"q":1}`)); !ok || string(body) != `{"a":1}` {
		t.Fatalf("POST = %q %v", body, ok)
	}
	if _, _, ok := x.Match("POST", "https://example.test/api", []byte(`{"q":2}`)); ok {
		t.Fatal("POST with another body matched")
	}
	if _, _, ok := x.Match("GET", "https://example.test/api", nil); ok {
		t.Fatal("GET matched a POST entry")
	}
	if e, _, ok := x.Match("GET", "https://example.test/old", nil); !ok || e.Status != 302 || Get(e.Headers, "location") != "https://example.test/" {
		t.Fatalf("redirect = %v %v", e, ok)
	}
	if _, _, ok := x.Match("GET", "https://example.test/missing", nil); ok {
		t.Fatal("unmapped URL matched")
	}
}

func TestMatcherSequenceAndPatterns(t *testing.T) {
	b := newBuilder(1 << 20)
	for _, s := range []string{"one", "two"} {
		if err := b.add(Entry{URL: "https://x.test/poll"}, []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.add(Entry{Method: "*", URL: "*://cdn.test/*.js", Pattern: true}, []byte("js")); err != nil {
		t.Fatal(err)
	}
	if err := b.add(Entry{URL: "https://cdn.test/app.js"}, []byte("exact")); err != nil {
		t.Fatal(err)
	}
	x := NewMatcher(&b.m, nil)
	var got []string
	for range 3 {
		_, body, _ := x.Match("GET", "https://x.test/poll", nil)
		got = append(got, string(body))
	}
	if strings.Join(got, ",") != "one,two,two" {
		t.Fatalf("sequence = %v", got)
	}
	if _, body, _ := x.Match("GET", "https://cdn.test/app.js", nil); string(body) != "exact" {
		t.Fatalf("exact did not win: %q", body)
	}
	if _, body, ok := x.Match("HEAD", "http://cdn.test/lib/v1.js", nil); !ok || string(body) != "js" {
		t.Fatalf("pattern = %q %v", body, ok)
	}
	if _, _, ok := x.Match("GET", "https://cdn.test/lib/v1.js?x=1", nil); ok {
		t.Fatal("pattern without a trailing * matched a query")
	}
	for pattern, s := range map[string]string{"a*c": "abbc", "*": "", "a*b*c": "aXbYc", "https://h/*": "https://h/"} {
		if !Glob(pattern, s) {
			t.Errorf("Glob(%q, %q) = false", pattern, s)
		}
	}
	for pattern, s := range map[string]string{"a*c": "abcd", "a*b*c": "acb", "https://h/x": "https://h/xy"} {
		if Glob(pattern, s) {
			t.Errorf("Glob(%q, %q) = true", pattern, s)
		}
	}
}

func TestEntryValidation(t *testing.T) {
	for name, e := range map[string]Entry{
		"credentials":     {URL: "https://u:p@x.test/"},
		"scheme":          {URL: "ftp://x.test/"},
		"relative":        {URL: "/index.html"},
		"status":          {URL: "https://x.test/", Status: 700},
		"redirect":        {URL: "https://x.test/", Status: 301},
		"method":          {URL: "https://x.test/", Method: "G ET"},
		"digest":          {URL: "https://x.test/", BodySHA256: "abc"},
		"header":          {URL: "https://x.test/", Headers: []Header{{"X-A", "a\r\nb"}}},
		"patternFragment": {URL: "https://x.test/*#a", Pattern: true},
	} {
		if err := newBuilder(1<<20).add(e, nil); err == nil {
			t.Errorf("%s: accepted %+v", name, e)
		} else if !errors.As(err, new(Error)) {
			t.Errorf("%s: %v is not a resmap.Error", name, err)
		}
	}
	b := newBuilder(10)
	if err := b.add(Entry{URL: "https://x.test/"}, []byte("more than ten bytes")); err == nil {
		t.Error("map over its byte limit accepted")
	}
}

func TestSafePath(t *testing.T) {
	for _, ok := range []string{"manifest.json", "bodies/a.html", "a/./b"} {
		if _, err := SafePath(ok); err != nil {
			t.Errorf("SafePath(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "../x", "a/../../x", "/etc/passwd", "C:x", "a\\b", "a\x00b", "..", "a/\nb"} {
		if _, err := SafePath(bad); err == nil {
			t.Errorf("SafePath(%q) accepted", bad)
		}
	}
}

func tarOf(t *testing.T, files map[string]string, extra ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(data))
	}
	for _, h := range extra {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	return buf.Bytes()
}

func TestFromDirectory(t *testing.T) {
	man, _ := json.Marshal(SourceManifest{Entries: []SourceEntry{
		{URL: "https://site.test/", BodyFile: "index.html"},
		{URL: "https://site.test/data", Method: "POST", BodySHA256: sum("x"), Status: 201, ContentType: "application/json", BodyFile: "bodies/data.json"},
	}})
	m, err := FromDirectory(bytes.NewReader(tarOf(t, map[string]string{"manifest.json": string(man), "index.html": "<p>ok</p>", "bodies/data.json": "{}"})), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Entries) != 2 || Get(m.Entries[0].Headers, "content-type") != "text/html; charset=utf-8" || m.Entries[1].Status != 201 {
		t.Fatalf("entries = %+v", m.Entries)
	}
	escape, _ := json.Marshal(SourceManifest{Entries: []SourceEntry{{URL: "https://site.test/", BodyFile: "../secret"}}})
	if _, err := FromDirectory(bytes.NewReader(tarOf(t, map[string]string{"manifest.json": string(escape)})), 1<<20); err == nil {
		t.Error("bodyFile outside the directory accepted")
	}
	if _, err := FromDirectory(bytes.NewReader(tarOf(t, map[string]string{"manifest.json": string(man), "../evil": "x"})), 1<<20); err == nil {
		t.Error("archive member outside the directory accepted")
	}
	link := &tar.Header{Name: "index.html", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink}
	if _, err := FromDirectory(bytes.NewReader(tarOf(t, map[string]string{"manifest.json": string(man)}, link)), 1<<20); err == nil {
		t.Error("symlink accepted")
	}
	if _, err := ReadArchive(bytes.NewReader(tarOf(t, map[string]string{"x": "y"})), 1<<20); err == nil {
		t.Error("archive without manifest accepted")
	}
}

func TestFromCaptured(t *testing.T) {
	list := []Captured{
		{Method: "GET", URL: "https://a.test/", Status: 200, Body: "aGk="},
		{Method: "GET", URL: "https://a.test/big", Status: 200, Truncated: true},
		{Method: "GET", URL: "https://a.test/r", Status: 302, Headers: []Header{{"Location", "/"}}},
	}
	m, skipped, err := FromCaptured(func(add func(Captured) error) error {
		for _, c := range list {
			if err := add(c); err != nil {
				return err
			}
		}
		return nil
	}, Options{Limit: 1 << 20})
	if err != nil || skipped != 1 || len(m.Entries) != 2 {
		t.Fatalf("FromCaptured = %v, %d, %v", m, skipped, err)
	}
	if _, body, ok := NewMatcher(m, nil).Match("GET", "https://a.test/", nil); !ok || string(body) != "hi" {
		t.Fatalf("captured body = %q %v", body, ok)
	}
}
