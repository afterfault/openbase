// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// inputCDP answers every command like fakeCDP and keeps the Input
// commands it was sent.
type inputCDP struct {
	mu    sync.Mutex
	input []map[string]any
}

func (f *inputCDP) start(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow() //nolint:errcheck // test
		result := json.RawMessage(`{"sessionId":"S1","targetId":"T1","targetInfos":[{"targetId":"T1","type":"page","url":"about:blank"}]}`)
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID     int64          `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &m) != nil {
				return
			}
			if strings.HasPrefix(m.Method, "Input.") {
				m.Params["method"] = m.Method
				f.mu.Lock()
				f.input = append(f.input, m.Params)
				f.mu.Unlock()
			}
			out, _ := json.Marshal(map[string]any{"id": m.ID, "result": result})
			if c.Write(context.Background(), websocket.MessageText, out) != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func (f *inputCDP) take() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.input
	f.input = nil
	return out
}

func humanBrowser(t *testing.T, human bool) (*Browser, *Tab, *inputCDP) {
	f := &inputCDP{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, err := connect(ctx, "s1", f.start(t), "token", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	b.SetHuman(human)
	tab, err := b.tab("")
	if err != nil {
		t.Fatal(err)
	}
	f.take()
	return b, tab, f
}

func TestHumanTyping(t *testing.T) {
	ctx := t.Context()
	b, tab, f := humanBrowser(t, false)
	if err := b.insert(ctx, tab, "hi you"); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); len(got) != 1 || got[0]["method"] != "Input.insertText" {
		t.Fatalf("plain typing sent %v", got)
	}
	b.SetHuman(true)
	start := time.Now()
	if err := b.insert(ctx, tab, "hi you"); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	got := f.take()
	var typed strings.Builder
	downs := 0
	for _, e := range got {
		if e["method"] != "Input.dispatchKeyEvent" {
			t.Fatalf("human typing sent %v", e)
		}
		if e["type"] == "keyDown" {
			downs++
			typed.WriteString(e["text"].(string))
		}
	}
	if downs != 6 || len(got) != 12 || typed.String() != "hi you" {
		t.Fatalf("human typing sent %d events, %d keys, %q", len(got), downs, typed.String())
	}
	if took < 6*60*time.Millisecond {
		t.Fatalf("six keys typed in %v", took)
	}
}

func TestHumanPointerAndWheel(t *testing.T) {
	ctx := t.Context()
	b, tab, f := humanBrowser(t, false)
	if err := b.moveTo(ctx, tab, 400, 300); err != nil {
		t.Fatal(err)
	}
	if got := f.take(); len(got) != 1 {
		t.Fatalf("plain move sent %d events", len(got))
	}
	b.SetHuman(true)
	// A fixed seed: the path's bend is random, and an unlucky draw can stay
	// within 5 px of the straight line, which failed this test at random.
	b.rand = rand.New(rand.NewPCG(1, 2)) //nolint:gosec // test
	if err := b.moveTo(ctx, tab, 900, 600); err != nil {
		t.Fatal(err)
	}
	got := f.take()
	if len(got) < 8 {
		t.Fatalf("human move sent %d events", len(got))
	}
	last := got[len(got)-1]
	if last["x"].(float64) != 900 || last["y"].(float64) != 600 {
		t.Fatalf("the path ends at %v", last)
	}
	// Off the straight line somewhere: a path, not a jump or a ruler.
	off := 0.0
	for _, e := range got {
		x, y := e["x"].(float64), e["y"].(float64)
		off = math.Max(off, math.Abs((600-300)*(x-400)-(900-400)*(y-300))/math.Hypot(500, 300))
	}
	if off < 5 {
		t.Fatalf("the path never leaves the straight line (%.1f px)", off)
	}
	if err := b.wheel(ctx, tab, 10, 10, 0, 450); err != nil {
		t.Fatal(err)
	}
	got = f.take()
	sum := 0.0
	for _, e := range got {
		sum += e["deltaY"].(float64)
	}
	if len(got) != 5 || math.Abs(sum-450) > 1e-9 {
		t.Fatalf("human scroll sent %d steps summing %v", len(got), sum)
	}
}

func TestHumanPath(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // test
	between := func(lo, hi float64) float64 { return lo + r.Float64()*(hi-lo) }
	for range 200 {
		a := point{between(0, 1920), between(0, 1080)}
		z := point{between(0, 1920), between(0, 1080)}
		p := humanPath(a, z, between)
		if p[len(p)-1] != z {
			t.Fatal("the path does not end on its target")
		}
		d := math.Hypot(z.x-a.x, z.y-a.y)
		for _, q := range p {
			// Never far outside the box around the two ends.
			if q.x < math.Min(a.x, z.x)-d*0.3-1 || q.x > math.Max(a.x, z.x)+d*0.3+1 || q.y < math.Min(a.y, z.y)-d*0.3-1 || q.y > math.Max(a.y, z.y)+d*0.3+1 {
				t.Fatalf("path from %v to %v wanders to %v", a, z, q)
			}
		}
	}
}
