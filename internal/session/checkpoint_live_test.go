// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// fakeLiveCheckpointer is a runtime whose checkpoints leave the sandbox
// running (Firecracker) and that keeps its snapshots itself.
type fakeLiveCheckpointer struct {
	fakeCheckpointer
	mu      sync.Mutex
	deleted []string
	snaps   atomic.Int32
}

func (f *fakeLiveCheckpointer) Checkpoint(ctx context.Context, id string) (string, error) {
	f.snaps.Add(1)
	return f.fakeCheckpointer.Checkpoint(ctx, id)
}

func (f *fakeLiveCheckpointer) LiveCheckpoints() bool      { return true }
func (f *fakeLiveCheckpointer) SnapshotTTL() time.Duration { return time.Hour }
func (f *fakeLiveCheckpointer) DeleteSnapshot(_ context.Context, snap string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, snap)
	return nil
}

// liveService is a service on a live checkpointer: no Modal settings.
func liveService(cp *fakeLiveCheckpointer) (*Service, *fakeCheckpoints) {
	s, db := checkpointService(&cp.fakeCheckpointer)
	s.rt = cp
	s.cfg.Runtime, s.cfg.Modal.Snapshots = "firecracker", false
	return s, db
}

func TestLiveCheckpointKeepsTheSource(t *testing.T) {
	cp := &fakeLiveCheckpointer{fakeCheckpointer: fakeCheckpointer{policy: "pol"}}
	s, db := liveService(cp)
	if !s.CheckpointsEnabled() || s.CheckpointsEndSource() {
		t.Fatalf("live checkpointer: enabled %v, ends source %v", s.CheckpointsEnabled(), s.CheckpointsEndSource())
	}
	l := runningSession(s, db, "src")
	before := time.Now()
	c, err := s.Checkpoint(context.Background(), "p1", "src")
	if err != nil {
		t.Fatal(err)
	}
	if l.release || l.endDetail != "" || l.checkpointing {
		t.Fatalf("source after a live checkpoint: release %v detail %q checkpointing %v", l.release, l.endDetail, l.checkpointing)
	}
	// The runtime keeps its snapshot for SnapshotTTL, not Modal's week.
	if c.ExpiresAt.Before(before.Add(time.Hour)) || c.ExpiresAt.After(time.Now().Add(time.Hour)) {
		t.Fatalf("expires at %v, want an hour from now", c.ExpiresAt)
	}
	// A second checkpoint of the same session works: it is still running.
	if _, err := s.Checkpoint(context.Background(), "p1", "src"); err != nil {
		t.Fatalf("second live checkpoint: %v", err)
	}
	// Deleting the checkpoint frees its snapshot.
	if err := s.DeleteCheckpoint(context.Background(), "p1", c.ID); err != nil {
		t.Fatal(err)
	}
	if len(cp.deleted) != 1 || cp.deleted[0] != "sn-1" {
		t.Fatalf("deleted snapshots %v, want [sn-1]", cp.deleted)
	}
	if err := s.DeleteCheckpoint(context.Background(), "p1", c.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestLiveForkForksACheckpointAndDeletesIt(t *testing.T) {
	cp := &fakeLiveCheckpointer{fakeCheckpointer: fakeCheckpointer{policy: "pol"}}
	s, db := liveService(cp)
	l := runningSession(s, db, "src")
	var mu sync.Mutex
	var sources []forkSource
	s.fork.create = func(_ context.Context, p store.CreateParams) (store.Session, error) {
		f, ok := s.fork.starts.Load(p.ID)
		if !ok {
			t.Error("fork started without its snapshot")
		}
		mu.Lock()
		sources = append(sources, f.(forkSource))
		mu.Unlock()
		return store.Session{ID: p.ID, Status: store.Running}, nil
	}
	if _, err := s.ForkLive(context.Background(), "p1", "src", MaxForks+1, store.CreateParams{ProjectID: "p1"}, ForkOptions{}); !errors.Is(err, ErrForkCount) {
		t.Fatalf("too many forks: %v", err)
	}
	if len(db.saved) != 0 {
		t.Fatal("a refused fork took a checkpoint")
	}
	started, err := s.ForkLive(context.Background(), "p1", "src", 5, store.CreateParams{ProjectID: "p1"}, ForkOptions{})
	if err != nil || len(started) != 5 {
		t.Fatalf("started %d: %v", len(started), err)
	}
	for _, f := range sources {
		if f.snapshot != "sn-1" || f.source != "src" {
			t.Fatalf("fork restored from %+v", f)
		}
	}
	if l.release {
		t.Fatal("the source ended")
	}
	// The checkpoint was only the fork's means: record and snapshot are gone.
	if len(db.saved) != 0 || len(cp.deleted) != 1 {
		t.Fatalf("after the fork: %d checkpoints recorded, snapshots deleted %v", len(db.saved), cp.deleted)
	}
}

func TestModalCheckpointsStillNeedSnapshotsOn(t *testing.T) {
	s, _ := checkpointService(&fakeCheckpointer{})
	if !s.CheckpointsEndSource() {
		t.Fatal("a Modal checkpoint ends its source")
	}
	s.cfg.Modal.Snapshots = false
	if s.CheckpointsEnabled() {
		t.Fatal("Modal without snapshots offers checkpoints")
	}
}
