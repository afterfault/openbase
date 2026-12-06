// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command fcapp is the Firecracker spike's test app: a logged-in single-page
// app with a WebSocket, served inside the microVM (the co-located workspace)
// and on the host (an outside server), plus a TLS endpoint that reports
// whether a client resumed an earlier TLS session.
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

var (
	mu       sync.Mutex
	sessions = map[string]string{}
	conns    atomic.Int64
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	tlsAddr := flag.String("tls-addr", "", "HTTPS listen address (needs -cert and -key)")
	cert := flag.String("cert", "", "TLS certificate")
	key := flag.String("key", "", "TLS key")
	flag.Parse()
	mux := http.NewServeMux()
	mux.HandleFunc("/", page)
	mux.HandleFunc("/login", login)
	mux.HandleFunc("/me", me)
	mux.HandleFunc("/ws", ws)
	mux.HandleFunc("/tls", func(w http.ResponseWriter, r *http.Request) {
		res := map[string]any{"remote": r.RemoteAddr, "resumed": r.TLS != nil && r.TLS.DidResume, "at": time.Now().UnixMilli()}
		log.Printf("tls %v", res)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Connection", "close") // every request a new TLS connection
		_ = json.NewEncoder(w).Encode(res)
	})
	if *tlsAddr != "" {
		go func() {
			srv := &http.Server{Addr: *tlsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second,
				TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
			log.Fatal(srv.ListenAndServeTLS(*cert, *key))
		}()
	}
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

func login(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user")
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	sid := hex.EncodeToString(b)
	mu.Lock()
	sessions[sid] = user
	mu.Unlock()
	// Not HttpOnly or Secure: the fork checks read it from the page over plain
	// HTTP on the spike's private bridge.
	http.SetCookie(w, &http.Cookie{Name: "sid", Value: sid, Path: "/", SameSite: http.SameSiteLaxMode}) //nolint:gosec // test app, see above
	_ = json.NewEncoder(w).Encode(map[string]string{"sid": sid, "user": user})
}

func who(r *http.Request) string {
	c, err := r.Cookie("sid")
	if err != nil {
		return ""
	}
	mu.Lock()
	defer mu.Unlock()
	return sessions[c.Value]
}

func me(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]string{"user": who(r)})
}

func ws(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow() //nolint:errcheck // test server
	id := conns.Add(1)
	ctx := context.Background()
	log.Printf("ws open conn=%d", id)
	_ = c.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf("hello conn=%d user=%s", id, who(r))))
	for {
		_, msg, err := c.Read(ctx)
		if err != nil {
			log.Printf("ws close conn=%d: %v", id, err)
			return
		}
		if err := c.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf("echo:%s conn=%d", msg, id))); err != nil {
			return
		}
	}
}

func page(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(spa))
}

const spa = `<!doctype html><meta charset=utf-8><title>fcapp</title>
<div id=who>anonymous</div><ul id=log></ul>
<script>
window.counter = 0; window.heapToken = null; window.ws = {};
function addMsg(t){ const li=document.createElement('li'); li.className='msg'; li.textContent=t; document.getElementById('log').appendChild(li); }
async function login(user){ const r = await fetch('/login?user='+encodeURIComponent(user), {method:'POST'}); const j = await r.json(); localStorage.setItem('user', user); start(); return j; }
function openWS(name, url){
  const st = window.ws[name] || (window.ws[name] = {opens:0, closes:0, msgs:0, last:''});
  const s = new WebSocket(url); st.sock = s;
  s.onopen = () => { st.opens++; st.open = true; addMsg(name+' open'); };
  s.onmessage = (e) => { st.msgs++; st.last = e.data; addMsg(name+' '+e.data); if (st.waiter) { const w = st.waiter; st.waiter = null; w(e.data); } };
  s.onclose = () => { st.open = false; st.closes++; addMsg(name+' closed'); setTimeout(() => openWS(name, url), 200); };
}
function start(){
  document.getElementById('who').textContent = 'user:' + localStorage.getItem('user');
  window.heapToken = window.heapToken || Math.random().toString(36).slice(2);
  window.big = window.big || Array.from({length: 50000}, (_, i) => ({i, s: 'x' + i}));
  if (!window.timer) window.timer = setInterval(() => { window.counter++; }, 50);
  openWS('local', 'ws://' + location.host + '/ws');
  const ext = new URLSearchParams(location.search).get('ext'); if (ext) openWS('ext', ext);
  addMsg('started ' + window.heapToken);
}
function ping(name, msg, ms){ return new Promise((res) => { const st = window.ws[name]; if (!st || !st.open) return res('not-open'); const t = setTimeout(() => { st.waiter = null; res('timeout'); }, ms || 2000); st.waiter = (d) => { clearTimeout(t); res(d); }; st.sock.send(msg); }); }
function snapshot(){ return JSON.stringify({who: document.getElementById('who').textContent, counter: window.counter, heapToken: window.heapToken, big: window.big ? window.big.length : 0, nodes: document.querySelectorAll('.msg').length, cookie: document.cookie, ls: localStorage.getItem('user'), ws: Object.fromEntries(Object.entries(window.ws).map(([k, v]) => [k, {open: v.open, opens: v.opens, closes: v.closes, msgs: v.msgs, last: v.last}]))}); }
if (localStorage.getItem('user')) start();
</script>`
