// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/net/publicsuffix"

	"github.com/afterfault/openbase/internal/navpolicy"
)

// Bandwidth diet modes (browserSettings.diet). Off, the default, changes
// nothing: the proxy relays TLS untouched.
const (
	dietAgent  = "agent"
	dietStrict = "strict"
)

// dietImageCap is the largest image the agent diet lets through. Images
// above it are hero and gallery pictures; agents read the DOM, and the
// element keeps its place on the page without the bytes.
const dietImageCap = 256 << 10

// dietStreamWindow is the most body an origin is assumed to have sent for
// one response before the diet cuts it on HTTP/1.1, where closing the
// connection stops the transfer. On HTTP/2 the origin connection grants the
// browser's own stream window instead (h2Profile.streamWindow).
const dietStreamWindow = 256 << 10

// dietStats counts what the diet refused, by reason, and the upstream bytes
// the diet kept from being fetched.
type dietStats struct {
	mu      sync.Mutex
	blocked map[string]int64
	// aborted is a lower bound of upstream bytes not fetched: for each cut
	// response, its declared length minus what may already have arrived
	// (notFetched). Refused requests and undeclared lengths add nothing.
	aborted atomic.Int64
	// passed counts tunnels relayed untouched although a diet is on
	// (first-party hosts, passHosts, and hosts learned to challenge the
	// interceptor).
	passed atomic.Int64
}

// notFetched is the part of a cut response that the origin cannot have
// sent yet: its declared length past window, the most the origin may send
// before the proxy reads (the stream window on HTTP/2, dietStreamWindow
// otherwise).
func notFetched(resp *http.Response, window int64) int64 {
	return max(0, resp.ContentLength-window)
}

func (s *dietStats) block(reason string, saved int64) {
	s.mu.Lock()
	if s.blocked == nil {
		s.blocked = map[string]int64{}
	}
	s.blocked[reason]++
	s.mu.Unlock()
	if saved > 0 {
		s.aborted.Add(saved)
	}
}

func (s *dietStats) snapshot() (map[string]int64, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int64, len(s.blocked))
	for k, v := range s.blocked {
		out[k] = v
	}
	return out, s.aborted.Load()
}

var fontExt = map[string]bool{".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true}
var mediaExt = map[string]bool{".mp4": true, ".webm": true, ".m4v": true, ".mov": true, ".mp3": true, ".m4a": true, ".ogg": true, ".oga": true, ".ogv": true, ".wav": true, ".flac": true, ".m4s": true}

// fetchDest is the request's Sec-Fetch-Dest, or a guess from the Accept
// header and file extension when Chromium sent none (plain http is not a
// secure context, so it gets no Sec-Fetch headers).
func fetchDest(r *http.Request) string {
	if d := r.Header.Get("Sec-Fetch-Dest"); d != "" {
		return d
	}
	ext := strings.ToLower(path.Ext(r.URL.Path))
	switch accept := r.Header.Get("Accept"); {
	case fontExt[ext]:
		return "font"
	case mediaExt[ext]:
		return "video"
	case strings.HasPrefix(accept, "image/"):
		return "image"
	case strings.HasPrefix(accept, "text/html"):
		return "document"
	}
	return ""
}

// thirdParty reports whether a request goes to another site than the one
// that made it: Sec-Fetch-Site, or on plain http (no Sec-Fetch headers)
// the Referer's registrable domain against host's. A request that shows
// neither counts as third-party.
func thirdParty(r *http.Request, host string) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "same-site", "none":
		return false
	case "cross-site":
		return true
	}
	ref, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || ref.Host == "" {
		return true
	}
	from, err := navpolicy.Host(ref.Hostname())
	if err != nil {
		return true
	}
	a, errA := publicsuffix.EffectiveTLDPlusOne(from)
	b, errB := publicsuffix.EffectiveTLDPlusOne(host)
	return errA != nil || errB != nil || a != b
}

// dietRequest names the reason a request is refused before it leaves the
// sandbox, or returns "". Speculative fetches (prefetch, prerender) are
// refused first; Chromium fetches the page again if it is really visited.
// Otherwise top-level documents are never refused: the page the agent
// asked for always loads. Ad hosts are refused only as third parties, so a
// vendor's own app (its dashboard calling its API) keeps working. Script
// requests (fetch, XHR: dest "empty") are refused only as ads.
func dietRequest(mode string, r *http.Request, host string) string {
	if strings.Contains(r.Header.Get("Sec-Purpose"), "prefetch") || strings.Contains(r.Header.Get("Purpose"), "prefetch") {
		return "prefetch"
	}
	dest := fetchDest(r)
	if dest == "document" {
		return ""
	}
	if adHost(host) && thirdParty(r, host) {
		return "ads"
	}
	switch dest {
	case "font":
		return "font"
	case "video", "audio", "track":
		return "media"
	}
	// No Sec-Fetch-Dest (plain http): the extension shows a font.
	if dest == "" && r.Header.Get("Sec-Fetch-Dest") == "" && fontExt[strings.ToLower(path.Ext(r.URL.Path))] {
		return "font"
	}
	if mode == dietStrict {
		switch dest {
		case "image":
			return "image"
		case "manifest":
			return "manifest"
		}
	}
	return ""
}

// cuttable reports whether a response to r may be cut at all: only what
// an element loads by GET (an image, media, a font). Documents and script
// requests (fetch, XHR, POST) always get their whole answer: the app
// reads those.
func cuttable(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	switch fetchDest(r) {
	case "image", "video", "audio", "track", "font":
		return true
	}
	return false
}

// dietResponse names the reason a response is cut at its headers, or "".
// It catches what the request did not show: fonts and media whose URL
// hides them, and large images.
func dietResponse(mode string, r *http.Request, resp *http.Response) string {
	if !cuttable(r) || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case strings.HasPrefix(ct, "video/"), strings.HasPrefix(ct, "audio/"), ct == "application/vnd.apple.mpegurl", ct == "application/x-mpegurl", ct == "application/dash+xml":
		return "media"
	case strings.HasPrefix(ct, "font/"), strings.HasPrefix(ct, "application/font-"), strings.HasPrefix(ct, "application/x-font-"):
		return "font"
	case strings.HasPrefix(ct, "image/") && mode == dietStrict:
		return "image"
	case strings.HasPrefix(ct, "image/") && resp.ContentLength > dietImageCap:
		return "large-image"
	}
	return ""
}

// errDietCap ends an image body of unknown length once it passes the cap.
var errDietCap = errors.New("image is larger than the bandwidth diet allows")

// cappedBody fails the read that takes an image past dietImageCap, for
// responses that did not declare their length.
type cappedBody struct {
	io.ReadCloser
	read  int64
	over  bool
	stats *dietStats
}

func (c *cappedBody) Read(p []byte) (int, error) {
	if c.over {
		return 0, errDietCap
	}
	n, err := c.ReadCloser.Read(p)
	c.read += int64(n)
	if c.read > dietImageCap {
		c.over = true
		c.stats.block("large-image", 0)
		return 0, errDietCap
	}
	return n, err
}

// dietBlocked answers a refused request the way the page sees it.
func dietBlocked(w http.ResponseWriter, reason string) {
	w.Header().Set("X-OpenBase-Diet", reason)
	http.Error(w, "Blocked by the OpenBase bandwidth diet", http.StatusForbidden)
}

// Which tunnels the diet terminates. With a diet on, a CONNECT goes one of
// four ways (dietRoute):
//
//   - first-party: the host is on the same site (registrable domain, or the
//     same IP literal) as a top-level page the session opened. Relayed
//     untouched, with Chromium's own TLS: the page and its own hosts are
//     never intercepted, so nothing on them is cut.
//   - pass: passHosts (bot checks, challenge pages) and hosts learned to
//     refuse the interceptor. Relayed untouched.
//   - refuse: any other host on the ad and tracker list (adHosts). Refused
//     at CONNECT with 403, before anything is dialed.
//   - intercept: every other third-party host. TLS is terminated so the
//     diet can refuse prefetches, fonts and media, cut large images (and,
//     strict, all images), with the origin connection copying Chromium's
//     handshake (shape.go). Documents, scripts, fetch and XHR responses
//     and every POST pass whole (cuttable).
const (
	routeIntercept = iota
	routeFirstParty
	routePass
	routeRefuse
)

func (e *egress) dietRoute(addr string) int {
	host, err := navpolicy.Host(hostOnly(addr))
	if err != nil {
		return routeIntercept
	}
	switch {
	case e.firstParty(host):
		return routeFirstParty
	case e.passThrough(addr):
		return routePass
	case adHost(host):
		return routeRefuse
	}
	return routeIntercept
}

// siteOf is a host's site for the first-party test: its registrable
// domain (eTLD+1), or the host itself for an IP literal or a name with no
// registrable domain.
func siteOf(host string) string {
	host = strings.Trim(host, "[]")
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	if s, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return s
	}
	return host
}

// topLevel reports a top-level page load the browser really makes: a
// document navigation that is no prefetch or prerender. Popups and
// window.open count: they open a top-level page the agent can read, and
// Chromium sends them as one. Iframes have their own destination, so they
// never count.
func topLevel(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Dest") == "document" && r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
		r.Header.Get("Sec-Purpose") == "" && r.Header.Get("Purpose") == ""
}

// noteSite records host's site as one the session opened as a top-level
// page, for the rest of the sandbox's life.
func (e *egress) noteSite(host string) { e.sites.Store(siteOf(host), struct{}{}) }

func (e *egress) firstParty(host string) bool {
	_, ok := e.sites.Load(siteOf(host))
	return ok
}

// noteNavigation records the site of a page a CDP client opens
// (Page.navigate, Target.createTarget) before the command reaches
// Chromium, so the page's own hosts connect directly from its first
// request. Pages opened another way (a link, a redirect, a script) are
// learned from their document request (serveHTTP).
func (e *egress) noteNavigation(method string, msg []byte) {
	if method != "Page.navigate" && method != "Target.createTarget" {
		return
	}
	var m struct {
		Params struct {
			URL string `json:"url"`
		} `json:"params"`
	}
	if json.Unmarshal(msg, &m) != nil {
		return
	}
	u, err := url.Parse(m.Params.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return
	}
	h := u.Hostname()
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	if host, err := navpolicy.Host(h); err == nil {
		e.noteSite(host)
	}
}
