// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package inbox is OpenBase's test inbox: a catch-all SMTP sink for addresses
// under one domain, so agents can finish signup and email-verification flows.
// The app under test sends mail to the SMTP listener; agents create fresh
// addresses and read received messages and their links through the Service
// and its REST handlers.
package inbox

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// ErrInvalid marks a request the caller must fix (REST maps it to 400).
var ErrInvalid = errors.New("invalid inbox request")

const (
	defaultDomain   = "inbox.openbase.test"
	defaultMaxBytes = 2 << 20
	defaultTTL      = 24 * time.Hour
	minTTL          = time.Minute
	maxTTL          = 7 * 24 * time.Hour
	maxWait         = 120 * time.Second
	defaultLimit    = 20
	maxLimit        = 100
	pageSize        = 25
	maxField        = 1 << 20 // text and HTML bodies, each
	// Storage caps: past them the oldest messages are evicted. Messages never
	// outlive their inbox, which lives at most maxTTL (seven days).
	perInboxMessages = 200
	projectBytes     = 100 << 20
)

// storage is the part of *store.Store the inbox uses; tests fake it.
type storage interface {
	CreateInbox(ctx context.Context, project, address string, expires time.Time) (store.Inbox, error)
	InboxByAddress(ctx context.Context, address string) (store.Inbox, error)
	ProjectInbox(ctx context.Context, project, idOrAddress string) (store.Inbox, error)
	AddInboxMessage(ctx context.Context, m store.InboxMessage, caps store.InboxCaps) (store.InboxMessage, error)
	InboxMessages(ctx context.Context, inboxID string, since time.Time, limit int) ([]store.InboxMessage, error)
	ExpireInboxes(ctx context.Context, now time.Time) (int, error)
}

// Options configures a Service.
type Options struct {
	DB       *store.Store
	Domain   string
	MaxBytes int64
	Logger   *slog.Logger
	// Authenticate resolves a REST request's API key to its project. It
	// returns contract.ErrUnauthorized for a missing or wrong key.
	Authenticate func(r *http.Request) (projectID string, err error)
}

// Query selects an inbox's messages.
type Query struct {
	// Wait long-polls up to this long (at most 120 s) for a first match.
	Wait time.Duration
	// Since returns only messages received strictly after this time.
	Since time.Time
	// SubjectContains matches a case-insensitive substring of the subject.
	SubjectContains string
	// Limit caps the result (default 20, at most 100).
	Limit int
	// Newest returns the newest matches, newest first, instead of the
	// oldest matches oldest first.
	Newest bool
}

// Service runs the SMTP sink and answers inbox queries.
type Service struct {
	db       storage
	domain   string
	maxBytes int64
	log      *slog.Logger
	auth     func(*http.Request) (string, error)
	waiters  notifier
	caps     store.InboxCaps

	connRecipients int
	connBytes      int64

	maxConns       int
	commandTimeout time.Duration
	sessionTimeout time.Duration
	sweepEvery     time.Duration
	pollEvery      time.Duration
}

// New returns a Service backed by opts.DB.
func New(opts Options) *Service { return newService(opts, opts.DB) }

func newService(opts Options, db storage) *Service {
	s := &Service{
		db:             db,
		domain:         strings.ToLower(strings.TrimSpace(opts.Domain)),
		maxBytes:       opts.MaxBytes,
		log:            opts.Logger,
		auth:           opts.Authenticate,
		maxConns:       64,
		commandTimeout: 2 * time.Minute,
		sessionTimeout: 10 * time.Minute,
		sweepEvery:     time.Minute,
		pollEvery:      2 * time.Second,
		caps:           store.InboxCaps{PerInbox: perInboxMessages, ProjectBytes: projectBytes},
		connRecipients: maxConnRecipients,
		connBytes:      maxConnBytes,
	}
	if s.domain == "" {
		s.domain = defaultDomain
	}
	if s.maxBytes <= 0 {
		s.maxBytes = defaultMaxBytes
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	return s
}

// Create registers a fresh random address @Domain for the project. ttl 0
// means 24 hours; otherwise it must be between one minute and seven days.
func (s *Service) Create(ctx context.Context, projectID string, ttl time.Duration) (store.Inbox, error) {
	if ttl == 0 {
		ttl = defaultTTL
	}
	if ttl < minTTL || ttl > maxTTL {
		return store.Inbox{}, fmt.Errorf("%w: ttlSeconds must be between 60 and 604800", ErrInvalid)
	}
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return store.Inbox{}, fmt.Errorf("random inbox address: %w", err)
	}
	local := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
	inbox, err := s.db.CreateInbox(ctx, projectID, local+"@"+s.domain, time.Now().Add(ttl))
	if err != nil {
		return store.Inbox{}, fmt.Errorf("create inbox: %w", err)
	}
	return inbox, nil
}

// Messages returns the project inbox's messages matching q, oldest first
// (newest first with q.Newest).
// inbox is the inbox ID or address. With q.Wait set it long-polls until at
// least one message matches or the wait ends, which returns an empty list.
func (s *Service) Messages(ctx context.Context, projectID, inbox string, q Query) ([]store.InboxMessage, error) {
	if q.Wait < 0 || q.Wait > maxWait {
		return nil, fmt.Errorf("%w: wait must be between 0 and 120 seconds", ErrInvalid)
	}
	limit := q.Limit
	if limit == 0 {
		limit = defaultLimit
	}
	if limit < 0 || limit > maxLimit {
		return nil, fmt.Errorf("%w: limit must be between 1 and 100", ErrInvalid)
	}
	b, err := s.db.ProjectInbox(ctx, projectID, inbox)
	if err != nil {
		return nil, fmt.Errorf("find inbox: %w", err)
	}
	var deadline <-chan time.Time
	if q.Wait > 0 {
		t := time.NewTimer(q.Wait)
		defer t.Stop()
		deadline = t.C
	}
	// The ticker covers deliveries this process did not see (another replica).
	tick := time.NewTicker(s.pollEvery)
	defer tick.Stop()
	for {
		arrived, release := s.waiters.watch(b.ID)
		list, err := s.match(ctx, b.ID, q, limit)
		if err != nil || len(list) > 0 || q.Wait == 0 {
			release()
			return list, err
		}
		select {
		case <-arrived:
		case <-tick.C:
		case <-deadline:
			release()
			return list, nil
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		}
		release()
	}
}

func (s *Service) match(ctx context.Context, inboxID string, q Query, limit int) ([]store.InboxMessage, error) {
	needle := strings.ToLower(q.SubjectContains)
	since := q.Since
	out := []store.InboxMessage{}
	for {
		page, err := s.db.InboxMessages(ctx, inboxID, since, pageSize)
		if err != nil {
			return nil, fmt.Errorf("list inbox messages: %w", err)
		}
		for _, m := range page {
			if needle == "" || strings.Contains(strings.ToLower(m.Subject), needle) {
				out = append(out, m)
				if len(out) == limit && !q.Newest {
					return out, nil
				}
			}
		}
		if len(page) < pageSize {
			break
		}
		since = page[len(page)-1].ReceivedAt
	}
	if q.Newest {
		// An inbox keeps at most perInboxMessages, so reading it all is bounded.
		out = out[max(len(out)-limit, 0):]
		slices.Reverse(out)
	}
	return out, nil
}

// sweep deletes expired inboxes until ctx is done.
func (s *Service) sweep(ctx context.Context) {
	t := time.NewTicker(s.sweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := s.db.ExpireInboxes(c, time.Now())
		cancel()
		switch {
		case err != nil && ctx.Err() == nil:
			s.log.Warn("inbox expiry sweep failed", "err", err)
		case n > 0:
			s.log.Debug("expired inboxes removed", "count", n)
		}
	}
}

// notifier wakes long-polls when a message for their inbox is stored.
type notifier struct {
	mu sync.Mutex
	m  map[string]*waitSet
}

type waitSet struct {
	ch chan struct{}
	n  int
}

// watch returns a channel closed by the next notify for id and a release
// function the caller must call when it stops waiting.
func (n *notifier) watch(id string) (<-chan struct{}, func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.m == nil {
		n.m = map[string]*waitSet{}
	}
	w := n.m[id]
	if w == nil {
		w = &waitSet{ch: make(chan struct{})}
		n.m[id] = w
	}
	w.n++
	var once sync.Once
	return w.ch, func() {
		once.Do(func() {
			n.mu.Lock()
			defer n.mu.Unlock()
			if w.n--; w.n == 0 && n.m[id] == w {
				delete(n.m, id)
			}
		})
	}
}

func (n *notifier) notify(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if w := n.m[id]; w != nil {
		close(w.ch)
		delete(n.m, id)
	}
}
