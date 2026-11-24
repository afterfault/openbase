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
	if err := json.Unmarshal(redact(in), &got); err != nil {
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
	if redact(json.RawMessage("not json")) != nil {
		t.Fatal("invalid input should give nil")
	}
	big := json.RawMessage(`{"items":[` + strings.Repeat(`"`+strings.Repeat("x", 400)+`",`, 40) + `"y"]}`)
	if out := redact(big); len(out) > 8<<10 || !json.Valid(out) {
		t.Fatalf("large input: %d bytes, valid %v", len(out), json.Valid(out))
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
		if err := s.flowStep(context.Background(), nil, "", st); err == nil {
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
