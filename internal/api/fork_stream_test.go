// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

func TestLiveForkRequestOptions(t *testing.T) {
	parse := func(raw string) (session.ForkOptions, error) {
		var v liveForkRequest
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		return v.options()
	}
	o, err := parse(`{}`)
	if err != nil || o.Wait != 30*time.Second || !slices.Equal(o.Carry, []string{"indexeddb", "scroll"}) {
		t.Fatalf("defaults: %+v, %v", o, err)
	}
	if o, err = parse(`{"carry":null,"waitSec":0}`); err != nil || o.Wait != 0 || !slices.Equal(o.Carry, contract.DefaultCarry) {
		t.Fatalf("null carry, no wait: %+v, %v", o, err)
	}
	if o, err = parse(`{"carry":[]}`); err != nil || o.Carry == nil || len(o.Carry) != 0 {
		t.Fatalf("empty carry: %+v, %v", o, err)
	}
	if o, err = parse(`{"carry":["scroll","forms","scroll"],"waitSec":300}`); err != nil || !slices.Equal(o.Carry, []string{"scroll", "forms"}) || o.Wait != 300*time.Second {
		t.Fatalf("carry list: %+v, %v", o, err)
	}
	for _, raw := range []string{`{"waitSec":-1}`, `{"waitSec":301}`, `{"carry":["heap"]}`, `{"carry":["IndexedDB"]}`, `{"carry":["forms\u0000"]}`, `{"carry":[""]}`} {
		_, err := parse(raw)
		var p problem
		if !errors.As(err, &p) || p.code != http.StatusBadRequest {
			t.Errorf("%s: %v, want 400", raw, err)
		}
	}
	// Wrong types fail as any invalid body does.
	if err := body(httptest.NewRecorder(), httptest.NewRequest("POST", "/", strings.NewReader(`{"carry":"forms"}`)), &liveForkRequest{}, true); err == nil {
		t.Fatal("a carry string was accepted")
	}
}

func TestWantsStream(t *testing.T) {
	for accept, want := range map[string]bool{
		"":                                       false,
		"application/json":                       false,
		"application/x-ndjson":                   true,
		"Application/X-NDJSON; q=0.5":            true,
		"application/json, application/x-ndjson": true,
		"application/x-ndjsonx":                  false,
		"text/*;;;,application/x-ndjson":         true,
		"\x00application/x-ndjson":               false,
	} {
		r := httptest.NewRequest("POST", "/", nil)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		if got := wantsStream(liveForkRequest{}, r); got != want {
			t.Errorf("Accept %q: stream %v, want %v", accept, got, want)
		}
	}
	if !wantsStream(liveForkRequest{Stream: true}, httptest.NewRequest("POST", "/", nil)) {
		t.Fatal("stream: true did not stream")
	}
}

// A streamed answer, through a real server: 201 and ndjson with the first
// line, which the client reads while the next fork is still starting; then
// one line per fork and a summary; lines from several goroutines never mix.
func TestForkStreamLines(t *testing.T) {
	a := &API{}
	view := func(i int) forkSession {
		return a.forkView(session.Fork{Session: store.Session{ID: "f" + strings.Repeat("x", i), Status: store.Pending},
			Carried: &contract.Carried{Cookies: 1, IndexedDB: &contract.CarriedIDB{Records: 2}, Skipped: []contract.CarrySkip{}}})
	}
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		st := &forkStream{w: w, rc: http.NewResponseController(w)}
		st.line(view(0))
		<-release // the second fork is still starting
		var wg sync.WaitGroup
		for i := 1; i < 20; i++ {
			wg.Go(func() { st.line(view(i)) })
		}
		wg.Wait()
		st.line(liveForkSummary{SourceID: "src", Failed: 1, Error: "capacity"})
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	// The request and the first line both come within 5 s, or the answer
	// is not streamed.
	type answer struct {
		resp  *http.Response
		r     *bufio.Reader
		first string
		err   error
	}
	got := make(chan answer, 1)
	go func() {
		resp, err := http.Post(srv.URL, "application/json", nil) //nolint:noctx,bodyclose // test server; the body is closed below
		if err != nil {
			got <- answer{err: err}
			return
		}
		r := bufio.NewReader(resp.Body)
		l, err := r.ReadString('\n')
		got <- answer{resp: resp, r: r, first: l, err: err}
	}()
	var ans answer
	select {
	case ans = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the first fork's line did not arrive while the next fork was starting")
	}
	if ans.err != nil {
		t.Fatal(ans.err)
	}
	resp, r := ans.resp, ans.r
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 201 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("status %d, type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var m0 map[string]any
	if err := json.Unmarshal([]byte(ans.first), &m0); err != nil || m0["id"] != "f" {
		t.Fatalf("first line %q: %v", ans.first, err)
	}
	close(release)
	var lines []map[string]any
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			break
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		lines = append(lines, m)
	}
	if len(lines) != 20 {
		t.Fatalf("%d more lines", len(lines))
	}
	for _, m := range lines[:19] {
		c, ok := m["carried"].(map[string]any)
		if m["id"] == nil || !ok || c["indexeddb"].(map[string]any)["records"] != float64(2) {
			t.Fatalf("fork line %v", m)
		}
	}
	if last := lines[19]; last["sourceId"] != "src" || last["failed"] != float64(1) || last["error"] != "capacity" || last["sessions"] != nil {
		t.Fatalf("summary %v", last)
	}
}

// Every line is written under its own write deadline, so a client that
// stopped reading cannot hold the forks' goroutines.
func TestForkStreamLinesHaveADeadline(t *testing.T) {
	d := &deadlineWriter{ResponseRecorder: *httptest.NewRecorder()}
	st := &forkStream{w: d, rc: http.NewResponseController(d)}
	for range 3 {
		st.line(map[string]string{"id": "x"})
	}
	if len(d.at) != 3 {
		t.Fatalf("writes %d", len(d.at))
	}
	for i, dl := range d.at {
		if left := time.Until(dl); left <= 0 || left > forkLineTimeout {
			t.Fatalf("line %d had deadline %v (in %v)", i, dl, left)
		}
	}
}

// failingWriter is a client that went away.
type failingWriter struct {
	httptest.ResponseRecorder
	writes int
}

func (f *failingWriter) Write([]byte) (int, error) {
	f.writes++
	return 0, errors.New("broken pipe")
}

// A client that stops reading gets no more lines; the stream does not
// block or fail the forks.
func TestForkStreamStopsOnABrokenClient(t *testing.T) {
	w := &failingWriter{ResponseRecorder: *httptest.NewRecorder()}
	st := &forkStream{w: w, rc: http.NewResponseController(w)}
	for range 5 {
		st.line(map[string]string{"id": "x"})
	}
	if w.writes != 1 || !st.broken {
		t.Fatalf("%d writes to a broken client", w.writes)
	}
}
