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
	if err != nil || o.Wait != defaultForkWaitSec*time.Second || !slices.Equal(o.Carry, contract.CarryItems) {
		t.Fatalf("defaults: %+v, %v", o, err)
	}
	if o, err = parse(`{"carry":null,"waitSec":0}`); err != nil || o.Wait != 0 || !slices.Equal(o.Carry, contract.CarryItems) {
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

// A streamed answer: 201 and ndjson with the first line, then one line per
// fork as it comes and a summary; lines from several goroutines never mix.
func TestForkStreamLines(t *testing.T) {
	rec := httptest.NewRecorder()
	st := &forkStream{w: rec, rc: http.NewResponseController(rec)}
	a := &API{}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			st.line(a.forkView(session.Fork{Session: store.Session{ID: "f" + strings.Repeat("x", i), Status: store.Pending},
				Carried: &contract.Carried{Cookies: 1, IndexedDB: &contract.CarriedIDB{Records: 2}, Skipped: []contract.CarrySkip{}}}))
		})
	}
	wg.Wait()
	st.line(liveForkSummary{SourceID: "src", Failed: 1, Error: "capacity"})
	if rec.Code != 201 || rec.Header().Get("Content-Type") != "application/x-ndjson" || !rec.Flushed {
		t.Fatalf("status %d, type %q, flushed %v", rec.Code, rec.Header().Get("Content-Type"), rec.Flushed)
	}
	sc := bufio.NewScanner(rec.Body)
	var lines []map[string]any
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		lines = append(lines, m)
	}
	if len(lines) != 21 {
		t.Fatalf("%d lines", len(lines))
	}
	for _, m := range lines[:20] {
		c, ok := m["carried"].(map[string]any)
		if m["id"] == nil || !ok || c["indexeddb"].(map[string]any)["records"] != float64(2) {
			t.Fatalf("fork line %v", m)
		}
	}
	if last := lines[20]; last["sourceId"] != "src" || last["failed"] != float64(1) || last["error"] != "capacity" || last["sessions"] != nil {
		t.Fatalf("summary %v", last)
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
