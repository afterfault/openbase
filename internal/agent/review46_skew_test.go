// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// Review of PR #46, run against origin/main's agent: the control plane of
// PR #46 sends {"exit":"home"} in the egress config. An agent built before
// the PR (an older openbase/browser:dev image, or a warm sandbox started
// before an upgrade) decodes the config with json.Unmarshal, drops the
// unknown field and connects directly from the server's address.
func TestReview46OldAgentIgnoresExit(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "from the server's address")
	}))
	defer target.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))

	var eg contract.Egress
	if err := json.Unmarshal([]byte(`{"exit":"home","allow":["127.0.0.0/8"]}`), &eg); err != nil {
		t.Fatal(err)
	}
	e, err := newEgress(&eg)
	if err != nil {
		t.Fatal(err)
	}
	e.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	res, err := proxyClient(t, e).Get("http://site.example:" + port + "/")
	if err != nil {
		return // refused: fail closed
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode == http.StatusOK {
		t.Fatalf("a session configured with home exit \"home\" connected directly: %q", b)
	}
}
