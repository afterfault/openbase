// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrEnded reports that the session is no longer running.
var ErrEnded = errors.New("the session has ended")

// API calls the Browserbase-compatible REST API and the live-view endpoints of
// one OpenBase server.
type API struct {
	Base, Key string
	HTTP      *http.Client
}

// Session is the part of a session the terminal needs.
type Session struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	SigningKey string `json:"signingKey"`
}

// Page is one open tab, as the live view lists it.
type Page struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

func (a *API) client() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return &http.Client{Timeout: 90 * time.Second}
}

func (a *API) do(ctx context.Context, method, path string, body any, dst any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.Base+path, rd)
	if err != nil {
		return 0, err
	}
	if a.Key != "" && strings.HasPrefix(path, "/v1/") {
		req.Header.Set("X-BB-API-Key", a.Key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close() //nolint:errcheck // read-only body
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return res.StatusCode, err
	}
	if res.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Message == "" {
			e.Message = http.StatusText(res.StatusCode)
		}
		e.Message = Clean(e.Message)
		return res.StatusCode, fmt.Errorf("%s %s: %d %s", method, strings.SplitN(path, "?", 2)[0], res.StatusCode, e.Message)
	}
	if dst != nil {
		if err := json.Unmarshal(data, dst); err != nil {
			return res.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return res.StatusCode, nil
}

// Create starts a session with the given viewport and timeout in seconds,
// plus any extra browserSettings.
func (a *API) Create(ctx context.Context, width, height, timeout int, extra map[string]any) (Session, error) {
	bs := map[string]any{"viewport": map[string]int{"width": width, "height": height}}
	for k, v := range extra {
		bs[k] = v
	}
	body := map[string]any{"browserSettings": bs}
	if timeout > 0 {
		body["timeout"] = timeout
	}
	var s Session
	_, err := a.do(ctx, http.MethodPost, "/v1/sessions", body, &s)
	return s, err
}

// Get returns a session; SigningKey is set only while it runs.
func (a *API) Get(ctx context.Context, id string) (Session, error) {
	var s Session
	_, err := a.do(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id), nil, &s)
	return s, err
}

// Release ends a session.
func (a *API) Release(ctx context.Context, id string) error {
	_, err := a.do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id), map[string]string{"status": "REQUEST_RELEASE"}, nil)
	return err
}

// Pages lists the session's open tabs through the live view.
func (a *API) Pages(ctx context.Context, s Session) ([]Page, error) {
	var pages []Page
	code, err := a.do(ctx, http.MethodGet, "/live/"+url.PathEscape(s.ID)+"/pages?"+url.Values{"signingKey": {s.SigningKey}}.Encode(), nil, &pages)
	if code == http.StatusNotFound || code == http.StatusConflict || code == http.StatusUnauthorized {
		return nil, ErrEnded
	}
	return pages, err
}

// LiveURL is the live view's relay socket for one page.
func (a *API) LiveURL(s Session, page string) string {
	base := a.Base
	switch {
	case strings.HasPrefix(base, "https://"):
		base = "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		base = "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base + "/live/" + url.PathEscape(s.ID) + "/ws?" + url.Values{"signingKey": {s.SigningKey}, "pageId": {page}}.Encode()
}
