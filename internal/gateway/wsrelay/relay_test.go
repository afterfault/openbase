package wsrelay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// pair returns the two ends of one WebSocket connection.
func pair(t *testing.T) (client, server *websocket.Conn) {
	t.Helper()
	ch := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ch <- c
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil) //nolint:bodyclose // Dial owns it
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(ReadLimit)
	s := <-ch
	s.SetReadLimit(ReadLimit)
	t.Cleanup(func() { _ = c.CloseNow(); _ = s.CloseNow() })
	return c, s
}

func TestFilterCopy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	user, src := pair(t)
	dst, browser := pair(t)
	done := make(chan error, 1)
	go func() {
		_, err := FilterCopy(ctx, dst, src, nil, nil, func(msg []byte) ([]byte, []byte) {
			switch string(msg) {
			case "deny":
				return nil, []byte("refused")
			case "rewrite":
				return []byte("rewritten"), nil
			}
			return msg, nil
		})
		done <- err
	}()
	read := func(c *websocket.Conn) string {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, m := range []string{"hello", "deny", "rewrite"} {
		if err := user.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(browser); got != "hello" {
		t.Fatal(got)
	}
	if got := read(user); got != "refused" {
		t.Fatal(got)
	}
	if got := read(browser); got != "rewritten" {
		t.Fatal(got)
	}
	// Binary frames (CBOR to Chromium) end the connection.
	_ = user.Write(ctx, websocket.MessageBinary, []byte{0xd8, 0x5a})
	if err := <-done; !errors.Is(err, ErrFiltered) {
		t.Fatalf("binary message: %v", err)
	}
	if _, _, err := user.Read(ctx); websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Fatalf("close %v", err)
	}
}

func TestFilterCopyLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	user, src := pair(t)
	dst, _ := pair(t)
	done := make(chan error, 1)
	go func() {
		_, err := FilterCopy(ctx, dst, src, nil, nil, func(msg []byte) ([]byte, []byte) { return msg, nil })
		done <- err
	}()
	go func() { _ = user.Write(ctx, websocket.MessageText, make([]byte, FilterLimit+1)) }()
	if err := <-done; !errors.Is(err, ErrFiltered) {
		t.Fatalf("oversized message: %v", err)
	}
}
