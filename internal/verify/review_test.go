// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

// Tests for the PR #34 review findings. They use only the package's API as it
// was at 5d9b1e1, so each one can be run against that commit and fails there.

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reviewSecret = "Qw7pass!word*R34(xyz)"

func reviewScrubber() *scrubber {
	s := &scrubber{}
	s.add(reviewSecret)
	return s
}

func realPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func consoleEvent(text string) event {
	p, _ := json.Marshal(map[string]any{"type": "error", "args": []map[string]any{{"value": text}}})
	return event{Method: "Runtime.consoleAPICalled", Params: p, SessionID: "p"}
}

// M3: console text was cut to 2000 bytes before masking, so a secret that
// straddled the cut kept its first characters.
func TestConsoleMaskedBeforeCut(t *testing.T) {
	x := &runner{s: reviewScrubber(), page: "p", reqs: map[string]request{}, loads: make(chan struct{}, 8)}
	for _, pad := range []int{1990, 1995, 1999, 1985} {
		x.onEvent(consoleEvent(strings.Repeat("a", pad) + reviewSecret))
	}
	// A multi-byte character at the cut must not be split.
	x.onEvent(consoleEvent(strings.Repeat("a", 1999) + "é" + reviewSecret))
	for i, c := range x.console {
		for n := 4; n <= len(reviewSecret); n++ {
			if strings.Contains(c.Text, reviewSecret[:n]) {
				t.Errorf("entry %d keeps the first %d characters of the secret", i, n)
				break
			}
		}
		if !strings.HasPrefix(c.Text, "aaa") || !json.Valid([]byte(mustJSON(c.Text))) || !utf8Valid(c.Text) {
			t.Errorf("entry %d: %q", i, c.Text[max(0, len(c.Text)-30):])
		}
	}
}

func mustJSON(s string) string { b, _ := json.Marshal(s); return string(b) }

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "�") == s }

// M4: --confirm-unscanned looked for known secrets in the raw bytes only, so
// a deflated zip (a Playwright trace) holding one was accepted.
func TestConfirmedArchivesAreOpened(t *testing.T) {
	s := reviewScrubber()
	body := []byte(strings.Repeat("{\"cookie\":\""+reviewSecret+"\"}", 50))
	zipOf := func(name string, data []byte) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
		_ = zw.Close()
		return buf.Bytes()
	}
	gz := func(data []byte) []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(data)
		_ = zw.Close()
		return buf.Bytes()
	}
	tarOf := func(name string, data []byte) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(data)
		_ = tw.Close()
		return buf.Bytes()
	}
	token := []byte("token ghp_" + strings.Repeat("Q", 36) + "\n")
	for name, data := range map[string][]byte{
		"trace.zip":             zipOf("trace/network.json", body),
		"nested.zip":            zipOf("inner.zip", zipOf("a.json", body)),
		"logs.tar.gz":           gz(tarOf("logs/net.json", gz(body))),
		"token.gz":              gz(token),
		"not-really.zip":        []byte("PK\x03\x04 not a zip the scan can open"),
		"trace.bz2":             append([]byte("BZh91AY&SY"), 0, 1, 2, 3),
		"trace.zst":             {0x28, 0xb5, 0x2f, 0xfd, 0, 1, 2},
		"trace.xz":              append([]byte("\xfd7zXZ\x00"), 1, 2, 3),
		"appended-to-blob.data": append([]byte{0, 1, 2, 3}, zipOf("a.json", body)...),
	} {
		t.Run(name, func(t *testing.T) {
			if bytes.Contains(data, []byte(reviewSecret)) {
				t.Fatal("the fixture is not compressed")
			}
			dir := t.TempDir()
			write(t, dir, name, data)
			_, err := scan(dir, s, true)
			var r *Refusal
			if !errors.As(err, &r) {
				t.Fatalf("accepted with --confirm-unscanned: %v", err)
			}
			if strings.Contains(err.Error(), reviewSecret) || strings.Contains(err.Error(), "ghp_") {
				t.Fatalf("the refusal quotes the secret: %v", err)
			}
		})
	}
	// A clean trace is still accepted once confirmed.
	dir := t.TempDir()
	write(t, dir, "trace.zip", zipOf("trace/network.json", []byte("{\"ok\":true}")))
	write(t, dir, "logs.tar.gz", gz(tarOf("a.txt", []byte("all good\n"))))
	if _, err := scan(dir, s, true); err != nil {
		t.Fatalf("a clean confirmed archive was refused: %v", err)
	}
}

// S2: a file that starts like a PNG skipped every check.
func TestMediaIsScannedToo(t *testing.T) {
	s := reviewScrubber()
	good := realPNG(t)
	for name, data := range map[string][]byte{
		"polyglot":       append([]byte("\x89PNG\r\n\x1a\n"), []byte("junk "+reviewSecret+" ghp_"+strings.Repeat("Q", 36)+" -----BEGIN RSA PRIVATE KEY-----")...),
		"known value":    append(append([]byte{}, good[:len(good)-12]...), append([]byte(reviewSecret), good[len(good)-12:]...)...),
		"after IEND":     append(append([]byte{}, good...), []byte("trailing bytes")...),
		"zip after IEND": append(append([]byte{}, good...), mustZip(t, reviewSecret)...),
		"base64 inside":  append(append([]byte{}, good...), []byte(base64.StdEncoding.EncodeToString([]byte(reviewSecret)))...),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "shot.png", data)
			if _, err := scan(dir, s, false); err == nil {
				t.Fatal("passed the scan")
			}
		})
	}
	dir := t.TempDir()
	write(t, dir, "shot.png", good)
	if _, err := scan(dir, s, false); err != nil {
		t.Fatalf("a real PNG was refused: %v", err)
	}
}

func mustZip(t *testing.T, v string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("x.json")
	_, _ = w.Write([]byte(strings.Repeat(v, 20)))
	_ = zw.Close()
	return buf.Bytes()
}

// S3: base64 forms of a known value, whole or inside a longer value (such as
// a Basic auth header), were not masked.
func TestBase64FormsMasked(t *testing.T) {
	s := reviewScrubber()
	for _, prefix := range []string{"", "q", "qa", "qa:", "qa@example.com:", "user:x"} {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
			form := enc.EncodeToString([]byte(prefix + reviewSecret + "!tail"))
			out := s.text("auth " + form)
			whole := enc.EncodeToString([]byte(reviewSecret))
			if strings.Contains(out, form) || strings.Contains(out, strings.TrimRight(whole, "=")[:12]) && prefix == "" {
				t.Errorf("prefix %q: %q kept", prefix, out)
			}
			if !s.knownIn("auth " + form) {
				t.Errorf("prefix %q: the scan would not see %q", prefix, form)
			}
		}
	}
	if got := s.text("plain words stay"); got != "plain words stay" {
		t.Errorf("ordinary text changed: %q", got)
	}
}

// S4: encoding/json matched keys case-insensitively, so a second key that
// differed only in case was accepted and one value silently won.
func TestParseKeysAreCaseSensitive(t *testing.T) {
	for _, doc := range []string{
		"name: x\nsteps:\n  - expect: {selector: body, text: Welcome, Text: \"\"}\n",
		"name: x\nsteps:\n  - expect: {text: Done, absent: true, ABSENT: false}\n",
		"name: x\nsteps:\n  - goto: /safe\n    GOTO: /other\n",
		"Name: x\nsteps:\n  - goto: /\n",
		"name: x\nfailOn: {consoleerrors: true}\nsteps:\n  - goto: /\n",
		"name: x\nsteps:\n  - fill: {Selector: \"#a\", value: b}\n",
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("accepted:\n%s", doc)
		}
	}
	if _, err := Parse([]byte("name: x\nfailOn: {consoleErrors: true}\nviewport: {width: 800, height: 600}\nsteps:\n  - fill: {selector: \"#a\", value: b}\n    timeout: 2s\n")); err != nil {
		t.Errorf("a valid file was refused: %v", err)
	}
}

var _ = os.ReadFile
var _ = filepath.Join
