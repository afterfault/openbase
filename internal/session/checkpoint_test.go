// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// fakeCheckpointer is a Modal runtime's checkpoint half. Its snapshot takes
// snapDelay and, like the SDK, gives up when its context ends.
type fakeCheckpointer struct {
	runtime.Runtime
	snapDelay time.Duration
	snapErr   error
	policy    string
	agentURL  string
	restored  atomic.Int32
}

func (f *fakeCheckpointer) Checkpoint(ctx context.Context, _ string) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(f.snapDelay):
	}
	return "sn-1", f.snapErr
}

func (f *fakeCheckpointer) Restore(_ context.Context, _, session string) (runtime.Instance, error) {
	f.restored.Add(1)
	return runtime.Instance{ID: "sb-" + session, SessionID: session, AgentURL: f.agentURL, Running: true}, nil
}

func (f *fakeCheckpointer) Policy() string { return f.policy }

// fakeCheckpoints is the store's checkpoint tables in memory.
type fakeCheckpoints struct {
	mu       sync.Mutex
	sessions map[string]store.Session
	saved    map[string]store.Checkpoint
	forks    []string
}

func (f *fakeCheckpoints) Get(_ context.Context, project, id string) (store.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.sessions[id]; ok && r.ProjectID == project {
		return r, nil
	}
	return store.Session{}, contract.ErrNotFound
}

func (f *fakeCheckpoints) AddCheckpoint(ctx context.Context, c store.Checkpoint) (store.Checkpoint, error) {
	if err := ctx.Err(); err != nil {
		return c, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved[c.ID] = c
	return c, nil
}

func (f *fakeCheckpoints) GetCheckpoint(_ context.Context, project, id string) (store.Checkpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.saved[id]; ok && c.ProjectID == project {
		return c, nil
	}
	return store.Checkpoint{}, contract.ErrNotFound
}

func (f *fakeCheckpoints) DeleteCheckpoint(_ context.Context, project, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.saved[id]; ok && c.ProjectID == project {
		delete(f.saved, id)
		return nil
	}
	return contract.ErrNotFound
}

func (f *fakeCheckpoints) AddFork(_ context.Context, _, session string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forks = append(f.forks, session)
	return nil
}

func checkpointService(cp *fakeCheckpointer) (*Service, *fakeCheckpoints) {
	db := &fakeCheckpoints{sessions: map[string]store.Session{}, saved: map[string]store.Checkpoint{}}
	s := &Service{rt: cp, logger: slog.New(slog.DiscardHandler), live: map[string]*live{},
		signer: auth.NewSigner("test-secret"), http: &http.Client{}}
	s.cfg.Runtime, s.cfg.Modal.Snapshots = config.RuntimeModal, true
	s.fork.db = db
	return s, db
}

func runningSession(s *Service, db *fakeCheckpoints, id string) *live {
	db.sessions[id] = store.Session{ID: id, ProjectID: "p1", Status: store.Running}
	l := &live{id: id, sandbox: "sb-" + id, wake: make(chan struct{}, 1)}
	s.live[id] = l
	return l
}

func TestCheckpointOutlivesTheClient(t *testing.T) {
	s, db := checkpointService(&fakeCheckpointer{snapDelay: 50 * time.Millisecond, policy: "pol"})
	l := runningSession(s, db, "src")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client gave up before Modal finished the snapshot
	c, err := s.Checkpoint(ctx, "p1", "src")
	if err != nil {
		t.Fatalf("checkpoint after the client left: %v", err)
	}
	if got := db.saved[c.ID]; got.SnapshotID != "sn-1" || got.Policy != "pol" || got.SessionID != "src" {
		t.Fatalf("recorded %+v", got)
	}
	if !l.release || l.endDetail != detailCheckpointed {
		t.Fatalf("source session not ended as checkpointed: release %v detail %q", l.release, l.endDetail)
	}
}

func TestCheckpointBusyAndFailedSnapshot(t *testing.T) {
	cp := &fakeCheckpointer{snapErr: errors.New("modal down")}
	s, db := checkpointService(cp)
	l := runningSession(s, db, "src")
	l.checkpointing = true
	if _, err := s.Checkpoint(context.Background(), "p1", "src"); !errors.Is(err, ErrCheckpointBusy) {
		t.Fatalf("second checkpoint: %v", err)
	}
	l.checkpointing = false
	if _, err := s.Checkpoint(context.Background(), "p2", "src"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("another project's session: %v", err)
	}
	if _, err := s.Checkpoint(context.Background(), "p1", "src"); err == nil || !strings.Contains(err.Error(), "modal down") {
		t.Fatalf("failed snapshot: %v", err)
	}
	// A failed snapshot hands the session back and asks it to inspect its
	// sandbox, which Modal may have ended.
	if l.checkpointing || !l.inspect || l.release || len(db.saved) != 0 {
		t.Fatalf("after a failed snapshot: checkpointing %v inspect %v release %v saved %d", l.checkpointing, l.inspect, l.release, len(db.saved))
	}
	delete(s.live, "src")
	if _, err := s.Checkpoint(context.Background(), "p1", "src"); !errors.Is(err, ErrCheckpointBusy) {
		t.Fatalf("session run by another replica: %v", err)
	}
	for name, r := range map[string]store.Session{
		"recorded": {RecordSession: true}, "function": {FunctionBridge: true},
		"context": {ContextPersist: true}, "proxy": {Egress: json.RawMessage(`{"proxy":true}`)},
	} {
		r.ID, r.ProjectID, r.Status = name, "p1", store.Running
		db.sessions[name] = r
		if _, err := s.Checkpoint(context.Background(), "p1", name); !errors.Is(err, runtime.ErrUnsupported) {
			t.Errorf("%s session: %v", name, err)
		}
	}
}

func TestForkRecordsOnlyStartedForks(t *testing.T) {
	s, db := checkpointService(&fakeCheckpointer{policy: "pol"})
	db.saved["ck"] = store.Checkpoint{ID: "ck", ProjectID: "p1", SessionID: "src", SnapshotID: "sn-1", Policy: "pol", ExpiresAt: time.Now().Add(time.Hour)}
	var n atomic.Int32
	s.fork.create = func(_ context.Context, p store.CreateParams) (store.Session, error) {
		if _, ok := s.fork.starts.Load(p.ID); !ok {
			t.Error("fork started without its snapshot")
		}
		// Create returns the admitted row along with a failed start.
		if n.Add(1)%2 == 0 {
			return store.Session{ID: p.ID, Status: store.Failed}, ErrStart
		}
		return store.Session{ID: p.ID, Status: store.Running}, nil
	}
	started, err := s.Fork(context.Background(), "p1", "ck", 4, store.CreateParams{ProjectID: "p1"})
	if len(started) != 2 || !errors.Is(err, ErrStart) {
		t.Fatalf("started %d, error %v", len(started), err)
	}
	if len(db.forks) != 2 {
		t.Fatalf("%d forks recorded, want only the 2 that started", len(db.forks))
	}
	for _, f := range started {
		if f.Status != store.Running {
			t.Errorf("listed fork %s is %s", f.ID, f.Status)
		}
	}
}

func TestForkRefusals(t *testing.T) {
	cp := &fakeCheckpointer{policy: "pol"}
	s, db := checkpointService(cp)
	db.saved["ck"] = store.Checkpoint{ID: "ck", ProjectID: "p1", SessionID: "src", Policy: "pol", ExpiresAt: time.Now().Add(time.Hour)}
	db.saved["old"] = store.Checkpoint{ID: "old", ProjectID: "p1", SessionID: "src", Policy: "pol", ExpiresAt: time.Now().Add(-time.Second)}
	s.fork.create = func(context.Context, store.CreateParams) (store.Session, error) {
		t.Fatal("refused fork started")
		return store.Session{}, nil
	}
	for name, tc := range map[string]struct {
		project, id string
		n           int
		p           store.CreateParams
		want        error
	}{
		"other project": {"p2", "ck", 1, store.CreateParams{}, contract.ErrNotFound},
		"expired":       {"p1", "old", 1, store.CreateParams{}, ErrCheckpointExpired},
		"zero":          {"p1", "ck", 0, store.CreateParams{}, ErrForkCount},
		"too many":      {"p1", "ck", MaxForks + 1, store.CreateParams{}, ErrForkCount},
		"context":       {"p1", "ck", 1, store.CreateParams{ContextID: "c"}, runtime.ErrUnsupported},
	} {
		if _, err := s.Fork(context.Background(), tc.project, tc.id, tc.n, tc.p); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	// The operator changed the image or allowlists: a restored sandbox
	// would keep the old ones.
	cp.policy = "narrowed"
	if _, err := s.Fork(context.Background(), "p1", "ck", 1, store.CreateParams{}); !errors.Is(err, ErrCheckpointStale) {
		t.Fatalf("fork under changed settings: %v", err)
	}
	s.cfg.Modal.Snapshots = false
	if _, err := s.Fork(context.Background(), "p1", "ck", 1, store.CreateParams{}); !errors.Is(err, ErrCheckpointsOff) {
		t.Fatalf("fork with snapshots off: %v", err)
	}
	if err := s.DeleteCheckpoint(context.Background(), "p1", "ck"); !errors.Is(err, ErrCheckpointsOff) {
		t.Fatalf("delete with snapshots off: %v", err)
	}
	s.cfg.Modal.Snapshots = true
	if err := s.DeleteCheckpoint(context.Background(), "p2", "ck"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("delete from another project: %v", err)
	}
	if err := s.DeleteCheckpoint(context.Background(), "p1", "ck"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fork(context.Background(), "p1", "ck", 1, store.CreateParams{}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("fork of a deleted checkpoint: %v", err)
	}
}

// agentStub is a restored agent: it answers to tokens[0] until a rebind
// moves it to the token in the request.
type agentStub struct {
	mu        sync.Mutex
	token     string
	failFirst int
	dropReply bool
	// refuse answers every rebind 409, as an agent that cannot enforce
	// the fork's safe-action policy does.
	refuse  bool
	rebinds []contract.RebindRequest
}

func (a *agentStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+a.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case contract.AgentPathRebind:
		if a.refuse {
			var req contract.RebindRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			a.rebinds = append(a.rebinds, req)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"statusCode":409,"message":"the restored browser cannot enforce the fork's safe-action policy: it was checkpointed without safe-action holds"}`))
			return
		}
		if a.failFirst > 0 { // the tunnel is not passing requests yet
			a.failFirst--
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var req contract.RebindRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		a.rebinds = append(a.rebinds, req)
		a.token = req.Token
		if a.dropReply {
			w.WriteHeader(http.StatusBadGateway) // the reply is lost on the way back
			return
		}
	case contract.AgentPathHealth:
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestRestoreRebindsTheAgent(t *testing.T) {
	for name, stub := range map[string]*agentStub{
		"first try":     {},
		"tunnel not up": {failFirst: 3},
		"reply lost":    {dropReply: true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(stub)
			defer srv.Close()
			s, _ := checkpointService(&fakeCheckpointer{agentURL: srv.URL})
			stub.token = s.signer.AgentToken("src")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			l := runtime.Launch{Token: s.signer.AgentToken("fork-1")}
			i, err := s.restore(ctx, store.Session{ID: "fork-1"}, l, forkSource{snapshot: "sn-1", source: "src"})
			if err != nil || i.SessionID != "fork-1" {
				t.Fatalf("restore %+v %v", i, err)
			}
			if len(stub.rebinds) != 1 || stub.rebinds[0].SessionID != "fork-1" || stub.rebinds[0].Token != l.Token {
				t.Fatalf("rebinds %+v", stub.rebinds)
			}
			if stub.token != s.signer.AgentToken("fork-1") {
				t.Fatal("agent still answers to the source's token")
			}
		})
	}
	// An agent that never takes the rebind fails the start at its deadline.
	srv := httptest.NewServer(&agentStub{token: "someone-else"})
	defer srv.Close()
	s, _ := checkpointService(&fakeCheckpointer{agentURL: srv.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, err := s.restore(ctx, store.Session{ID: "fork-2"}, runtime.Launch{Token: "t"}, forkSource{source: "src"}); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("rebind refused until the deadline: %v", err)
	}
}

// BugReportForkMinimum: the rebind carried only the fork's identity, so
// a restored agent kept its source's hold policy whatever the project's
// minimum. It carries the fork's policy now, and an agent that refuses it
// fails the fork at once as a refusal, without starting it.
func TestRestoreGivesTheAgentTheForksHoldPolicy(t *testing.T) {
	policy := &contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", URL: "*://*/*"}},
		Minimum: &contract.SafeActionsMinimum{Mode: "hold"}}
	stub := &agentStub{}
	srv := httptest.NewServer(stub)
	defer srv.Close()
	s, _ := checkpointService(&fakeCheckpointer{agentURL: srv.URL})
	stub.token = s.signer.AgentToken("src")
	l := runtime.Launch{Token: s.signer.AgentToken("fork-1")}
	l.Config.SafeActions = policy
	if _, err := s.restore(t.Context(), store.Session{ID: "fork-1"}, l, forkSource{snapshot: "sn-1", source: "src"}); err != nil {
		t.Fatal(err)
	}
	if len(stub.rebinds) != 1 || !reflect.DeepEqual(stub.rebinds[0].SafeActions, policy) {
		t.Fatalf("rebind carried %+v, want %+v", stub.rebinds[0].SafeActions, policy)
	}

	refusing := &agentStub{refuse: true}
	srv2 := httptest.NewServer(refusing)
	defer srv2.Close()
	s2, _ := checkpointService(&fakeCheckpointer{agentURL: srv2.URL})
	refusing.token = s2.signer.AgentToken("src")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	began := time.Now()
	_, err := s2.restore(ctx, store.Session{ID: "fork-2"}, runtime.Launch{Token: s2.signer.AgentToken("fork-2"), Config: contract.SessionConfig{SafeActions: policy}}, forkSource{snapshot: "sn-1", source: "src"})
	if !errors.Is(err, runtime.ErrUnsupported) || !strings.Contains(err.Error(), "checkpointed without safe-action holds") {
		t.Fatalf("refused rebind: %v", err)
	}
	if len(refusing.rebinds) != 1 || time.Since(began) > 2*time.Second {
		t.Fatalf("a refusal is final: %d rebinds in %v", len(refusing.rebinds), time.Since(began))
	}
}

func TestRefusedCreateReplaysTheSameRefusal(t *testing.T) {
	s := &Service{}
	detail := "unsupported by the session runtime: modal runtime: proxy 10.1.2.3 is a private address"
	r := store.Session{ID: "s1", Status: store.Failed, FailureReason: contract.FailureUnsupported, FailureDetail: detail}
	// Every replay, on any replica, reads the same row.
	for range 2 {
		_, err := s.createResult(context.Background(), r)
		if !errors.Is(err, runtime.ErrUnsupported) || !errors.Is(err, ErrStart) || err.Error() != detail {
			t.Fatalf("replayed refusal: %v", err)
		}
	}
	r.FailureReason = contract.FailureBrowserStart
	if _, err := s.createResult(context.Background(), r); errors.Is(err, runtime.ErrUnsupported) || !errors.Is(err, ErrStart) {
		t.Fatalf("browser start failure: %v", err)
	}
}

func TestCleanupLeavesSandboxesItDoesNotOwn(t *testing.T) {
	s := &Service{}
	s.cfg.Runtime = config.RuntimeModal
	recent, old := time.Now().Add(-time.Minute), time.Now().Add(-RestoreWindow-time.Minute)
	for name, tc := range map[string]struct {
		r      store.Session
		lookup error
		want   bool
	}{
		"ended session":                {store.Session{Status: store.Completed, EndedAt: &recent}, nil, true},
		"another deployment's session": {store.Session{}, contract.ErrNotFound, false},
		"fork being restored":          {store.Session{Status: store.Completed, FailureDetail: detailCheckpointed, EndedAt: &recent}, nil, false},
		"checkpointed long ago":        {store.Session{Status: store.Completed, FailureDetail: detailCheckpointed, EndedAt: &old}, nil, true},
	} {
		if got := s.removable(tc.r, tc.lookup); got != tc.want {
			t.Errorf("%s: removable %v, want %v", name, got, tc.want)
		}
	}
	s.cfg.Runtime = "docker"
	if !s.removable(store.Session{}, contract.ErrNotFound) {
		t.Error("docker: a container of an unknown session is this installation's to remove")
	}
}
