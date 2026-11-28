// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wsrelay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// echoServer answers every message with the same bytes, standing in for Chromium.
func echoServer(tb testing.TB) string {
	tb.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow() //nolint:errcheck // test teardown
		c.SetReadLimit(ReadLimit)
		for {
			kind, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), kind, data); err != nil {
				return
			}
		}
	}))
	tb.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// relayServer accepts a client and relays it to upstream with Copy in both
// directions, the way the gateway and the session agent do.
func relayServer(tb testing.TB, upstream string, observe func() Tap) string {
	tb.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up, err := Dial(r.Context(), upstream, "", nil)
		if err != nil {
			return
		}
		defer up.CloseNow() //nolint:errcheck // test teardown
		client, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		client.SetReadLimit(ReadLimit)
		defer client.CloseNow() //nolint:errcheck // test teardown
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		done := make(chan struct{}, 2)
		go func() { _, _ = Copy(ctx, up, client, nil, observe); cancel(); done <- struct{}{} }()
		go func() { _, _ = Copy(ctx, client, up, nil, observe); cancel(); done <- struct{}{} }()
		<-done
		<-done
	}))
	tb.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

type countTap struct{ n int }

func (t *countTap) Write(p []byte) (int, error) { t.n += len(p); return len(p), nil }
func (t *countTap) Finish()                     {}
func (t *countTap) Abort()                      {}

func roundTrips(b *testing.B, endpoint string, msg []byte) {
	ctx := context.Background()
	c, err := Dial(ctx, endpoint, "", nil)
	if err != nil {
		b.Fatal(err)
	}
	defer c.CloseNow() //nolint:errcheck // test teardown
	b.SetBytes(int64(len(msg)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
			b.Fatal(err)
		}
		if _, _, err := c.Read(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

// evaluate is a typical small CDP command.
var evaluate = []byte(`{"id":17,"method":"Runtime.evaluate","params":{"expression":"1+1","returnByValue":true},"sessionId":"6F2B5A6C1D0E4F3A9B8C7D6E5F4A3B2C"}`)

// BenchmarkRoundTrip compares a direct connection with one and two relay hops
// (gateway, then session agent). The difference is the relay overhead per command.
func BenchmarkRoundTrip(b *testing.B) {
	echo := echoServer(b)
	tap := func() Tap { return &countTap{} }
	for _, size := range []int{len(evaluate), 64 << 10, 1 << 20} {
		msg := evaluate
		if size != len(evaluate) {
			msg = []byte(`{"id":1,"result":"` + strings.Repeat("x", size) + `"}`)
		}
		name := map[int]string{len(evaluate): "small", 64 << 10: "64KiB", 1 << 20: "1MiB"}[size]
		b.Run(name+"/direct", func(b *testing.B) { roundTrips(b, echo, msg) })
		b.Run(name+"/one-hop", func(b *testing.B) { roundTrips(b, relayServer(b, echo, nil), msg) })
		b.Run(name+"/two-hops-tapped", func(b *testing.B) {
			roundTrips(b, relayServer(b, relayServer(b, echo, nil), tap), msg)
		})
	}
}
