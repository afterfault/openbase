// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package functions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

// frame encodes a result the way images/functions/runner.mjs does: base64
// chunks of 24 KiB of the value's UTF-8 JSON, then END.
func frame(t *testing.T, nonce string, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := 0; i < len(b); i += 24576 {
		lines = append(lines, nonce+" PART "+base64.StdEncoding.EncodeToString(b[i:min(i+24576, len(b))]))
	}
	return append(lines, nonce+" END RESULT")
}

// A large result of multi-byte characters, with chunk boundaries inside
// characters, arrives intact (it used to be split at 64 KiB and corrupted).
func TestOutputReassemblesLargeUnicodeResult(t *testing.T) {
	want := map[string]string{"text": strings.Repeat("字", 30000) + strings.Repeat("🙂", 20000) + "end"}
	o := &output{nonce: "n0", limit: maxResultBytes}
	for _, l := range frame(t, "n0", want) {
		if len(l) > 64<<10 {
			t.Fatalf("control line of %d bytes", len(l))
		}
		o.line([]byte(l), false)
	}
	if o.kind != "RESULT" || o.over || o.bad {
		t.Fatalf("kind %q over %v bad %v", o.kind, o.over, o.bad)
	}
	var got map[string]string
	if err := json.Unmarshal(o.value, &got); err != nil || got["text"] != want["text"] {
		t.Fatalf("result differs (err %v, %d bytes)", err, len(o.value))
	}
}

func TestOutputLimitsDecodedBytesAndRejectsBadChunks(t *testing.T) {
	o := &output{nonce: "n0", limit: 1000}
	for _, l := range frame(t, "n0", strings.Repeat("é", 600)) {
		o.line([]byte(l), false)
	}
	if !o.over {
		t.Fatal("a 1.2 KB result passed a 1000 byte limit")
	}
	o = &output{nonce: "n0", limit: 1000}
	o.line([]byte("n0 PART {not base64}"), false)
	if !o.bad {
		t.Fatal("a chunk that is not base64 was accepted")
	}
	// Lines without the nonce are logs, even when they imitate the framing.
	o = &output{nonce: "n0", limit: 1000}
	o.line([]byte("n1 END RESULT"), false)
	if o.kind != "" || len(o.take()) != 1 {
		t.Fatal("a foreign control line was obeyed")
	}
}

const pem = "-----BEGIN PRIVATE KEY-----\n" +
	"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj\n" +
	"MzEfYyjiWA4R4/M2bS1GB4t7NXp98C3SC6dVMvDuictGeurT8jNbvJZHtCSuYEvu\n" +
	"NMoSfm76oqFvAp8Gy0iz5sxjZmSnXyCdPEovGhLa0VzMaQ8s+CLOyS56YyCFGeJZ\n" +
	"qg==\n" +
	"-----END PRIVATE KEY-----\n"

func saKey(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"type": "service_account", "project_id": "demo-project-4411",
		"private_key_id": "5f0c1e8ab2d94c7781f3a6b0e2d4c9a1", "private_key": pem,
		"client_email": "runner@demo-project-4411.iam.gserviceaccount.com", "client_id": "104293857102938471029"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// logged runs lines through an output with the given secrets and returns
// what would be stored.
func logged(secrets []string, lines ...string) string {
	o := &output{nonce: "n0", red: newRedactor(secrets)}
	for _, l := range lines {
		for part := range strings.SplitSeq(l, "\n") {
			o.line([]byte(part), false)
		}
	}
	o.drain()
	return strings.Join(o.take(), "\n")
}

// assertHidden fails if any fragment of the secret, at least minPart long,
// survives in out: each line of a PEM body, each JSON field.
func assertHidden(t *testing.T, name, out string, fragments ...string) {
	t.Helper()
	for _, f := range fragments {
		if strings.Contains(out, f) {
			t.Errorf("%s: %q leaked in\n%s", name, f, out)
		}
	}
	if !strings.Contains(out, redacted) {
		t.Errorf("%s: nothing redacted in\n%s", name, out)
	}
}

func pemFragments() []string {
	var out []string
	for l := range strings.SplitSeq(strings.TrimSpace(pem), "\n") {
		if !strings.HasPrefix(l, "-----") {
			out = append(out, l)
		}
	}
	return out
}

func TestRedactsPEMInEveryForm(t *testing.T) {
	secrets := []string{pem}
	frags := pemFragments() // includes the short last line "qg=="
	escaped, _ := json.Marshal(pem)
	cases := map[string][]string{
		"printed whole":         {pem},
		"after a prefix":        {"key=" + pem + "done"},
		"line by line":          strings.Split(pem, "\n"),
		"JSON-escaped":          {"{\"key\":" + string(escaped) + "}"},
		"base64":                {"b64:" + base64.StdEncoding.EncodeToString([]byte(pem))},
		"base64 inside a blob":  {base64.StdEncoding.EncodeToString(append([]byte("xy"), pem+"tail"...))},
		"base64url, no padding": {base64.RawURLEncoding.EncodeToString([]byte(pem))},
		"URL-encoded":           {"https://x.example/?k=" + url.QueryEscape(pem)},
		"encodeURIComponent":    {"https://x.example/?k=" + uriComponent(pem)},
	}
	for name, lines := range cases {
		out := logged(secrets, lines...)
		switch name {
		case "base64", "base64 inside a blob", "base64url, no padding", "URL-encoded", "encodeURIComponent":
			if strings.Contains(out, base64.StdEncoding.EncodeToString([]byte(pem))[8:64]) ||
				strings.Contains(out, base64.RawURLEncoding.EncodeToString([]byte(pem))[8:64]) ||
				strings.Contains(out, url.QueryEscape(pem)[30:90]) || strings.Contains(out, uriComponent(pem)[30:90]) {
				t.Errorf("%s: encoded secret leaked in\n%s", name, out)
			}
			if !strings.Contains(out, redacted) {
				t.Errorf("%s: nothing redacted in\n%s", name, out)
			}
		default:
			assertHidden(t, name, out, frags...)
		}
	}
	// Lines around the secret survive.
	if out := logged(secrets, "before", pem, "after"); !strings.HasPrefix(out, "before\n") || !strings.HasSuffix(out, "\nafter") {
		t.Errorf("surrounding lines lost:\n%s", out)
	}
}

func TestRedactsServiceAccountJSON(t *testing.T) {
	sa := saKey(t)
	secrets := []string{sa}
	var doc map[string]string
	_ = json.Unmarshal([]byte(sa), &doc)
	frags := append(pemFragments(), doc["private_key_id"], doc["client_email"], doc["client_id"])
	quoted, _ := json.Marshal(sa)
	cases := map[string][]string{
		"whole":               {sa},
		"stringified twice":   {string(quoted)},
		"private key printed": {"key: " + doc["private_key"]},
		"one field":           {"using key " + doc["private_key_id"] + " for " + doc["client_email"]},
		"pretty printed":      {prettyJSON(t, sa)},
	}
	for name, lines := range cases {
		assertHidden(t, name, logged(secrets, lines...), frags...)
	}
}

func prettyJSON(t *testing.T, s string) string {
	t.Helper()
	var v any
	_ = json.Unmarshal([]byte(s), &v)
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRedactionLeavesShortAndUnrelatedTextAlone(t *testing.T) {
	r := newRedactor([]string{"abc", "hunter22"})
	if got := r.text("abc and hunter22"); got != "abc and "+redacted {
		t.Fatalf("text = %q", got)
	}
	// An error message gets the same treatment as logs.
	r = newRedactor([]string{pem})
	if got := r.text("Error: bad key " + pem); strings.Contains(got, "MIIEvQ") || strings.Contains(got, "qg==") {
		t.Fatalf("message leaked: %q", got)
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(2, 1, 2)
	first, second, third := l.reserve("a"), l.reserve("a"), l.reserve("a")
	if !first || !second || third {
		t.Fatal("project queue cap not applied")
	}
	if !l.reserve("b") {
		t.Fatal("another project's queue is separate")
	}
	ctx := context.Background()
	if err := l.acquire(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	// a's second run waits for a's first: the per-project cap is 1.
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := l.acquire(short, "a"); err == nil {
		t.Fatal("a second run of project a started past its cap")
	}
	if !l.reserve("a") {
		t.Fatal("a timed-out wait kept its queue place")
	}
	if err := l.acquire(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- l.acquire(ctx, "a") }()
	select {
	case err := <-done:
		t.Fatalf("started past the global cap (%v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	l.release("a")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
