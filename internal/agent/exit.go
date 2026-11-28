// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"errors"
	"net"
	"net/netip"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/exitdial"
	"github.com/afterfault/openbase/internal/hostmatch"
	"github.com/afterfault/openbase/internal/netguard"
)

// upstream is the upstream-egress interface (docs/home-exit.md): a way for
// the egress proxy to reach addr other than dialing it from the sandbox.
// The proxy has already applied the session's policy (allowed domains,
// navigation policy) to addr, a canonical host:port; the upstream decides
// only how the bytes leave. A home exit is one; other ways out can
// implement it too. An upstream must never fall back to a direct dial.
type upstream interface {
	Dial(ctx context.Context, addr string) (net.Conn, error)
}

// exitError is a connection a home exit could not carry; its text is shown to
// the session.
type exitError struct{ msg string }

func (e *exitError) Error() string { return e.msg }

// exitUpstream reaches addresses through the session's home exit, as the
// session's current agent identity (it changes when a pooled agent is
// claimed or a fork is rebound).
type exitUpstream struct{ t *tunnels }

func (x exitUpstream) Dial(ctx context.Context, addr string) (net.Conn, error) {
	x.t.idMu.RLock()
	session, token := x.t.session, x.t.token
	x.t.idMu.RUnlock()
	return exitdial.Dial(ctx, x.t.ctx, x.t.control, session, token, addr)
}

// dialExit sends a connection through the home exit. The exit resolves
// names and refuses private addresses itself, on its own network; an IP
// literal or localhost in a denied range is refused here first. Whatever
// fails, the connection fails: it never leaves from the server's address.
func (e *egress) dialExit(ctx context.Context, rules *egressRules, t target) (net.Conn, error) {
	ip, err := netip.ParseAddr(t.host)
	if hostmatch.Under(t.host, "localhost") {
		ip, err = netip.AddrFrom4([4]byte{127, 0, 0, 1}), nil
	}
	if err == nil {
		for _, p := range netguard.Ranges {
			if p.Contains(ip.Unmap()) {
				e.refused(contract.ViolationPrivateNetwork, t.addr, "")
				return nil, errDenied
			}
		}
	}
	if e.exitUp == nil {
		x := &exitError{msg: "home exit " + rules.exit + " is unavailable in this session"}
		e.refused(contract.ViolationExit, t.addr, x.msg)
		return nil, x
	}
	c, err := e.exitUp.Dial(ctx, t.addr)
	if err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			return nil, err
		}
		x := &exitError{msg: "home exit unavailable"}
		var d *exitdial.DialError
		if errors.As(err, &d) {
			x.msg = d.Message
		}
		e.refused(contract.ViolationExit, t.addr, x.msg)
		return nil, x
	}
	return &counted{Conn: c, all: &e.all}, nil
}
