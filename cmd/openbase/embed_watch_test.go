// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func testPicture(t *testing.T, format string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 40))
	for y := range 40 {
		for x := range 64 {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(y * 6), 200, 255})
		}
	}
	var buf bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buf, img)
	} else {
		err = jpeg.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func lines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var all []map[string]any
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(nil, 8<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("not JSON: %q", sc.Text())
		}
		all = append(all, m)
	}
	return all
}

func TestEmbedFrame(t *testing.T) {
	for _, c := range []struct {
		name  string
		input []byte
	}{
		{"raw png", testPicture(t, "png")},
		{"base64 jpeg", []byte(base64.StdEncoding.EncodeToString(testPicture(t, "jpeg")) + "\n")},
		{"data url", []byte("data:image/png;base64," + base64.StdEncoding.EncodeToString(testPicture(t, "png")))},
	} {
		stdin = bytes.NewReader(c.input)
		var out bytes.Buffer
		if err := run(t.Context(), []string{"embed", "frame", "--cells", "16x5", "--png", "32", "--jpeg", "48"}, &out); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var f frameOut
		if err := json.Unmarshal(out.Bytes(), &f); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		cells, _ := base64.StdEncoding.DecodeString(f.Cells)
		if f.Type != "frame" || f.Width != 64 || f.Height != 40 || f.Cols != 16 || f.Rows != 5 || len(cells) != 16*5*12 {
			t.Fatalf("%s: %+v (%d cell bytes)", c.name, f, len(cells))
		}
		for _, enc := range []struct {
			b64, format string
			width       int
		}{{f.PNG, "png", 32}, {f.JPEG, "jpeg", 48}} {
			raw, _ := base64.StdEncoding.DecodeString(enc.b64)
			cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
			if err != nil || format != enc.format || cfg.Width != enc.width || cfg.Height != 40*enc.width/64 {
				t.Errorf("%s: %s copy %v %s %+v", c.name, enc.format, err, format, cfg)
			}
		}
	}
	for _, c := range []struct {
		args  []string
		input string
	}{
		{[]string{"embed", "frame"}, "x"},
		{[]string{"embed", "frame", "--cells", "0x4"}, "x"},
		{[]string{"embed", "frame", "--cells", "600x4"}, "x"},
		{[]string{"embed", "frame", "--png", "9999"}, "x"},
		{[]string{"embed", "frame", "--png", "10", "extra"}, "x"},
		{[]string{"embed", "frame", "--png", "10"}, "not a picture"},
		{[]string{"embed", "frame", "--png", "10"}, base64.StdEncoding.EncodeToString([]byte("GIF89a"))},
	} {
		stdin = strings.NewReader(c.input)
		if err := run(t.Context(), c.args, &bytes.Buffer{}); err == nil {
			t.Errorf("%v with %q: want an error", c.args, c.input)
		}
	}
}

func TestEmbedStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" || r.Header.Get("X-BB-API-Key") != "ob_test_key_0123456789" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"s1","projectId":"p1","status":"RUNNING","createdAt":"2026-01-01T00:00:00Z"},{"id":"s0","projectId":"p1","status":"RELEASED","createdAt":"2026-01-01T00:00:00Z"}]`))
	}))
	defer srv.Close()
	t.Setenv("OPENBASE_URL", srv.URL)
	t.Setenv("OPENBASE_API_KEY", "ob_test_key_0123456789")
	var out bytes.Buffer
	if err := run(t.Context(), []string{"embed", "status", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var st statusOut
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || !st.Reachable || len(st.Sessions) != 1 || st.Sessions[0].DashboardURL != srv.URL+"/dashboard/#/p/p1/s/s1" {
		t.Fatalf("%v %s", err, out.String())
	}
	if strings.Contains(out.String(), "ob_test_key") {
		t.Fatal("status printed the key")
	}
	out.Reset()
	if err := run(t.Context(), []string{"embed", "status"}, &out); err != nil || !strings.Contains(out.String(), "1 running session") {
		t.Fatalf("%v %s", err, out.String())
	}
	srv.Close()
	out.Reset()
	if err := run(t.Context(), []string{"embed", "status", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st.Reachable || st.Error == "" {
		t.Fatalf("down server: %v %s", err, out.String())
	}
	if err := run(t.Context(), []string{"embed", "status"}, &bytes.Buffer{}); err == nil {
		t.Fatal("plain status of a down server: want an error")
	}
}

// TestEmbedWatch runs watch against a fake server: a view token, an
// events socket, the pages list and a CDP relay sending one frame.
func TestEmbedWatch(t *testing.T) {
	frame := base64.StdEncoding.EncodeToString(testPicture(t, "jpeg"))
	acked := make(chan struct{})
	var tokens, eventDials atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/x/sessions/s1/embed-tokens", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["scope"] != "view" || r.Header.Get("X-BB-API-Key") == "" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		tokens.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"sessionId":"s1","scope":"view","token":"tok","viewerUrl":"http://ob/live/s1?live=tok","expiresAt":"2026-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("GET /v1/x/sessions/s1/events/ws", func(w http.ResponseWriter, r *http.Request) {
		// The token travels in a header: a URL carrying it would show in dial errors.
		if r.Header.Get("X-OpenBase-Embed-Token") != "tok" || r.URL.Query().Has("token") {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		n := eventDials.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := r.Context()
		if n == 1 {
			// The first token expires; watch has to mint another and resume.
			_ = wsjson.Write(ctx, c, map[string]any{"v": 1, "seq": 1, "type": "navigation", "sessionId": "s1", "data": map[string]any{"tab": "t1", "url": "https://example.com/", "title": "Example"}})
			_ = c.Close(4002, "expired")
			return
		}
		if r.URL.Query().Get("after") != "1" {
			_ = c.Close(websocket.StatusPolicyViolation, "did not resume")
			return
		}
		_ = wsjson.Write(ctx, c, map[string]any{"v": 1, "seq": 2, "type": "step.started", "sessionId": "s1", "data": map[string]any{"tool": "click"}})
		select {
		case <-acked:
		case <-time.After(10 * time.Second):
		}
		time.Sleep(400 * time.Millisecond)
		_ = c.Close(4000, "ended")
	})
	mux.HandleFunc("GET /live/s1/pages", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-OpenBase-Embed-Token") != "tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"t1","title":"Example","url":"https://example.com/"}]`))
	})
	var once atomic.Bool
	mux.HandleFunc("GET /live/s1/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("live") != "tok" || r.URL.Query().Get("pageId") != "t1" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		ctx := r.Context()
		for {
			var msg struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if wsjson.Read(ctx, c, &msg) != nil {
				return
			}
			switch msg.Method {
			case "Page.startScreencast":
				_ = wsjson.Write(ctx, c, map[string]any{"id": msg.ID, "result": map[string]any{}})
				_ = wsjson.Write(ctx, c, map[string]any{"method": "Page.screencastFrame", "params": map[string]any{"data": frame, "sessionId": 7, "metadata": map[string]any{"deviceWidth": 64, "deviceHeight": 40}}})
			case "Page.screencastFrameAck":
				if strings.Contains(string(msg.Params), `"sessionId":7`) && once.CompareAndSwap(false, true) {
					close(acked)
				}
			default:
				_ = wsjson.Write(ctx, c, map[string]any{"id": msg.ID, "error": map[string]any{"message": "not allowed"}})
			}
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("OPENBASE_URL", srv.URL)
	t.Setenv("OPENBASE_API_KEY", "ob_test_key_0123456789")
	var out bytes.Buffer
	if err := run(t.Context(), []string{"embed", "watch", "s1", "--cells", "8x2", "--fps", "20"}, &out); err != nil {
		t.Fatal(err)
	}
	got := lines(t, out.String())
	var types []string
	var frames, events int
	for _, m := range got {
		types = append(types, m["type"].(string))
		switch m["type"] {
		case "frame":
			frames++
			if m["page"] != "t1" || m["cols"] != float64(8) || m["width"] != float64(64) {
				t.Errorf("frame %v", m)
			}
		case "event":
			events++
		}
	}
	if types[0] != "hello" || types[1] != "ready" || types[len(types)-1] != "end" || got[len(got)-1]["reason"] != "ended" {
		t.Fatalf("lines %v", types)
	}
	if frames == 0 || events != 2 || tokens.Load() != 2 {
		t.Fatalf("frames %d, events %d, tokens %d: %v", frames, events, tokens.Load(), types)
	}
	if strings.Contains(out.String(), "ob_test_key") {
		t.Fatal("watch printed the key")
	}
	for _, args := range [][]string{{"embed", "watch"}, {"embed", "watch", "--cells", "8x2"}, {"embed", "watch", "s1"}, {"embed", "watch", "s1", "--png", "10", "--fps", "0"}} {
		if err := run(t.Context(), args, &bytes.Buffer{}); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
}
