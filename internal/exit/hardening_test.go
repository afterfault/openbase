// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestClientIPTrustedProxies(t *testing.T) {
	r := NewRegistry(Options{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24"), netip.MustParsePrefix("fd00::/64")}})
	defer r.Close()
	for _, tc := range []struct{ peer, xff, want string }{
		{"203.0.113.9:1234", "", "203.0.113.9"},
		{"203.0.113.9:1234", "81.2.69.160", "203.0.113.9"}, // not a trusted proxy: the header is the client's own
		{"10.0.0.5:1234", "81.2.69.160", "81.2.69.160"},
		{"10.0.0.5:1234", "1.1.1.1, 81.2.69.160", "81.2.69.160"},  // the client wrote 1.1.1.1
		{"10.0.0.5:1234", "81.2.69.160, 10.0.0.6", "81.2.69.160"}, // two proxies
		{"10.0.0.5:1234", "garbage, 81.2.69.160", "81.2.69.160"},  // left of the client is ignored
		{"10.0.0.5:1234", "81.2.69.160, garbage", "10.0.0.5"},     // a malformed hop stops the walk
		{"10.0.0.5:1234", "[2a02:c7c:1:2::10]:443", "2a02:c7c:1:2::10"},
		{"[fd00::1]:1234", "2a02:c7c:1:2::10", "2a02:c7c:1:2::10"},
		{"10.0.0.5:1234", "::ffff:81.2.69.160", "81.2.69.160"},
		{"10.0.0.5:1234", "", "10.0.0.5"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = tc.peer
		if tc.xff != "" {
			req.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := r.clientIP(req); got != tc.want {
			t.Errorf("peer %s, header %q: %s, want %s", tc.peer, tc.xff, got, tc.want)
		}
	}
	// Another header, when the proxy sets one.
	r2 := NewRegistry(Options{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}, ClientIPHeader: "x-real-ip"})
	defer r2.Close()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:1"
	req.Header.Set("X-Forwarded-For", "1.1.1.1")
	req.Header.Set("X-Real-IP", "81.2.69.160")
	if got := r2.clientIP(req); got != "81.2.69.160" {
		t.Errorf("X-Real-IP: %s", got)
	}
}

func TestWhoami(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	get := func(cred string) (int, Whoami) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, h.srv.URL+"/v1/x/exits/whoami", nil)
		if cred != "" {
			req.Header.Set("Authorization", "Bearer "+cred)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck // test
		var w Whoami
		_ = json.NewDecoder(resp.Body).Decode(&w)
		return resp.StatusCode, w
	}
	if code, _ := get(""); code != http.StatusUnauthorized {
		t.Fatalf("no credential: HTTP %d", code)
	}
	if code, _ := get("obx_nope"); code != http.StatusUnauthorized {
		t.Fatalf("wrong credential: HTTP %d", code)
	}
	if code, w := get(cfg.Credential); code != http.StatusOK || w.Address != "127.0.0.1" {
		t.Fatalf("HTTP %d %+v", code, w)
	}
	// The exit's own request over IPv4 learns the same.
	c, err := newClient(h.options(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.whoami(t.Context(), "tcp4"); err != nil || got != "127.0.0.1" {
		t.Fatalf("whoami tcp4: %q %v", got, err)
	}
}

// The addresses the exit learns are refused end to end, by name and as
// literals, and the exit waits for them before it carries a stream.
func TestExitRefusesLearnedPublicAddresses(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	opts := h.options(cfg)
	lookup := opts.Lookup
	opts.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		if host == "router.test" {
			return []netip.Addr{netip.MustParseAddr("81.2.69.160")}, nil
		}
		return lookup(ctx, host)
	}
	release := make(chan struct{})
	opts.Whoami = func(ctx context.Context, network string) (string, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if network == "tcp4" {
			return "81.2.69.160", nil
		}
		return "", errors.New("no IPv6")
	}
	h.start(opts)
	// Not learned yet: streams wait, then are refused rather than carried.
	start := time.Now()
	_, err := h.dial("s1", "tok1", h.fixture)
	wantDialError(t, err, http.StatusBadGateway, "still starting")
	if time.Since(start) < learnWait-time.Second {
		t.Fatalf("refused after %v, before the wait", time.Since(start))
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := h.dial("s1", "tok1", h.fixture)
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after learning: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, target := range []string{"81.2.69.160:80", "router.test:443", "[::ffff:81.2.69.160]:80"} {
		_, err := h.dial("s1", "tok1", target)
		wantDialError(t, err, http.StatusBadGateway, "private, local and reserved addresses")
	}
}

func TestPairingLimitPerCode(t *testing.T) {
	r := NewRegistry(Options{})
	defer r.Close()
	now := time.Unix(1_000_000, 0)
	r.now = func() time.Time { return now }
	a, b := [32]byte{1}, [32]byte{2}
	for range pairFailures {
		r.pairFailed(a)
	}
	if r.allowPairAttempt(a) {
		t.Fatal("the code was not limited")
	}
	if !r.allowPairAttempt(b) {
		t.Fatal("another code was limited too")
	}
	now = now.Add(time.Minute + time.Second)
	if !r.allowPairAttempt(a) {
		t.Fatal("the limit did not expire")
	}
	// The table stays bounded under a flood of distinct codes.
	for i := range 3 * maxFailEntries {
		var k [32]byte
		k[0], k[1], k[2] = byte(i), byte(i>>8), byte(i>>16)
		r.pairFailed(k)
		now = now.Add(time.Millisecond)
	}
	if n := len(r.fails); n > maxFailEntries {
		t.Fatalf("%d entries", n)
	}
}

func TestConfigOwnerOnly(t *testing.T) {
	t.Setenv("OPENBASE_HOME", filepath.Join(t.TempDir(), "home"))
	if err := SaveConfig(Config{URL: "https://x.test", ExitID: "e", Credential: "obx_secret"}); err != nil {
		t.Fatal(err)
	}
	p, _, _, err := Paths()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		checkOwnerOnlyACL(t, p)
		return
	}
	for path, want := range map[string]os.FileMode{p: 0o600, filepath.Dir(p): 0o700} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: %o, want %o", path, got, want)
		}
	}
}

// A pause closes the connections already open, not only new ones: an
// HTTP/2 connection or a WebSocket would otherwise keep carrying requests.
func TestPauseClosesOpenConnections(t *testing.T) {
	for _, where := range []string{"dashboard", "machine"} {
		t.Run(where, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.pair("p1", "home", nil)
			opts := h.options(cfg)
			opts.PauseFile = filepath.Join(t.TempDir(), "paused")
			h.start(opts)
			c, err := h.dial("s1", "tok1", h.fixture)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close() //nolint:errcheck // test
			held := make(chan error, 1)
			go func() {
				_, _ = fmt.Fprintf(c, "GET /?hold=1 HTTP/1.1\r\nHost: x\r\n\r\n")
				_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
				_, err := c.Read(make([]byte, 1))
				held <- err
			}()
			time.Sleep(200 * time.Millisecond)
			if where == "dashboard" {
				if code := h.api(http.MethodPatch, "/v1/x/exits/"+cfg.ExitID, "p1", map[string]any{"paused": true}, nil); code != http.StatusOK {
					t.Fatalf("pause: HTTP %d", code)
				}
			} else if err := os.WriteFile(opts.PauseFile, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-held:
				var ne net.Error
				if err == nil || errors.As(err, &ne) && ne.Timeout() {
					t.Fatalf("the open connection outlived the pause: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the open connection outlived the pause")
			}
		})
	}
}
