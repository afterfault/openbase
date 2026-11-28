// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// fakeSandboxes is a runtime whose List shows the sandboxes a test sets.
type fakeSandboxes struct {
	runtime.Runtime
	mu      sync.Mutex
	list    []runtime.Instance
	lists   int
	failRm  bool
	removed []string
	// gone, when set, says after how many List calls the owner has removed
	// every sandbox.
	gone int
}

func (f *fakeSandboxes) List(context.Context) ([]runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.gone > 0 && f.lists > f.gone {
		f.list = nil
	}
	return slices.Clone(f.list), nil
}

func (f *fakeSandboxes) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRm {
		return errors.New("remove failed")
	}
	f.removed = append(f.removed, id)
	f.list = slices.DeleteFunc(f.list, func(i runtime.Instance) bool { return i.ID == id })
	return nil
}

// fakeBlobs records removals; fail makes them fail.
type fakeBlobs struct {
	mu      sync.Mutex
	fail    bool
	removed []string
}

func (b *fakeBlobs) Put(context.Context, string, io.Reader) error { return nil }
func (b *fakeBlobs) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("not here")
}

func (b *fakeBlobs) Remove(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail {
		return errors.New("blob store down")
	}
	b.removed = append(b.removed, id)
	return nil
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type deletionFixture struct {
	db    *store.Store
	svc   *Service
	rt    *fakeSandboxes
	blobs *fakeBlobs
	log   *lockedBuffer
}

func newDeletionFixture(t *testing.T) *deletionFixture {
	t.Helper()
	db, _ := storetest.Postgres(t)
	f := &deletionFixture{db: db, rt: &fakeSandboxes{}, blobs: &fakeBlobs{}, log: &lockedBuffer{}}
	f.svc = New(t.Context(), config.Config{}, db, f.rt, f.blobs, slog.New(slog.NewTextHandler(f.log, nil)))
	return f
}

// endedSession is a finished session of project whose recording has one
// chunk.
func (f *deletionFixture) endedSession(t *testing.T, project, chunk string) string {
	t.Helper()
	ctx := t.Context()
	sess, _, err := f.db.Admit(ctx, store.CreateParams{ProjectID: project, Region: "us-west-2", RecordSession: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Ready(ctx, sess.ID, "http://agent"); err != nil {
		t.Fatal(err)
	}
	if chunk != "" {
		if _, err := f.db.AddObserveChunk(ctx, sess.ID, "recording", chunk, 10, 0, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.Finish(ctx, sess.ID, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	return sess.ID
}

// A deletion runs to the end when its caller has gone away, and the audit
// log names who asked.
func TestDeleteProjectOutlivesItsCaller(t *testing.T) {
	f := newDeletionFixture(t)
	id, err := f.db.CreateProject(t.Context(), "gone", 3)
	if err != nil {
		t.Fatal(err)
	}
	f.endedSession(t, id, "chunk-1")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d, err := f.svc.DeleteProject(ctx, id, false, "admin key from 192.0.2.1:4000")
	if err != nil || d.FinishedAt == nil {
		t.Fatalf("delete with the caller gone: %+v %v", d, err)
	}
	if !slices.Contains(f.blobs.removed, "chunk-1") {
		t.Fatalf("blobs removed: %v", f.blobs.removed)
	}
	out := f.log.String()
	for _, want := range []string{"audit: project deletion started", "audit: project deleted", "192.0.2.1:4000"} {
		if !strings.Contains(out, want) {
			t.Errorf("audit log lacks %q:\n%s", want, out)
		}
	}
}

// Refusals are audited; a deletion whose blobs cannot all be removed stays
// unfinished and a repeat call resumes it, audited as resumed.
func TestDeleteProjectBlobFailureResumes(t *testing.T) {
	f := newDeletionFixture(t)
	ctx := t.Context()
	id, err := f.db.CreateProject(ctx, "flaky", 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.Admit(ctx, store.CreateParams{ProjectID: id, Region: "us-west-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.DeleteProject(ctx, id, false, "admin key from a"); !errors.Is(err, store.ErrProjectBusy) {
		t.Fatalf("live session: %v", err)
	}
	if !strings.Contains(f.log.String(), "audit: project deletion refused") {
		t.Fatalf("refusal not audited:\n%s", f.log.String())
	}
	other, err := f.db.CreateProject(ctx, "flaky2", 3)
	if err != nil {
		t.Fatal(err)
	}
	f.endedSession(t, other, "chunk-2")
	f.blobs.fail = true
	if _, err := f.svc.DeleteProject(ctx, other, false, "admin key from b"); !errors.Is(err, ErrProjectEnding) {
		t.Fatalf("blob store down: %v", err)
	}
	f.blobs.fail = false
	d, err := f.svc.DeleteProject(ctx, other, false, "admin key from c")
	if err != nil || d.FinishedAt == nil {
		t.Fatalf("resume: %+v %v", d, err)
	}
	if !slices.Contains(f.blobs.removed, "chunk-2") {
		t.Fatalf("blobs removed on resume: %v", f.blobs.removed)
	}
	if out := f.log.String(); !strings.Contains(out, "audit: project deletion resumed") || strings.Count(out, "audit: project deletion started") != 1 {
		t.Fatalf("resume not audited as one:\n%s", out)
	}
}

// A deletion waits for the replica that owned a session to remove its
// sandbox, and removes one still left after sandboxWait itself; one it cannot
// remove leaves the deletion unfinished.
func TestDeleteProjectAwaitsSandboxes(t *testing.T) {
	f := newDeletionFixture(t)
	ctx := t.Context()
	id, err := f.db.CreateProject(ctx, "sandboxed", 3)
	if err != nil {
		t.Fatal(err)
	}
	sid := f.endedSession(t, id, "")
	pooled := runtime.Instance{ID: "warm", Pool: "default", WarmID: "w1", Running: true}
	f.rt.list = []runtime.Instance{{ID: "box", SessionID: sid, Running: true}, pooled, {ID: "unrelated", SessionID: "not-a-session"}}

	defer func(w time.Duration) { sandboxWait = w }(sandboxWait)
	sandboxWait = 0
	f.rt.failRm = true
	if _, err := f.svc.DeleteProject(ctx, id, false, "t"); !errors.Is(err, ErrProjectEnding) {
		t.Fatalf("sandbox that cannot be removed: %v", err)
	}
	if n, err := f.db.ProjectSessions(ctx, id, []string{sid}); err != nil || len(n) != 1 {
		t.Fatalf("the session was purged with its sandbox still there: %v %v", n, err)
	}
	f.rt.failRm = false
	if _, err := f.svc.DeleteProject(ctx, id, false, "t"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.rt.removed, []string{"box"}) {
		t.Fatalf("removed %v, want only the project's sandbox", f.rt.removed)
	}

	// The owner removes the sandbox within the wait: nothing is removed here.
	id2, err := f.db.CreateProject(ctx, "owned", 3)
	if err != nil {
		t.Fatal(err)
	}
	sid2 := f.endedSession(t, id2, "")
	sandboxWait = time.Minute
	f.rt.mu.Lock()
	f.rt.list, f.rt.removed, f.rt.lists, f.rt.gone = []runtime.Instance{{ID: "box2", SessionID: sid2}}, nil, 0, 3
	f.rt.mu.Unlock()
	if _, err := f.svc.DeleteProject(ctx, id2, false, "t"); err != nil {
		t.Fatal(err)
	}
	if len(f.rt.removed) != 0 || f.rt.lists < 4 {
		t.Fatalf("did not wait for the owner: removed %v after %d lists", f.rt.removed, f.rt.lists)
	}
}

// A deletion fails the project's function work and sweeps its job
// containers.
func TestDeleteProjectStopsFunctionWork(t *testing.T) {
	f := newDeletionFixture(t)
	ctx := t.Context()
	id, err := f.db.CreateProject(ctx, "fn", 3)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.db.CreateBuild(ctx, id, "index.ts", "archive", store.Lease{Owner: "replica-a", Duration: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	var leased []bool
	f.svc.OnProjectDelete(func(ctx context.Context) error {
		live, err := f.db.JobLeased(ctx, "build-"+b.ID, "replica-a")
		leased = append(leased, live)
		return err
	})
	if _, err := f.svc.DeleteProject(ctx, id, false, "t"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(leased, []bool{false}) {
		t.Fatalf("job sweep calls (lease live at each): %v", leased)
	}
}

// An MP4 render that finishes after its project was purged removes the file
// it made.
func TestFinishMP4AfterPurgeRemovesBlob(t *testing.T) {
	f := newDeletionFixture(t)
	ctx := t.Context()
	id, err := f.db.CreateProject(ctx, "mp4", 3)
	if err != nil {
		t.Fatal(err)
	}
	sid := f.endedSession(t, id, "")
	if err := f.db.QueueReplay(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ClaimReplay(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveReplay(ctx, sid, []store.ReplayPage{{Index: 0, Playlist: "#EXTM3U", Segments: []string{"seg"}}}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RequestMP4(ctx, sid); err != nil {
		t.Fatal(err)
	}
	page, ok, err := f.db.NextMP4(ctx)
	if err != nil || !ok {
		t.Fatalf("next: %v %v", ok, err)
	}
	if _, err := f.svc.DeleteProject(ctx, id, false, "t"); err != nil {
		t.Fatal(err)
	}
	f.svc.finishMP4(page, "late-mp4")
	if !slices.Contains(f.blobs.removed, "late-mp4") {
		t.Fatalf("the late MP4 was kept: %v", f.blobs.removed)
	}
}
