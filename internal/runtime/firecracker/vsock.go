// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// GuestPort is the vsock port the guest init answers on.
const GuestPort = 52

// GuestRequest is one command to the guest init, one JSON line per request.
type GuestRequest struct {
	// Op is "status", "identity", "claim", "rand", "log" or "eth0down".
	Op string `json:"op"`
	// Identity: the clone's new MAC, address and prefix, gateway, the host's
	// wall clock and the session it serves.
	MAC        string `json:"mac,omitempty"`
	IP         string `json:"ip,omitempty"`
	Prefix     int    `json:"prefix,omitempty"`
	Gateway    string `json:"gw,omitempty"`
	GatewayMAC string `json:"gwMac,omitempty"`
	UnixNanos  int64  `json:"unixNanos,omitempty"`
	Session    string `json:"session,omitempty"`
	// Claim: the guest init posts Claim (a contract.ClaimRequest) to its
	// warm agent with the pool token Token, inside the guest. When set on an
	// "identity" request, both run in one vsock round trip.
	Token string          `json:"token,omitempty"`
	Claim json.RawMessage `json:"claim,omitempty"`
}

// GuestReply answers a GuestRequest.
type GuestReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Ready bool   `json:"ready"`
	// Claimed is true when an "identity" request also claimed the warm agent
	// in the same round trip. Older guest inits leave it false so the host
	// falls back to a separate "claim" call.
	Claimed bool `json:"claimed,omitempty"`
	// BeforeNanos is the guest's wall clock when the identity arrived, before
	// it was corrected; AfterNanos after.
	BeforeNanos int64 `json:"beforeNanos,omitempty"`
	AfterNanos  int64 `json:"afterNanos,omitempty"`
	// Rand is 16 bytes of the guest kernel's getrandom, hex.
	Rand       string `json:"rand,omitempty"`
	BootID     string `json:"bootId,omitempty"`
	TookMicros int64  `json:"tookMicros,omitempty"`
	Log        string `json:"log,omitempty"`
}

const (
	// vsockDialTimeout bounds the vsock CONNECT handshake so a stalled
	// pre-reset connect retries quickly.
	vsockDialTimeout = 3 * time.Second
)

// vsockCallTimeout bounds an accepted vsock request when the caller's context
// carries no deadline. Package var so tests can shorten it.
var vsockCallTimeout = 30 * time.Second

// DialVsock connects to a guest vsock port through Firecracker's host socket.
func DialVsock(ctx context.Context, uds string, port uint32) (net.Conn, *bufio.Reader, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", uds)
	if err != nil {
		return nil, nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })
	defer stop()
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", port); err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	if !strings.HasPrefix(line, "OK ") {
		_ = c.Close()
		return nil, nil, fmt.Errorf("vsock connect: %q", strings.TrimSpace(line))
	}
	return c, br, nil
}

// GuestCall sends one request to the guest init, retrying the connection
// until ctx ends: right after a restore the guest's vsock transport resets.
func GuestCall(ctx context.Context, uds string, req GuestRequest) (GuestReply, error) {
	var last error
	for wait := 500 * time.Microsecond; ; wait = min(wait*2, 20*time.Millisecond) {
		rep, err := guestCallOnce(ctx, uds, req)
		if err == nil {
			if !rep.OK {
				return rep, errors.New("guest: " + rep.Error)
			}
			return rep, nil
		}
		last = err
		select {
		case <-ctx.Done():
			return GuestReply{}, fmt.Errorf("%w (last: %w)", ctx.Err(), last)
		case <-time.After(wait):
		}
	}
}

func guestCallOnce(ctx context.Context, uds string, req GuestRequest) (GuestReply, error) {
	// Bound only the vsock CONNECT handshake so a stalled pre-reset connect
	// retries quickly, while an accepted request gets ctx's full deadline (or a
	// sane default upper bound when ctx has none) and honors ctx cancellation.
	dialCtx, cancel := context.WithTimeout(ctx, vsockDialTimeout)
	c, br, err := DialVsock(dialCtx, uds, GuestPort)
	cancel()
	if err != nil {
		return GuestReply{}, err
	}
	defer c.Close() //nolint:errcheck // one request per connection
	dl, ok := ctx.Deadline()
	if !ok {
		dl = time.Now().Add(vsockCallTimeout)
	}
	_ = c.SetDeadline(dl)
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })
	defer stop()
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return GuestReply{}, err
	}
	line, err := br.ReadBytes('\n')
	if err != nil {
		return GuestReply{}, err
	}
	var rep GuestReply
	return rep, json.Unmarshal(line, &rep)
}
