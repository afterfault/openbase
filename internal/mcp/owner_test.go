// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/store"
)

// TestSessionOwners checks which sessions count as a client's own: those its
// key and client label started, or its key over REST, and sessions with no
// recorded creator.
func TestSessionOwners(t *testing.T) {
	const key, other = "0123456789abcdef", "fedcba9876543210"
	for _, c := range []struct {
		name string
		r    store.Session
		want bool
	}{
		{"this client", store.Session{CreatorKey: key, CreatorClient: "claude-code #ab12cd34"}, true},
		{"same key over REST", store.Session{CreatorKey: key}, true},
		{"no recorded creator", store.Session{}, true},
		{"another client, same key", store.Session{CreatorKey: key, CreatorClient: "cursor #99999999"}, false},
		{"same client name, another process", store.Session{CreatorKey: key, CreatorClient: "claude-code #00000000"}, false},
		{"another key", store.Session{CreatorKey: other, CreatorClient: "claude-code #ab12cd34"}, false},
		{"another key over REST", store.Session{CreatorKey: other}, false},
	} {
		if got := owns(c.r, key, "claude-code #ab12cd34"); got != c.want {
			t.Errorf("%s: owns = %v, want %v", c.name, got, c.want)
		}
	}
	err := notYours(store.Session{ID: "s1", CreatorKey: other, CreatorClient: "cursor #99999999"}, "session_use").Error()
	for _, want := range []string{"cursor #99999999", "API key fedcba98", "force=true", "session_use"} {
		if !strings.Contains(err, want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if strings.Contains(err, other) {
		t.Errorf("error %q shows the whole key id", err)
	}
	if got := ownerName(store.Session{CreatorKey: key}); got != "a REST client with API key 01234567" {
		t.Errorf("REST owner %q", got)
	}
}

func TestClientLabel(t *testing.T) {
	for in, want := range map[string]string{
		"  claude-code #ab12  ":  "claude-code #ab12",
		"evil\x1b[2Jname\n#1":    "evil[2Jname#1",
		strings.Repeat("x", 200): strings.Repeat("x", 80),
		"":                       "",
	} {
		if got := clientLabel(in); got != want {
			t.Errorf("clientLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestBridgeSendsLabel checks the bridge's transport sends the owner label,
// and none before the local client connects.
func TestBridgeSendsLabel(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get(ClientHeader)+"|"+r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	label := ""
	c := &http.Client{Transport: keyTransport{key: "k", label: func() string { return label }, base: http.DefaultTransport}}
	for _, l := range []string{"", "claude-code #ab12cd34"} {
		label = l
		res, err := c.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
	}
	if want := []string{"|Bearer k", "claude-code #ab12cd34|Bearer k"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("headers %q, want %q", got, want)
	}
}
