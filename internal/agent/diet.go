// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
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

// dietStats counts what the diet refused, by reason, and the bytes that
// aborted responses declared but were not read.
type dietStats struct {
	mu      sync.Mutex
	blocked map[string]int64
	aborted atomic.Int64
	// passed counts tunnels relayed untouched although a diet is on
	// (passHosts, and hosts learned to challenge the interceptor).
	passed atomic.Int64
}

func (s *dietStats) block(reason string, declared int64) {
	s.mu.Lock()
	if s.blocked == nil {
		s.blocked = map[string]int64{}
	}
	s.blocked[reason]++
	s.mu.Unlock()
	if declared > 0 {
		s.aborted.Add(declared)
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

// dietRequest names the reason a request is refused before it leaves the
// sandbox, or returns "". Speculative fetches (prefetch, prerender) are
// refused first; Chromium fetches the page again if it is really visited.
// Otherwise top-level documents are never refused: the page the agent
// asked for always loads.
func dietRequest(mode string, r *http.Request, host string) string {
	if strings.Contains(r.Header.Get("Sec-Purpose"), "prefetch") || strings.Contains(r.Header.Get("Purpose"), "prefetch") {
		return "prefetch"
	}
	dest := fetchDest(r)
	if dest == "document" {
		return ""
	}
	if adHost(host) {
		return "ads"
	}
	switch dest {
	case "font":
		return "font"
	case "video", "audio", "track":
		return "media"
	}
	if fontExt[strings.ToLower(path.Ext(r.URL.Path))] {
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

// dietResponse names the reason a response is cut at its headers, or "".
// It catches what the request did not show: media fetched by script (HLS,
// DASH), fonts without an extension, and large images.
func dietResponse(mode string, r *http.Request, resp *http.Response) string {
	if fetchDest(r) == "document" || resp.StatusCode < 200 || resp.StatusCode >= 300 {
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
