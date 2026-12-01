// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/blob/fs"
	"github.com/afterfault/openbase/internal/keys"
)

// privateText is what the test types into the form: it must never reach a
// recording, a stored screenshot or the CDP log.
const privateText = "Jane Doe 1 Main Street"

// formSite serves a page with one red text field at a known place.
func formSite(t *testing.T, host string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /form", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<title>Address</title><link rel="icon" href="data:,"><body style="margin:0;background:#fff"><input id="name" autocomplete="off" style="position:absolute;left:100px;top:100px;width:500px;height:120px;border:0;outline:0;background:#f00;color:#00f;font-size:60px;caret-color:transparent"><p style="position:absolute;left:100px;top:400px;font-size:30px">Shipping address</p></body>`)
	})
	// The same field, filled in, inside a closed shadow root: made by a
	// script, or declared in the HTML.
	mux.HandleFunc("GET /closed", func(w http.ResponseWriter, r *http.Request) {
		input := `<input value="` + privateText + `" style="display:block;margin:0;padding:0;width:500px;height:120px;border:0;outline:0;background:#f00;color:#f00;font-size:60px;caret-color:transparent">`
		root := `<script>document.getElementById("host").attachShadow({mode:"closed"}).innerHTML='` + input + `'</script>`
		if r.URL.Query().Has("declarative") {
			root = ""
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<title>Address</title><link rel="icon" href="data:,"><body style="margin:0;background:#fff"><div id="host" style="position:absolute;left:100px;top:100px;width:500px;height:120px">`)
		if root == "" {
			_, _ = io.WriteString(w, `<template shadowrootmode="closed">`+input+`</template>`)
		}
		_, _ = io.WriteString(w, `</div>`+root+`<p style="position:absolute;left:100px;top:400px;font-size:30px">Shipping address</p></body>`)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String()
}

// fieldColour reports the colour at the middle of the red field in an image of
// a viewport viewWidth CSS pixels wide: "red" unmasked, "grey" masked.
func fieldColour(t *testing.T, img []byte, viewWidth float64) string {
	t.Helper()
	return colourAt(t, img, viewWidth, 350, 160)
}

// colourAt reports the colour at CSS pixel (x, y) of an image of a viewport
// viewWidth CSS pixels wide: "red", "grey", "white" or its RGB.
func colourAt(t *testing.T, img []byte, viewWidth, x, y float64) string {
	t.Helper()
	m, _, err := image.Decode(bytes.NewReader(img))
	if err != nil {
		t.Fatal(err)
	}
	s := float64(m.Bounds().Dx()) / viewWidth
	r, g, b, _ := m.At(m.Bounds().Min.X+int(x*s), m.Bounds().Min.Y+int(y*s)).RGBA()
	r, g, b = r>>8, g>>8, b>>8
	switch {
	case r > 180 && g < 90 && b < 90:
		return "red"
	case r > 100 && r < 160 && g > 100 && g < 160 && b > 100 && b < 160:
		return "grey"
	case r > 230 && g > 230 && b > 230:
		return "white"
	}
	return fmt.Sprintf("rgb(%d,%d,%d)", r, g, b)
}

// TestPrivacy checks the privacy settings end to end: under standard, stored
// frames have the form field painted over, the DOM recording and the CDP log
// never hold what was typed, and stored screenshots are masked while the
// agent's own screenshot is not; under strict, nothing is recorded and no
// screenshot is stored.
func TestPrivacy(t *testing.T) {
	network := "openbase-privacy-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=privacy", network)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", network).Run() })
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := formSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	ctx := t.Context()
	files, err := fs.New(f.blobs)
	if err != nil {
		t.Fatal(err)
	}
	blobs := keys.NewBlobs(files, keys.New(f.secret, f.db, keys.Options{}))
	// sealedOnDisk checks a stored object is sealed under its project's key,
	// so the blob directory itself holds nothing readable.
	sealedOnDisk := func(t *testing.T, id string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(f.blobs, id)) // #nosec G304 -- the test's blob directory and a server UUID
		if err != nil {
			t.Fatal(err)
		}
		// Markers short enough to turn up in random ciphertext would fail
		// now and then on large frame chunks.
		if !bytes.HasPrefix(raw, []byte("OBK1")) || bytes.Contains(raw, []byte(privateText)) || bytes.Contains(raw, []byte("\"type\":")) {
			t.Fatalf("blob %s is not sealed: %q", id, raw[:min(24, len(raw))])
		}
	}
	stream := func(t *testing.T, id, kind string) [][]byte {
		t.Helper()
		ids, err := f.db.ObserveChunks(ctx, id, kind)
		if err != nil {
			t.Fatal(err)
		}
		var lines [][]byte
		for _, c := range ids {
			sealedOnDisk(t, c)
			r, err := blobs.Open(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			sc := bufio.NewScanner(r)
			sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
			for sc.Scan() {
				lines = append(lines, append([]byte(nil), sc.Bytes()...))
			}
			_ = r.Close()
		}
		return lines
	}
	// fill opens the form in a new session's page, types into the field and
	// returns the screencast frames stored while the session ran: when it
	// ends they become the session's video and are removed.
	fill := func(t *testing.T, body string) (string, float64, [][]byte) {
		t.Helper()
		b := f.create(t, f.key, body)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		s := openPage(t, c)
		if _, msg := cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": site + "/form"}, s); msg != "" {
			t.Fatal(msg)
		}
		if got := evaluate(t, c, 4, s, `new Promise((done) => { const tick = () => document.getElementById("name") ? (document.getElementById("name").focus(), done("ok")) : setTimeout(tick, 50); tick() })`); got != "ok" {
			t.Fatalf("form: %s", got)
		}
		time.Sleep(time.Second)
		if _, msg := cdpTry(t, c, 5, "Input.insertText", map[string]any{"text": privateText}, s); msg != "" {
			t.Fatal(msg)
		}
		if got := evaluate(t, c, 6, s, `document.getElementById("name").value`); got != privateText {
			t.Fatalf("typed %q", got)
		}
		width := evaluate(t, c, 7, s, "innerWidth")
		time.Sleep(3 * time.Second) // one upload tick of the agent's streams
		frames := stream(t, b.ID, "frames")
		_ = c.CloseNow()
		f.release(t, f.key, b.ID)
		var w float64
		_, _ = fmt.Sscan(width, &w)
		return b.ID, w, frames
	}
	noPrivateText := func(t *testing.T, what string, lines [][]byte) {
		t.Helper()
		for _, l := range lines {
			if bytes.Contains(l, []byte(privateText)) || bytes.Contains(l, []byte("Jane")) {
				t.Fatalf("%s holds the typed text: %.300s", what, l)
			}
		}
	}

	t.Run("standard masks recordings and logs", func(t *testing.T) {
		id, width, frames := fill(t, `{}`)
		if len(frames) == 0 {
			t.Fatal("no frames were stored")
		}
		grey := 0
		for _, l := range frames {
			var fr struct{ Data string }
			if err := json.Unmarshal(l, &fr); err != nil {
				t.Fatal(err)
			}
			img, err := base64.StdEncoding.DecodeString(fr.Data)
			if err != nil {
				t.Fatal(err)
			}
			switch c := fieldColour(t, img, width); c {
			case "grey":
				grey++
			case "red":
				t.Fatal("a stored frame shows the form field unmasked")
			}
		}
		if grey == 0 {
			t.Fatal("no stored frame shows the masked field")
		}
		recording := stream(t, id, "recording")
		if len(recording) == 0 {
			t.Fatal("no DOM recording was stored")
		}
		noPrivateText(t, "the DOM recording", recording)
		logs := f.json(ctx, "GET", "/v1/sessions/"+id+"/logs", f.key, "")
		if logs.status != 200 || !strings.Contains(string(logs.data), "Input.insertText") {
			t.Fatalf("logs: HTTP %d %.300s", logs.status, logs.data)
		}
		if strings.Contains(string(logs.data), privateText) {
			t.Fatal("the CDP log holds the typed text")
		}
	})

	t.Run("settings", func(t *testing.T) {
		var got struct{ Privacy string }
		f.json(ctx, "GET", "/v1/x/privacy", f.key, "").expect(t, 200, &got)
		if got.Privacy != "standard" {
			t.Fatalf("default privacy %q", got.Privacy)
		}
		for _, body := range []string{`{}`, `{"privacy":"loose"}`, `{"privacy":""}`} {
			f.json(ctx, "PUT", "/v1/x/privacy", f.key, body).expect(t, 400, nil)
		}
		f.json(ctx, "POST", "/v1/sessions", f.key, `{"browserSettings":{"privacy":"loose"}}`).expect(t, 400, nil)
		f.json(ctx, "POST", "/v1/sessions", f.key, `{"browserSettings":{"privacy":"strict","resourceMap":{"mode":"record"}}}`).expect(t, 400, nil)
		// Another project's setting is its own.
		f.json(ctx, "PUT", "/v1/x/privacy", f.otherKey, `{"privacy":"strict"}`).expect(t, 200, nil)
		f.json(ctx, "GET", "/v1/x/privacy", f.key, "").expect(t, 200, &got)
		if got.Privacy != "standard" {
			t.Fatalf("another project's setting changed this one: %q", got.Privacy)
		}
		f.json(ctx, "PUT", "/v1/x/privacy", f.otherKey, `{"privacy":"standard"}`).expect(t, 200, nil)
	})

	t.Run("strict session stores nothing", func(t *testing.T) {
		id, _, frames := fill(t, `{"browserSettings":{"privacy":"strict"}}`)
		if len(frames) != 0 {
			t.Fatalf("a strict session stored %d frames", len(frames))
		}
		for _, kind := range []string{"frames", "recording"} {
			if n := len(stream(t, id, kind)); n != 0 {
				t.Fatalf("a strict session stored %d %s lines", n, kind)
			}
		}
	})

	t.Run("mcp screenshots", func(t *testing.T) {
		a := connectHTTP(t, f, f.key)
		a.call("session_create", nil)
		a.call("navigate", map[string]any{"url": site + "/form"})
		a.call("fill", map[string]any{"selector": "#name", "value": privateText})
		text, images := a.call("screenshot", map[string]any{"format": "png", "save": true})
		if len(images) != 1 {
			t.Fatal("no screenshot")
		}
		if c := fieldColour(t, images[0].Data, 1024); c != "red" {
			t.Fatalf("the agent's own screenshot shows the field as %s", c)
		}
		link := strings.TrimSpace(strings.TrimPrefix(text, "saved: "))
		u := link[strings.Index(link, "/v1/"):]
		stored := f.call(ctx, "GET", u, f.key, nil, nil)
		if stored.status != 200 {
			t.Fatalf("artifact %s: HTTP %d", u, stored.status)
		}
		if c := fieldColour(t, stored.data, 1024); c != "grey" {
			t.Fatalf("the stored screenshot shows the field as %s", c)
		}
		f.json(ctx, "PUT", "/v1/x/privacy", f.key, `{"privacy":"strict"}`).expect(t, 200, nil)
		defer func() { f.json(ctx, "PUT", "/v1/x/privacy", f.key, `{"privacy":"standard"}`).expect(t, 200, nil) }()
		if msg := a.fail("screenshot", map[string]any{"save": true}); !strings.Contains(msg, "strict") {
			t.Fatalf("a stored screenshot under strict: %s", msg)
		}
		if _, images := a.call("screenshot", nil); len(images) != 1 {
			t.Fatal("under strict the agent still gets its own screenshot")
		}
		a.call("session_release", nil)
	})

	// Page scripts cannot reach a closed shadow root, and neither can the
	// isolated worlds fields are measured from: the field inside one is
	// found from outside the page and masked like any other, while the page
	// around it is not painted over.
	t.Run("closed shadow roots", func(t *testing.T) {
		for _, page := range []string{"/closed", "/closed?declarative=1"} {
			b := f.create(t, f.key, `{}`)
			c := dial(t, b.ConnectURL)
			s := openPage(t, c)
			if _, msg := cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": site + page}, s); msg != "" {
				t.Fatal(msg)
			}
			if got := evaluate(t, c, 4, s, `new Promise((done) => { const tick = () => document.readyState === "complete" ? done("ok") : setTimeout(tick, 50); tick() })`); got != "ok" {
				t.Fatalf("%s: %s", page, got)
			}
			var w float64
			_, _ = fmt.Sscan(evaluate(t, c, 5, s, "innerWidth"), &w)
			// Frames reach the store on the agent's upload tick; a loaded
			// host can take a few ticks.
			var frames [][]byte
			masked := 0
			for deadline := time.Now().Add(30 * time.Second); masked == 0 && time.Now().Before(deadline); {
				time.Sleep(2 * time.Second)
				frames = stream(t, b.ID, "frames")
				for _, l := range frames {
					var fr struct{ Data string }
					if err := json.Unmarshal(l, &fr); err != nil {
						t.Fatal(err)
					}
					img, err := base64.StdEncoding.DecodeString(fr.Data)
					if err != nil {
						t.Fatal(err)
					}
					switch c := fieldColour(t, img, w); c {
					case "red":
						t.Fatalf("%s: a stored frame shows the field in the closed shadow root unmasked", page)
					case "grey":
						if colourAt(t, img, w, 800, 300) == "white" {
							masked++
						}
					}
				}
			}
			_ = c.CloseNow()
			f.release(t, f.key, b.ID)
			if masked == 0 {
				t.Fatalf("%s: no stored frame (of %d) shows the field masked and the page around it", page, len(frames))
			}
		}
		a := connectHTTP(t, f, f.key)
		a.call("session_create", nil)
		for _, page := range []string{"/closed", "/closed?declarative=1"} {
			a.call("navigate", map[string]any{"url": site + page})
			text, images := a.call("screenshot", map[string]any{"format": "png", "save": true})
			if len(images) != 1 {
				t.Fatalf("%s: no screenshot", page)
			}
			if c := fieldColour(t, images[0].Data, 1024); c != "red" {
				t.Fatalf("%s: the agent's own screenshot shows the field as %s", page, c)
			}
			link := strings.TrimSpace(strings.TrimPrefix(text, "saved: "))
			stored := f.call(ctx, "GET", link[strings.Index(link, "/v1/"):], f.key, nil, nil)
			if stored.status != 200 {
				t.Fatalf("%s: artifact HTTP %d", page, stored.status)
			}
			if c := fieldColour(t, stored.data, 1024); c != "grey" {
				t.Fatalf("%s: the stored screenshot shows the field in the closed shadow root as %s", page, c)
			}
			if c := colourAt(t, stored.data, 1024, 800, 300); c != "white" {
				t.Fatalf("%s: the stored screenshot paints over the page around the field: %s", page, c)
			}
		}
		a.call("session_release", nil)
	})

	t.Run("strict project stores nothing", func(t *testing.T) {
		f.json(ctx, "PUT", "/v1/x/privacy", f.key, `{"privacy":"strict"}`).expect(t, 200, nil)
		defer func() { f.json(ctx, "PUT", "/v1/x/privacy", f.key, `{"privacy":"standard"}`).expect(t, 200, nil) }()
		id, _, frames := fill(t, `{"browserSettings":{"privacy":"standard"}}`)
		if len(frames) != 0 {
			t.Fatalf("a strict project's session stored %d frames", len(frames))
		}
		for _, kind := range []string{"frames", "recording"} {
			if n := len(stream(t, id, kind)); n != 0 {
				t.Fatalf("a strict project's session stored %d %s lines", n, kind)
			}
		}
	})
}
