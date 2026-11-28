// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package botauthtest runs the independent Web Bot Auth verifier
// (scripts/botauth-verify: Cloudflare's web-bot-auth and http-message-sig
// packages under bun) from Go tests.
package botauthtest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// Message is a captured HTTP message: a request, or the directory response
// with the URL it was fetched from.
type Message struct {
	Method  string      `json:"method,omitempty"`
	URL     string      `json:"url"`
	Status  int         `json:"status,omitempty"`
	Headers [][2]string `json:"headers"`
	Body    string      `json:"body,omitempty"`
}

// Input is what the verifier checks: the directory, then each request
// against the directory's keys. Now, ClockSkew and MaxAge are seconds; zero
// Now is the verifier's clock.
type Input struct {
	Directory Message   `json:"directory"`
	Requests  []Message `json:"requests"`
	Now       int64     `json:"now,omitempty"`
	ClockSkew int64     `json:"clockSkew,omitempty"`
	MaxAge    int64     `json:"maxAge,omitempty"`
}

// Result is the verifier's verdict.
type Result struct {
	Directory struct {
		OK     bool     `json:"ok"`
		Keys   []string `json:"keys"`
		Signed []string `json:"signed"`
		Errors []string `json:"errors"`
	} `json:"directory"`
	Requests []Verdict `json:"requests"`
}

// Verdict is one request's result. Signed is false for a request without a
// signature; OK is true only for one that verified.
type Verdict struct {
	OK      bool            `json:"ok"`
	Signed  bool            `json:"signed"`
	KeyID   string          `json:"keyid"`
	Error   string          `json:"error"`
	Created float64         `json:"created"`
	Expires float64         `json:"expires"`
	Nonce   string          `json:"nonce"`
	Agent   json.RawMessage `json:"agent"`
}

var install sync.Once

// Dir is the verifier's directory in the repository.
func Dir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "scripts", "botauth-verify")
}

// Verify runs the verifier on in.
func Verify(t testing.TB, in Input) Result {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal("the Web Bot Auth verifier needs bun on PATH")
	}
	dir := Dir()
	install.Do(func() {
		if _, err := os.Stat(filepath.Join(dir, "node_modules", "web-bot-auth")); err == nil {
			return
		}
		cmd := exec.CommandContext(t.Context(), bun, "install", "--frozen-lockfile") // #nosec G204 -- fixed arguments.
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bun install for the verifier: %v: %s", err, out)
		}
	})
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bun, "run", "verify.ts") // #nosec G204 -- fixed arguments.
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(raw)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("verifier: %v: %s", err, stderr.String())
	}
	var r Result
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("verifier output %q: %v", out, err)
	}
	if len(r.Requests) != len(in.Requests) {
		t.Fatalf("verifier returned %d verdicts for %d requests", len(r.Requests), len(in.Requests))
	}
	return r
}
