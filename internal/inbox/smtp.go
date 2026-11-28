// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

const (
	maxRecipients  = 50
	maxCommandLine = 4096     // RFC 5321 needs 512 including CRLF
	maxDataLine    = 64 << 10 // RFC 5321 needs 1000; be lenient but bounded
	maxBadCommands = 10
	storeTimeout   = 30 * time.Second
)

// Per-connection totals across messages, so one client cannot fill the
// store over a single long session.
const (
	maxConnRecipients = 100
	maxConnBytes      = 32 << 20
)

var errLineTooLong = errors.New("line too long")

// Serve accepts SMTP connections on ln until ctx is done, then closes ln and
// every open connection and returns once all of its goroutines have ended.
// It also runs the inbox expiry sweep. It returns nil after ctx ends and an
// error when the listener fails for another reason.
func (s *Service) Serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	var wg sync.WaitGroup
	wg.Go(func() { s.sweep(ctx) })
	err := s.accept(ctx, ln, &wg)
	cancel()
	stop()
	_ = ln.Close()
	wg.Wait()
	return err
}

func (s *Service) accept(ctx context.Context, ln net.Listener, wg *sync.WaitGroup) error {
	slots := make(chan struct{}, s.maxConns)
	var backoff time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("smtp listener: %w", err)
			}
			backoff = min(max(2*backoff, 5*time.Millisecond), time.Second)
			s.log.Warn("smtp accept failed", "err", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			continue
		}
		backoff = 0
		select {
		case slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-slots }()
				s.serveConn(ctx, conn)
			})
		default:
			wg.Go(func() { refuse(conn) })
		}
	}
}

func refuse(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("421 4.3.2 Too many connections, try again later\r\n"))
}

// smtpConn is one client connection; only its own goroutine touches it.
type smtpConn struct {
	s        *Service
	conn     net.Conn
	r        *bufio.Reader
	w        *bufio.Writer
	deadline time.Time
	helo     bool
	inMail   bool
	from     string
	rcpts    []store.Inbox
	envTo    []string
	bad      int
	// Totals for the whole connection, across messages.
	accepted int   // recipients accepted
	stored   int64 // bytes stored (message size times recipients)
}

func (s *Service) serveConn(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	c := &smtpConn{
		s: s, conn: conn,
		r:        bufio.NewReaderSize(conn, maxDataLine),
		w:        bufio.NewWriter(conn),
		deadline: time.Now().Add(s.sessionTimeout),
	}
	if !c.reply(220, s.domain+" OpenBase test inbox ESMTP ready") {
		return
	}
	for {
		line, err := c.readLine(maxCommandLine)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				c.reply(500, "5.5.2 Line too long")
			}
			return
		}
		if !c.command(ctx, string(line)) {
			return
		}
	}
}

// readLine reads one line without its line ending, bounded by limit bytes and
// by the per-command and per-connection deadlines.
func (c *smtpConn) readLine(limit int) ([]byte, error) {
	_ = c.conn.SetReadDeadline(earliest(time.Now().Add(c.s.commandTimeout), c.deadline))
	line, err := c.r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) || len(line) > limit {
		return nil, errLineTooLong
	}
	if err != nil {
		return nil, err
	}
	line = bytes.TrimSuffix(line[:len(line)-1], []byte("\r"))
	return line, nil
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// reply writes one (possibly multi-line) response and reports success.
func (c *smtpConn) reply(code int, lines ...string) bool {
	_ = c.conn.SetWriteDeadline(earliest(time.Now().Add(c.s.commandTimeout), c.deadline))
	for i, l := range lines {
		sep := " "
		if i < len(lines)-1 {
			sep = "-"
		}
		_, _ = fmt.Fprintf(c.w, "%d%s%s\r\n", code, sep, l)
	}
	return c.w.Flush() == nil
}

func (c *smtpConn) reset() {
	c.inMail, c.from, c.rcpts, c.envTo = false, "", nil, nil
}

// command handles one command line and reports whether to keep the
// connection open.
func (c *smtpConn) command(ctx context.Context, line string) bool {
	verb, arg, _ := strings.Cut(line, " ")
	arg = strings.TrimSpace(arg)
	var ok bool
	switch strings.ToUpper(verb) {
	case "HELO", "EHLO":
		if arg == "" {
			ok = c.fail(501, "5.5.4 Domain name required")
			break
		}
		c.helo = true
		c.reset()
		if strings.EqualFold(verb, "HELO") {
			ok = c.reply(250, c.s.domain)
		} else {
			ok = c.reply(250, c.s.domain+" greets "+printable(arg), "SIZE "+strconv.FormatInt(c.s.maxBytes, 10), "8BITMIME", "PIPELINING")
		}
	case "MAIL":
		ok = c.mail(arg)
	case "RCPT":
		ok = c.rcpt(ctx, arg)
	case "DATA":
		ok = c.data(ctx)
	case "RSET":
		c.reset()
		ok = c.reply(250, "2.0.0 OK")
	case "NOOP":
		ok = c.reply(250, "2.0.0 OK")
	case "VRFY":
		ok = c.reply(252, "2.5.0 Cannot VRFY user, but will accept message for known inboxes")
	case "QUIT":
		c.reply(221, "2.0.0 Bye")
		return false
	case "STARTTLS", "AUTH", "EXPN", "TURN", "ETRN", "BDAT":
		ok = c.fail(502, "5.5.1 Command not implemented")
	default:
		ok = c.fail(500, "5.5.2 Command unrecognized")
	}
	return ok
}

// fail sends an error reply and counts it; too many errors end the session.
func (c *smtpConn) fail(code int, text string) bool {
	c.bad++
	if c.bad >= maxBadCommands {
		c.reply(421, "4.7.0 Too many errors, closing connection")
		return false
	}
	return c.reply(code, text)
}

func (c *smtpConn) mail(arg string) bool {
	if !c.helo {
		return c.fail(503, "5.5.1 Send HELO or EHLO first")
	}
	if c.inMail {
		return c.fail(503, "5.5.1 Sender already specified")
	}
	rest, ok := cutPrefixFold(arg, "FROM:")
	if !ok {
		return c.fail(501, "5.5.4 Syntax: MAIL FROM:<address>")
	}
	addr, params, ok := parsePath(rest)
	if !ok {
		return c.fail(501, "5.1.7 Bad sender address syntax")
	}
	for _, p := range strings.Fields(params) {
		k, v, _ := strings.Cut(p, "=")
		switch strings.ToUpper(k) {
		case "SIZE":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return c.fail(501, "5.5.4 Bad SIZE parameter")
			}
			if n > c.s.maxBytes {
				return c.reply(552, "5.3.4 Message size exceeds fixed maximum message size")
			}
		case "BODY":
		default:
			return c.fail(555, "5.5.4 Unsupported MAIL parameter")
		}
	}
	c.inMail, c.from = true, printable(addr)
	return c.reply(250, "2.1.0 OK")
}

func (c *smtpConn) rcpt(ctx context.Context, arg string) bool {
	if !c.inMail {
		return c.fail(503, "5.5.1 Need MAIL command first")
	}
	rest, ok := cutPrefixFold(arg, "TO:")
	if !ok {
		return c.fail(501, "5.5.4 Syntax: RCPT TO:<address>")
	}
	addr, _, ok := parsePath(rest)
	local, domain, hasAt := strings.Cut(strings.ToLower(addr), "@")
	if !ok || !hasAt || local == "" || strings.Contains(domain, "@") {
		return c.fail(501, "5.1.3 Bad recipient address syntax")
	}
	if domain != c.s.domain {
		return c.fail(550, "5.7.1 Relaying denied")
	}
	if len(c.rcpts) >= maxRecipients {
		return c.reply(452, "4.5.3 Too many recipients")
	}
	if c.accepted >= c.s.connRecipients {
		return c.reply(452, "4.5.3 Too many recipients for this connection")
	}
	lookup, cancel := context.WithTimeout(ctx, storeTimeout)
	inbox, err := c.s.db.InboxByAddress(lookup, local+"@"+domain)
	cancel()
	switch {
	case errors.Is(err, contract.ErrNotFound):
		return c.fail(550, "5.1.1 Mailbox unavailable")
	case err != nil:
		c.s.log.Warn("inbox lookup failed", "err", err)
		return c.reply(451, "4.3.0 Temporary lookup failure, try again later")
	}
	for _, b := range c.rcpts {
		if b.ID == inbox.ID {
			return c.reply(250, "2.1.5 OK")
		}
	}
	c.rcpts = append(c.rcpts, inbox)
	c.envTo = append(c.envTo, inbox.Address)
	c.accepted++
	return c.reply(250, "2.1.5 OK")
}

func (c *smtpConn) data(ctx context.Context) bool {
	if !c.inMail {
		return c.fail(503, "5.5.1 Need MAIL command first")
	}
	if len(c.rcpts) == 0 {
		return c.fail(554, "5.5.1 No valid recipients")
	}
	if !c.reply(354, "Start mail input; end with <CRLF>.<CRLF>") {
		return false
	}
	var buf bytes.Buffer
	over := false
	for {
		line, err := c.readLine(maxDataLine)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				c.reply(500, "5.5.2 Line too long")
			}
			return false
		}
		if len(line) == 1 && line[0] == '.' {
			break
		}
		if len(line) > 0 && line[0] == '.' {
			line = line[1:]
		}
		if over {
			continue
		}
		if int64(buf.Len()+len(line)+2) > c.s.maxBytes {
			over = true
			buf = bytes.Buffer{}
			continue
		}
		buf.Write(line)
		buf.WriteString("\r\n")
	}
	defer c.reset()
	if over {
		return c.reply(552, "5.3.4 Message exceeds the size limit")
	}
	size := int64(buf.Len()) * int64(len(c.rcpts))
	if c.stored+size > c.s.connBytes {
		return c.reply(552, "5.3.4 Too much mail on this connection")
	}
	c.stored += size
	return c.deliver(ctx, buf.Bytes())
}

// deliver stores the message once per accepted inbox.
func (c *smtpConn) deliver(ctx context.Context, raw []byte) bool {
	p := parseMessage(raw)
	if p.From == "" {
		p.From = c.from
	}
	if len(p.To) == 0 {
		p.To = c.envTo
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	var first string
	for _, b := range c.rcpts {
		m, err := c.s.db.AddInboxMessage(ctx, store.InboxMessage{
			InboxID: b.ID, From: p.From, To: p.To, Subject: p.Subject,
			Text: p.Text, HTML: p.HTML, Links: p.Links, Size: int64(len(raw)),
		}, c.s.caps)
		if err != nil {
			c.s.log.Warn("inbox message not stored", "inbox", b.ID, "err", err)
			return c.reply(451, "4.3.0 Could not store message, try again later")
		}
		c.s.waiters.notify(b.ID)
		if first == "" {
			first = m.ID
		}
	}
	c.s.log.Debug("inbox message delivered", "inboxes", len(c.rcpts), "bytes", len(raw))
	return c.reply(250, "2.0.0 OK queued as "+first)
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

// parsePath splits "<path> params" and strips an RFC 5321 source route.
func parsePath(s string) (addr, params string, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "<") {
		return "", "", false
	}
	end := strings.IndexByte(s, '>')
	if end < 0 {
		return "", "", false
	}
	addr, params = s[1:end], strings.TrimSpace(s[end+1:])
	if strings.HasPrefix(addr, "@") {
		if _, a, found := strings.Cut(addr, ":"); found {
			addr = a
		}
	}
	return addr, params, true
}

// printable keeps client-supplied text safe for replies and storage.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, clean([]byte(s)))
}
