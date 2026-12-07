// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

// cameraPage takes the camera (and the microphone when asked), sends them
// over an RTCPeerConnection to a second one in the same page, and reads
// what arrives: pixel() is the received video's centre colour, peak() the
// received audio's strongest frequency. window.state is "ready" once the
// script has run: Page.navigate returns before it does.
const cameraPage = `<!doctype html><title>call</title><script>
window.start = async (constraints) => {
  try {
    const local = await navigator.mediaDevices.getUserMedia(constraints);
    const a = new RTCPeerConnection(), b = new RTCPeerConnection();
    a.onicecandidate = e => e.candidate && b.addIceCandidate(e.candidate);
    b.onicecandidate = e => e.candidate && a.addIceCandidate(e.candidate);
    local.getTracks().forEach(t => a.addTrack(t, local));
    await a.setLocalDescription(await a.createOffer());
    await b.setRemoteDescription(a.localDescription);
    await b.setLocalDescription(await b.createAnswer());
    await a.setRemoteDescription(b.localDescription);
    const tracks = b.getReceivers().map(r => r.track);
    const video = tracks.find(t => t.kind === "video"), audio = tracks.find(t => t.kind === "audio");
    const v = document.createElement("video");
    v.muted = true; v.playsInline = true; v.srcObject = new MediaStream([video]);
    document.body.append(v);
    await v.play();
    const canvas = document.createElement("canvas"); canvas.width = 64; canvas.height = 36;
    const g = canvas.getContext("2d", {willReadFrequently: true});
    window.pixel = () => { g.drawImage(v, 0, 0, 64, 36); return Array.from(g.getImageData(32, 18, 1, 1).data).slice(0, 3).join(","); };
    if (audio) {
      // Chromium feeds a remote stream to Web Audio only while a media
      // element plays it; volume 0 keeps it quiet without muting the track.
      const el = new Audio(); el.volume = 0; el.srcObject = new MediaStream([audio]); await el.play();
      const ctx = new AudioContext(); await ctx.resume();
      const analyse = track => {
        const an = ctx.createAnalyser(); an.fftSize = 8192;
        ctx.createMediaStreamSource(new MediaStream([track])).connect(an);
        return () => {
          const d = new Float32Array(an.frequencyBinCount); an.getFloatFrequencyData(d);
          let best = 2; for (let i = 3; i < d.length; i++) if (d[i] > d[best]) best = i;
          return Math.round(best * ctx.sampleRate / an.fftSize) + "," + d[best].toFixed(1);
        };
      };
      window.peak = analyse(audio);
      window.sentPeak = analyse(local.getAudioTracks()[0]);
    }
    window.label = local.getVideoTracks()[0].label;
    return window.state = "live";
  } catch (e) { return window.state = "error " + e.name + ": " + e.message; }
};
window.permission = name => navigator.permissions.query({name}).then(p => p.state);
window.state = "ready";
</script>`

// solidPicture encodes a w x h picture of one colour as PNG or JPEG.
func solidPicture(t *testing.T, format string, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, 255
	}
	var b bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, &jpeg.Options{Quality: 90})
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// twoColourGIF is an animated GIF that alternates red and blue every 300 ms.
func twoColourGIF(t *testing.T) []byte {
	t.Helper()
	g := &gif.GIF{}
	for _, c := range []color.Color{color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}} {
		p := image.NewPaletted(image.Rect(0, 0, 320, 180), palette.Plan9)
		for i := range p.Pix {
			p.Pix[i] = uint8(p.Palette.Index(c)) // #nosec G115 -- a palette index
		}
		g.Image, g.Delay = append(g.Image, p), append(g.Delay, 30)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// colourName names an RGB triple "r,g,b" as red, green or blue when one
// channel clearly dominates.
func colourName(rgb string) string {
	var r, g, b int
	if _, err := fmt.Sscanf(rgb, "%d,%d,%d", &r, &g, &b); err != nil {
		return rgb
	}
	switch {
	case r > 180 && g < 80 && b < 80:
		return "red"
	case g > 180 && r < 80 && b < 80:
		return "green"
	case b > 180 && r < 80 && g < 80:
		return "blue"
	}
	return rgb
}

// waitEval polls js in the page until ok accepts its value.
func waitEval(t *testing.T, c *websocket.Conn, id *int, session, js string, ok func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		*id++
		if last = evaluate(t, c, *id, session, js); ok(last) {
			return last
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("%s: last %q", js, last)
	return last
}

func (f *stack) putCamera(t *testing.T, id string, file []byte) map[string]any {
	t.Helper()
	r := f.call(t.Context(), "PUT", "/v1/x/sessions/"+id+"/camera", f.key, bytes.NewReader(file), nil)
	var shown map[string]any
	if r.err != nil || r.status != http.StatusOK || json.Unmarshal(r.data, &shown) != nil {
		t.Fatalf("PUT camera: %d %v %s", r.status, r.err, r.data)
	}
	return shown
}

func (f *stack) permissions(t *testing.T, method, id, body string) {
	t.Helper()
	r := f.call(t.Context(), method, "/v1/x/sessions/"+id+"/permissions", f.key, strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
	if r.err != nil || r.status != http.StatusNoContent {
		t.Fatalf("%s permissions: %d %v %s", method, r.status, r.err, r.data)
	}
}

func TestSessionCamera(t *testing.T) {
	network := "openbase-camera-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=camera", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	audioPages["/call"] = cameraPage
	site, caPEM := audioSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	caID := f.uploadCA(t, caPEM)
	body := func(settings map[string]any) string {
		b, _ := json.Marshal(map[string]any{"browserSettings": settings, "proxySettings": map[string]any{"caCertificates": []string{caID}}})
		return string(b)
	}
	red := color.RGBA{255, 0, 0, 255}

	t.Run("a session without a camera refuses camera requests", func(t *testing.T) {
		b := f.create(t, f.key, body(map[string]any{}))
		r := f.call(t.Context(), "PUT", "/v1/x/sessions/"+b.ID+"/camera", f.key, bytes.NewReader(solidPicture(t, "png", 8, 8, red)), nil)
		if r.status != http.StatusConflict || !strings.Contains(string(r.data), "camera is off") {
			t.Fatalf("PUT camera without one: %d %s", r.status, r.data)
		}
		f.release(t, f.key, b.ID)
	})

	t.Run("camera frames reach a page over WebRTC after a per-origin grant", func(t *testing.T) {
		b, took := timedCreate(t, f, body(map[string]any{"camera": true}))
		t.Logf("camera session started in %v", took)
		c := dial(t, b.ConnectURL)
		id := 10
		s := openPage(t, c)
		navigateTo(t, c, id, s, site+"/call")
		waitState(t, c, &id, s, "ready")
		id++
		if got := evaluate(t, c, id, s, `permission("camera")`); got != "prompt" {
			t.Fatalf("camera permission before the grant: %q", got)
		}
		f.permissions(t, "POST", b.ID, `{"origin":"`+site+`/call","permissions":["camera","microphone"]}`)
		id++
		if got := evaluate(t, c, id, s, `permission("camera")`); got != "granted" {
			t.Fatalf("camera permission after the grant: %q", got)
		}
		shown := f.putCamera(t, b.ID, solidPicture(t, "png", 640, 480, red))
		t.Logf("PUT red PNG: %v", shown)
		id++
		if got := evaluate(t, c, id, s, `start({video: true})`); got != "live" {
			t.Fatalf("start: %s", got)
		}
		id++
		t.Logf("the page's camera track: %s", evaluate(t, c, id, s, "window.label"))
		px := waitEval(t, c, &id, s, "pixel()", func(v string) bool { return colourName(v) == "red" })
		t.Logf("received video after a red PNG: %s", px)

		// The live track switches without the page asking again.
		f.putCamera(t, b.ID, solidPicture(t, "jpeg", 1280, 720, color.RGBA{0, 255, 0, 255}))
		px = waitEval(t, c, &id, s, "pixel()", func(v string) bool { return colourName(v) == "green" })
		t.Logf("received video after a green JPEG: %s", px)

		u := strings.Replace(f.base, "http", "ws", 1) + "/v1/x/sessions/" + b.ID + "/camera/frames"
		ws, resp, err := websocket.Dial(t.Context(), u, &websocket.DialOptions{HTTPHeader: http.Header{"X-BB-API-Key": {f.key}}}) //nolint:bodyclose // Dial owns the response body.
		if err != nil {
			t.Fatalf("frames: %v %v", resp, err)
		}
		if err := ws.Write(t.Context(), websocket.MessageBinary, solidPicture(t, "jpeg", 640, 360, color.RGBA{0, 0, 255, 255})); err != nil {
			t.Fatal(err)
		}
		px = waitEval(t, c, &id, s, "pixel()", func(v string) bool { return colourName(v) == "blue" })
		t.Logf("received video after a blue frame over the frames WebSocket: %s", px)
		_, resp, err = websocket.Dial(t.Context(), u, &websocket.DialOptions{HTTPHeader: http.Header{"X-BB-API-Key": {f.key}}}) //nolint:bodyclose // Dial owns the response body.
		if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("a second frame stream: %v %v, want 429", resp, err)
		}
		_ = ws.Close(websocket.StatusNormalClosure, "")

		shown = f.putCamera(t, b.ID, twoColourGIF(t))
		t.Logf("PUT animated GIF: %v", shown)
		if shown["source"] != "video" || shown["frames"] != float64(2) {
			t.Fatalf("animated GIF shown as %v", shown)
		}
		seen := map[string]bool{}
		for deadline := time.Now().Add(10 * time.Second); (!seen["red"] || !seen["blue"]) && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			id++
			seen[colourName(evaluate(t, c, id, s, "pixel()"))] = true
		}
		if !seen["red"] || !seen["blue"] {
			t.Fatalf("the looping GIF showed %v", seen)
		}
		t.Logf("received video while the GIF loops: %v", seen)

		f.permissions(t, "DELETE", b.ID, "")
		id++
		if got := evaluate(t, c, id, s, `permission("camera")`); got != "prompt" {
			t.Fatalf("camera permission after the reset: %q", got)
		}
		f.release(t, f.key, b.ID)
	})

	t.Run("camera and microphone together: the page receives both", func(t *testing.T) {
		b, took := timedCreate(t, f, body(map[string]any{"camera": true, "audio": true}))
		t.Logf("camera and audio session started in %v", took)
		c := dial(t, b.ConnectURL)
		id := 10
		s := openPage(t, c)
		navigateTo(t, c, id, s, site+"/call")
		waitState(t, c, &id, s, "ready")
		f.putCamera(t, b.ID, solidPicture(t, "png", 1280, 720, red))
		mic, status, err := f.audioSocket(t.Context(), b.ID, "mic", 48000)
		if err != nil {
			t.Fatalf("mic: HTTP %d %v", status, err)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go func() {
			pcm := tone(1000, 48000, 30)
			for i := 0; i < len(pcm) && ctx.Err() == nil; i += 1920 {
				if mic.Write(ctx, websocket.MessageBinary, pcm[i:min(i+1920, len(pcm))]) != nil {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
		id++
		if got := evaluate(t, c, id, s, `start({video: true, audio: {echoCancellation: false, noiseSuppression: false, autoGainControl: false}})`); got != "live" {
			t.Fatalf("start: %s", got)
		}
		px := waitEval(t, c, &id, s, "pixel()", func(v string) bool { return colourName(v) == "red" })
		t.Logf("received video: %s", px)
		// The strongest frequency is the tone's, and loud: silence or noise
		// sits far below -100 dB.
		isTone := func(v string) bool {
			hz, db, _ := strings.Cut(v, ",")
			n, err1 := strconv.Atoi(hz)
			level, err2 := strconv.ParseFloat(db, 64)
			return err1 == nil && err2 == nil && n > 985 && n < 1015 && level > -100
		}
		sent := waitEval(t, c, &id, s, "sentPeak()", isTone)
		peak := waitEval(t, c, &id, s, "peak()", isTone)
		t.Logf("1000 Hz into the microphone: the page's microphone track peaks at %s, the received WebRTC track at %s (Hz, dB)", sent, peak)
		stop()
		_ = mic.Close(websocket.StatusNormalClosure, "")
		f.release(t, f.key, b.ID)
	})
}
