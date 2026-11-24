package agent

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// errDenied means the destination is in a range sessions may not reach.
var errDenied = errors.New("destination address is not allowed")

// deniedRanges are never reached directly from a session unless the operator
// allows them: loopback, private, link-local (including cloud metadata),
// carrier-grade NAT, benchmarking, documentation, multicast and NAT64.
var deniedRanges = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/127", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "ff00::/8"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

type route struct {
	pattern  *regexp.Regexp
	upstream *url.URL // nil routes directly
	trusted  bool
}

// egress is the session's forward proxy. Chromium sends every request through
// it, so the destination checks, allowed domains and upstream proxies apply
// to pages, workers and extensions alike.
type egress struct {
	routes  []route
	allow   []netip.Prefix
	domains []string
	bytes   atomic.Int64
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	dialer  net.Dialer
	// loopback reports whether a developer tunnel listens on a loopback port
	// (tunnel.go). Nil allows none.
	loopback func(port int) bool
}

func newEgress(cfg *contract.Egress) (*egress, error) {
	e := &egress{dialer: net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}}
	e.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	for _, s := range cfg.Allow {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("invalid egress allow range %q", s)
		}
		e.allow = append(e.allow, p.Masked())
	}
	for _, d := range cfg.AllowedDomains {
		e.domains = append(e.domains, strings.ToLower(strings.TrimPrefix(d, "*.")))
	}
	for _, r := range cfg.Routes {
		var rt route
		if r.DomainPattern != "" {
			re, err := regexp.Compile("^(?:" + r.DomainPattern + ")$")
			if err != nil {
				return nil, errors.New("invalid proxy domainPattern")
			}
			rt.pattern = re
		}
		if r.Server != "" {
			u, err := url.Parse(r.Server)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
				return nil, errors.New("invalid proxy server")
			}
			if r.Username != "" {
				u.User = url.UserPassword(r.Username, r.Password)
			}
			rt.upstream, rt.trusted = u, r.Trusted
		}
		e.routes = append(e.routes, rt)
	}
	return e, nil
}

func (e *egress) denied(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range e.allow {
		if p.Contains(ip) {
			return false
		}
	}
	for _, p := range deniedRanges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (e *egress) domainAllowed(host string) bool {
	if len(e.domains) == 0 {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, d := range e.domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func (e *egress) match(host string) route {
	host = strings.ToLower(host)
	for _, r := range e.routes {
		if r.pattern == nil || r.pattern.MatchString(host) {
			return r
		}
	}
	return route{}
}

// dialChecked resolves host itself and dials only allowed addresses, so DNS
// rebinding cannot reach a denied range between the check and the dial.
func (e *egress) dialChecked(ctx context.Context, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else if ips, err = e.lookup(ctx, host); err != nil {
		return nil, err
	}
	last := errDenied
	for _, ip := range ips {
		if e.denied(ip) {
			continue
		}
		c, err := e.dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

// tunnelPort reports whether host:port names the session's own loopback on a
// port an active developer tunnel listens on. Only those loopback ports are
// reachable through the proxy; the tunnel listener is always on 127.0.0.1.
func (e *egress) tunnelPort(host, port string) bool {
	if e.loopback == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSuffix(host, ".")) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && e.loopback(n)
}

// open returns a connection to addr through the route for host. Bytes through
// an upstream proxy are counted for usage.
func (e *egress) open(ctx context.Context, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if e.tunnelPort(host, port) {
		return e.dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
	}
	if !e.domainAllowed(host) {
		return nil, errDenied
	}
	r := e.match(host)
	if r.upstream == nil {
		return e.dialChecked(ctx, addr)
	}
	c, err := e.dialUpstream(ctx, r)
	if err != nil {
		return nil, err
	}
	c = &counted{Conn: c, n: &e.bytes}
	if r.upstream.Scheme == "socks5" {
		err = socksConnect(c, r.upstream.User, addr)
	} else {
		c, err = httpConnect(c, r.upstream.User, addr)
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (e *egress) dialUpstream(ctx context.Context, r route) (net.Conn, error) {
	u := r.upstream
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443", "socks5": "1080"}[u.Scheme]
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	var c net.Conn
	var err error
	if r.trusted {
		c, err = e.dialer.DialContext(ctx, "tcp", addr)
	} else {
		// A client-supplied proxy must not be a way into private ranges.
		c, err = e.dialChecked(ctx, addr)
	}
	if err != nil {
		return nil, err
	}
	if u.Scheme == "https" {
		t := tls.Client(c, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		if err := t.HandshakeContext(ctx); err != nil {
			_ = c.Close()
			return nil, err
		}
		c = t
	}
	return c, nil
}

func httpConnect(c net.Conn, user *url.Userinfo, addr string) (net.Conn, error) {
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	req := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
	if user != nil {
		pass, _ := user.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+pass)) + "\r\n"
	}
	if _, err := io.WriteString(c, req+"\r\n"); err != nil {
		return nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream proxy answered HTTP %d", resp.StatusCode)
	}
	_ = c.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &buffered{Conn: c, r: br}, nil
	}
	return c, nil
}

// socksConnect performs a SOCKS5 CONNECT (RFC 1928) with optional
// username/password authentication (RFC 1929). The proxy resolves the name.
func socksConnect(c net.Conn, user *url.Userinfo, addr string) error {
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	defer c.SetDeadline(time.Time{}) //nolint:errcheck // clearing a deadline
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || len(host) > 255 {
		return errors.New("invalid SOCKS destination")
	}
	methods := []byte{5, 1, 0}
	if user != nil {
		methods = []byte{5, 1, 2}
	}
	if _, err := c.Write(methods); err != nil {
		return err
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(c, reply); err != nil || reply[0] != 5 || reply[1] != methods[2] {
		return errors.New("SOCKS proxy refused the authentication method")
	}
	if user != nil {
		pass, _ := user.Password()
		name := user.Username()
		if len(name) > 255 || len(pass) > 255 {
			return errors.New("SOCKS credentials are too long")
		}
		msg := append([]byte{1, byte(len(name))}, name...)  // #nosec G115 -- checked above
		msg = append(append(msg, byte(len(pass))), pass...) // #nosec G115 -- checked above
		if _, err := c.Write(msg); err != nil {
			return err
		}
		if _, err := io.ReadFull(c, reply); err != nil || reply[1] != 0 {
			return errors.New("SOCKS proxy rejected the credentials")
		}
	}
	msg := []byte{5, 1, 0}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is4() {
		b := ip.As4()
		msg = append(append(msg, 1), b[:]...)
	} else if err == nil {
		b := ip.As16()
		msg = append(append(msg, 4), b[:]...)
	} else {
		msg = append(append(msg, 3, byte(len(host))), host...) // #nosec G115 -- checked above
	}
	msg = binary.BigEndian.AppendUint16(msg, uint16(port))
	if _, err := c.Write(msg); err != nil {
		return err
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(c, head); err != nil || head[1] != 0 {
		return errors.New("SOCKS proxy could not connect")
	}
	skip := map[byte]int{1: 4, 4: 16}[head[3]]
	if head[3] == 3 {
		var n [1]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			return err
		}
		skip = int(n[0])
	}
	_, err = io.CopyN(io.Discard, c, int64(skip+2))
	return err
}

type counted struct {
	net.Conn
	n *atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.n.Add(int64(n))
	return n, err
}
func (c *counted) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.n.Add(int64(n))
	return n, err
}

type buffered struct {
	net.Conn
	r *bufio.Reader
}

func (b *buffered) Read(p []byte) (int, error) { return b.r.Read(p) }

func hostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	if u.Scheme == "https" || u.Scheme == "wss" {
		return net.JoinHostPort(u.Hostname(), "443")
	}
	return net.JoinHostPort(u.Hostname(), "80")
}

func (e *egress) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		e.tunnel(w, r)
		return
	}
	if !r.URL.IsAbs() || (r.URL.Scheme != "http" && r.URL.Scheme != "ws") {
		http.Error(w, "OpenBase egress proxy", http.StatusBadRequest)
		return
	}
	upstream, err := e.open(r.Context(), hostPort(r.URL))
	if err != nil {
		e.refuse(w, err)
		return
	}
	defer upstream.Close() //nolint:errcheck // per request
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authorization")
	if out.Header.Get("Upgrade") == "" {
		// One request per upstream connection: Chromium may reuse its proxy
		// connection for another host, which this relay cannot follow.
		out.Close = true
	}
	if err := out.Write(upstream); err != nil {
		http.Error(w, "upstream write failed", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close() //nolint:errcheck // per request
	_ = buf.Flush()
	// The upstream answers on the raw connection; relay it, including any
	// upgrade, until either side closes. Each request uses a fresh connection.
	splice(client, upstream, buf.Reader)
}

func (e *egress) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := e.open(r.Context(), r.Host)
	if err != nil {
		e.refuse(w, err)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	defer client.Close()   //nolint:errcheck // per tunnel
	defer upstream.Close() //nolint:errcheck // per tunnel
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	splice(client, upstream, buf.Reader)
}

func splice(client, upstream net.Conn, pending io.Reader) {
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = io.Copy(upstream, pending)
		if c, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
	})
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	_ = upstream.Close()
	wg.Wait()
}

func (*egress) refuse(w http.ResponseWriter, err error) {
	if errors.Is(err, errDenied) {
		http.Error(w, "OpenBase blocked this destination", http.StatusForbidden)
		return
	}
	http.Error(w, "Destination unreachable", http.StatusBadGateway)
}

// startEgress serves the proxy on loopback and returns the Chromium flags that
// route the browser through it.
func startEgress(ctx context.Context, cfg contract.SessionConfig, e *egress, logger *slog.Logger) ([]string, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: e, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug)}
	go func() { _ = srv.Serve(ln) }()
	go func() { <-ctx.Done(); _ = srv.Close() }()
	bypass := "<-loopback>"
	if sc := cfg.SelfConnect; sc != nil {
		if u, err := url.Parse(sc.ConnectURL); err == nil {
			bypass += ";" + hostPort(u)
		}
	}
	flags := []string{"--proxy-server=http://" + ln.Addr().String(), "--proxy-bypass-list=" + bypass}
	if cfg.Egress.IgnoreCertificateErrors {
		flags = append(flags, "--ignore-certificate-errors")
	}
	return flags, nil
}
