// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/demo"
)

func TestDemo(t *testing.T) {
	f := newStack(t)
	t.Setenv("OPENBASE_API_KEY", f.key)
	t.Setenv("OPENBASE_URL", f.base)
	ids := []string{"server", "session", "cdp", "navigate", "act", "read", "close"}

	t.Run("json", func(t *testing.T) {
		var out bytes.Buffer
		if err := run(t.Context(), []string{"demo", "--json"}, &out); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		var r demo.Report
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatalf("%v in %s", err, out.String())
		}
		if strings.Contains(out.String(), f.key) || strings.Contains(out.String(), "signingKey") {
			t.Fatal("the report contains a credential")
		}
		var got []string
		var sum float64
		for _, s := range r.Steps {
			got = append(got, s.ID)
			sum += s.DurationMS
			if !s.OK || s.DurationMS <= 0 || s.Title == "" || s.Error != "" {
				t.Errorf("step %+v", s)
			}
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("steps %v, want %v", got, ids)
		}
		if !r.OK || r.Server != f.base || r.SessionID == "" || !strings.Contains(r.Browser, "Chrome") || r.Host.CPUs < 1 {
			t.Fatalf("report %s", out.String())
		}
		if r.BrowserReadyMS <= 0 || r.BrowserReadyMS > r.TotalMS || r.TotalMS < sum {
			t.Fatalf("totals: ready %.1f ms, total %.1f ms, steps %.1f ms", r.BrowserReadyMS, r.TotalMS, sum)
		}
		var s struct{ Status string }
		f.json(t.Context(), "GET", "/v1/sessions/"+r.SessionID, f.key, "").expect(t, 200, &s)
		if s.Status != "COMPLETED" {
			t.Fatalf("session left %s", s.Status)
		}
	})

	t.Run("plain", func(t *testing.T) {
		var out bytes.Buffer
		if err := run(t.Context(), []string{"demo"}, &out); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		if len(lines) != len(ids)+1 || strings.Contains(out.String(), "\r") || strings.Contains(out.String(), "\x1b") {
			t.Fatalf("output %q", out.String())
		}
		for _, l := range lines[:len(ids)] {
			if !strings.HasPrefix(l, "[  OK  ] ") || !strings.HasSuffix(l, ")") {
				t.Errorf("line %q", l)
			}
		}
		if !strings.HasPrefix(lines[len(ids)], "Browser ready in ") {
			t.Errorf("summary %q", lines[len(ids)])
		}
	})

	t.Run("unreachable server fails cleanly", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		t.Setenv("OPENBASE_URL", "http://"+addr)
		var out bytes.Buffer
		err = run(t.Context(), []string{"demo"}, &out)
		if !errors.Is(err, errReported) {
			t.Fatalf("error %v", err)
		}
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "[ FAIL ] Reaching OpenBase at http://"+addr+": ") ||
			!strings.Contains(lines[0], "openbase up") || !strings.HasPrefix(lines[1], "Failed after ") {
			t.Fatalf("output %q", out.String())
		}
		out.Reset()
		if err = run(t.Context(), []string{"demo", "--json"}, &out); !errors.Is(err, errReported) {
			t.Fatalf("error %v", err)
		}
		var r demo.Report
		if err = json.Unmarshal(out.Bytes(), &r); err != nil || r.OK || len(r.Steps) != 1 || r.Steps[0].OK || r.Steps[0].Error == "" || r.BrowserReadyMS != 0 {
			t.Fatalf("report %v %s", err, out.String())
		}
	})
}
