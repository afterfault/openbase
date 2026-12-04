// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/store"
)

// audioPages are the test site's pages: a 440 Hz tone, and the two ends of
// a WebRTC call between two tabs, signalled over a BroadcastChannel.
var audioPages = map[string]string{
	"/tone": `<!doctype html><title>tone</title><script>
const ctx = new AudioContext(); const osc = ctx.createOscillator();
osc.frequency.value = 440; osc.connect(ctx.destination); osc.start();
ctx.resume().then(() => window.state = ctx.state);
</script>`,
	"/send": `<!doctype html><title>send</title><script>
window.state = "init";
const ch = new BroadcastChannel("call");
const gathered = pc => new Promise(r => { if (pc.iceGatheringState === "complete") r();
  pc.onicegatheringstatechange = () => pc.iceGatheringState === "complete" && r(); setTimeout(r, 3000); });
(async () => {
  const mic = await navigator.mediaDevices.getUserMedia({audio: {echoCancellation: false, noiseSuppression: false, autoGainControl: false}});
  const pc = new RTCPeerConnection();
  pc.onconnectionstatechange = () => window.state = pc.connectionState;
  mic.getTracks().forEach(t => pc.addTrack(t, mic));
  ch.onmessage = e => e.data.answer && pc.setRemoteDescription(e.data.answer);
  await pc.setLocalDescription(await pc.createOffer());
  await gathered(pc);
  ch.postMessage({offer: {type: "offer", sdp: pc.localDescription.sdp}});
  window.state = "offered";
})().catch(e => window.state = "error " + e);
</script>`,
	"/receive": `<!doctype html><title>receive</title><script>
window.state = "waiting";
const ch = new BroadcastChannel("call");
const pc = new RTCPeerConnection();
const gathered = pc => new Promise(r => { if (pc.iceGatheringState === "complete") r();
  pc.onicegatheringstatechange = () => pc.iceGatheringState === "complete" && r(); setTimeout(r, 3000); });
pc.onconnectionstatechange = () => window.state = pc.connectionState;
pc.ontrack = e => { const a = new Audio(); a.srcObject = e.streams[0]; a.play().catch(err => window.state = "play " + err); };
ch.onmessage = async e => {
  if (!e.data.offer) return;
  await pc.setRemoteDescription(e.data.offer);
  await pc.setLocalDescription(await pc.createAnswer());
  await gathered(pc);
  ch.postMessage({answer: {type: "answer", sdp: pc.localDescription.sdp}});
};
</script>`,
}

// audioSite serves audioPages over HTTPS on host: getUserMedia needs a
// secure context.
func audioSite(t *testing.T, host string) (string, string) {
	t.Helper()
	caPEM, cert := dietCA(t, host)
	mux := http.NewServeMux()
	for path, page := range audioPages {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(page))
		})
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return "https://" + ln.Addr().String(), caPEM
}

// dominantHz is the strongest whole-hertz frequency between 50 Hz and 5 kHz
// in one second of pcm, found by evaluating the DFT at every hertz (1 Hz
// resolution over a one-second window).
func dominantHz(pcm []int16, rate int) (int, float64) {
	window := pcm[:rate]
	best, bestPower, total := 0, 0.0, 0.0
	for _, v := range window {
		total += float64(v) * float64(v)
	}
	for hz := 50; hz <= 5000 && hz < rate/2; hz++ {
		// Goertzel: one DFT bin.
		coeff := 2 * math.Cos(2*math.Pi*float64(hz)/float64(rate))
		var s1, s2 float64
		for _, v := range window {
			s1, s2 = float64(v)+coeff*s1-s2, s1
		}
		if p := s1*s1 + s2*s2 - coeff*s1*s2; p > bestPower {
			best, bestPower = hz, p
		}
	}
	rms := math.Sqrt(total / float64(len(window)))
	return best, rms
}

// audioSocket opens one of a session's audio streams through the gateway.
func (f *stack) audioSocket(ctx context.Context, id, which string, rate int) (*websocket.Conn, int, error) {
	u := strings.Replace(f.base, "http", "ws", 1) + "/v1/x/sessions/" + id + "/audio/" + which + "?rate=" + strconv.Itoa(rate)
	c, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: http.Header{"X-BB-API-Key": {f.key}}}) //nolint:bodyclose // Dial owns the response body.
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	return c, status, err
}

// listenSpeaker reads seconds of the speaker after skip and returns the samples.
func listenSpeaker(t *testing.T, c *websocket.Conn, rate int, skip, seconds float64) []int16 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Duration((skip+seconds+10)*float64(time.Second)))
	defer cancel()
	var pcm []int16
	want, drop := int(seconds*float64(rate)), int(skip*float64(rate))
	for len(pcm) < drop+want {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("speaker read after %d samples: %v", len(pcm), err)
		}
		if typ != websocket.MessageBinary || len(data)%2 != 0 {
			t.Fatalf("speaker message: type %v, %d bytes", typ, len(data))
		}
		for i := 0; i < len(data); i += 2 {
			pcm = append(pcm, int16(binary.LittleEndian.Uint16(data[i:]))) // #nosec G115 -- a sample's bits
		}
	}
	return pcm[drop : drop+want]
}

func navigateTo(t *testing.T, c *websocket.Conn, id int, session, url string) {
	t.Helper()
	raw, msg := cdpTry(t, c, id, "Page.navigate", map[string]any{"url": url}, session)
	var nav struct{ ErrorText string }
	_ = json.Unmarshal(raw, &nav)
	if msg != "" || nav.ErrorText != "" {
		t.Fatalf("navigate %s: %s %s", url, msg, nav.ErrorText)
	}
}

// waitState polls the page's window.state until it is want.
func waitState(t *testing.T, c *websocket.Conn, id *int, session, want string) {
	t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		*id++
		if last = evaluate(t, c, *id, session, "String(window.state)"); last == want {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("page state %q, want %q", last, want)
}

// tone is seconds of a sine wave at hz as 16-bit mono PCM.
func tone(hz, rate int, seconds float64) []byte {
	n := int(seconds * float64(rate))
	out := make([]byte, 2*n)
	for i := range n {
		v := int16(12000 * math.Sin(2*math.Pi*float64(hz)*float64(i)/float64(rate)))
		binary.LittleEndian.PutUint16(out[2*i:], uint16(v)) // #nosec G115 -- a sample's bits
	}
	return out
}

func audioProcesses(t *testing.T, id string) bool {
	t.Helper()
	out, err := exec.Command("docker", "top", "openbase-session-"+id).CombinedOutput()
	if err != nil {
		t.Fatalf("docker top: %v %s", err, out)
	}
	return strings.Contains(string(out), "pulseaudio")
}

func timedCreate(t *testing.T, f *stack, body string) (browser, time.Duration) {
	t.Helper()
	began := time.Now()
	b := f.create(t, f.key, body)
	return b, time.Since(began)
}

func TestSessionAudio(t *testing.T) {
	network := "openbase-audio-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=audio", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site, caPEM := audioSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	caID := f.uploadCA(t, caPEM)
	body := func(audio bool) string {
		b, _ := json.Marshal(map[string]any{"browserSettings": map[string]any{"audio": audio}, "proxySettings": map[string]any{"caCertificates": []string{caID}}})
		return string(b)
	}

	t.Run("a session without audio has no audio server and refuses audio streams", func(t *testing.T) {
		b, took := timedCreate(t, f, body(false))
		t.Logf("non-audio session started in %v", took)
		if audioProcesses(t, b.ID) {
			t.Fatal("a session without audio runs pulseaudio")
		}
		r := f.call(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/audio/speaker", f.key, nil, nil)
		if r.status != http.StatusConflict || !strings.Contains(string(r.data), "audio is off") {
			t.Fatalf("speaker on a session without audio: %d %s", r.status, r.data)
		}
		f.release(t, f.key, b.ID)
	})

	b, took := timedCreate(t, f, body(true))
	t.Logf("audio session started in %v", took)
	if !audioProcesses(t, b.ID) {
		t.Fatal("an audio session runs no pulseaudio")
	}
	c := dial(t, b.ConnectURL)
	id := 10

	t.Run("the speaker carries a page's 440 Hz tone", func(t *testing.T) {
		s := openPage(t, c)
		navigateTo(t, c, id, s, site+"/tone")
		waitState(t, c, &id, s, "running")
		for _, rate := range []int{16000, 48000} {
			ws, status, err := f.audioSocket(t.Context(), b.ID, "speaker", rate)
			if err != nil {
				t.Fatalf("speaker at %d Hz: HTTP %d %v", rate, status, err)
			}
			// A failure must not hold the stream: the next subtests need
			// the session's speaker slots.
			defer ws.CloseNow() //nolint:errcheck // teardown
			pcm := listenSpeaker(t, ws, rate, 0.3, 1)
			_ = ws.Close(websocket.StatusNormalClosure, "")
			hz, periods := toneHz(pcm, rate)
			rms := level(pcm)
			t.Logf("speaker at %d Hz sample rate: %.1f Hz over %d periods, RMS %.0f", rate, hz, periods, rms)
			if hz < 437 || hz > 443 || periods < 100 || rms < 300 {
				t.Fatalf("speaker: %.1f Hz over %d periods, RMS %.0f; want 440 Hz", hz, periods, rms)
			}
		}
		id++
		_, _ = cdpTry(t, c, id, "Page.navigate", map[string]any{"url": "about:blank"}, s)
	})

	t.Run("closing streams leaves the session running; each kind is capped", func(t *testing.T) {
		var open []*websocket.Conn
		for i := range 5 {
			ws, status, err := f.audioSocket(t.Context(), b.ID, "speaker", 16000)
			if i < 4 && err != nil {
				t.Fatalf("speaker stream %d: HTTP %d %v", i+1, status, err)
			}
			if i == 4 {
				if err == nil || status != http.StatusTooManyRequests {
					t.Fatalf("fifth speaker stream: HTTP %d %v, want 429", status, err)
				}
				break
			}
			open = append(open, ws)
		}
		for _, ws := range open {
			_ = ws.CloseNow()
		}
		var got browser
		f.json(t.Context(), "GET", "/v1/sessions/"+b.ID, f.key, "").expect(t, 200, &got)
		if got.Status != store.Running {
			t.Fatalf("session after closing its audio streams: %s", got.Status)
		}
		// The agent frees the slots as the streams end.
		deadline := time.Now().Add(5 * time.Second)
		for {
			ws, status, err := f.audioSocket(t.Context(), b.ID, "speaker", 16000)
			if err == nil {
				_ = ws.Close(websocket.StatusNormalClosure, "")
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("speaker after closing the others: HTTP %d %v", status, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	})

	t.Run("PCM sent to the microphone reaches another tab over WebRTC", func(t *testing.T) {
		receive, send := openPage(t, c), openPage(t, c)
		navigateTo(t, c, id+1, receive, site+"/receive")
		id++
		waitState(t, c, &id, receive, "waiting")
		navigateTo(t, c, id+1, send, site+"/send")
		id++
		waitState(t, c, &id, send, "connected")
		waitState(t, c, &id, receive, "connected")

		mic, status, err := f.audioSocket(t.Context(), b.ID, "mic", 48000)
		if err != nil {
			t.Fatalf("mic: HTTP %d %v", status, err)
		}
		pcm := tone(1000, 48000, 6)
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			for i := 0; i < len(pcm); i += 1920 {
				if mic.Write(t.Context(), websocket.MessageBinary, pcm[i:min(i+1920, len(pcm))]) != nil {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
		speaker, status, err := f.audioSocket(t.Context(), b.ID, "speaker", 16000)
		if err != nil {
			t.Fatalf("speaker: HTTP %d %v", status, err)
		}
		heard := listenSpeaker(t, speaker, 16000, 1.5, 1)
		hz, rms := dominantHz(heard, 16000)
		t.Logf("tab B's speaker while 1000 Hz goes into the microphone: dominant %d Hz, RMS %.0f", hz, rms)
		if hz < 995 || hz > 1005 || rms < 100 {
			t.Fatalf("speaker: dominant %d Hz, RMS %.0f; want 1000 Hz", hz, rms)
		}
		<-sent
		_ = mic.Close(websocket.StatusNormalClosure, "")
		_ = speaker.Close(websocket.StatusNormalClosure, "")
	})
	f.release(t, f.key, b.ID)
}

// TestSessionStartTime times sessions without audio, for comparing an image
// against the one before it: OPENBASE_TEST_BROWSER_IMAGE picks the image.
func TestSessionStartTime(t *testing.T) {
	f := newStack(t)
	var took []time.Duration
	for range 5 {
		b, d := timedCreate(t, f, `{}`)
		if audioProcesses(t, b.ID) {
			t.Fatal("a session without audio runs pulseaudio")
		}
		took = append(took, d)
		f.release(t, f.key, b.ID)
	}
	slices.Sort(took)
	t.Logf("non-audio session start: min %v, median %v, max %v", took[0], took[len(took)/2], took[len(took)-1])
}
