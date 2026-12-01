// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
)

func TestRedact(t *testing.T) {
	in := json.RawMessage(`{"url":"https://example.com","password":"hunter2","fields":[{"selector":"#token","value":"x"},{"apiToken":"abc"}],"files":[{"name":"a.png","contentBase64":"AAAA"}],"n":3}`)
	var got map[string]any
	if err := json.Unmarshal(redact(in, nil), &got); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(got)
	for _, secret := range []string{"hunter2", "abc", "AAAA"} {
		if strings.Contains(s, secret) {
			t.Fatalf("redact kept %q: %s", secret, s)
		}
	}
	if got["url"] != "https://example.com" || got["n"] != float64(3) || got["password"] != "[7 chars]" {
		t.Fatalf("redact changed plain values: %v", got)
	}
	if redact(json.RawMessage("not json"), nil) != nil {
		t.Fatal("invalid input should give nil")
	}
	big := json.RawMessage(`{"items":[` + strings.Repeat(`"`+strings.Repeat("x", 400)+`",`, 40) + `"y"]}`)
	if out := redact(big, nil); len(out) > 8<<10 || !json.Valid(out) {
		t.Fatalf("large input: %d bytes, valid %v", len(out), json.Valid(out))
	}
}

// TestRedactTypedValues covers values typed into fields: every one is kept
// only as its length, and the typed secrets the browser flagged are masked
// wherever they appear.
func TestRedactTypedValues(t *testing.T) {
	cases := []struct {
		name, in string
		secrets  []string
		hidden   []string
		kept     []string
	}{
		{"fill value into a password input", `{"ref":"e7","value":"Sup3r-secret!"}`, []string{"Sup3r-secret!"}, []string{"Sup3r-secret!"}, []string{"e7"}},
		{"fill fields by secret-looking selector", `{"fields":[{"selector":"#email","value":"a@b.test"},{"selector":"input[name=pwd]","value":"hunter22"}]}`, nil, []string{"hunter22", "a@b.test"}, []string{"#email", "[8 chars]"}},
		{"type text into an OTP field", `{"selector":"#otp-code","text":"492817"}`, nil, []string{"492817"}, nil},
		{"type text the browser flagged", `{"ref":"e3","text":"correct horse"}`, []string{"correct horse"}, []string{"correct horse"}, nil},
		{"record_flow steps", `{"steps":[{"action":"fill","selector":"#user","value":"ada"},{"action":"fill","ref":"e9","value":"letmein99"},{"action":"type","selector":"#card-number","text":"4242424242424242"}]}`, []string{"letmein99"}, []string{"letmein99", "4242424242424242", "ada"}, []string{"#user", "[3 chars]"}},
		{"URL secrets in arguments", `{"url":"https://app.test/reset?token=abc123def&next=/home"}`, nil, []string{"abc123def"}, []string{"next=/home"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := string(redact(json.RawMessage(c.in), c.secrets))
			for _, h := range c.hidden {
				if strings.Contains(out, h) {
					t.Fatalf("kept %q: %s", h, out)
				}
			}
			for _, k := range c.kept {
				if !strings.Contains(out, k) {
					t.Fatalf("lost %q: %s", k, out)
				}
			}
		})
	}
}

// TestScrubOutput covers links with credentials in step output and errors.
func TestScrubOutput(t *testing.T) {
	in := strings.Join([]string{
		"live view: https://ob.test/live/s1?signingKey=eyJhbGciOi.secret.sig",
		"watch: https://ob.test/live/s2?live=1700000900.v.5eed5eed",
		"CDP connect URL: wss://ob.test/?signingKey=eyJhbGciOi.other.sig",
		"handoff: https://ob.test/handoff/h1?token=0123456789abcdef",
		"har: https://ob.test/v1/x/artifacts/a1?token=feedface&expires=1700000000",
		"grader: https://ob.test/v1/x/runs/r1/verdicts?token=c0ffee",
		"signed: https://bucket.s3.test/o?X-Amz-Signature=deadbeef&X-Amz-Credential=AKIAEXAMPLE",
		"typed: hunter22",
	}, "\n")
	out := scrub(in, []string{"hunter22"})
	for _, secret := range []string{"eyJhbGciOi", "5eed5eed", "0123456789abcdef", "feedface", "c0ffee", "deadbeef", "AKIAEXAMPLE", "hunter22"} {
		if strings.Contains(out, secret) {
			t.Fatalf("scrub kept %q:\n%s", secret, out)
		}
	}
	for _, kept := range []string{"https://ob.test/live/s1?", "/handoff/h1", "/v1/x/artifacts/a1", "expires=1700000000"} {
		if !strings.Contains(out, kept) {
			t.Fatalf("scrub lost %q:\n%s", kept, out)
		}
	}
}

func TestClip(t *testing.T) {
	if clip("short", 10) != "short" {
		t.Fatal("clip changed a short string")
	}
	s := clip(strings.Repeat("é", 10), 5) // 2-byte runes: never cut one in half
	if !utf8.ValidString(s) || !strings.HasSuffix(s, "…") {
		t.Fatalf("clip produced %q", s)
	}
}

func TestDescribe(t *testing.T) {
	cases := map[error]string{
		contract.ErrNotRunning:                       "session_create",
		fmt.Errorf("wrap: %w", contract.ErrNotFound): "sessions_list",
		context.DeadlineExceeded:                     "wait_for",
		errors.New("element e4 is not visible"):      "element e4 is not visible",
		fmt.Errorf("tab t1: %w", browser.ErrClosed):  "session_create",
	}
	for err, want := range cases {
		if got := describe(err); !strings.Contains(got, want) {
			t.Errorf("describe(%v) = %q, want it to mention %q", err, got, want)
		}
	}
}

func TestViewports(t *testing.T) {
	vs, err := viewports(nil, []string{"mobile", "desktop", "mobile"})
	if err != nil || len(vs) != 2 || vs[0].Name != "mobile" || vs[1].Width != 1440 {
		t.Fatalf("defaults: %v %v", vs, err)
	}
	if _, err := viewports([]string{"watch"}, nil); err == nil {
		t.Fatal("unknown viewport accepted")
	}
	if vs, err := viewports([]string{"800x600"}, nil); err != nil || vs[0].Height != 600 {
		t.Fatalf("custom: %v %v", vs, err)
	}
	if shotName("", "desktop") != "page@desktop" || shotName("home", "mobile") != "home@mobile" {
		t.Fatal("shot names")
	}
}

func TestFlowStepValidation(t *testing.T) {
	s := &Server{}
	for _, st := range []flowStep{{Action: "navigate"}, {Action: "click"}, {Action: "press"}, {Action: "teleport"}} {
		if err := s.flowStep(context.Background(), &call{}, nil, "", st); err == nil {
			t.Errorf("%+v accepted", st)
		}
	}
}

func TestProtocolVersions(t *testing.T) {
	for _, v := range protocolVersions {
		if v >= "2026-07-28" {
			t.Fatalf("%s is sessionless; the tools need per-connection state", v)
		}
	}
}
