// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// fakeDB is an in-memory storage with the same semantics as the Postgres one.
type fakeDB struct {
	mu      sync.Mutex
	inboxes []store.Inbox
	msgs    []store.InboxMessage
	addErr  error
	last    time.Time
	seq     int
	caps    store.InboxCaps // the caps of the last AddInboxMessage
}

func (f *fakeDB) CreateInbox(_ context.Context, project, address string, expires time.Time) (store.Inbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	b := store.Inbox{ID: "ib-" + strings.Repeat("x", f.seq), ProjectID: project, Address: strings.ToLower(address), CreatedAt: time.Now(), ExpiresAt: expires}
	f.inboxes = append(f.inboxes, b)
	return b, nil
}

func (f *fakeDB) InboxByAddress(_ context.Context, address string) (store.Inbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.inboxes {
		if b.Address == strings.ToLower(address) && b.ExpiresAt.After(time.Now()) {
			return b, nil
		}
	}
	return store.Inbox{}, contract.ErrNotFound
}

func (f *fakeDB) ProjectInbox(_ context.Context, project, idOrAddress string) (store.Inbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.inboxes {
		if b.ProjectID == project && (b.ID == idOrAddress || b.Address == strings.ToLower(idOrAddress)) && b.ExpiresAt.After(time.Now()) {
			return b, nil
		}
	}
	return store.Inbox{}, contract.ErrNotFound
}

func (f *fakeDB) AddInboxMessage(_ context.Context, m store.InboxMessage, caps store.InboxCaps) (store.InboxMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.caps = caps
	if f.addErr != nil {
		return m, f.addErr
	}
	now := time.Now()
	if !now.After(f.last) {
		now = f.last.Add(time.Microsecond)
	}
	f.last = now
	f.seq++
	m.ID, m.ReceivedAt = "msg-"+strings.Repeat("y", f.seq), now
	f.msgs = append(f.msgs, m)
	return m, nil
}

func (f *fakeDB) InboxMessages(_ context.Context, inboxID string, since time.Time, limit int) ([]store.InboxMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []store.InboxMessage{}
	for _, m := range f.msgs {
		if m.InboxID == inboxID && m.ReceivedAt.After(since) && len(out) < limit {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeDB) ExpireInboxes(_ context.Context, now time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	keep := f.inboxes[:0]
	n := 0
	for _, b := range f.inboxes {
		if b.ExpiresAt.After(now) {
			keep = append(keep, b)
		} else {
			n++
		}
	}
	f.inboxes = keep
	return n, nil
}

func (f *fakeDB) messages() []store.InboxMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.InboxMessage(nil), f.msgs...)
}

// startServer runs a Service on a loopback listener for the test's lifetime.
func startServer(t *testing.T, tweak func(*Service)) (*Service, *fakeDB, string) {
	t.Helper()
	db := &fakeDB{}
	s := newService(Options{Domain: "Inbox.Test", MaxBytes: 64 << 10}, db)
	if tweak != nil {
		tweak(s)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after cancel")
		}
	})
	return s, db, ln.Addr().String()
}

func mustInbox(t *testing.T, s *Service, project string) store.Inbox {
	t.Helper()
	b, err := s.Create(context.Background(), project, 0)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
