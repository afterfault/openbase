// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/redact"
)

// Request is one network request seen in a tab.
type Request struct {
	Seq          int64             `json:"seq"`
	Tab          string            `json:"tab"`
	ID           string            `json:"-"`
	Method       string            `json:"method"`
	URL          string            `json:"url"`
	Type         string            `json:"type,omitempty"`
	Status       int               `json:"status,omitempty"`
	StatusText   string            `json:"-"`
	MimeType     string            `json:"mimeType,omitempty"`
	Failure      string            `json:"failure,omitempty"`
	Canceled     bool              `json:"canceled,omitempty"`
	Bytes        int64             `json:"bytes,omitempty"`
	Started      time.Time         `json:"started"`
	DurationMs   float64           `json:"durationMs,omitempty"`
	Done         bool              `json:"-"`
	Protocol     string            `json:"-"`
	ReqHeaders   map[string]string `json:"-"`
	RespHeaders  map[string]string `json:"-"`
	Timing       *resourceTiming   `json:"-"`
	monoStart    float64           // CDP monotonic seconds
	monoEnd      float64
	redirectedTo string
	PostData     string `json:"-"`
}

type resourceTiming struct {
	RequestTime       float64 `json:"requestTime"`
	DNSStart          float64 `json:"dnsStart"`
	DNSEnd            float64 `json:"dnsEnd"`
	ConnectStart      float64 `json:"connectStart"`
	ConnectEnd        float64 `json:"connectEnd"`
	SSLStart          float64 `json:"sslStart"`
	SSLEnd            float64 `json:"sslEnd"`
	SendStart         float64 `json:"sendStart"`
	SendEnd           float64 `json:"sendEnd"`
	ReceiveHeadersEnd float64 `json:"receiveHeadersEnd"`
}

type cdpResponse struct {
	URL        string          `json:"url"`
	Status     int             `json:"status"`
	StatusText string          `json:"statusText"`
	MimeType   string          `json:"mimeType"`
	Headers    map[string]any  `json:"headers"`
	Protocol   string          `json:"protocol"`
	Timing     *resourceTiming `json:"timing"`
}

func headerMap(h map[string]any) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func (b *Browser) finish(key string, r *Request) {
	delete(b.pending, key)
	r.Done = true
	b.requests = append(b.requests, r)
	if len(b.requests) > maxRequests {
		b.requests = b.requests[len(b.requests)-maxRequests:]
	}
}

// network records Network domain events; b.mu is held.
func (b *Browser) network(tab *Tab, method string, raw json.RawMessage) {
	var p struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL      string         `json:"url"`
			Method   string         `json:"method"`
			Headers  map[string]any `json:"headers"`
			PostData string         `json:"postData"`
		} `json:"request"`
		Type              string       `json:"type"`
		FrameID           string       `json:"frameId"`
		Timestamp         float64      `json:"timestamp"`
		WallTime          float64      `json:"wallTime"`
		RedirectResponse  *cdpResponse `json:"redirectResponse"`
		Response          *cdpResponse `json:"response"`
		ErrorText         string       `json:"errorText"`
		Canceled          bool         `json:"canceled"`
		BlockedReason     string       `json:"blockedReason"`
		EncodedDataLength float64      `json:"encodedDataLength"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	key := tab.session + "/" + p.RequestID
	r := b.pending[key]
	switch method {
	case "Network.requestWillBeSent":
		if r != nil && p.RedirectResponse != nil {
			applyResponse(r, p.RedirectResponse)
			r.monoEnd = p.Timestamp
			r.DurationMs = (r.monoEnd - r.monoStart) * 1000
			r.redirectedTo = p.Request.URL
			b.finish(key, r)
		}
		b.seq++
		started := time.Now()
		if p.WallTime > 0 {
			started = time.Unix(0, int64(p.WallTime*1e9))
		}
		post := p.Request.PostData
		if len(post) > 64<<10 {
			post = post[:64<<10]
		}
		b.pending[key] = &Request{Seq: b.seq, Tab: tab.ID, ID: p.RequestID, Method: p.Request.Method, URL: p.Request.URL, Type: p.Type,
			Started: started, monoStart: p.Timestamp, ReqHeaders: headerMap(p.Request.Headers), PostData: post}
		tab.inflight[p.RequestID] = true
		if p.Type == "Document" && p.FrameID == tab.TargetID {
			tab.doc = b.pending[key]
			if p.RedirectResponse == nil {
				tab.navSeq = b.seq
			}
		}
	case "Network.responseReceived":
		if r != nil && p.Response != nil {
			applyResponse(r, p.Response)
		}
	case "Network.loadingFinished":
		if r != nil {
			r.Bytes = int64(p.EncodedDataLength)
			r.monoEnd = p.Timestamp
			r.DurationMs = (r.monoEnd - r.monoStart) * 1000
			b.finish(key, r)
		}
		b.settle(tab, p.RequestID)
	case "Network.loadingFailed":
		if r != nil {
			r.Failure, r.Canceled = p.ErrorText, p.Canceled
			if p.BlockedReason != "" {
				r.Failure += " (blocked: " + p.BlockedReason + ")"
			}
			r.monoEnd = p.Timestamp
			r.DurationMs = (r.monoEnd - r.monoStart) * 1000
			b.finish(key, r)
		}
		b.settle(tab, p.RequestID)
	}
}

func (b *Browser) settle(tab *Tab, id string) {
	delete(tab.inflight, id)
	if len(tab.inflight) == 0 {
		tab.idleSince = time.Now()
	}
}

func applyResponse(r *Request, resp *cdpResponse) {
	r.Status, r.StatusText, r.MimeType, r.Protocol = resp.Status, resp.StatusText, resp.MimeType, resp.Protocol
	r.RespHeaders = headerMap(resp.Headers)
	r.Timing = resp.Timing
}

// Failed reports whether the request failed or got an HTTP error status.
func (r *Request) Failed() bool {
	return (r.Failure != "" && !r.Canceled) || r.Status >= 400
}

// NetworkFilter selects requests from the network log.
type NetworkFilter struct {
	After       int64
	Since       int64 // only requests with this sequence number or later
	Tab         string
	FailedOnly  bool
	URLContains string
	Type        string // resource type, like Document, XHR or Fetch (any case)
	Status      StatusFilter
	Limit       int
}

// Requests returns finished requests matching f, oldest first, and the
// cursor to pass as After next time, read with the list.
func (b *Browser) Requests(f NetworkFilter) ([]Request, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Request
	for _, r := range b.requests {
		if r.Seq <= f.After || r.Seq < f.Since || (f.Tab != "" && r.Tab != f.Tab) || (f.FailedOnly && !r.Failed()) ||
			(f.URLContains != "" && !strings.Contains(r.URL, f.URLContains)) ||
			(f.Type != "" && !strings.EqualFold(r.Type, f.Type)) || (f.Status != nil && !f.Status(r)) {
			continue
		}
		out = append(out, *r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[len(out)-f.Limit:]
	}
	return out, b.seq
}

// HAR files are shareable, so credentials are redacted from them: headers
// and query parameters whose names look like they carry one. Request bodies
// are never kept (see HAR).
var secretField = redact.Field

const redacted = redact.Mask

func secretHeaderName(k string) bool { return redact.Header(k) }

func redactURL(raw string) string { return redact.URL(raw) }

type harNV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// harmlessHeaders are the headers whose values a HAR keeps: they describe
// the transfer (type, size, caching, encoding, CORS and fetch metadata), never
// the person or their session. Other headers keep their name only.
var harmlessHeaders = map[string]bool{
	"accept": true, "accept-encoding": true, "accept-language": true, "accept-ranges": true, "age": true, "alt-svc": true,
	"cache-control": true, "connection": true, "content-encoding": true, "content-length": true, "content-range": true,
	"content-type": true, "date": true, "etag": true, "expires": true, "keep-alive": true, "last-modified": true,
	"location": true, "origin": true, "pragma": true, "priority": true, "range": true, "referer": true, "referrer-policy": true,
	"server": true, "server-timing": true, "strict-transport-security": true, "timing-allow-origin": true,
	"transfer-encoding": true, "upgrade-insecure-requests": true, "user-agent": true, "vary": true, "via": true,
	"x-cache": true, "x-content-type-options": true, "x-frame-options": true,
}

func harmlessHeader(name string) bool {
	n := strings.ToLower(name)
	return harmlessHeaders[n] || strings.HasPrefix(n, "access-control-") || strings.HasPrefix(n, "sec-fetch-") ||
		strings.HasPrefix(n, "sec-ch-ua") || strings.HasPrefix(n, "cross-origin-")
}

func harHeaders(h map[string]string) []harNV {
	out := make([]harNV, 0, len(h))
	for k, v := range h {
		switch {
		case secretHeaderName(k) || !harmlessHeader(k):
			v = redacted
		case strings.EqualFold(k, "location") || strings.EqualFold(k, "referer"):
			v = redactURL(v)
		}
		out = append(out, harNV{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func harQuery(raw string) []harNV {
	out := []harNV{}
	u, err := url.Parse(raw)
	if err != nil {
		return out
	}
	for k, vs := range u.Query() {
		for _, v := range vs {
			if secretField.MatchString(k) {
				v = redacted
			}
			out = append(out, harNV{k, v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func contentType(h map[string]string) string {
	for k, v := range h {
		if strings.EqualFold(k, "content-type") {
			return v
		}
	}
	return ""
}

func ms(a, b float64) float64 {
	if a < 0 || b < 0 || b < a {
		return -1
	}
	return b - a
}

// HARDetail is how much of each request a HAR keeps.
type HARDetail int

const (
	// HARStandard keeps each request's method, URL (secret-named query
	// values masked), status, sizes, timings and the values of harmless
	// headers (harmlessHeaders). Request bodies are never kept, only their
	// size and type.
	HARStandard HARDetail = iota
	// HARTimings keeps the method, the URL without its query, the status,
	// sizes and timings: no headers, query or bodies.
	HARTimings
)

// pathOnly is a URL without its user info, query and fragment.
func pathOnly(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return redacted
	}
	if u.Opaque != "" {
		return u.Scheme + ":" + redacted
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// HAR builds a HAR 1.2 log of the requests with the detail given.
func HAR(requests []Request, browserVersion string, detail HARDetail) map[string]any {
	entries := make([]map[string]any, 0, len(requests))
	for _, r := range requests {
		timings := map[string]float64{"blocked": -1, "dns": -1, "connect": -1, "ssl": -1, "send": 0, "wait": 0, "receive": 0}
		total := r.DurationMs
		if t := r.Timing; t != nil {
			timings["dns"] = ms(t.DNSStart, t.DNSEnd)
			timings["connect"] = ms(t.ConnectStart, t.ConnectEnd)
			timings["ssl"] = ms(t.SSLStart, t.SSLEnd)
			if t.SendStart >= 0 {
				timings["blocked"] = t.SendStart
				if t.DNSStart >= 0 {
					timings["blocked"] = t.DNSStart
				}
			}
			timings["send"] = max(0, t.SendEnd-t.SendStart)
			timings["wait"] = max(0, t.ReceiveHeadersEnd-t.SendEnd)
			recv := r.monoEnd*1000 - (t.RequestTime*1000 + t.ReceiveHeadersEnd)
			timings["receive"] = max(0, recv)
		}
		status, text := r.Status, r.StatusText
		if r.Failure != "" && status == 0 {
			text = r.Failure
		}
		version := r.Protocol
		if version == "" {
			version = "HTTP/1.1"
		}
		reqURL, query, reqHeaders, respHeaders, redirect := redactURL(r.URL), harQuery(r.URL), harHeaders(r.ReqHeaders), harHeaders(r.RespHeaders), redactURL(r.redirectedTo)
		if detail == HARTimings {
			reqURL, query, reqHeaders, respHeaders, redirect = pathOnly(r.URL), []harNV{}, []harNV{}, []harNV{}, ""
			if r.redirectedTo != "" {
				redirect = pathOnly(r.redirectedTo)
			}
		}
		req := map[string]any{"method": r.Method, "url": reqURL, "httpVersion": version, "headers": reqHeaders,
			"queryString": query, "cookies": []any{}, "headersSize": -1, "bodySize": len(r.PostData)}
		if r.PostData != "" && detail == HARStandard {
			req["postData"] = map[string]any{"mimeType": contentType(r.ReqHeaders), "text": "[" + strconv.Itoa(len(r.PostData)) + " bytes, not stored]"}
		}
		entries = append(entries, map[string]any{
			"startedDateTime": r.Started.UTC().Format(time.RFC3339Nano),
			"time":            max(0, total),
			"request":         req,
			"response": map[string]any{"status": status, "statusText": text, "httpVersion": version, "headers": respHeaders,
				"cookies": []any{}, "content": map[string]any{"size": r.Bytes, "mimeType": r.MimeType}, "redirectURL": redirect,
				"headersSize": -1, "bodySize": r.Bytes},
			"cache":    map[string]any{},
			"timings":  timings,
			"_failure": r.Failure,
		})
	}
	return map[string]any{"log": map[string]any{
		"version": "1.2",
		"creator": map[string]any{"name": "OpenBase", "version": "1"},
		"browser": map[string]any{"name": "Chromium", "version": browserVersion},
		"pages":   []any{},
		"entries": entries,
	}}
}
