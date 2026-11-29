// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

// eventSchema loads spec/events/<type>.schema.json.
func eventSchema(t *testing.T, typ string) *jsonschema.Resolved {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "spec", "events", typ+".schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s: %v", typ, err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("%s: %v", typ, err)
	}
	return rs
}

func TestEveryEventTypeHasASchema(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "spec", "events", "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var have []string
	for _, f := range files {
		have = append(have, strings.TrimSuffix(filepath.Base(f), ".schema.json"))
	}
	want := slices.Clone(EventTypes)
	slices.Sort(want)
	slices.Sort(have)
	if !slices.Equal(have, want) {
		t.Fatalf("schemas %v, event types %v", have, want)
	}
	for _, typ := range EventTypes {
		eventSchema(t, typ)
	}
}

func TestEventSchemaChecksTheEnvelope(t *testing.T) {
	rs := eventSchema(t, EventPointer)
	ok := map[string]any{"v": 1, "seq": 3, "type": "pointer", "time": "2026-11-30T10:00:00Z", "sessionId": "s",
		"data": map[string]any{"tab": "t1", "action": "click", "x": 10.5, "y": 20}}
	if err := rs.Validate(ok); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(m map[string]any){
		"version":  func(m map[string]any) { m["v"] = 2 },
		"type":     func(m map[string]any) { m["type"] = "navigation" },
		"seq":      func(m map[string]any) { m["seq"] = 0 },
		"action":   func(m map[string]any) { m["data"].(map[string]any)["action"] = "teleport" },
		"no data":  func(m map[string]any) { delete(m, "data") },
		"no x":     func(m map[string]any) { delete(m["data"].(map[string]any), "x") },
		"stranger": func(m map[string]any) { m["extra"] = true },
	} {
		raw, _ := json.Marshal(ok)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		change(m)
		if rs.Validate(m) == nil {
			t.Errorf("%s: an invalid event validated", name)
		}
	}
}

func TestResumeFrom(t *testing.T) {
	r := httptest.NewRequest("GET", "/v1/x/sessions/x/events?after=4", nil)
	if n, err := resumeFrom(r); err != nil || n != 4 {
		t.Fatalf("after: %d %v", n, err)
	}
	r.Header.Set("Last-Event-ID", "9")
	if n, err := resumeFrom(r); err != nil || n != 9 {
		t.Fatalf("Last-Event-ID wins: %d %v", n, err)
	}
	for _, bad := range []string{"-1", "x", "1.5"} {
		r := httptest.NewRequest("GET", "/e?after="+bad, nil)
		if _, err := resumeFrom(r); err == nil {
			t.Errorf("after=%s accepted", bad)
		}
	}
	if n, err := resumeFrom(httptest.NewRequest("GET", "/e", nil)); err != nil || n != 0 {
		t.Fatalf("default: %d %v", n, err)
	}
}

func TestReadControl(t *testing.T) {
	for body, ok := range map[string]bool{
		`{"holder":"human","by":"Ana"}`:  true,
		`{"holder":"agent"}`:             true,
		`{"holder":"robot"}`:             false,
		`{}`:                             false,
		``:                               false,
		`{"holder":"human","by":"a\nb"}`: false,
		`{"holder":"human","by":"` + strings.Repeat("x", 65) + `"}`: false,
	} {
		_, err := readControl(httptest.NewRequest("POST", "/c", strings.NewReader(body)))
		if (err == nil) != ok {
			t.Errorf("%q: err %v", body, err)
		}
	}
}

func TestTerminalEvents(t *testing.T) {
	if !terminal(EventEnded, false) || terminal(EventEnded, true) || !terminal(EventAccountDone, true) || terminal(EventStepFinished, false) {
		t.Fatal("terminal events")
	}
}

func TestEmbedTokenScopes(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://ob.test", SecretKey: "secret-key-value"}, signer: auth.NewSigner("secret-key-value")}
	rec := store.Session{ID: "7f9c1b3e-0000-4000-8000-000000000001", LinkEpoch: 3, Status: store.Running}
	for _, control := range []bool{false, true} {
		l := a.Embed(rec, control, 5*time.Minute)
		scope := map[bool]string{false: "view", true: "control"}[control]
		if l.Scope != scope || l.SessionID != rec.ID {
			t.Fatalf("links %+v", l)
		}
		got, ok := a.signer.VerifyLive(rec.ID, l.Token, rec.LinkEpoch, time.Now())
		if !ok || got != control {
			t.Fatalf("%s token: ok %v control %v", scope, ok, got)
		}
		// Revoking links bumps the epoch, which retires every token.
		if _, ok := a.signer.VerifyLive(rec.ID, l.Token, rec.LinkEpoch+1, time.Now()); ok {
			t.Fatal("a token outlived its epoch")
		}
		if _, ok := a.signer.VerifyLive(rec.ID, l.Token, rec.LinkEpoch, time.Now().Add(6*time.Minute)); ok {
			t.Fatal("a token outlived its ttl")
		}
		raw, _ := json.Marshal(l)
		for _, leak := range []string{"secret-key-value", "signingKey", "connect", "cdp", "devtools"} {
			if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(leak)) {
				t.Fatalf("embed links carry %q: %s", leak, raw)
			}
		}
		for _, u := range []string{l.ViewerURL, l.EventsURL, l.EventsWSURL} {
			if _, err := url.Parse(u); err != nil || !strings.Contains(u, rec.ID) {
				t.Fatalf("link %q", u)
			}
		}
		if !strings.HasPrefix(l.EventsWSURL, "wss://ob.test/v1/x/sessions/"+rec.ID+"/events/ws?token=") {
			t.Fatalf("ws link %q", l.EventsWSURL)
		}
	}
}
