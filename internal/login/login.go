// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package login runs openbase login and openbase contexts: it opens a
// session on a persistent context, hands the live view to a person to sign in
// once, and saves the signed-in profile for agents to reuse.
package login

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

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/term"
)

// Client calls one OpenBase server.
type Client struct {
	Base, Key string
	HTTP      *http.Client
}

// Error is an HTTP error from the API.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message) }

func (c *Client) do(ctx context.Context, method, path string, body, dst any) error {
	if body == nil {
		return c.Send(ctx, method, path, "", nil, dst)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.Send(ctx, method, path, "application/json", bytes.NewReader(b), dst)
}

// Send calls the API with a raw body (nil for none) of the given content
// type and decodes a JSON answer into dst.
func (c *Client) Send(ctx context.Context, method, path, contentType string, body io.Reader, dst any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-BB-API-Key", c.Key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: 90 * time.Second}
	}
	res, err := h.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var e struct{ Message string }
		_ = json.Unmarshal(data, &e)
		if e.Message == "" {
			e.Message = http.StatusText(res.StatusCode)
		}
		return &Error{Status: res.StatusCode, Message: term.Clean(e.Message)}
	}
	if dst != nil {
		return json.Unmarshal(data, dst)
	}
	return nil
}

// Context is a saved browser profile.
type Context struct {
	ID        string    `json:"id"`
	Name      *string   `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Saved     bool      `json:"saved"`
	InUse     bool      `json:"inUse"`
}

// DisplayName is the context's name, or "-".
func (c Context) DisplayName() string {
	if c.Name == nil {
		return "-"
	}
	return *c.Name
}

// Contexts lists the project's contexts, optionally only those named name.
func (c *Client) Contexts(ctx context.Context, name string) ([]Context, error) {
	q := url.Values{"limit": {"1000"}}
	if name != "" {
		q.Set("name", name)
	}
	var v struct{ Data []Context }
	err := c.do(ctx, http.MethodGet, "/v1/x/contexts?"+q.Encode(), nil, &v)
	return v.Data, err
}

// Context returns one context.
func (c *Client) Context(ctx context.Context, id string) (Context, error) {
	var v Context
	err := c.do(ctx, http.MethodGet, "/v1/contexts/"+url.PathEscape(id), nil, &v)
	return v, err
}

// CreateContext creates an empty named context for the person running
// openbase login: personal, so sessions using it run in stealth by default
// (docs/stealth.md), with this machine's locale and timezone when known.
func (c *Client) CreateContext(ctx context.Context, name string) (string, error) {
	var v struct{ ID string }
	body := map[string]any{"name": name, "personal": true}
	if l := localLocale(); l != "" {
		body["locale"] = l
	}
	if z := localZone(); z != "" {
		body["timezone"] = z
	}
	err := c.do(ctx, http.MethodPost, "/v1/contexts", body, &v)
	var e *Error
	if _, sent := body["timezone"]; sent && errors.As(err, &e) && e.Status == http.StatusBadRequest {
		// The server does not know this machine's zone. The person never
		// typed it, so log in without one rather than fail.
		delete(body, "timezone")
		err = c.do(ctx, http.MethodPost, "/v1/contexts", body, &v)
	}
	return v.ID, err
}

// DeleteContext deletes a context and its saved profile.
func (c *Client) DeleteContext(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/contexts/"+url.PathEscape(id), nil, nil)
}

// Resolve finds a context by ID or by its unique name.
func (c *Client) Resolve(ctx context.Context, ref string) (Context, error) {
	if uuid.Validate(ref) == nil {
		return c.Context(ctx, ref)
	}
	list, err := c.Contexts(ctx, ref)
	if err != nil {
		return Context{}, err
	}
	switch len(list) {
	case 0:
		return Context{}, fmt.Errorf("no context named %q (openbase contexts list shows them)", ref)
	case 1:
		return list[0], nil
	}
	return Context{}, fmt.Errorf("%d contexts are named %q; use the context ID", len(list), ref)
}

type session struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	ConnectURL string `json:"connectUrl"`
}

type handoff struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
	Done      bool      `json:"done"`
	Expired   bool      `json:"expired"`
}

// Options configure one login.
type Options struct {
	// URL is the page to sign in on.
	URL string
	// Context names the context to save into, or gives its ID. "" uses the
	// URL's host as the name.
	Context string
	// Cookies, when set, are written into the context instead of asking a
	// person to sign in (CDP Storage.setCookies parameters).
	Cookies []map[string]any
	// Open shows the handoff page to the user; nil only prints it.
	Open func(string) error
	// Wait bounds how long the person has to press Done.
	Wait time.Duration
	Out  io.Writer
}

// Result is the saved context.
type Result struct {
	ContextID, Name string
	Created         bool
	Imported        int
}

// Target validates a login URL.
func Target(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("openbase login takes an http or https URL, such as https://github.com/login")
	}
	return u, nil
}

// Run opens a session on the context, lets the person sign in (or imports
// cookies), and returns once the context is saved.
func Run(ctx context.Context, c *Client, o Options) (res Result, err error) {
	u, err := Target(o.URL)
	if err != nil {
		return res, err
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Wait <= 0 {
		o.Wait = 30 * time.Minute
	}
	ref := o.Context
	if ref == "" {
		ref = u.Hostname()
	}
	var cx Context
	switch list, lerr := c.Contexts(ctx, ref); {
	case lerr != nil:
		return res, lerr
	case uuid.Validate(ref) == nil:
		if cx, err = c.Context(ctx, ref); err != nil {
			return res, err
		}
	case len(list) > 1:
		return res, fmt.Errorf("%d contexts are named %q; pass --context with an ID", len(list), ref)
	case len(list) == 1:
		cx = list[0]
	default:
		id, cerr := c.CreateContext(ctx, ref)
		var e *Error
		if errors.As(cerr, &e) && e.Status == http.StatusConflict {
			// Another login created it first: names are unique per project.
			if cx, err = c.Resolve(ctx, ref); err != nil {
				return res, err
			}
			break
		}
		if cerr != nil {
			return res, cerr
		}
		if cx, err = c.Context(ctx, id); err != nil {
			return res, err
		}
		res.Created = true
	}
	res.ContextID, res.Name = cx.ID, ref
	if cx.InUse {
		return res, fmt.Errorf("context %s is in use by a running session; release it first", ref)
	}
	if res.Created {
		_, _ = fmt.Fprintf(o.Out, "Created context %s (%s)\n", ref, cx.ID)
	} else {
		_, _ = fmt.Fprintf(o.Out, "Using context %s (%s)\n", ref, cx.ID)
	}
	timeout := int(o.Wait/time.Second) + 300
	var s session
	err = c.do(ctx, http.MethodPost, "/v1/sessions", map[string]any{
		"keepAlive": true, "timeout": min(max(timeout, 60), 21600),
		// confirmSave: the server saves the context only after Done is
		// confirmed, so an abandoned, expired or failed login (or a killed
		// CLI) leaves an existing context's profile as it was. The log and
		// recording would hold what the person types.
		"browserSettings": map[string]any{"context": map[string]any{"id": cx.ID, "persist": true, "confirmSave": true}, "recordSession": false, "logSession": false},
	}, &s)
	if err != nil {
		return res, fmt.Errorf("could not start a session: %w", err)
	}
	done := false
	defer func() {
		if done {
			return
		}
		// Interrupted or failed: end the session. The save was never
		// confirmed, so the server keeps the context as it was; drop a context
		// this run created.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = c.release(cleanup, s.ID)
		if res.Created {
			for range 10 {
				var e *Error
				if derr := c.DeleteContext(cleanup, cx.ID); derr == nil || !errors.As(derr, &e) || e.Status != http.StatusConflict {
					break
				}
				time.Sleep(time.Second)
			}
		}
	}()
	before, err := c.Context(ctx, cx.ID)
	if err != nil {
		return res, err
	}
	if res.Imported, err = prepare(ctx, s.ConnectURL, u.String(), o.Cookies); err != nil {
		return res, err
	}
	if o.Cookies == nil {
		if err = c.handOff(ctx, s.ID, u, o); err != nil {
			return res, err
		}
	}
	if err = c.do(ctx, http.MethodPost, "/v1/x/sessions/"+url.PathEscape(s.ID)+"/context/confirm", map[string]any{}, nil); err != nil {
		return res, fmt.Errorf("could not confirm the context save (the server may be older than this CLI): %w", err)
	}
	if err = c.release(ctx, s.ID); err != nil {
		return res, err
	}
	_, _ = fmt.Fprintln(o.Out, "Saving the context...")
	if err = c.waitSaved(ctx, cx.ID, before.UpdatedAt); err != nil {
		return res, err
	}
	done = true
	return res, nil
}

// prepare writes the imported cookies, then opens the URL in the session's
// only tab.
func prepare(ctx context.Context, connect, target string, cookies []map[string]any) (int, error) {
	dial, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := term.Dial(dial, connect)
	if err != nil {
		return 0, fmt.Errorf("could not connect to the session: %w", err)
	}
	defer conn.Close()
	go func() {
		for {
			select {
			case <-conn.Events():
			case <-conn.Done():
				return
			}
		}
	}()
	n := 0
	if cookies != nil {
		if err = conn.Call(dial, "Storage.setCookies", map[string]any{"cookies": cookies}, nil); err != nil {
			return 0, errors.New("the browser refused the imported cookies")
		}
		var got struct {
			Cookies []struct {
				Name   string `json:"name"`
				Domain string `json:"domain"`
				Path   string `json:"path"`
			} `json:"cookies"`
		}
		if err = conn.Call(dial, "Storage.getCookies", map[string]any{}, &got); err != nil {
			return 0, err
		}
		have := map[string]bool{}
		for _, c := range got.Cookies {
			have[strings.TrimPrefix(c.Domain, ".")+"\x00"+c.Name+"\x00"+c.Path] = true
		}
		for _, p := range cookies {
			d, _ := p["domain"].(string)
			if d == "" {
				if pu, err := url.Parse(fmt.Sprint(p["url"])); err == nil {
					d = pu.Hostname()
				}
			}
			if have[strings.TrimPrefix(d, ".")+"\x00"+fmt.Sprint(p["name"])+"\x00"+fmt.Sprint(p["path"])] {
				n++
			}
		}
		if n != len(cookies) {
			return n, fmt.Errorf("the browser kept %d of %d imported cookies", n, len(cookies))
		}
	}
	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	if err = conn.Call(dial, "Target.getTargets", nil, &targets); err != nil {
		return n, err
	}
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err = conn.Call(dial, "Target.createTarget", map[string]any{"url": target}, &created); err != nil {
		return n, fmt.Errorf("could not open %s: %w", target, err)
	}
	for _, t := range targets.TargetInfos {
		if t.Type == "page" && t.TargetID != created.TargetID {
			_ = conn.Call(dial, "Target.closeTarget", map[string]string{"targetId": t.TargetID}, nil)
		}
	}
	return n, nil
}

func (c *Client) handOff(ctx context.Context, id string, u *url.URL, o Options) error {
	var h handoff
	ttl := int(o.Wait / time.Second)
	err := c.do(ctx, http.MethodPost, "/v1/x/sessions/"+url.PathEscape(id)+"/handoffs", map[string]any{
		"message":    "Sign in to " + u.Hostname() + " in this browser, then press Done. OpenBase saves the signed-in profile for your agents.",
		"ttlSeconds": min(max(ttl, 60), 86400), "allowInput": true,
	}, &h)
	if err != nil {
		return fmt.Errorf("could not create the sign-in page: %w", err)
	}
	_, _ = fmt.Fprintf(o.Out, "\nSign in here, then press Done:\n  %s\n\n", h.URL)
	if o.Open != nil {
		if err := o.Open(h.URL); err != nil {
			_, _ = fmt.Fprintln(o.Out, "(could not open a browser; open the link above yourself)")
		}
	}
	_, _ = fmt.Fprintln(o.Out, "Waiting for Done (Ctrl+C cancels and saves nothing)...")
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
		var cur handoff
		if err := c.do(ctx, http.MethodGet, "/v1/x/handoffs/"+url.PathEscape(h.ID), nil, &cur); err != nil {
			return err
		}
		switch {
		case cur.Done:
			return nil
		case cur.Expired:
			return errors.New("the sign-in page expired before Done was pressed; nothing was saved")
		}
		var s session
		if err := c.do(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id), nil, &s); err != nil {
			return err
		}
		if s.Status != "RUNNING" {
			return fmt.Errorf("the session ended (%s) before Done was pressed; nothing was saved", s.Status)
		}
	}
}

func (c *Client) release(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id), map[string]string{"status": "REQUEST_RELEASE"}, nil)
}

// waitSaved waits until the session's end has stored the profile.
func (c *Client) waitSaved(ctx context.Context, id string, before time.Time) error {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		cx, err := c.Context(ctx, id)
		if err != nil {
			return err
		}
		if cx.UpdatedAt.After(before) {
			list, err := c.Contexts(ctx, "")
			if err != nil {
				return err
			}
			for _, l := range list {
				if l.ID == id && l.Saved && !l.InUse {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("the session ended but the context was not saved within 2 minutes; check the server logs")
}

// Snippet shows how agents use the saved context.
func Snippet(id string) string {
	return fmt.Sprintf(`Use it from any Browserbase SDK pointed at OpenBase:

  // Node (@browserbasehq/sdk)
  const session = await bb.sessions.create({
    browserSettings: { context: { id: "%[1]s", persist: true } },
  });

  # Python (browserbase)
  session = bb.sessions.create(
      browser_settings={"context": {"id": "%[1]s", "persist": True}},
  )
`, id)
}
