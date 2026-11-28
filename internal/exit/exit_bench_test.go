// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"net"
	"testing"
)

// The cost the exit adds to a session's connection, against the same
// request made straight to the site: a new connection with its first
// response, and a request on a connection already open. Run with
// go test -run '^$' -bench Exit ./internal/exit/.
func BenchmarkExitConnect(b *testing.B) {
	h := newHarness(b)
	cfg := h.pair("p1", "home", nil)
	h.start(h.options(cfg))
	h.waitOnline(cfg.ExitID, true)
	b.Run("direct", func(b *testing.B) {
		for b.Loop() {
			c, err := net.Dial("tcp", h.fixture)
			if err != nil {
				b.Fatal(err)
			}
			get(b, c, "/")
			_ = c.Close()
		}
	})
	b.Run("exit", func(b *testing.B) {
		for b.Loop() {
			c, err := h.dial("s1", "tok1", "fixture.test:"+port(h.fixture))
			if err != nil {
				b.Fatal(err)
			}
			get(b, c, "/")
			_ = c.Close()
		}
	})
}

func BenchmarkExitRoundTrip(b *testing.B) {
	h := newHarness(b)
	cfg := h.pair("p1", "home", nil)
	h.start(h.options(cfg))
	h.waitOnline(cfg.ExitID, true)
	direct, err := net.Dial("tcp", h.fixture)
	if err != nil {
		b.Fatal(err)
	}
	defer direct.Close() //nolint:errcheck // bench
	via, err := h.dial("s1", "tok1", "fixture.test:"+port(h.fixture))
	if err != nil {
		b.Fatal(err)
	}
	defer via.Close() //nolint:errcheck // bench
	b.Run("direct", func(b *testing.B) {
		for b.Loop() {
			get(b, direct, "/")
		}
	})
	b.Run("exit", func(b *testing.B) {
		for b.Loop() {
			get(b, via, "/")
		}
	})
}

func port(addr string) string {
	_, p, _ := net.SplitHostPort(addr)
	return p
}
