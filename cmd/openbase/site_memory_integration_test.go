//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestSiteMemory: pages one agent reached are offered to another agent of
// the same project when it lands on a missing page of that site, nearest to
// what it asked for first, and to no other project.
func TestSiteMemory(t *testing.T) {
	network := "openbase-sitemem-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=sitemem", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]string{"/news/public-relations": "Press releases", "/about": "About us", "/": "Home"}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		title, ok := pages[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<title>Not found</title><h1>Page not found</h1>"))
			return
		}
		_, _ = w.Write([]byte("<title>" + title + "</title><h1>" + title + "</h1>"))
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	site := "http://" + ln.Addr().String()
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)

	first := connectHTTP(t, f, f.key)
	for _, p := range []string{"/", "/about", "/news/public-relations?ref=home"} {
		first.call("navigate", map[string]any{"url": site + p})
	}
	second := connectHTTP(t, f, f.key)
	deadline := time.Now().Add(15 * time.Second)
	var out string
	for {
		out, _ = second.call("navigate", map[string]any{"url": site + "/press-release"})
		if strings.Contains(out, "that this project's agents reached") || time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	want := "pages on " + ln.Addr().String() + " that this project's agents reached:\n- " + site + "/news/public-relations \"Press releases\""
	if !strings.Contains(out, want) {
		t.Fatalf("a missing page did not offer the press page first:\n%s", out)
	}
	if strings.Contains(out, "ref=home") {
		t.Fatalf("a query string was remembered: %s", out)
	}
	other := connectHTTP(t, f, f.otherKey)
	if out, _ := other.call("navigate", map[string]any{"url": site + "/press-release"}); strings.Contains(out, "agents reached") {
		t.Fatalf("another project saw this project's pages:\n%s", out)
	}
}
