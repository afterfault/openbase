// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbedToken(t *testing.T) {
	var got struct {
		path, key string
		body      map[string]any
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.key = r.Method+" "+r.URL.Path, r.Header.Get("X-BB-API-Key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got.body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"sessionId":"s1","scope":"control","token":"tok","viewerUrl":"https://ob/live/s1?live=tok","eventsUrl":"https://ob/v1/x/sessions/s1/events?token=tok","expiresAt":"2026-01-01T00:00:00Z"}`)
	}))
	defer srv.Close()
	t.Setenv("OPENBASE_URL", srv.URL)
	t.Setenv("OPENBASE_API_KEY", "ob_test_key_0123456789")
	var out bytes.Buffer
	if err := run(t.Context(), []string{"embed", "token", "s1", "--control", "--ttl", "10m"}, &out); err != nil {
		t.Fatal(err)
	}
	if got.path != "POST /v1/x/sessions/s1/embed-tokens" || got.key != "ob_test_key_0123456789" || got.body["scope"] != "control" || got.body["ttlSeconds"] != float64(600) {
		t.Fatalf("request %+v", got)
	}
	if s := out.String(); !strings.Contains(s, "Viewer:  https://ob/live/s1?live=tok") || !strings.Contains(s, "Scope:   control") {
		t.Fatalf("output %s", s)
	}
	out.Reset()
	if err := run(t.Context(), []string{"embed", "token", "s1", "--json"}, &out); err != nil || got.body["scope"] != "view" || got.body["ttlSeconds"] != float64(900) || !json.Valid(out.Bytes()) {
		t.Fatalf("default token: %v %+v %s", err, got.body, out.String())
	}
	for _, args := range [][]string{{"embed"}, {"embed", "token"}, {"embed", "token", "--control"}, {"embed", "list", "s1"}, {"embed", "token", "s1", "--ttl", "5s"}, {"embed", "token", "s1", "--ttl", "48h"}, {"embed", "token", "s1", "extra"}} {
		if err := run(t.Context(), args, &out); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
}
