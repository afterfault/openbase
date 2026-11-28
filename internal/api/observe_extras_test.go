// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func TestObserveParams(t *testing.T) {
	for body, want := range map[string]string{
		`{}`: "",
		`{"wireTiming":true,"statsTimeline":true}`:         "",
		`{"resourceMap":{"mode":"record"}}`:                "",
		`{"resourceMap":{"id":"m1","mode":"strict"}}`:      "",
		`{"resourceMap":{"id":"m1","mode":"passthrough"}}`: "",
		`{"resourceMap":{"id":"m1","mode":"record"}}`:      "record mode takes no id",
		`{"resourceMap":{"mode":"strict"}}`:                "id is required",
		`{"resourceMap":{"id":"m1","mode":"replay"}}`:      "mode must be",
		`{"resourceMap":{"id":"m1"}}`:                      "mode must be",
	} {
		var b settings
		if err := json.Unmarshal([]byte(body), &b); err != nil {
			t.Fatal(err)
		}
		o, err := observeParams(b)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", body, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: error %v, want %q", body, err, want)
		case want == "" && b.ResourceMap != nil && o.ResourceMapMode != b.ResourceMap.Mode:
			t.Errorf("%s: mode %q", body, o.ResourceMapMode)
		}
	}
}

func TestSanitizeCrash(t *testing.T) {
	methods := []string{"Page.navigate", "https://x.test/?token=secret", "Runtime.evaluate", "{\"a\":1}", "DOM.getDocument"}
	for range 60 {
		methods = append(methods, "Network.enable")
	}
	c := contract.CrashContext{Kind: "renderer", Status: strings.Repeat("s", 100), LastMethods: methods, MemoryBytes: -5, At: time.Now().Add(time.Hour)}
	if err := sanitizeCrash(&c); err != nil {
		t.Fatal(err)
	}
	if len(c.LastMethods) != 50 || len(c.Status) > 40 || c.MemoryBytes != 0 || c.At.After(time.Now().Add(time.Minute)) {
		t.Fatalf("sanitized = %+v", c)
	}
	c = contract.CrashContext{Kind: "renderer", LastMethods: methods[:5]}
	if err := sanitizeCrash(&c); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.LastMethods, ",") != "Page.navigate,Runtime.evaluate,DOM.getDocument" {
		t.Fatalf("methods = %v", c.LastMethods)
	}
	if err := sanitizeCrash(&contract.CrashContext{Kind: "sandbox"}); err == nil {
		t.Fatal("agent may not file a sandbox report")
	}
}

// TestParseMapEvent reads the line format the agent writes (internal/agent
// pinned.event), with "at" in Unix milliseconds.
func TestParseMapEvent(t *testing.T) {
	e, ok := parseMapEvent([]byte(`{"at":1795644091348,"outcome":"miss","method":"GET","url":"http://example.test/missing","resourceType":"Document"}`))
	if !ok || e.Outcome != "miss" || e.URL != "http://example.test/missing" || e.ResourceType != "Document" || e.At.UnixMilli() != 1795644091348 {
		t.Fatalf("parsed %+v %v", e, ok)
	}
	if _, ok := parseMapEvent([]byte(`{"at":"x"}`)); ok {
		t.Fatal("a malformed line parsed")
	}
}
