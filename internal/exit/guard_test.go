// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuardDenies(t *testing.T) {
	g, err := newGuard(nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.ifaces = func() ([]net.Addr, error) {
		_, home, _ := net.ParseCIDR("203.0.113.7/24") // a machine on a public LAN range
		home.IP = net.ParseIP("203.0.113.7")
		return []net.Addr{home}, nil
	}
	g.setPublic("198.51.100.9")
	for _, s := range []string{
		"10.1.2.3", "172.31.255.255", "192.168.0.1", "127.0.0.1", "127.9.9.9", "0.0.0.0", "169.254.169.254",
		"100.64.0.1", "224.0.0.1", "255.255.255.255", "::1", "::", "fe80::1", "fc00::1", "fd12::1", "ff02::1",
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", "64:ff9b::a00:1",
		"203.0.113.200", // the machine's own subnet
		"198.51.100.9",  // the address the control plane sees: the router
	} {
		if g.denied(netip.MustParseAddr(s)) == "" {
			t.Errorf("%s is reachable", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "1.1.1.1", "2606:4700:4700::1111", "8.8.8.8"} {
		if r := g.denied(netip.MustParseAddr(s)); r != "" {
			t.Errorf("%s refused: %s", s, r)
		}
	}
	if g.denied(netip.MustParseAddr("fe80::1%eth0")) == "" {
		t.Error("an address with a zone is reachable")
	}
}

func TestGuardResolve(t *testing.T) {
	lookups := 0
	g, _ := newGuard([]int{443}, nil, func(_ context.Context, host string) ([]netip.Addr, error) {
		lookups++
		switch host {
		case "public.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "rebind.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("192.168.1.1")}, nil
		}
		return nil, errors.New("nxdomain")
	}, nil)
	if a, err := g.resolve(t.Context(), "public.test:443"); err != nil || len(a) != 1 || a[0].String() != "93.184.216.34:443" {
		t.Fatalf("public: %v %v", a, err)
	}
	for target, reason := range map[string]string{
		"rebind.test:443": reasonPrivate, "public.test:22": reasonPort, "missing.test:443": reasonResolve,
		"public.test:0443": reasonInvalid, "public.test": reasonInvalid, ":443": reasonInvalid, "10.0.0.1:443": reasonPrivate,
	} {
		_, err := g.resolve(t.Context(), target)
		var r errRefused
		if !errors.As(err, &r) || r.reason != reason {
			t.Errorf("%s: %v, want %s", target, err, reason)
		}
	}
}

// The dialer checks the address it connects to, after resolution: what a
// rebinding resolver answers between the check and the connect is refused.
func TestGuardChecksAtConnect(t *testing.T) {
	g, _ := newGuard(nil, nil, nil, nil)
	for _, a := range []string{"10.0.0.1:443", "[::1]:80", "127.0.0.1:80", "169.254.169.254:80", "garbage"} {
		if g.control("tcp4", a, nil) == nil {
			t.Errorf("connect to %s allowed", a)
		}
	}
	if err := g.control("tcp4", "93.184.216.34:443", nil); err != nil {
		t.Fatal(err)
	}
	// End to end: a name whose checked answer is fine, dialed with an address
	// that turns private (simulated by a guard that refuses loopback while
	// resolve was told to allow it).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // test
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	var p int
	for _, c := range port {
		p = p*10 + int(c-'0')
	}
	g, _ = newGuard([]int{p}, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, nil, nil)
	if c, err := g.dial(t.Context(), ln.Addr().String()); err != nil {
		t.Fatal(err)
	} else {
		_ = c.Close()
	}
	g.allow = nil
	if _, err := g.dial(t.Context(), ln.Addr().String()); err == nil {
		t.Fatal("dialed loopback")
	}
}

func TestBucket(t *testing.T) {
	b := newBucket(0)
	if err := b.wait(t.Context(), 1<<30); err != nil {
		t.Fatal(err)
	}
	b.set(100 << 10)
	start := time.Now()
	for range 30 {
		if err := b.wait(t.Context(), 10<<10); err != nil {
			t.Fatal(err)
		}
	}
	// 300 KiB at 100 KiB/s with a 100 KiB burst: about 2 s.
	if d := time.Since(start); d < 1500*time.Millisecond || d > 4*time.Second {
		t.Fatalf("took %s", d)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	b.set(1)
	if err := b.wait(ctx, 1<<20); err == nil {
		t.Fatal("waited past the context")
	}
}

func TestPinning(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	roots, err := rootPool(ca)
	if err != nil {
		t.Fatal(err)
	}
	var seen chainKeys
	if res, err := pinnedClient(roots, nil, seen.add).Get(srv.URL); err != nil {
		t.Fatal(err)
	} else {
		_ = res.Body.Close()
	}
	pins := seen.list()
	if len(pins) == 0 || pins[0] != spki(srv.Certificate()) {
		t.Fatalf("pins %v", pins)
	}
	if res, err := pinnedClient(roots, pins, nil).Get(srv.URL); err != nil {
		t.Fatal(err)
	} else {
		_ = res.Body.Close()
	}
	res, err := pinnedClient(roots, []string{"sha256/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}, nil).Get(srv.URL)
	if err == nil {
		_ = res.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), errPinMismatch.Error()) {
		t.Fatalf("other pin: %v", err)
	}
	// Without the CA, the certificate is not trusted at all.
	if res, err := pinnedClient(x509.NewCertPool(), pins, nil).Get(srv.URL); err == nil {
		_ = res.Body.Close()
		t.Fatal("untrusted certificate accepted")
	}
	for _, u := range []string{"http://example.com", "ftp://x", "https://", "http://10.0.0.1:1"} {
		if _, err := baseURL(u); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	for _, u := range []string{"https://openbase.example", "http://127.0.0.1:8080", "http://localhost:3000/"} {
		if _, err := baseURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	_ = tls.VersionTLS13
}

func TestServiceDefinitions(t *testing.T) {
	s := Service{Exe: "/opt/open base/openbase", Args: ServiceArgs("/home/a b/.openbase/exit/exit.log"), Home: "/home/a b/.ob%x$y", Log: "/tmp/l&<.log"}
	unit := s.Unit()
	for _, want := range []string{
		`ExecStart="/opt/open base/openbase" "exit" "run" "--service" "--log" "/home/a b/.openbase/exit/exit.log"`,
		`Environment="OPENBASE_HOME=/home/a b/.ob%%x$y"`, "Restart=on-failure", "WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
	for name, doc := range map[string]string{"plist": s.Plist(), "task": s.TaskXML(`HOST\user`)} {
		d := xml.NewDecoder(strings.NewReader(doc))
		d.Strict = true
		// The task declares UTF-16 for schtasks; doc is its Go string.
		d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
		for {
			_, err := d.Token()
			if err != nil {
				if err.Error() != "EOF" {
					t.Fatalf("%s is not well-formed: %v\n%s", name, err, doc)
				}
				break
			}
		}
	}
	if p := s.Plist(); !strings.Contains(p, "<string>/tmp/l&amp;&lt;.log</string>") || !strings.Contains(p, "<string>/opt/open base/openbase</string>") {
		t.Fatalf("plist:\n%s", p)
	}
	if x := s.TaskXML(`HOST\user`); !strings.Contains(x, "<UserId>HOST\\user</UserId>") || !strings.Contains(x, `exit run --service --log &#34;/home/a b/.openbase/exit/exit.log&#34; --home`) {
		t.Fatalf("task:\n%s", x)
	}
	f := taskFile("<a>é😀</a>")
	if !bytes.Equal(f[:4], []byte{0xff, 0xfe, '<', 0}) || len(f) != 2+2*10 {
		t.Fatalf("task file % x", f)
	}
	for in, want := range map[string]string{
		"plain": "plain", "": `""`, "a b": `"a b"`, `C:\Program Files\x\`: `"C:\Program Files\x\\"`, `say "hi"`: `"say \"hi\""`,
	} {
		if got := windowsQuote(in); got != want {
			t.Errorf("windowsQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
