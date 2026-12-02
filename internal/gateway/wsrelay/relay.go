// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package wsrelay streams CDP messages between two WebSocket peers.
package wsrelay

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// ReadLimit applies to a whole, possibly fragmented, WebSocket message.
const ReadLimit = 256 << 20

// Upgrade checks the RFC 6455 handshake before credentials or upstream sockets are used.
func Upgrade(r *http.Request) bool {
	key, err := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
	if !r.ProtoAtLeast(1, 1) || err != nil || len(key) != 16 || r.Method != http.MethodGet ||
		r.Header.Get("Sec-WebSocket-Version") != "13" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, line := range r.Header.Values("Connection") {
		for token := range strings.SplitSeq(line, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// PrivateHTTP reaches only the specified peer and never forwards credentials on redirects.
var PrivateHTTP = &http.Client{
	Transport:     &http.Transport{MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Handshake bounds for Dial. An agent on the local network answers in
// milliseconds; one behind a remote runtime's TLS tunnel (Modal) needs a
// name lookup for a host seen for the first time, a TLS handshake across
// the internet and the tunnel's routing, which under a burst of new sessions
// can take several seconds.
const (
	LocalHandshake  = 5 * time.Second
	RemoteHandshake = 20 * time.Second
)

// HandshakeTimeout is Dial's bound for endpoint: RemoteHandshake for wss
// (a TLS tunnel), LocalHandshake otherwise.
func HandshakeTimeout(endpoint string) time.Duration {
	if strings.HasPrefix(endpoint, "wss://") || strings.HasPrefix(endpoint, "https://") {
		return RemoteHandshake
	}
	return LocalHandshake
}

// Dial opens an upstream socket with a bounded handshake.
func Dial(ctx context.Context, endpoint, token string, onPing func(context.Context, []byte) bool) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, HandshakeTimeout(endpoint))
	defer cancel()
	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	conn, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: PrivateHTTP, HTTPHeader: header, OnPingReceived: onPing}) //nolint:bodyclose // Dial owns the response body.
	if err == nil {
		conn.SetReadLimit(ReadLimit)
	}
	return conn, err
}

// Tap observes one message. Finish runs before the final fragment reaches the peer.
type Tap interface {
	io.Writer
	Finish()
	Abort()
}

// Copy forwards data without retaining a whole message in memory. It returns true
// on a source read failure and false on a destination write failure.
//
// A message that fits in the 32 KiB buffer (nearly every CDP command and most
// replies) is forwarded as one frame. Larger ones are streamed in fragments, so
// memory stays bounded whatever the peer sends.
func Copy(ctx context.Context, dst, src *websocket.Conn, activity func(), observe func() Tap) (bool, error) {
	return CopyTracked(ctx, dst, src, activity, observe, nil)
}

// Progress records whether a message from the source is part way through:
// begun but not yet forwarded whole. A peer that answers pings only while
// it reads (coder/websocket does) cannot answer one while it is still
// sending, nor while the relay has stopped reading it because the
// destination is slow to take the message. The zero value is ready; a nil
// *Progress records nothing.
type Progress struct{ open atomic.Bool }

// Open reports whether a message is part way through.
func (p *Progress) Open() bool { return p != nil && p.open.Load() }

func (p *Progress) set(open bool) {
	if p != nil {
		p.open.Store(open)
	}
}

// CopyTracked is Copy that also records in progress whether a message from
// src is part way through.
func CopyTracked(ctx context.Context, dst, src *websocket.Conn, activity func(), observe func() Tap, progress *Progress) (bool, error) {
	defer progress.set(false)
	buf := make([]byte, 32<<10)
	for {
		progress.set(false)
		kind, r, err := src.Reader(ctx)
		if err != nil {
			return true, err
		}
		progress.set(true)
		var tap Tap
		if observe != nil && kind == websocket.MessageText {
			tap = observe()
		}
		n, readErr := io.ReadFull(r, buf)
		if activity != nil {
			activity()
		}
		// Identity, not errors.Is: the message reader returns a bare io.EOF only
		// at the real end of a message (ReadFull turns a short one into a bare
		// ErrUnexpectedEOF). A connection cut mid-message is reported as a
		// wrapped unexpected EOF, and that prefix must never go out as a whole
		// message.
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF { //nolint:errorlint // see above
			// The whole message is in buf.
			if tap != nil {
				_, _ = tap.Write(buf[:n])
				tap.Finish()
			}
			if err := dst.Write(ctx, kind, buf[:n]); err != nil {
				return false, err
			}
			continue
		}
		if readErr != nil {
			if tap != nil {
				tap.Abort()
			}
			return true, readErr
		}
		w, err := dst.Writer(ctx, kind)
		if err != nil {
			if tap != nil {
				tap.Abort()
			}
			return false, err
		}
		for first := true; ; first = false {
			if !first {
				n, readErr = r.Read(buf)
			}
			if activity != nil {
				activity()
			}
			if n > 0 {
				if tap != nil {
					_, _ = tap.Write(buf[:n])
				}
				if _, err = w.Write(buf[:n]); err != nil {
					if tap != nil {
						tap.Abort()
					}
					return false, err
				}
			}
			if first {
				readErr = nil
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				if tap != nil {
					tap.Abort()
				}
				return true, readErr
			}
		}
		if tap != nil {
			tap.Finish()
		}
		if err = w.Close(); err != nil {
			return false, err
		}
	}
}

// FilterLimit bounds one client message the filter must read whole.
const FilterLimit = 32 << 20

// ErrFiltered closes a connection whose client sent a message the filter
// cannot check.
var ErrFiltered = errors.New("message cannot be checked")

// Filter decides one whole client text message: forward it (possibly
// rewritten) to the browser, or answer the client with reply instead.
type Filter func(msg []byte) (forward, reply []byte)

// Oversize returns a check for one client message over FilterLimit. A nil
// check refuses the message; otherwise the message is streamed to the
// browser while the check approves each piece in order, then nil at its
// end.
type Oversize func() func(piece []byte) bool

// FilterCopy is Copy for the client-to-browser direction when commands must
// be checked first: each message is read whole (up to FilterLimit) and passed
// to filter. Binary messages are refused, since Chromium can read them as
// CBOR the filter does not parse. It returns like Copy; a message over the
// limit (unless oversize approves it) or a binary one ends it with
// ErrFiltered after closing src with an explanation.
func FilterCopy(ctx context.Context, dst, src *websocket.Conn, activity func(), observe func() Tap, filter Filter, oversize Oversize) (bool, error) {
	return filterCopy(ctx, dst, src, activity, observe, filter, oversize, FilterLimit, nil)
}

// FilterCopyTracked is FilterCopy that also records in progress whether a
// message from src is part way through.
func FilterCopyTracked(ctx context.Context, dst, src *websocket.Conn, activity func(), observe func() Tap, filter Filter, oversize Oversize, progress *Progress) (bool, error) {
	return filterCopy(ctx, dst, src, activity, observe, filter, oversize, FilterLimit, progress)
}

// filterCopy is FilterCopy with the limit as a parameter, so tests can send
// messages over it without moving tens of MiB through the race detector.
func filterCopy(ctx context.Context, dst, src *websocket.Conn, activity func(), observe func() Tap, filter Filter, oversize Oversize, limit int, progress *Progress) (bool, error) {
	defer progress.set(false)
	for {
		progress.set(false)
		kind, r, err := src.Reader(ctx)
		if err != nil {
			return true, err
		}
		progress.set(true)
		if kind != websocket.MessageText {
			_ = src.Close(websocket.StatusUnsupportedData, "binary CDP messages are not accepted")
			return true, ErrFiltered
		}
		// Each piece reports activity as it arrives: a client may spend tens
		// of seconds sending one large message, and cannot answer a ping
		// until it is done.
		msg, err := io.ReadAll(io.LimitReader(activityReader{r, activity}, int64(limit)+1))
		if activity != nil {
			activity()
		}
		if err != nil {
			return true, err
		}
		if len(msg) > limit {
			var check func([]byte) bool
			if oversize != nil {
				check = oversize()
			}
			if check == nil || !check(msg) {
				_ = src.Close(websocket.StatusMessageTooBig, "CDP message too large to check")
				return true, ErrFiltered
			}
			if fromSource, err := streamChecked(ctx, dst, src, r, msg, activity, check); err != nil {
				return fromSource, err
			}
			continue
		}
		forward, reply := filter(msg)
		if reply != nil {
			if err := src.Write(ctx, websocket.MessageText, reply); err != nil {
				return true, err
			}
			continue
		}
		if observe != nil {
			if tap := observe(); tap != nil {
				_, _ = tap.Write(forward)
				tap.Finish()
			}
		}
		if err := dst.Write(ctx, websocket.MessageText, forward); err != nil {
			return false, err
		}
	}
}

// activityReader calls activity after each read that brings data.
type activityReader struct {
	r        io.Reader
	activity func()
}

func (a activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 && a.activity != nil {
		a.activity()
	}
	return n, err
}

// streamChecked forwards a message too large to hold, head first, while
// check approves every piece. Chromium acts only on whole messages, so a
// refused piece ends the browser connection before the message completes.
func streamChecked(ctx context.Context, dst, src *websocket.Conn, r io.Reader, head []byte, activity func(), check func([]byte) bool) (bool, error) {
	w, err := dst.Writer(ctx, websocket.MessageText)
	if err != nil {
		return false, err
	}
	if _, err = w.Write(head); err != nil {
		return false, err
	}
	buf := make([]byte, 32<<10)
	for {
		n, readErr := r.Read(buf)
		if activity != nil {
			activity()
		}
		if n > 0 {
			if !check(buf[:n]) {
				_ = dst.CloseNow()
				_ = src.Close(websocket.StatusMessageTooBig, "CDP message too large to check")
				return true, ErrFiltered
			}
			if _, err = w.Write(buf[:n]); err != nil {
				return false, err
			}
		}
		if readErr == io.EOF {
			// The end of the message lets check refuse one that is incomplete
			// or malformed before the browser receives its last frame.
			if !check(nil) {
				_ = dst.CloseNow()
				_ = src.Close(websocket.StatusMessageTooBig, "CDP message too large to check")
				return true, ErrFiltered
			}
			return false, w.Close()
		}
		if readErr != nil {
			return true, readErr
		}
	}
}

// TargetID accepts a single opaque CDP path component without URL metacharacters.
func TargetID(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for _, c := range s {
		valid := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !valid {
			return false
		}
	}
	return true
}

// HTTPError writes the common error envelope without exposing connect credentials.
func HTTPError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Status  int    `json:"statusCode"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}{status, http.StatusText(status), message})
}
