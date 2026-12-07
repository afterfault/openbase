// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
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
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// localLive is a local session's live view: a page on this machine's
// loopback address that shows the session's active tab as it changes, for
// a person to watch what the agent does in a headless browser. It only
// shows: a person takes over with handoff. It runs in the openbase mcp
// process, from the first live_view call until the connection ends, and
// streams frames only while a page is open on it.
type localLive struct {
	l     *localSide
	token string
	ln    net.Listener
	srv   *http.Server

	mu      sync.Mutex
	frame   []byte
	seq     uint64
	changed chan struct{} // closed and replaced on each frame
	viewers int
	b       *browser.Browser // the browser and tab being watched
	tab     string
	stop    func()
	done    chan struct{}
}

// liveMaxWidth is the widest frame the view streams.
const liveMaxWidth = 1280

// liveURL starts the view when it does not run yet and returns its address.
func (l *localSide) liveURL() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.live != nil {
		return l.live.url(), nil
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
	v := &localLive{l: l, token: hex.EncodeToString(raw[:]), ln: ln, changed: make(chan struct{}), done: make(chan struct{})}
	v.srv = &http.Server{Handler: v, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = v.srv.Serve(ln) }()
	go v.follow()
	l.live = v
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
	stop := v.stop
	v.stop, v.b, v.tab = nil, nil, ""
	v.mu.Unlock()
	if stop != nil {
		stop()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = v.srv.Shutdown(ctx)
	_ = v.srv.Close()
}

// follow keeps the screencast on the session's active tab while someone
// watches: it moves with the agent between tabs and across a browser that
// started again, and stops when no page is open on the view.
func (v *localLive) follow() {
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-v.done:
			return
		case <-t.C:
		}
		v.l.mu.Lock()
		b := v.l.b
		v.l.mu.Unlock()
		active := ""
		if b != nil && b.Alive() {
			_, active = b.Tabs()
		}
		v.mu.Lock()
		want := v.viewers > 0 && active != ""
		same := v.b == b && v.tab == active
		if want && same {
			v.mu.Unlock()
			continue
		}
		stop := v.stop
		v.stop, v.b, v.tab = nil, nil, ""
		v.mu.Unlock()
		if stop != nil {
			stop()
		}
		if !want {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		stop, err := b.Watch(ctx, active, liveMaxWidth, v.put)
		cancel()
		if err != nil {
			continue // a tab that is loading or closing; the next tick tries again
		}
		v.mu.Lock()
		v.stop, v.b, v.tab = stop, b, active
		v.mu.Unlock()
	}
}

// put keeps a frame and wakes the streams. It runs on the browser's event
// loop, so it only swaps a slice and a channel.
func (v *localLive) put(jpeg []byte) {
	v.mu.Lock()
	v.frame = jpeg
	v.seq++
	close(v.changed)
	v.changed = make(chan struct{})
	v.mu.Unlock()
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
	v.mu.Lock()
	v.viewers++
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.viewers--
		v.mu.Unlock()
	}()
	const boundary = "openbaseframe"
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	// Each part ends with the next part's boundary: a browser shows a part
	// once the boundary after it arrives, and a still page sends no next
	// frame to bring one.
	if _, err := fmt.Fprintf(w, "--%s\r\n", boundary); err != nil {
		return
	}
	var sent uint64
	for {
		v.mu.Lock()
		frame, seq, changed := v.frame, v.seq, v.changed
		v.mu.Unlock()
		if seq != sent && frame != nil {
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
			sent = seq
		}
		select {
		case <-changed:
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

// liveView serves live_view for a local session.
func (l *localSide) liveView(ctx context.Context) (string, error) {
	if _, _, err := l.browser(ctx, ""); err != nil {
		return "", err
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
img.addEventListener("error",()=>setTimeout(()=>{img.src="stream?"+Date.now()},1000));
// The stream never finishes loading: start it after the page's load, so
// the page does not show as loading for ever.
addEventListener("load",()=>{img.src="stream"});
poll();
</script></body></html>`
