// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// localLive is a local session's live view: the screencast of the tab a
// person watches, shared by the page live_view serves on this machine's
// loopback address (watch only) and the in-conversation view of MCP Apps
// clients (live_poll, which can also take control). It runs in the
// openbase mcp process until the connection ends, and streams frames only
// while someone watches: an open page, or a poll in the last liveIdle.
type localLive struct {
	l *localSide

	mu      sync.Mutex
	frame   []byte
	info    browser.FrameInfo
	page    string // the tab frame shows
	seq     int64
	changed chan struct{}    // closed and replaced on each frame
	viewers int              // open streams of the loopback page
	polled  time.Time        // the in-conversation view's last poll
	pin     string           // the tab that poll asked for ("" the active tab)
	b       *browser.Browser // the browser and tab being watched
	tab     string
	stop    func()
	kick    chan struct{} // wakes follow early
	sharp   sharpener
	sharpTo int // viewers of the loopback page whose screen shows more than liveMaxWidth
	pollTo  int // the width the in-conversation view last asked for
	done    chan struct{}

	// The loopback page, once live_view has started it.
	token string
	ln    net.Listener
	srv   *http.Server
}

// liveMaxWidth is the widest screencast frame the view streams, and
// liveSharpWidth the widest still a high-density screen gets (sharpener).
const (
	liveMaxWidth   = 1280
	liveSharpWidth = 2560
)

// liveIdle is how long the screencast runs on after the in-conversation
// view's last poll.
const liveIdle = 15 * time.Second

// liveRepeat is how long a frame of the loopback page's stream waits for a
// next one before it is sent again: longer than the gap between the frames
// of a moving page.
const liveRepeat = 30 * time.Millisecond

// liveStillAfter is how long a poll waits for the screencast's first frame
// of a tab before it captures the tab's look itself: a still page sends
// none.
var liveStillAfter = 700 * time.Millisecond

// liveHub returns the connection's live view, starting it if need be.
func (l *localSide) liveHub() *localLive {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.liveHubLocked()
}

func (l *localSide) liveHubLocked() *localLive {
	if l.live == nil {
		v := &localLive{l: l, changed: make(chan struct{}), kick: make(chan struct{}, 1), done: make(chan struct{})}
		go v.follow()
		l.live = v
	}
	return l.live
}

// liveURL starts the loopback page when it does not run yet and returns
// its address.
func (l *localSide) liveURL() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.liveHubLocked().serve()
}

func (v *localLive) serve() (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.srv != nil {
		return v.url(), nil
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("live view: %w", err)
	}
	v.token, v.ln = hex.EncodeToString(raw[:]), ln
	v.srv = &http.Server{Handler: v, ReadHeaderTimeout: 5 * time.Second}
	srv := v.srv
	go func() { _ = srv.Serve(ln) }()
	return v.url(), nil
}

func (v *localLive) url() string {
	return "http://" + v.ln.Addr().String() + "/" + v.token + "/"
}

// close ends the view, its viewers' streams and the screencast.
func (v *localLive) close() {
	v.mu.Lock()
	select {
	case <-v.done:
		v.mu.Unlock()
		return
	default:
	}
	close(v.done)
	stop, srv := v.stop, v.srv
	v.stop, v.b, v.tab = nil, nil, ""
	v.mu.Unlock()
	if stop != nil {
		stop()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = srv.Close()
	}
}

// follow keeps the screencast on the tab being watched (the one the view
// asked for, else the session's active tab) while someone watches: it
// moves with the agent between tabs and across a browser that started
// again, and stops when no one watches.
func (v *localLive) follow() {
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-v.done:
			return
		case <-t.C:
		case <-v.kick:
		}
		v.l.mu.Lock()
		b := v.l.b
		v.l.mu.Unlock()
		var list []browser.Tab
		active := ""
		if b != nil && b.Alive() {
			list, active = b.Tabs()
		}
		v.mu.Lock()
		polling := time.Since(v.polled) < liveIdle
		if !polling {
			v.pin = ""
		}
		target := active
		if v.pin != "" && hasTab(list, v.pin) {
			target = v.pin
		}
		want := (v.viewers > 0 || polling) && target != ""
		same := v.b == b && v.tab == target
		if want && same {
			v.mu.Unlock()
			continue
		}
		stop := v.stop
		v.stop, v.b, v.tab = nil, nil, ""
		gen := v.sharp.reset()
		v.mu.Unlock()
		if stop != nil {
			stop()
		}
		if !want {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		stop, err := b.Watch(ctx, target, liveMaxWidth, func(jpeg []byte, info browser.FrameInfo) { v.cast(b, gen, target, jpeg, info) })
		cancel()
		if err != nil {
			continue // a tab that is loading or closing; the next tick tries again
		}
		v.mu.Lock()
		v.stop, v.b, v.tab = stop, b, target
		v.mu.Unlock()
	}
}

func hasTab(list []browser.Tab, id string) bool {
	for _, t := range list {
		if t.ID == id || t.TargetID == id {
			return true
		}
	}
	return false
}

// put keeps a frame and wakes the streams and polls. It runs on the
// browser's event loop, so it only swaps slices and a channel.
func (v *localLive) put(page string, jpeg []byte, info browser.FrameInfo) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.putLocked(page, jpeg, info)
}

func (v *localLive) putLocked(page string, jpeg []byte, info browser.FrameInfo) {
	if page == v.page && info == v.info && bytes.Equal(jpeg, v.frame) {
		return // the same picture again
	}
	v.frame, v.info, v.page = jpeg, info, page
	v.seq++
	close(v.changed)
	v.changed = make(chan struct{})
}

// poll waits up to wait for a frame of tab page ("" the active tab) newer
// than after, and returns it with the tab it shows; the frame is nil when
// none came. The first poll of a tab gets one at once even on a still page.
// width is the widest frame the view can show.
func (v *localLive) poll(ctx context.Context, page string, after int64, wait time.Duration, width int) (*liveFrame, string) {
	v.mu.Lock()
	wanted := v.wantSharpLocked()
	v.polled = time.Now()
	v.pollTo = width
	if !wanted && v.wantSharpLocked() {
		v.sharpenNowLocked()
	}
	v.pin = page
	v.mu.Unlock()
	select {
	case v.kick <- struct{}{}:
	default:
	}
	start := time.Now()
	deadline := start.Add(wait)
	stilled := false
	for {
		v.l.mu.Lock()
		b := v.l.b
		v.l.mu.Unlock()
		target := page
		if target == "" && b != nil && b.Alive() {
			_, target = b.Tabs()
		}
		v.mu.Lock()
		f, info, fp, seq, changed := v.frame, v.info, v.page, v.seq, v.changed
		v.mu.Unlock()
		if target != "" && f != nil && fp == target && seq > after {
			return &liveFrame{Seq: seq, JPEG: f, DeviceWidth: info.DeviceWidth, DeviceHeight: info.DeviceHeight}, target
		}
		if target != "" && b != nil && !stilled && (f == nil || fp != target) && time.Since(start) >= liveStillAfter {
			stilled = true
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			jpeg, info, err := b.Still(sctx, target, liveMaxWidth)
			cancel()
			if err == nil {
				v.put(target, jpeg, info)
				continue
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, target
		}
		select {
		case <-changed:
		case <-time.After(min(left, 250*time.Millisecond)):
		case <-ctx.Done():
			return nil, target
		case <-v.done:
			return nil, target
		}
	}
}

func (v *localLive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	// Only this address: a page elsewhere cannot reach the view through a
	// name that resolves to 127.0.0.1 (DNS rebinding), and the token in the
	// path is the view's only key.
	host := r.Host
	if host != v.ln.Addr().String() && host != strings.Replace(v.ln.Addr().String(), "127.0.0.1", "localhost", 1) {
		http.Error(w, "unknown host", http.StatusMisdirectedRequest)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/")
	tok, sub, _ := strings.Cut(rest, "/")
	if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(v.token)) != 1 {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	switch sub {
	case "":
		var nonce [12]byte
		_, _ = rand.Read(nonce[:])
		n := hex.EncodeToString(nonce[:])
		h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; connect-src 'self'; style-src 'nonce-"+n+"'; script-src 'nonce-"+n+"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, strings.ReplaceAll(livePage, "NONCE", html.EscapeString(n)))
	case "stream":
		v.stream(w, r)
	case "state":
		v.state(w)
	default:
		http.NotFound(w, r)
	}
}

// stream sends the frames as an MJPEG stream (multipart/x-mixed-replace),
// which an img element shows as it comes.
func (v *localLive) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	sharp := 0
	if n, err := strconv.Atoi(r.URL.Query().Get("w")); err == nil && n > liveMaxWidth {
		sharp = 1
	}
	v.mu.Lock()
	v.viewers++
	v.sharpTo += sharp
	if sharp > 0 {
		v.sharpenNowLocked()
	}
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.viewers--
		v.sharpTo -= sharp
		v.mu.Unlock()
	}()
	const boundary = "openbaseframe"
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	// Chromium shows a part once the next part has arrived, and a still page
	// has no next frame: without one the view stays black, or one frame
	// behind. So a frame that nothing follows within liveRepeat is sent
	// again. Each part also ends with the next part's boundary, for browsers
	// that only wait for that.
	if _, err := fmt.Fprintf(w, "--%s\r\n", boundary); err != nil {
		return
	}
	var sent int64
	var repeat <-chan time.Time
	for again := false; ; {
		v.mu.Lock()
		frame, seq, changed := v.frame, v.seq, v.changed
		v.mu.Unlock()
		if (seq != sent || again) && frame != nil {
			if _, err := fmt.Fprintf(w, "Content-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame)); err != nil {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "\r\n--%s\r\n", boundary); err != nil {
				return
			}
			fl.Flush()
			repeat = nil
			if seq != sent {
				repeat = time.After(liveRepeat)
			}
			sent, again = seq, false
		}
		select {
		case <-changed:
		case <-repeat:
			again, repeat = true, nil
		case <-r.Context().Done():
			return
		case <-v.done:
			return
		}
	}
}

// state is the session's tabs, for the page's address bar.
func (v *localLive) state(w http.ResponseWriter) {
	v.l.mu.Lock()
	b := v.l.b
	v.l.mu.Unlock()
	type tab struct {
		URL    string `json:"url"`
		Title  string `json:"title"`
		Active bool   `json:"active"`
	}
	out := struct {
		Running bool  `json:"running"`
		Tabs    []tab `json:"tabs"`
	}{Tabs: []tab{}}
	if b != nil && b.Alive() {
		out.Running = true
		list, active := b.Tabs()
		for _, t := range list {
			out.Tabs = append(out.Tabs, tab{URL: t.URL, Title: t.Title, Active: t.ID == active})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// liveView serves live_view for a local session. apps: the client shows
// the in-conversation view too.
func (l *localSide) liveView(ctx context.Context, apps bool) (string, error) {
	if _, _, err := l.browser(ctx, ""); err != nil {
		return "", err
	}
	if apps {
		// The view reads frames through live_poll: no page on loopback.
		return "The session's screen is shown live in this conversation: the person can watch, take control (your driving tools then return human_in_control until they give it back), point at elements (annotations lists them) and write to you.", nil
	}
	u, err := l.liveURL()
	if err != nil {
		return "", errors.Join(errors.New("the live view could not start"), err)
	}
	return "live view (watch only) of this session's active tab, on this machine: " + u +
		"\nOpen it in a browser on this machine; it follows the agent between tabs and lasts until this MCP connection ends. Anyone on this machine with the link can watch. For a person to take over the page, use handoff.", nil
}

// livePage is the view: the frames, the active tab's address and the
// session's state. NONCE is replaced per response.
const livePage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>OpenBase live view</title>
<style nonce="NONCE">
html,body{margin:0;height:100%;background:#111;color:#ddd;font:13px system-ui,sans-serif}
header{display:flex;gap:10px;align-items:center;padding:6px 10px;background:#1c1c1c;border-bottom:1px solid #333}
#dot{width:8px;height:8px;border-radius:50%;background:#555;flex:none}
#dot.on{background:#3c3}
#url{flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:#aaa}
#tabs{color:#777;flex:none}
main{height:calc(100% - 33px);display:flex;align-items:center;justify-content:center}
img{max-width:100%;max-height:100%;object-fit:contain}
</style></head>
<body><header><span id="dot"></span><span id="url">waiting for the session…</span><span id="tabs"></span><span>watch only</span></header>
<main><img id="screen" alt="the agent's browser tab"></main>
<script nonce="NONCE">
const dot=document.getElementById("dot"),url=document.getElementById("url"),tabs=document.getElementById("tabs"),img=document.getElementById("screen");
let failures=0;
async function poll(){
  try{
    const r=await fetch("state",{cache:"no-store"});
    const s=await r.json();failures=0;
    dot.className=s.running?"on":"";
    const a=s.tabs.find(t=>t.active);
    url.textContent=s.running?(a?(a.title?a.title+" — ":"")+a.url:"no tab"):"the session's browser is not running";
    document.title=(a&&a.title?a.title+" · ":"")+"OpenBase live view";
    tabs.textContent=s.tabs.length>1?s.tabs.length+" tabs":"";
  }catch(e){
    failures++;dot.className="";
    if(failures>2){url.textContent="the session ended";return}
  }
  setTimeout(poll,1000);
}
// w is how many of the screen's own pixels the view spans: a high-density
// screen gets sharper frames.
function start(){img.src="stream?w="+Math.round(innerWidth*(devicePixelRatio||1))+"&t="+Date.now()}
img.addEventListener("error",()=>setTimeout(start,1000));
// The stream never finishes loading: start it after the page's load, so
// the page does not show as loading for ever.
addEventListener("load",start);
poll();
</script></body></html>`
