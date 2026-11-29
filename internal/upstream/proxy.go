// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package upstream

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"
)

func init() {
	Register("http", "80", proxyFactory)
	Register("https", "443", proxyFactory)
	Register("socks5", "1080", proxyFactory)
}

// proxy is an http, https (TLS to the proxy) or socks5 forward proxy.
type proxy struct {
	server  *url.URL
	network Network
}

func proxyFactory(server *url.URL, network Network) (Dialer, error) {
	if server.Hostname() == "" {
		return nil, errors.New("proxy server has no host")
	}
	return &proxy{server: server, network: network}, nil
}

func (p *proxy) DialContext(ctx context.Context, addr string) (net.Conn, error) {
	u := p.server
	c, err := p.network.Dial(ctx, Address(u))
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
	if u.Scheme == "socks5" {
		err = socksConnect(c, u.User, addr)
	} else {
		// httpConnect returns a nil conn on failure; keep c to close it.
		var hc net.Conn
		if hc, err = httpConnect(c, u.User, addr); err == nil {
			c = hc
		}
	}
	if err != nil {
		_ = c.Close()
		return nil, err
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

// buffered serves bytes the CONNECT reply read ahead of the stream.
type buffered struct {
	net.Conn
	r *bufio.Reader
}

func (b *buffered) Read(p []byte) (int, error) { return b.r.Read(p) }
