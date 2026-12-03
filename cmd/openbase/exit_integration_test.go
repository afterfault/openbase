// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/exit"
	"github.com/afterfault/openbase/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A real session whose browser goes out through a home exit: the site sees
// the exit machine's address, never the server's, and when the exit stops
// the session's traffic stops with it.
func TestHomeExit(t *testing.T) {
	f := newStack(t)
	ctx := t.Context()

	// The site: on 127.0.0.3, answering with the address it was reached from.
	ln, err := net.Listen("tcp", "127.0.0.3:0")
	if err != nil {
		t.Skipf("no 127.0.0.3: %v", err)
	}
	var hits atomic.Int64
	site := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<title>seen</title><p id=from>"+host+"</p>")
	})}
	go site.Serve(ln) //nolint:errcheck // closed below
	t.Cleanup(func() { _ = site.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(port)

	// Create and pair the exit through the public API.
	var created exit.Created
	f.json(ctx, "POST", "/v1/x/exits", f.key, `{"name":"home"}`).expect(t, 201, &created)
	if created.PairingCode == "" {
		t.Fatal("no pairing code")
	}
	cfg, err := exit.Pair(ctx, f.base, created.PairingCode, "")
	if err != nil {
		t.Fatal(err)
	}
	rctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	out := &syncWriter{w: &strings.Builder{}}
	go func() {
		done <- exit.Run(rctx, exit.ClientOptions{Config: cfg, Out: out, Ports: []int{p},
			Allow:     []netip.Prefix{netip.MustParsePrefix("127.0.0.3/32")},
			LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")},
			Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
				if host == "site.test" {
					return []netip.Addr{netip.MustParseAddr("127.0.0.3")}, nil
				}
				return nil, errors.New("no such host")
			}})
	}()
	stopped := false
	stopExit := func() {
		if !stopped {
			stopped = true
			stop()
			if err := <-done; err != nil {
				t.Errorf("exit: %v", err)
			}
		}
	}
	t.Cleanup(stopExit)
	deadline := time.Now().Add(15 * time.Second)
	for {
		var info exit.Info
		f.json(ctx, "GET", "/v1/x/exits/"+created.ID, f.key, "").expect(t, 200, &info)
		if info.Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exit never came online:\n%s", out.String())
		}
		time.Sleep(200 * time.Millisecond)
	}

	// An MCP client that names the exit in its default-exit header gets it
	// on the session navigate starts by itself (no session_create call).
	{
		cs, err := sdk.NewClient(&sdk.Implementation{Name: "exit-header", Version: "1"}, nil).Connect(ctx,
			&sdk.StreamableClientTransport{Endpoint: f.base + "/mcp", HTTPClient: &http.Client{Transport: exitHeader{f.key, "home"}}, MaxRetries: -1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		a := agent{t, cs}
		nav, _ := a.call("navigate", map[string]any{"url": "http://site.test:" + port + "/"})
		snap, _ := a.call("snapshot", nil)
		if !strings.Contains(snap, "127.0.0.2") {
			t.Fatalf("navigate with %s: home did not carry the session it started:\nnavigate: %s\nsnapshot: %s", mcp.ExitHeader, nav, snap)
		}
		a.call("session_release", nil)
		_ = cs.Close()
	}

	// Sessions name only exits of their own project.
	f.json(ctx, "POST", "/v1/sessions", f.key, `{"egress":{"exit":"elsewhere"}}`).expect(t, 400, nil)
	f.json(ctx, "POST", "/v1/sessions", f.otherKey, `{"egress":{"exit":"home"}}`).expect(t, 400, nil)

	b := f.create(t, f.key, `{"keepAlive":true,"egress":{"exit":"home"}}`)
	defer f.release(t, f.key, b.ID)
	defer func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "logs", "--tail", "60", "openbase-session-"+b.ID).CombinedOutput()
			t.Logf("exit:\n%s\nagent log:\n%s", out.String(), logs)
		}
	}()
	c := dial(t, b.ConnectURL)
	defer func() { _ = c.CloseNow() }()
	raw, msg := cdpTry(t, c, 1, "Target.createTarget", map[string]any{"url": "about:blank"}, "")
	if msg != "" {
		t.Fatal(msg)
	}
	var target struct{ TargetID string }
	_ = json.Unmarshal(raw, &target)
	raw, msg = cdpTry(t, c, 2, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, "")
	if msg != "" {
		t.Fatal(msg)
	}
	var attach struct{ SessionID string }
	_ = json.Unmarshal(raw, &attach)
	page := "http://site.test:" + port + "/"
	navigate := func(id int) (string, string) {
		raw, msg := cdpTry(t, c, id, "Page.navigate", map[string]any{"url": page}, attach.SessionID)
		if msg != "" {
			t.Fatal(msg)
		}
		var res struct{ ErrorText string }
		_ = json.Unmarshal(raw, &res)
		time.Sleep(300 * time.Millisecond)
		raw, msg = cdpTry(t, c, id+1, "Runtime.evaluate", map[string]any{"expression": "document.body ? document.body.innerText : ''", "returnByValue": true}, attach.SessionID)
		if msg != "" {
			t.Fatal(msg)
		}
		var v struct{ Result struct{ Value string } }
		_ = json.Unmarshal(raw, &v)
		return res.ErrorText, v.Result.Value
	}
	start := time.Now()
	errText, body := navigate(10)
	if errText != "" || strings.TrimSpace(body) != "127.0.0.2" {
		t.Fatalf("through the exit: error %q, the site saw %q, want 127.0.0.2 (the exit's address)", errText, body)
	}
	t.Logf("first page through the exit in %s", time.Since(start))

	// The exit reports which session used it.
	var info exit.Info
	deadline = time.Now().Add(10 * time.Second)
	for {
		f.json(ctx, "GET", "/v1/x/exits/"+created.ID, f.key, "").expect(t, 200, &info)
		if len(info.Usage) >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	// Two sessions used it: the one navigate started above, and b.
	used := false
	for _, u := range info.Usage {
		used = used || (u.SessionID == b.ID && u.BytesReceived > 0)
	}
	if len(info.Usage) != 2 || !used {
		t.Fatalf("usage %+v", info.Usage)
	}

	// Kill switch: with the exit gone, the page fails and nothing reaches the
	// site from the server.
	stopExit()
	before := hits.Load()
	errText, body = navigate(20)
	if errText == "" && !strings.Contains(body, "home exit") {
		t.Fatalf("with the exit stopped: error %q, page %q", errText, body)
	}
	if strings.Contains(body, "127.0.0.") || hits.Load() != before {
		t.Fatalf("the site was reached with the exit stopped: %q", body)
	}
	var list struct {
		Violations []contract.NavigationViolation
	}
	deadline = time.Now().Add(15 * time.Second)
	found := false
	for !found && time.Now().Before(deadline) {
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/navigation-violations", f.key, "").expect(t, 200, &list)
		for _, v := range list.Violations {
			found = found || v.Kind == contract.ViolationExit
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !found {
		t.Fatalf("no exit violation in %+v", list.Violations)
	}
}

// exitHeader sends an API key and a default home exit, like the stdio bridge
// started with --exit.
type exitHeader struct{ key, exit string }

func (h exitHeader) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-BB-API-Key", h.key)
	r.Header.Set(mcp.ExitHeader, h.exit)
	return http.DefaultTransport.RoundTrip(r)
}
