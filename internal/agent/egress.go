// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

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
	"github.com/afterfault/openbase/internal/hostmatch"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/netguard"
)

// errDenied means the destination is in a range sessions may not reach.
var errDenied = errors.New("destination address is not allowed")

// deniedRanges are never reached directly from a session unless the operator
// allows them (see netguard.Ranges).
var deniedRanges = netguard.Ranges

type route struct {
	pattern  *regexp.Regexp
	upstream *url.URL // nil routes directly
	trusted  bool
}

// egress is the session's forward proxy. Chromium sends every request through
// it, so the destination checks, allowed domains, navigation policy and
// upstream proxies apply to pages, workers and extensions alike.
type egress struct {
	// rules is replaced whole by configure; each connection reads it once.
	rules atomic.Pointer[egressRules]
	bytes atomic.Int64
	// all counts every byte the session sends and receives on the wire,
	// direct or through upstream proxies, TLS included.
	all atomic.Int64
	// mitm intercepts TLS for sessions on a bandwidth diet; dietStats
	// counts what the diet refused.
	mitm      *mitm
	dietStats dietStats
	// learned holds hosts that answered an intercepted page with a
	// challenge or failed the interceptor's handshake; their tunnels are
	// relayed untouched from then on, for the life of the sandbox.
	learned sync.Map // host -> struct{}
	// sites holds the sites of the top-level pages the session opened;
	// their hosts connect directly (dietRoute).
	sites  sync.Map // site -> struct{}
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	dialer net.Dialer
	// loopback reports whether a developer tunnel listens on a loopback port
	// (tunnel.go). Nil allows none.
	loopback func(port int) bool
	// report records a refused destination. Nil drops it.
	report func(contract.NavigationViolation)
	// offline refuses every connection, developer tunnels included: a
	// strict resource map session answers from its map and never reaches
	// the network, not even for preconnects, WebSockets or a page opened
	// before the interceptor attached. onOffline hears each refused address.
	offline   atomic.Bool
	onOffline func(addr string)

	// exitUp carries connections through the session's home exit. Nil
	// refuses every connection of a session that has one.
	exitUp upstream

	// live holds the open connections and the rules each was opened under;
	// configure closes those opened under older rules.
	liveMu sync.Mutex
	live   map[*liveConn]struct{}
}

type liveConn struct {
	rules *egressRules
	close func()
}

// egressRules is one immutable configuration of the proxy.
type egressRules struct {
	routes  []route
	allow   []netip.Prefix
	domains *hostmatch.List
	nav     *navpolicy.Policy
	policy  *contract.NavigationPolicy
	filter  *navpolicy.CDPFilter
	// diet is the session's bandwidth diet ("", agent or strict); insecure
	// mirrors ignoreCertificateErrors for origins behind the interceptor.
	diet     string
	insecure bool
	// plain relays plain-http requests for diet sessions.
	plain *http.Transport
	// exit names the session's home exit: every connection that is not a
	// developer tunnel goes through it, never directly (see exit.go).
	exit string
}

func newEgress(cfg *contract.Egress) (*egress, error) {
	e := &egress{dialer: net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}}
	e.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	if err := e.configure(cfg); err != nil {
		return nil, err
	}
	return e, nil
}

// configure validates cfg and then replaces the routes, operator ranges,
// allowed domains and navigation policy in one step. Connections opened
// under the previous rules (a warm sandbox's tunnels, at claim) are closed,
// so none outlives the rules it was checked against; Chromium reconnects
// under cfg. On error the previous rules stay in force.
func (e *egress) configure(cfg *contract.Egress) error {
	if cfg == nil {
		return errors.New("missing egress settings")
	}
	rules, err := compileRules(cfg)
	if err != nil {
		return err
	}
	if rules.diet != "" {
		rules.plain = &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return e.dialWith(ctx, rules, addr, false)
			},
			DisableCompression: true, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second,
		}
	}
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	if old := e.rules.Swap(rules); old != nil && old.plain != nil {
		old.plain.CloseIdleConnections()
	}
	for c := range e.live {
		if c.rules != rules {
			c.close()
			delete(e.live, c)
		}
	}
	return nil
}

// track registers a connection opened under rules until release is called.
// It reports false, having closed nothing, when the rules were replaced
// since the connection was opened: the caller must close it.
func (e *egress) track(rules *egressRules, closeFn func()) (release func(), ok bool) {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	if e.rules.Load() != rules {
		return nil, false
	}
	if e.live == nil {
		e.live = map[*liveConn]struct{}{}
	}
	c := &liveConn{rules: rules, close: closeFn}
	e.live[c] = struct{}{}
	return func() {
		e.liveMu.Lock()
		delete(e.live, c)
		e.liveMu.Unlock()
	}, true
}

func compileRules(cfg *contract.Egress) (*egressRules, error) {
	e := &egressRules{}
	for _, s := range cfg.Allow {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("invalid egress allow range %q", s)
		}
		e.allow = append(e.allow, p.Masked())
	}
	if len(cfg.AllowedDomains) > 0 {
		// "*.example.com" has always meant example.com and its subdomains
		// here, the same as "example.com".
		trimmed := make([]string, len(cfg.AllowedDomains))
		for i, d := range cfg.AllowedDomains {
			trimmed[i] = strings.TrimPrefix(strings.TrimSpace(d), "*.")
		}
		domains, err := hostmatch.Compile(trimmed, hostmatch.Options{BareCoversSubdomains: true})
		if err != nil {
			return nil, fmt.Errorf("invalid allowed domains: %w", err)
		}
		e.domains = domains
	}
	nav, err := navpolicy.Compile(cfg.Navigation)
	if err != nil {
		return nil, err
	}
	e.nav, e.policy = nav, cfg.Navigation
	switch cfg.Diet {
	case "", dietAgent, dietStrict:
		e.diet, e.insecure = cfg.Diet, cfg.IgnoreCertificateErrors
	default:
		return nil, fmt.Errorf("invalid bandwidth diet %q", cfg.Diet)
	}
	if e.filter, err = navpolicy.NewCDPFilter(cfg.Navigation); err != nil {
		return nil, err
	}
	if cfg.Exit != "" {
		if len(cfg.Routes) > 0 || len(cfg.Exit) > 63 {
			return nil, errors.New("invalid home exit settings")
		}
		e.exit = cfg.Exit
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
	for _, p := range e.rules.Load().allow {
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

// domainAllowed applies browserSettings.allowedDomains to a canonical host.
// No allowedDomains setting means no domain restriction; a set list matches
// only its hosts (hostmatch fails closed on anything it cannot read).
func (e *egressRules) domainAllowed(host string) bool {
	if e.domains == nil {
		return true
	}
	return e.domains.Match(host)
}

func (e *egressRules) match(host string) route {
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

// mapFloor applies the proxy's destination checks to a request a resource
// map would answer, so a map cannot serve what the proxy would refuse: the
// session's allowedDomains, and for an IP literal or localhost the denied
// ranges. Host names are not resolved: answering from the map opens no
// connection, and a DNS answer the browser never uses decides nothing. It
// returns the refusal's kind and rule, or ok.
func (e *egress) mapFloor(raw string) (kind, rule string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return contract.ViolationDomain, "invalid host or port", false
	}
	h := u.Hostname()
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	host, err := navpolicy.Host(h)
	if err != nil {
		return contract.ViolationDomain, "invalid host or port", false
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	if e.tunnelPort(host, port) {
		return "", "", true
	}
	if !e.rules.Load().domainAllowed(host) {
		return contract.ViolationDomain, "allowedDomains", false
	}
	ip, err := netip.ParseAddr(host)
	if hostmatch.Under(host, "localhost") {
		ip, err = netip.AddrFrom4([4]byte{127, 0, 0, 1}), nil
	}
	if err == nil && e.denied(ip) {
		return contract.ViolationPrivateNetwork, "", false
	}
	return "", "", true
}

// tunnelPort reports whether host:port names the session's own loopback on a
// port an active developer tunnel listens on. Only those loopback ports are
// reachable through the proxy; the tunnel listener is always on 127.0.0.1.
func (e *egress) tunnelPort(host, port string) bool {
	if e.loopback == nil {
		return false
	}
	switch host {
	case "localhost", "127.0.0.1", "::1":
	default:
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && e.loopback(n)
}

// refused reports a destination the proxy would not open.
func (e *egress) refused(kind, target, rule string) {
	if e.report != nil {
		e.report(contract.NavigationViolation{At: time.Now().UTC(), Kind: kind, Source: contract.SourceProxy, Target: target, Rule: rule})
	}
}

// open returns a connection to addr through the route for host. The host is
// canonicalised first (navpolicy.Host), so odd IP literals and IDN forms meet
// the same checks as their plain spelling. Bytes through an upstream proxy
// are counted for usage.
func (e *egress) open(ctx context.Context, addr string) (net.Conn, error) {
	c, _, err := e.dial(ctx, addr, false)
	return c, err
}

// dial is open that also returns the rules the connection was checked
// against. A tunnel (CONNECT) is checked with navpolicy.Policy.Tunnel, since
// it may carry https or a WebSocket; a plain request with Policy.Host, its
// URL having been checked already.
func (e *egress) dial(ctx context.Context, addr string, tunnel bool) (net.Conn, *egressRules, error) {
	rules := e.rules.Load()
	c, err := e.dialWith(ctx, rules, addr, tunnel)
	return c, rules, err
}

// target is an address the egress policy admitted (admit).
type target struct {
	host, addr string
	port       string
	// local is one of the sandbox's own tunnel ports (tunnelPort), dialed on
	// the loopback without further checks.
	local bool
}

// admit applies the egress policy to addr without dialing anything,
// reporting a refusal (and, offline, the attempt) as a dial would.
func (e *egress) admit(rules *egressRules, addr string, tunnel bool) (target, error) {
	rawHost, rawPort, err := net.SplitHostPort(addr)
	if err != nil {
		return target{}, err
	}
	if e.offline.Load() {
		if e.onOffline != nil {
			e.onOffline(addr)
		}
		return target{}, errDenied
	}
	host, herr := navpolicy.Host(rawHost)
	n, perr := strconv.Atoi(rawPort)
	if herr != nil || perr != nil || n < 1 || n > 65535 || strings.TrimLeft(rawPort, "0123456789") != "" {
		e.refused(contract.ViolationDomain, addr, "invalid host or port")
		return target{}, errDenied
	}
	port := strconv.Itoa(n)
	t := target{host: host, port: port, addr: net.JoinHostPort(host, port)}
	if e.tunnelPort(host, port) {
		t.local = true
		return t, nil
	}
	if !rules.domainAllowed(host) {
		e.refused(contract.ViolationDomain, t.addr, "allowedDomains")
		return target{}, errDenied
	}
	d := rules.nav.Host(host)
	if tunnel {
		d = rules.nav.Tunnel(host, n)
	}
	if !d.Allowed() {
		e.refused(d.Kind, t.addr, d.Rule)
		return target{}, errDenied
	}
	return t, nil
}

func (e *egress) dialWith(ctx context.Context, rules *egressRules, addr string, tunnel bool) (net.Conn, error) {
	t, err := e.admit(rules, addr, tunnel)
	if err != nil {
		return nil, err
	}
	if t.local {
		return e.dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", t.port))
	}
	if rules.exit != "" {
		return e.dialExit(ctx, rules, t)
	}
	host, addr := t.host, t.addr
	r := rules.match(host)
	if r.upstream == nil {
		c, err := e.dialChecked(ctx, addr)
		if errors.Is(err, errDenied) {
			e.refused(contract.ViolationPrivateNetwork, addr, "")
		}
		if err != nil {
			return nil, err
		}
		return &counted{Conn: c, all: &e.all}, nil
	}
	c, err := e.dialUpstream(ctx, r)
	if errors.Is(err, errDenied) {
		e.refused(contract.ViolationPrivateNetwork, addr, "proxy server address")
	}
	if err != nil {
		return nil, err
	}
	c = &counted{Conn: c, n: &e.bytes, all: &e.all}
	if r.upstream.Scheme == "socks5" {
		err = socksConnect(c, r.upstream.User, addr)
	} else {
		// httpConnect returns a nil conn on failure; keep c to close it.
		var hc net.Conn
		if hc, err = httpConnect(c, r.upstream.User, addr); err == nil {
			c = hc
		}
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

// counted adds the bytes a connection carries to n (upstream proxy bytes,
// when set) and all (every egress byte).
type counted struct {
	net.Conn
	n, all *atomic.Int64
}

func (c *counted) add(n int) {
	if c.n != nil {
		c.n.Add(int64(n))
	}
	if c.all != nil {
		c.all.Add(int64(n))
	}
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.add(n)
	return n, err
}
func (c *counted) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.add(n)
	return n, err
}

// CloseWrite half-closes the connection underneath, so splice can end a
// direction as it did before counting wrapped it.
func (c *counted) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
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
	// Plain http and ws show the whole URL, so URL patterns apply here too.
	if nav := e.rules.Load().nav; nav.URLRules() {
		u, err := navpolicy.ParseURL(r.URL.String())
		d := navpolicy.Decision{Kind: contract.ViolationURL, Rule: "invalid URL"}
		if err == nil {
			d = nav.URL(u)
		}
		if !d.Allowed() {
			target := r.URL.Scheme + "://" + r.URL.Host
			if err == nil {
				target = u.String()
			}
			e.refused(d.Kind, target, d.Rule)
			e.refuse(w, errDenied)
			return
		}
	}
	if rules := e.rules.Load(); rules.diet != "" && rules.plain != nil && r.Header.Get("Upgrade") == "" && !e.firstPartyURL(r.URL) {
		e.dietServe(w, r, rules, "http", hostPort(r.URL), rules.plain, dietStreamWindow, "", nil)
		return
	}
	upstream, rules, err := e.dial(r.Context(), hostPort(r.URL), false)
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
	release, ok := e.track(rules, func() { _ = client.Close(); _ = upstream.Close() })
	if !ok {
		return
	}
	defer release()
	_ = buf.Flush()
	// The upstream answers on the raw connection; relay it, including any
	// upgrade, until either side closes. Each request uses a fresh connection.
	splice(client, upstream, buf.Reader)
}

func (e *egress) tunnel(w http.ResponseWriter, r *http.Request) {
	if rules := e.rules.Load(); rules.diet != "" && e.mitm != nil && e.dietRoute(r.Host) == routeRefuse {
		// The policy still judges (and reports) the target first; the diet
		// only refuses what the policy would let through.
		if _, err := e.admit(rules, r.Host, true); err != nil {
			e.refuse(w, err)
			return
		}
		e.dietStats.block("ads", 0)
		dietBlocked(w, "ads")
		return
	}
	upstream, rules, err := e.dial(r.Context(), r.Host, true)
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
	release, ok := e.track(rules, func() { _ = client.Close(); _ = upstream.Close() })
	if !ok {
		return
	}
	defer release()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if rules.diet != "" && e.mitm != nil {
		if e.dietRoute(r.Host) == routeIntercept {
			e.intercept(client, buf.Reader, upstream, r.Host, rules)
			return
		}
		e.dietStats.passed.Add(1)
	}
	splice(client, upstream, buf.Reader)
}

// firstPartyURL reports a plain-http request to a first-party host, which a
// diet session relays untouched.
func (e *egress) firstPartyURL(u *url.URL) bool {
	h := u.Hostname()
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	host, err := navpolicy.Host(h)
	return err == nil && e.firstParty(host)
}

// passThrough reports whether a diet session's tunnel to addr goes to a
// passHost or a learned host.
func (e *egress) passThrough(addr string) bool {
	host, err := navpolicy.Host(hostOnly(addr))
	if err != nil {
		return false
	}
	if passHost(host) {
		return true
	}
	_, ok := e.learned.Load(host)
	return ok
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
	var x *exitError
	if errors.As(err, &x) {
		http.Error(w, "OpenBase: "+x.msg, http.StatusBadGateway)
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
	if e.mitm == nil {
		// Every proxied browser trusts the interceptor's CA from launch, so a
		// pooled browser can serve a diet session it is claimed for.
		if e.mitm, err = newMITM(e, cfg.CACertificates); err != nil {
			return nil, err
		}
		e.mitm.run(ctx)
	}
	flags := []string{"--proxy-server=http://" + ln.Addr().String(), "--proxy-bypass-list=" + bypass,
		"--ignore-certificate-errors-spki-list=" + e.mitm.pin}
	if cfg.Egress.IgnoreCertificateErrors {
		flags = append(flags, "--ignore-certificate-errors")
	}
	return flags, nil
}
