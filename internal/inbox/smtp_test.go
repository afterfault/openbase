// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"
)

const verifyMail = "From: App <no-reply@app.test>\r\n" +
	"To: user@inbox.test\r\n" +
	"Subject: =?UTF-8?Q?Verify_your_email_=E2=9C=94?=\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/alternative; boundary=\"b1\"\r\n" +
	"\r\n" +
	"--b1\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Open https://app.test/verify?token=3Dabc123&user=3D42 to verify.\r\n" +
	"--b1\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"<p>Hi</p><a href=3D\"https://app.test/verify?token=3Dabc123&amp;user=3D=\r\n" +
	"42\">Verify</a>\r\n" +
	"--b1--\r\n"

func send(addr, from string, to []string, body string) error {
	c, err := smtp.Dial(addr)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err = c.Hello("client.test"); err != nil {
		return err
	}
	if err = c.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err = c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write([]byte(body)); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func code(err error) int {
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code
	}
	return 0
}

func TestSMTPDeliversMultipartWithQPLink(t *testing.T) {
	s, db, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	if !strings.HasSuffix(b.Address, "@inbox.test") {
		t.Fatalf("address %q not under the configured domain", b.Address)
	}
	if err := send(addr, "bounce@app.test", []string{strings.ToUpper(b.Address)}, verifyMail); err != nil {
		t.Fatal(err)
	}
	msgs := db.messages()
	if len(msgs) != 1 {
		t.Fatalf("stored %d messages, want 1", len(msgs))
	}
	m := msgs[0]
	want := "https://app.test/verify?token=abc123&user=42"
	if m.InboxID != b.ID || m.From != "no-reply@app.test" || m.Subject != "Verify your email \u2714" {
		t.Fatalf("message %+v", m)
	}
	if !slices.Equal(m.Links, []string{want}) {
		t.Fatalf("links %q, want [%q]", m.Links, want)
	}
	if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, "<a href=") || !slices.Equal(m.To, []string{"user@inbox.test"}) {
		t.Fatalf("text %q html %q to %q", m.Text, m.HTML, m.To)
	}
	if m.Size == 0 {
		t.Fatal("size not recorded")
	}
}

func TestSMTPStoresOncePerInbox(t *testing.T) {
	s, db, addr := startServer(t, nil)
	a, b := mustInbox(t, s, "p1"), mustInbox(t, s, "p2")
	if err := send(addr, "x@app.test", []string{a.Address, b.Address, a.Address}, "Subject: hi\r\n\r\nbody\r\n"); err != nil {
		t.Fatal(err)
	}
	msgs := db.messages()
	if len(msgs) != 2 || msgs[0].InboxID != a.ID || msgs[1].InboxID != b.ID {
		t.Fatalf("messages %+v", msgs)
	}
	// No To header: the envelope recipients are recorded.
	if !slices.Equal(msgs[0].To, []string{a.Address, b.Address}) {
		t.Fatalf("to %q", msgs[0].To)
	}
}

func TestSMTPRejectsUnknownAndForeignRecipients(t *testing.T) {
	s, _, addr := startServer(t, nil)
	mustInbox(t, s, "p1")
	if err := send(addr, "x@app.test", []string{"nobody@inbox.test"}, "x"); code(err) != 550 {
		t.Fatalf("unknown recipient: %v, want 550", err)
	}
	if err := send(addr, "x@app.test", []string{"someone@example.com"}, "x"); code(err) != 550 {
		t.Fatalf("relay: %v, want 550", err)
	}
}

func TestSMTPRejectsExpiredInbox(t *testing.T) {
	s, db, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	db.mu.Lock()
	db.inboxes[0].ExpiresAt = time.Now().Add(-time.Second)
	db.mu.Unlock()
	if err := send(addr, "x@app.test", []string{b.Address}, "x"); code(err) != 550 {
		t.Fatalf("expired inbox: %v, want 550", err)
	}
}

func TestSMTPOversizeIs552AndConnectionStaysUsable(t *testing.T) {
	s, db, addr := startServer(t, func(s *Service) { s.maxBytes = 1024 })
	b := mustInbox(t, s, "p1")
	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if ok, param := c.Extension("SIZE"); !ok || param != "1024" {
		t.Fatalf("SIZE extension %v %q", ok, param)
	}
	if err := c.Mail("x@app.test"); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt(b.Address); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(w, "Subject: big\r\n\r\n%s\r\n", strings.Repeat("0123456789\r\n", 300))
	if err := w.Close(); code(err) != 552 {
		t.Fatalf("oversize data: %v, want 552", err)
	}
	// The declared SIZE is checked up front too.
	if id, err := c.Text.Cmd("MAIL FROM:<x@app.test> SIZE=5000"); err != nil {
		t.Fatal(err)
	} else {
		c.Text.StartResponse(id)
		_, _, err = c.Text.ReadResponse(552)
		c.Text.EndResponse(id)
		if err != nil {
			t.Fatalf("SIZE=5000: %v", err)
		}
	}
	if err := c.Mail("x@app.test"); err != nil {
		t.Fatalf("connection unusable after 552: %v", err)
	}
	if err := c.Rcpt(b.Address); err != nil {
		t.Fatal(err)
	}
	w, _ = c.Data()
	_, _ = fmt.Fprint(w, "Subject: small\r\n\r\nok\r\n")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if msgs := db.messages(); len(msgs) != 1 || msgs[0].Subject != "small" {
		t.Fatalf("messages %+v", msgs)
	}
}

func TestSMTPDotStuffing(t *testing.T) {
	s, db, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	body := "Subject: dots\r\n\r\nfirst\r\n.hidden line\r\n..two dots\r\n.\r\nlast\r\n"
	if err := send(addr, "x@app.test", []string{b.Address}, body); err != nil {
		t.Fatal(err)
	}
	msgs := db.messages()
	if len(msgs) != 1 || msgs[0].Text != "first\r\n.hidden line\r\n..two dots\r\n.\r\nlast\r\n" {
		t.Fatalf("text %q", msgs[0].Text)
	}
}

// raw opens a plain connection for protocol-level checks.
type raw struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func dialRaw(t *testing.T, addr string) *raw {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	return &raw{t, conn, bufio.NewReader(conn)}
}

// reply reads one complete response and returns its last line.
func (r *raw) reply() string {
	r.t.Helper()
	for {
		line, err := r.r.ReadString('\n')
		if err != nil {
			r.t.Fatalf("read reply: %v", err)
		}
		if len(line) < 4 || line[3] != '-' {
			return strings.TrimRight(line, "\r\n")
		}
	}
}

func (r *raw) cmd(line, wantPrefix string) {
	r.t.Helper()
	if _, err := r.conn.Write([]byte(line + "\r\n")); err != nil {
		r.t.Fatal(err)
	}
	if got := r.reply(); !strings.HasPrefix(got, wantPrefix) {
		r.t.Fatalf("%s: got %q, want %s", line, got, wantPrefix)
	}
}

func TestSMTPCommands(t *testing.T) {
	s, db, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	r := dialRaw(t, addr)
	if g := r.reply(); !strings.HasPrefix(g, "220 inbox.test") {
		t.Fatalf("greeting %q", g)
	}
	r.cmd("MAIL FROM:<x@app.test>", "503")
	r.cmd("HELO client.test", "250")
	r.cmd("RCPT TO:<"+b.Address+">", "503")
	r.cmd("DATA", "503")
	r.cmd("NOOP", "250")
	r.cmd("VRFY someone", "252")
	r.cmd("AUTH PLAIN", "502")
	r.cmd("BOGUS", "500")
	r.cmd("MAIL FROM:<>", "250")
	r.cmd("MAIL FROM:<x@app.test>", "503")
	r.cmd("RCPT TO:bad", "501")
	r.cmd("DATA", "554")
	r.cmd("RSET", "250")
	r.cmd("MAIL FROM:<x@app.test> BODY=8BITMIME", "250")
	r.cmd("rcpt to:<"+strings.ToUpper(b.Address)+">", "250")
	r.cmd("DATA", "354")
	r.cmd("Subject: raw\r\n\r\nbody\r\n.", "250")
	r.cmd("QUIT", "221")
	if msgs := db.messages(); len(msgs) != 1 || msgs[0].From != "x@app.test" || msgs[0].Subject != "raw" {
		t.Fatalf("messages %+v", msgs)
	}
}

func TestSMTPPipelining(t *testing.T) {
	s, db, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	r := dialRaw(t, addr)
	r.reply()
	r.cmd("EHLO client.test", "250 PIPELINING")
	batch := "MAIL FROM:<x@app.test>\r\nRCPT TO:<" + b.Address + ">\r\nRCPT TO:<nope@inbox.test>\r\nDATA\r\n"
	if _, err := r.conn.Write([]byte(batch)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"250", "250", "550", "354"} {
		if got := r.reply(); !strings.HasPrefix(got, want) {
			t.Fatalf("pipelined reply %q, want %s", got, want)
		}
	}
	r.cmd("Subject: p\r\n\r\nx\r\n.", "250")
	if len(db.messages()) != 1 {
		t.Fatal("pipelined message not stored")
	}
}

func TestSMTPTooManyRecipients(t *testing.T) {
	s, _, addr := startServer(t, nil)
	r := dialRaw(t, addr)
	r.reply()
	r.cmd("HELO c", "250")
	r.cmd("MAIL FROM:<x@app.test>", "250")
	for range maxRecipients {
		r.cmd("RCPT TO:<"+mustInbox(t, s, "p1").Address+">", "250")
	}
	r.cmd("RCPT TO:<"+mustInbox(t, s, "p1").Address+">", "452")
}

func TestSMTPConnectionRecipientAndByteLimits(t *testing.T) {
	s, db, addr := startServer(t, func(s *Service) { s.connRecipients, s.connBytes = 3, 200 })
	r := dialRaw(t, addr)
	r.reply()
	r.cmd("HELO c", "250")
	// Recipients count across messages on one connection.
	r.cmd("MAIL FROM:<x@app.test>", "250")
	r.cmd("RCPT TO:<"+mustInbox(t, s, "p1").Address+">", "250")
	r.cmd("RCPT TO:<"+mustInbox(t, s, "p1").Address+">", "250")
	r.cmd("DATA", "354")
	r.cmd("Subject: one\r\n\r\nhi\r\n.", "250") // about 25 bytes, stored twice
	r.cmd("MAIL FROM:<x@app.test>", "250")
	b := mustInbox(t, s, "p1")
	r.cmd("RCPT TO:<"+b.Address+">", "250")
	r.cmd("RCPT TO:<"+mustInbox(t, s, "p1").Address+">", "452")
	// Bytes stored count across messages too: this one would pass 200.
	r.cmd("DATA", "354")
	r.cmd("Subject: two\r\n\r\n"+strings.Repeat("x", 180)+"\r\n.", "552")
	if n := len(db.messages()); n != 2 {
		t.Fatalf("%d messages stored, want 2", n)
	}
}

func TestSMTPLongLineClosesConnection(t *testing.T) {
	_, _, addr := startServer(t, nil)
	r := dialRaw(t, addr)
	r.reply()
	r.cmd("NOOP "+strings.Repeat("a", maxCommandLine), "500")
	if _, err := r.r.ReadString('\n'); err == nil {
		t.Fatal("connection still open after an overlong line")
	}
}

func TestSMTPIdleTimeout(t *testing.T) {
	_, _, addr := startServer(t, func(s *Service) { s.commandTimeout = 150 * time.Millisecond })
	r := dialRaw(t, addr)
	r.reply()
	start := time.Now()
	if _, err := r.r.ReadString('\n'); err == nil {
		t.Fatal("idle connection not closed")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("closed after %v", d)
	}
}

func TestSMTPConnectionCap(t *testing.T) {
	_, _, addr := startServer(t, func(s *Service) { s.maxConns = 1 })
	first := dialRaw(t, addr)
	first.reply()
	second := dialRaw(t, addr)
	if got := second.reply(); !strings.HasPrefix(got, "421") {
		t.Fatalf("second connection got %q, want 421", got)
	}
	first.cmd("NOOP", "250")
}

func TestSMTPStoreFailureIsTemporary(t *testing.T) {
	s, db, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	db.addErr = errors.New("database down")
	if err := send(addr, "x@app.test", []string{b.Address}, "Subject: x\r\n\r\nx\r\n"); code(err) != 451 {
		t.Fatalf("store failure: %v, want 451", err)
	}
}

func TestServeStopsOnCancel(t *testing.T) {
	s := newService(Options{Domain: "inbox.test"}, &fakeDB{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	r := dialRaw(t, ln.Addr().String())
	r.reply()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return with a connection open")
	}
	if _, err := r.r.ReadString('\n'); err == nil {
		t.Fatal("open connection survived shutdown")
	}
}

func TestSweepExpiresInboxes(t *testing.T) {
	s, db, _ := startServer(t, func(s *Service) { s.sweepEvery = 20 * time.Millisecond })
	mustInbox(t, s, "p1")
	db.mu.Lock()
	db.inboxes[0].ExpiresAt = time.Now().Add(-time.Second)
	db.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		db.mu.Lock()
		n := len(db.inboxes)
		db.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("expired inbox not swept")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
