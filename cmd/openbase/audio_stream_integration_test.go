// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
)

// The latency page plays a 440 Hz tone into the speaker while beep(true),
// and reports in heard the Date.now() of each change between silence and
// sound in its microphone, as an AudioWorklet sees it.
func init() {
	audioPages["/latency"] = `<!doctype html><title>latency</title>
<script type="text/worklet" id="detector">
registerProcessor("detect", class extends AudioWorkletProcessor {
  constructor() { super(); this.loud = false; this.lastLoud = 0; }
  process(inputs) {
    const ch = inputs[0][0];
    if (ch) {
      let peak = 0; for (const v of ch) peak = Math.max(peak, Math.abs(v));
      if (peak > 0.1) {
        if (!this.loud) this.port.postMessage({t: Date.now(), loud: true});
        this.loud = true; this.lastLoud = currentTime;
      } else if (this.loud && currentTime - this.lastLoud > 0.04) {
        // 40 ms of silence: a gap shorter than that is a glitch, not the end.
        this.port.postMessage({t: Date.now(), loud: false});
        this.loud = false;
      }
    }
    return true;
  }
});
</script><script>
window.state = "init"; window.heard = [];
const ctx = new AudioContext({latencyHint: "interactive"});
const osc = ctx.createOscillator(), gain = ctx.createGain(), mute = ctx.createGain();
osc.frequency.value = 440; gain.gain.value = 0; mute.gain.value = 0;
osc.connect(gain).connect(ctx.destination); osc.start();
window.beep = on => { gain.gain.setValueAtTime(on ? 1 : 0, ctx.currentTime); return Date.now(); };
const detector = document.getElementById("detector").textContent;
(async () => {
  await ctx.audioWorklet.addModule(URL.createObjectURL(new Blob([detector], {type: "text/javascript"})));
  const mic = await navigator.mediaDevices.getUserMedia({audio: {echoCancellation: false, noiseSuppression: false, autoGainControl: false}});
  const node = new AudioWorkletNode(ctx, "detect");
  node.port.onmessage = e => window.heard.push(e.data);
  ctx.createMediaStreamSource(mic).connect(node).connect(mute).connect(ctx.destination);
  await ctx.resume();
  window.state = ctx.state;
})().catch(e => window.state = "error " + e);
</script>`
}

// streamFrame is one speaker frame of the duplex stream, as it arrived.
type streamFrame struct {
	seq, dropped uint32
	captured     time.Time
	arrived      time.Time
	peak         int
	samples      int
}

// duplex is a client of a session's duplex stream: a reader goroutine
// sends every frame to frames (dropping none: the channel is large) and
// keeps the format message.
type duplex struct {
	c      *websocket.Conn
	format contract.AudioStreamMessage
	frames chan streamFrame
	pongs  chan contract.AudioStreamMessage
	// paused stops the reader, to play a slow client.
	paused atomic.Bool
	err    atomic.Value
}

func (f *stack) openDuplex(t *testing.T, id, query string) *duplex {
	t.Helper()
	u := strings.Replace(f.base, "http", "ws", 1) + "/v1/x/sessions/" + id + "/audio/stream?" + query
	// A stream closed just before may still be playing out what it was sent,
	// holding its microphone slot.
	var c *websocket.Conn
	var resp *http.Response
	var err error
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		c, resp, err = websocket.Dial(t.Context(), u, &websocket.DialOptions{HTTPHeader: map[string][]string{"X-BB-API-Key": {f.key}}}) //nolint:bodyclose // Dial owns the response body.
		if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("duplex stream %s: HTTP %d %v", query, status, err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	c.SetReadLimit(1 << 20)
	typ, data, err := c.Read(t.Context())
	if err != nil || typ != websocket.MessageText {
		t.Fatalf("first message: %v %v", typ, err)
	}
	d := &duplex{c: c, frames: make(chan streamFrame, 1<<14), pongs: make(chan contract.AudioStreamMessage, 16)}
	if err := json.Unmarshal(data, &d.format); err != nil || d.format.Type != "format" {
		t.Fatalf("first message %s: %v", data, err)
	}
	go func() {
		for {
			for d.paused.Load() {
				time.Sleep(10 * time.Millisecond)
			}
			typ, data, err := c.Read(context.Background())
			if err != nil {
				d.err.Store(err)
				close(d.frames)
				return
			}
			if typ == websocket.MessageText {
				var m contract.AudioStreamMessage
				_ = json.Unmarshal(data, &m)
				d.pongs <- m
				continue
			}
			le := binary.LittleEndian
			fr := streamFrame{arrived: time.Now(), seq: le.Uint32(data), dropped: le.Uint32(data[4:]),
				captured: time.UnixMicro(int64(le.Uint64(data[8:]))), samples: (len(data) - contract.AudioFrameHeader) / 2} // #nosec G115 -- a Unix time
			for i := contract.AudioFrameHeader; i+1 < len(data); i += 2 {
				v := int(int16(le.Uint16(data[i:]))) // #nosec G115 -- a sample's bits
				fr.peak = max(fr.peak, v, -v)
			}
			d.frames <- fr
		}
	}()
	return d
}

// next is the next frame, failing the test after 5 seconds.
func (d *duplex) next(t *testing.T) streamFrame {
	t.Helper()
	select {
	case f, ok := <-d.frames:
		if !ok {
			t.Fatalf("stream ended: %v", d.err.Load())
		}
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("no frame for 5 seconds")
	}
	return streamFrame{}
}

// drain discards the frames already received.
func (d *duplex) drain() {
	for {
		select {
		case <-d.frames:
		default:
			return
		}
	}
}

func pageMS(t *testing.T, c *websocket.Conn, id *int, s, expr string) time.Time {
	t.Helper()
	*id++
	v := evaluate(t, c, *id, s, "String("+expr+")")
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		t.Fatalf("%s: %q", expr, v)
	}
	return time.UnixMilli(ms)
}

type heardChange struct {
	T    int64
	Loud bool
}

// heard is the page's microphone changes so far.
func heard(t *testing.T, c *websocket.Conn, id *int, s string) []heardChange {
	t.Helper()
	*id++
	var out []heardChange
	if err := json.Unmarshal([]byte(evaluate(t, c, *id, s, "JSON.stringify(window.heard)")), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// waitHeard waits for the page's microphone to report loud after n
// changes and returns when it did.
func waitHeard(t *testing.T, c *websocket.Conn, id *int, s string, n int, loud bool) time.Time {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got := heard(t, c, id, s)
		for _, h := range got[min(n, len(got)):] {
			if h.Loud == loud {
				return time.UnixMilli(h.T)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the page's microphone never went loud=%v", loud)
	return time.Time{}
}

func percentiles(ds []time.Duration) (time.Duration, time.Duration, time.Duration) {
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[len(s)/2], s[len(s)*9/10], s[len(s)-1]
}

func TestSessionAudioStream(t *testing.T) {
	network := "openbase-audiostream-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=audio", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site, caPEM := audioSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	caID := f.uploadCA(t, caPEM)
	body, _ := json.Marshal(map[string]any{"browserSettings": map[string]any{"audio": true}, "proxySettings": map[string]any{"caCertificates": []string{caID}}})
	b := f.create(t, f.key, string(body))
	defer f.release(t, f.key, b.ID)
	c := dial(t, b.ConnectURL)
	id := 10
	s := openPage(t, c)
	navigateTo(t, c, id, s, site+"/latency")
	waitState(t, c, &id, s, "running")

	t.Run("bad parameters are refused before the upgrade", func(t *testing.T) {
		for _, q := range []string{"rate=44100", "frameMs=30", "queueMs=5", "queueMs=5000"} {
			r := f.call(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/audio/stream?"+q, f.key, nil, nil)
			if r.status != 400 {
				t.Errorf("%s: HTTP %d %s", q, r.status, r.data)
			}
		}
	})

	t.Run("frames carry a header and the format message describes them", func(t *testing.T) {
		for _, c := range []struct{ rate, frameMS int }{{16000, 20}, {48000, 10}} {
			d := f.openDuplex(t, b.ID, "rate="+strconv.Itoa(c.rate)+"&frameMs="+strconv.Itoa(c.frameMS))
			want := contract.AudioStreamMessage{Type: "format", Encoding: "s16le", Rate: c.rate, Channels: 1, FrameMS: c.frameMS,
				FrameSamples: c.rate * c.frameMS / 1000, HeaderBytes: 16, QueueMS: 200}
			if !reflect.DeepEqual(d.format, want) {
				t.Fatalf("format %+v, want %+v", d.format, want)
			}
			for range 10 { // parec hands over what it buffered at the start at once
				d.next(t)
			}
			first := d.next(t)
			prev := first
			for range 100 {
				fr := d.next(t)
				if fr.samples != want.FrameSamples || fr.seq != prev.seq+1 || fr.dropped != 0 || fr.captured.Before(prev.captured) {
					t.Fatalf("frame %+v after %+v", fr, prev)
				}
				prev = fr
			}
			// 100 frames take 100 frame lengths of capture time.
			span := prev.captured.Sub(first.captured)
			if wantSpan := time.Duration(100*c.frameMS) * time.Millisecond; span < wantSpan*9/10 || span > wantSpan*11/10 {
				t.Fatalf("100 frames of %d ms span %v of capture time", c.frameMS, span)
			}
			t.Logf("%d Hz, %d ms frames: 111 frames in sequence, %d samples each, capture times %v apart on average",
				c.rate, c.frameMS, want.FrameSamples, span/100)
			_ = d.c.Close(websocket.StatusNormalClosure, "")
		}
	})

	t.Run("a page's tone reaches the client within about 100 ms", func(t *testing.T) {
		for _, frameMS := range []int{10, 20} {
			d := f.openDuplex(t, b.ID, "rate=16000&frameMs="+strconv.Itoa(frameMS))
			var took []time.Duration
			for range 12 {
				pageMS(t, c, &id, s, "beep(false)")
				time.Sleep(300 * time.Millisecond)
				d.drain()
				began := pageMS(t, c, &id, s, "beep(true)")
				for {
					fr := d.next(t)
					if fr.peak > 3000 && fr.arrived.After(began) {
						took = append(took, fr.arrived.Sub(began))
						break
					}
				}
			}
			pageMS(t, c, &id, s, "beep(false)")
			t.Logf("trials: %v", took)
			p50, p90, worst := percentiles(took)
			t.Logf("page tone to client, 16000 Hz, %d ms frames, %d trials: median %v, p90 %v, max %v", frameMS, len(took), p50, p90, worst)
			if p50 > 150*time.Millisecond {
				t.Fatalf("median speaker latency %v", p50)
			}
			_ = d.c.Close(websocket.StatusNormalClosure, "")
		}
	})

	t.Run("client audio reaches the page's getUserMedia without a backlog", func(t *testing.T) {
		// continuous sends 20 ms frames all the time, silence between tones (a
		// live microphone); otherwise only the tones are sent (an agent that
		// speaks now and then).
		for _, continuous := range []bool{false, true} {
			const rate, frameMS = 16000, 20
			d := f.openDuplex(t, b.ID, "rate=16000&frameMs=20")
			size := rate * frameMS / 1000 * 2
			silence, beep := make([]byte, size), tone(1000, rate, float64(frameMS)/1000)
			var loud atomic.Bool
			var mu sync.Mutex
			var sentAt []time.Time
			ctx, stop := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			wg.Go(func() {
				tick := time.NewTicker(frameMS * time.Millisecond)
				defer tick.Stop()
				was := false
				for {
					on := loud.Load()
					if on || continuous {
						frame := silence
						if on {
							frame = beep
						}
						now := time.Now()
						if d.c.Write(ctx, websocket.MessageBinary, frame) != nil {
							return
						}
						if on && !was {
							mu.Lock()
							sentAt = append(sentAt, now)
							mu.Unlock()
						}
					}
					was = on
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
					}
				}
			})
			time.Sleep(500 * time.Millisecond)
			var took []time.Duration
			for i := range 12 {
				n := len(heard(t, c, &id, s))
				loud.Store(true)
				got := waitHeard(t, c, &id, s, n, true)
				time.Sleep(200 * time.Millisecond)
				loud.Store(false)
				waitHeard(t, c, &id, s, n+1, false)
				mu.Lock()
				took = append(took, got.Sub(sentAt[i]))
				mu.Unlock()
				time.Sleep(200 * time.Millisecond)
			}
			stop()
			wg.Wait()
			t.Logf("trials: %v", took)
			p50, p90, worst := percentiles(took)
			early, _, _ := percentiles(took[:4])
			late, _, _ := percentiles(took[len(took)-4:])
			t.Logf("client audio to page getUserMedia, 16000 Hz, 20 ms frames, continuous %v, %d trials: median %v, p90 %v, max %v; first 4 %v, last 4 %v", continuous, len(took), p50, p90, worst, early, late)
			// A backlog that builds within a stream (every stall on a busy
			// host adding to the delay for good) makes the last trials slower
			// than the first.
			if late-early > 150*time.Millisecond {
				t.Errorf("microphone latency drifted within one stream: median %v in the first 4 trials, %v in the last 4", early, late)
			}
			// Measured medians of 145 to 340 ms on a busy shared host, steady
			// within a run; most of it is buffering in the session. The bound
			// catches a backlog: one that builds up reaches a second.
			if p50 > 500*time.Millisecond {
				t.Errorf("median microphone latency %v", p50)
			}
			_ = d.c.Close(websocket.StatusNormalClosure, "")
		}
	})

	t.Run("clear drops microphone audio not yet played", func(t *testing.T) {
		d := f.openDuplex(t, b.ID, "rate=16000")
		n := len(heard(t, c, &id, s))
		// Two seconds of tone, sent at once: far ahead of real time.
		if err := d.c.Write(t.Context(), websocket.MessageBinary, tone(1000, 16000, 2)); err != nil {
			t.Fatal(err)
		}
		waitHeard(t, c, &id, s, n, true)
		time.Sleep(300 * time.Millisecond)
		cleared := time.Now()
		if err := d.c.Write(t.Context(), websocket.MessageText, []byte(`{"type":"clear"}`)); err != nil {
			t.Fatal(err)
		}
		quiet := waitHeard(t, c, &id, s, n+1, false)
		t.Logf("clear to silence in the page: %v (1.7 s of tone was still queued)", quiet.Sub(cleared))
		if quiet.Sub(cleared) > 500*time.Millisecond {
			t.Fatalf("the page heard the tone for %v after clear", quiet.Sub(cleared))
		}
		_ = d.c.Close(websocket.StatusNormalClosure, "")
	})

	t.Run("ping answers with the server clock", func(t *testing.T) {
		d := f.openDuplex(t, b.ID, "rate=16000")
		// A second of audio waits to play.
		if err := d.c.Write(t.Context(), websocket.MessageBinary, make([]byte, 32000)); err != nil {
			t.Fatal(err)
		}
		sent := time.Now()
		if err := d.c.Write(t.Context(), websocket.MessageText, []byte(`{"type":"ping","id":"abc"}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case m := <-d.pongs:
			at := time.UnixMicro(m.ServerUS)
			if m.Type != "pong" || string(m.ID) != `"abc"` || at.Before(sent.Add(-time.Second)) || at.After(time.Now().Add(time.Second)) || m.MicQueuedMS < 800 || m.MicQueuedMS > 1000 {
				t.Fatalf("pong %+v", m)
			}
			t.Logf("ping round trip %v; %d ms of microphone audio queued", time.Since(sent), m.MicQueuedMS)
		case <-time.After(5 * time.Second):
			t.Fatal("no pong")
		}
		_ = d.c.Close(websocket.StatusNormalClosure, "")
	})

	t.Run("a slow client loses old frames and catches up to live audio", func(t *testing.T) {
		d := f.openDuplex(t, b.ID, "rate=48000&frameMs=20&queueMs=200")
		d.next(t)
		d.paused.Store(true)
		time.Sleep(5 * time.Second)
		d.drain()
		d.paused.Store(false)
		resumed := time.Now()
		var oldest time.Duration
		var dropped uint32
		stale := 0
		live := time.Duration(-1)
		for time.Since(resumed) < 3*time.Second {
			fr := d.next(t)
			age := fr.arrived.Sub(fr.captured)
			oldest = max(oldest, age)
			dropped = fr.dropped
			if age > time.Second {
				stale++
			}
			if live < 0 && age < 100*time.Millisecond {
				live = time.Since(resumed)
			}
		}
		t.Logf("after a 5 s stall: %d frames dropped (%.1f s); %d frames (%v of audio) from before the stall delivered, the oldest %v old; live again (under 100 ms old) %v after resuming",
			dropped, float64(dropped)*0.02, stale, time.Duration(stale)*20*time.Millisecond, oldest, live)
		if dropped < 150 || live < 0 || live > time.Second {
			t.Fatalf("dropped %d, live after %v", dropped, live)
		}
		// What was on its way when the client stopped reading (200 ms, a
		// round trip and 100 ms) and the relay's queue (200 ms) bound how
		// much old audio it gets.
		if stale*20 > 600 {
			t.Fatalf("%d frames from before the stall were delivered", stale)
		}
		_ = d.c.Close(websocket.StatusNormalClosure, "")
	})

	t.Run("the Go example client records the speaker and feeds the microphone", func(t *testing.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "audio-stream")
		if out, err := exec.Command("go", "build", "-o", bin, "./examples/audio-stream").CombinedOutput(); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		in := filepath.Join(dir, "in.raw")
		if err := os.WriteFile(in, tone(1000, 16000, 1), 0o600); err != nil {
			t.Fatal(err)
		}
		n := len(heard(t, c, &id, s))
		pageMS(t, c, &id, s, "beep(true)")
		defer pageMS(t, c, &id, s, "beep(false)")
		out := filepath.Join(dir, "out.raw")
		cmd := exec.Command(bin, "-session", b.ID, "-seconds", "3", "-out", out, "-in", in)
		cmd.Env = append(os.Environ(), "BROWSERBASE_BASE_URL="+f.base, "OPENBASE_API_KEY="+f.key)
		log, err := cmd.CombinedOutput()
		t.Logf("example output:\n%s", log)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		pcm := make([]int16, len(raw)/2)
		for i := range pcm {
			pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:])) // #nosec G115 -- a sample's bits
		}
		if len(pcm) < 2*16000 {
			t.Fatalf("the example wrote %d samples in 3 s", len(pcm))
		}
		hz, rms := dominantHz(pcm[len(pcm)-16000:], 16000)
		if hz < 437 || hz > 443 || rms < 300 {
			t.Fatalf("the example's recording: dominant %d Hz, RMS %.0f; want 440 Hz", hz, rms)
		}
		waitHeard(t, c, &id, s, n, true)
		if !strings.Contains(string(log), "format: 16000 Hz") || !strings.Contains(string(log), "sent 1.0 s into the microphone") {
			t.Fatal("the example did not report its format and what it sent")
		}
	})

	// These run last: a long reply into the microphone can leave the next
	// speaker stream slow to deliver its first frame.
	t.Run("a whole reply sent at once leaves ping and clear working", func(t *testing.T) {
		d := f.openDuplex(t, b.ID, "rate=16000")
		n := len(heard(t, c, &id, s))
		// 90 s of speech in 64000-byte messages, as fast as the socket takes
		// them.
		chunk := tone(1000, 16000, 2)
		for range 45 {
			if err := d.c.Write(t.Context(), websocket.MessageBinary, chunk); err != nil {
				t.Fatal(err)
			}
		}
		waitHeard(t, c, &id, s, n, true)
		// The server read it all at once, so a ping behind it is answered
		// at once, and the stream stays up past its 10 s ping timeout.
		for i := range 12 {
			if err := d.c.Write(t.Context(), websocket.MessageText, []byte(`{"type":"ping","id":1}`)); err != nil {
				t.Fatal(err)
			}
			select {
			case m := <-d.pongs:
				if m.MicQueuedMS < 70000 {
					t.Fatalf("pong %+v: the reply was not all queued", m)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("no pong to ping %d within 2 s, with 90 s of audio sent: %v", i, d.err.Load())
			}
			time.Sleep(time.Second)
		}
		cleared := time.Now()
		if err := d.c.Write(t.Context(), websocket.MessageText, []byte(`{"type":"clear"}`)); err != nil {
			t.Fatal(err)
		}
		quiet := waitHeard(t, c, &id, s, n+1, false)
		t.Logf("clear behind 90 s of audio to silence in the page: %v", quiet.Sub(cleared))
		if quiet.Sub(cleared) > 500*time.Millisecond {
			t.Fatalf("the page heard the tone for %v after clear", quiet.Sub(cleared))
		}
		_ = d.c.Close(websocket.StatusNormalClosure, "")
	})

	t.Run("a dropped client's audio stops and its slots are free", func(t *testing.T) {
		d := f.openDuplex(t, b.ID, "rate=16000")
		n := len(heard(t, c, &id, s))
		for range 5 { // 10 s queued
			if err := d.c.Write(t.Context(), websocket.MessageBinary, tone(1000, 16000, 2)); err != nil {
				t.Fatal(err)
			}
		}
		waitHeard(t, c, &id, s, n, true)
		_ = d.c.CloseNow() // the connection drops: no close message
		dropped := time.Now()
		quiet := waitHeard(t, c, &id, s, n+1, false)
		// Both microphone slots: the dropped stream's and the other one.
		one, two := f.openDuplex(t, b.ID, "rate=16000"), f.openDuplex(t, b.ID, "rate=16000")
		reopened := time.Since(dropped)
		_ = one.c.Close(websocket.StatusNormalClosure, "")
		_ = two.c.Close(websocket.StatusNormalClosure, "")
		t.Logf("after a drop with 9 s queued: page silent %v after it, both slots open again %v after it", quiet.Sub(dropped), reopened)
		if quiet.Sub(dropped) > time.Second || reopened > 3*time.Second {
			t.Fatalf("silent after %v, slots open after %v", quiet.Sub(dropped), reopened)
		}
	})
}
