// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// sealCall is one POST /v1/x/seal as the agent received it.
type sealCall struct {
	Sealed bool   `json:"sealed"`
	By     string `json:"by"`
}

// sealAgent is an agent that answers seals with code (200 when 0).
type sealAgent struct {
	mu    sync.Mutex
	code  int
	calls []sealCall
}

func (a *sealAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/x/seal" || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var c sealCall
	_ = json.NewDecoder(r.Body).Decode(&c)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, c)
	if a.code != 0 && c.Sealed {
		w.WriteHeader(a.code)
	}
}

func (a *sealAgent) seen() []sealCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sealCall(nil), a.calls...)
}

// orderedCheckpointer notes how many seals the agent had seen when the
// snapshot started.
type orderedCheckpointer struct {
	*fakeCheckpointer
	agent  *sealAgent
	atSnap []int
}

func (o *orderedCheckpointer) Checkpoint(ctx context.Context, sandbox string) (string, error) {
	o.atSnap = append(o.atSnap, len(o.agent.seen()))
	return o.fakeCheckpointer.Checkpoint(ctx, sandbox)
}

// BugForkTimer (spec/tla/SafeAction.tla): a checkpoint copied the agent
// with its held requests and their timers, and the fork's timer released a
// request the source had held. The agent is sealed before the snapshot,
// unsealed when the snapshot fails, and a seal it refuses fails the
// checkpoint before any snapshot.
func TestCheckpointSealsSafeActionsFirst(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		snapErr error
		want    []sealCall
		snaps   int
	}{
		{name: "sealed then snapshot", want: []sealCall{{true, "checkpoint"}}, snaps: 1},
		{name: "failed snapshot unseals", snapErr: errors.New("modal down"), want: []sealCall{{true, "checkpoint"}, {false, ""}}, snaps: 1},
		{name: "refused seal stops the checkpoint", code: http.StatusConflict, want: []sealCall{{true, "checkpoint"}, {false, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &sealAgent{code: tc.code}
			srv := httptest.NewServer(agent)
			defer srv.Close()
			s, db := checkpointService(&fakeCheckpointer{snapErr: tc.snapErr})
			cp := &orderedCheckpointer{fakeCheckpointer: s.rt.(*fakeCheckpointer), agent: agent}
			s.rt = cp
			l := runningSession(s, db, "src")
			r := db.sessions["src"]
			r.AgentURL, r.Observe.SafeActions = srv.URL, &contract.SafeActions{Mode: "hold"}
			db.sessions["src"] = r
			_, err := s.Checkpoint(context.Background(), "p1", "src")
			switch {
			case tc.code != 0 && !errors.Is(err, ErrCheckpointBusy):
				t.Fatalf("checkpoint with a refused seal: %v", err)
			case tc.code == 0 && tc.snapErr == nil && err != nil:
				t.Fatalf("checkpoint: %v", err)
			}
			if got := agent.seen(); len(got) != len(tc.want) || (len(got) > 0 && got[0] != tc.want[0]) || (len(got) > 1 && got[1] != tc.want[1]) {
				t.Fatalf("seals %+v, want %+v", got, tc.want)
			}
			if len(cp.atSnap) != tc.snaps || (tc.snaps > 0 && cp.atSnap[0] != 1) {
				t.Fatalf("snapshots %v (seals seen at each), want %d after the seal", cp.atSnap, tc.snaps)
			}
			if tc.code != 0 && (l.checkpointing || l.release) {
				t.Fatalf("after a refused seal: checkpointing %v release %v", l.checkpointing, l.release)
			}
		})
	}
}
