// Package wsrelay streams CDP messages between two WebSocket peers.
package wsrelay

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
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

// Dial opens an upstream socket with a bounded handshake.
func Dial(ctx context.Context, endpoint, token string, onPing func(context.Context, []byte) bool) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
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
func Copy(ctx context.Context, dst, src *websocket.Conn, activity func(), observe func() Tap) (bool, error) {
	buf := make([]byte, 32<<10)
	for {
		kind, r, err := src.Reader(ctx)
		if err != nil {
			return true, err
		}
		w, err := dst.Writer(ctx, kind)
		if err != nil {
			return false, err
		}
		var tap Tap
		if observe != nil && kind == websocket.MessageText {
			tap = observe()
		}
		for {
			n, readErr := r.Read(buf)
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
