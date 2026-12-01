// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/login"
	"github.com/afterfault/openbase/internal/term"
)

// The watch, frame and status commands serve clients that draw the live
// view themselves but cannot hold a socket, such as the Claude Code plugin's
// pane: they print one JSON object per line on stdout.

// stdin is where embed frame reads its picture; tests swap it.
var stdin io.Reader = os.Stdin

const (
	watchTokenTTL = time.Hour
	// maxJPEGBase64 keeps a frame's JPEG small enough to sit inside an SVG
	// a client draws, with room for the markup around it.
	maxJPEGBase64 = 120_000
	maxFrameInput = 16 << 20
)

type renderOpts struct {
	cols, rows int // half-block cells, when cols > 0
	png        int // width of a PNG copy, when > 0
	jpeg       int // width of a JPEG copy, when > 0
}

func (o *renderOpts) bind(f *flag.FlagSet) *string {
	f.IntVar(&o.png, "png", 0, "also a PNG this many pixels wide")
	f.IntVar(&o.jpeg, "jpeg", 0, "also a JPEG this many pixels wide")
	return f.String("cells", "", "half-block cells, COLSxROWS")
}

func (o *renderOpts) parse(cells string) error {
	if cells != "" {
		c, r, ok := strings.Cut(cells, "x")
		var err1, err2 error
		o.cols, err1 = strconv.Atoi(c)
		o.rows, err2 = strconv.Atoi(r)
		if !ok || err1 != nil || err2 != nil || o.cols < 1 || o.cols > 512 || o.rows < 1 || o.rows > 256 {
			return errors.New("--cells takes COLSxROWS, at most 512x256")
		}
	}
	if o.png < 0 || o.png > 2048 || o.jpeg < 0 || o.jpeg > 2048 {
		return errors.New("--png and --jpeg take a width up to 2048")
	}
	if o.cols == 0 && o.png == 0 && o.jpeg == 0 {
		return errors.New("name at least one of --cells, --png and --jpeg")
	}
	return nil
}

type frameOut struct {
	Type   string `json:"type"`
	Page   string `json:"page,omitempty"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Cols   int    `json:"cols,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Cells  string `json:"cells,omitempty"`
	PNG    string `json:"png,omitempty"`
	JPEG   string `json:"jpeg,omitempty"`
}

// render draws one picture in the forms o asks for.
func render(img image.Image, o renderOpts) (frameOut, error) {
	b := img.Bounds()
	f := frameOut{Type: "frame", Width: b.Dx(), Height: b.Dy()}
	if f.Width < 1 || f.Height < 1 {
		return f, errors.New("empty picture")
	}
	if o.cols > 0 {
		pw, ph := term.FitCells(f.Width, f.Height, o.cols, o.rows)
		f.Cols, f.Rows = o.cols, o.rows
		f.Cells = base64.StdEncoding.EncodeToString(term.Cells(term.Scale(img, pw, ph), o.cols, o.rows))
	}
	width := func(w int) (int, int) {
		w = min(w, f.Width)
		return w, max(1, f.Height*w/f.Width)
	}
	if o.png > 0 {
		w, h := width(o.png)
		var buf bytes.Buffer
		if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, term.Scale(img, w, h).Image()); err != nil {
			return f, err
		}
		f.PNG = base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	if o.jpeg > 0 {
		w, h := width(o.jpeg)
		small := term.Scale(img, w, h).Image()
		for q := 70; ; q -= 15 {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, small, &jpeg.Options{Quality: q}); err != nil {
				return f, err
			}
			f.JPEG = base64.StdEncoding.EncodeToString(buf.Bytes())
			if len(f.JPEG) <= maxJPEGBase64 || q <= 25 {
				break
			}
		}
		if len(f.JPEG) > maxJPEGBase64 {
			f.JPEG = ""
		}
	}
	return f, nil
}

// decodePicture reads a whole PNG or JPEG, raw or base64.
func decodePicture(data []byte) (image.Image, error) {
	data = bytes.TrimSpace(data)
	if !bytes.HasPrefix(data, []byte("\x89PNG")) && !bytes.HasPrefix(data, []byte{0xff, 0xd8}) {
		s := string(data)
		if i := strings.Index(s, ";base64,"); strings.HasPrefix(s, "data:") && i > 0 {
			s = s[i+len(";base64,"):]
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, errors.New("the picture is neither a PNG, a JPEG nor base64 of one")
		}
		data = raw
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("picture: %w", err)
	}
	if format != "png" && format != "jpeg" || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 16384 || cfg.Width*cfg.Height > 64<<20 {
		return nil, fmt.Errorf("picture is a %dx%d %s; want a PNG or JPEG up to 8192x16384", cfg.Width, cfg.Height, format)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("picture: %w", err)
	}
	return img, nil
}

// embedFrame converts one screenshot, read on stdin, for a client to draw.
func embedFrame(args []string, out io.Writer) error {
	f := flag.NewFlagSet("embed frame", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var o renderOpts
	cells := o.bind(f)
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		return errors.New(embedUsage)
	}
	if err := o.parse(*cells); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxFrameInput+1))
	if err != nil {
		return err
	}
	if len(data) > maxFrameInput {
		return errors.New("picture larger than 16 MiB")
	}
	img, err := decodePicture(data)
	if err != nil {
		return err
	}
	fr, err := render(img, o)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(fr)
}

type statusSession struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"projectId"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"createdAt"`
	DashboardURL string    `json:"dashboardUrl"`
}

type statusOut struct {
	URL       string          `json:"url,omitempty"`
	Reachable bool            `json:"reachable"`
	Error     string          `json:"error,omitempty"`
	Sessions  []statusSession `json:"sessions"`
}

// embedStatus says whether the server answers with this machine's key, and
// which of the project's sessions run.
func embedStatus(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("embed status", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	asJSON := f.Bool("json", false, "print JSON")
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		return errors.New(embedUsage)
	}
	st := statusOut{Sessions: []statusSession{}}
	c, err := apiClient()
	if err == nil {
		st.URL = c.Base
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var list []statusSession
		if err = c.Send(ctx, http.MethodGet, "/v1/sessions?status=RUNNING", "", nil, &list); err == nil {
			st.Reachable = true
			for _, s := range list {
				if strings.EqualFold(s.Status, "running") {
					s.DashboardURL = strings.TrimRight(c.Base, "/") + "/dashboard/#/p/" + s.ProjectID + "/s/" + s.ID
					st.Sessions = append(st.Sessions, s)
				}
			}
		}
	}
	if err != nil {
		st.Error = err.Error()
	}
	if *asJSON {
		return printJSON(out, st)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "OpenBase at %s answers; %d running session(s)\n", st.URL, len(st.Sessions))
	for _, s := range st.Sessions {
		if err == nil {
			_, err = fmt.Fprintf(out, "  %s  %s\n", s.ID, s.DashboardURL)
		}
	}
	return err
}

// emitter writes one JSON object per line, from several goroutines.
type emitter struct {
	mu  sync.Mutex
	enc *json.Encoder
	err error
}

func (e *emitter) emit(v any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err == nil {
		e.err = e.enc.Encode(v)
	}
}

func mintToken(ctx context.Context, c *login.Client, id, scope string, ttl time.Duration) (embedTokenOut, error) {
	var t embedTokenOut
	body := fmt.Sprintf(`{"scope":%q,"ttlSeconds":%d}`, scope, int(ttl.Seconds()))
	err := c.Send(ctx, http.MethodPost, "/v1/x/sessions/"+url.PathEscape(id)+"/embed-tokens", "application/json", strings.NewReader(body), &t)
	return t, err
}

func wsBase(base string) string {
	base = strings.TrimRight(base, "/")
	if s, ok := strings.CutPrefix(base, "https://"); ok {
		return "wss://" + s
	}
	return "ws://" + strings.TrimPrefix(base, "http://")
}

// embedWatch follows one session for a client: its activity events as they
// come, and the active tab's screencast drawn as frames. It mints its own
// view token with this machine's key and never prints the key.
func embedWatch(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(embedUsage)
	}
	id := args[0]
	f := flag.NewFlagSet("embed watch", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var o renderOpts
	cells := o.bind(f)
	fps := f.Float64("fps", 4, "most frames a second")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return errors.New(embedUsage)
	}
	if err := o.parse(*cells); err != nil {
		return err
	}
	if *fps <= 0 || *fps > 30 {
		return errors.New("--fps takes 0 to 30")
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	em := &emitter{enc: json.NewEncoder(out)}
	em.emit(map[string]any{"type": "hello", "sessionId": id, "server": c.Base, "graphics": term.Graphics(os.Getenv)})
	w := &watcher{base: c.Base, id: id, opts: o, every: time.Duration(float64(time.Second) / *fps), em: em}
	for {
		t, err := mintToken(ctx, c, id, "view", watchTokenTTL)
		if err != nil {
			em.emit(map[string]any{"type": "end", "reason": "error", "message": err.Error()})
			return err
		}
		em.emit(map[string]any{"type": "ready", "viewerUrl": t.ViewerURL, "expiresAt": t.ExpiresAt})
		reason := w.run(ctx, t.Token)
		if reason == "expired" && ctx.Err() == nil {
			continue
		}
		if ctx.Err() != nil {
			reason = "stopped"
		}
		em.emit(map[string]any{"type": "end", "reason": reason})
		return em.err
	}
}

type watcher struct {
	base, id string
	opts     renderOpts
	every    time.Duration
	em       *emitter
	seq      int64
}

// run watches with one token until the stream ends: "ended", "revoked",
// "expired", or "stopped" when ctx is done.
func (w *watcher) run(ctx context.Context, token string) string {
	ctx, cancel := context.WithCancel(ctx)
	pages := make(chan string, 1)
	var wg sync.WaitGroup
	wg.Go(func() { w.screencast(ctx, token, pages) })
	reason := w.events(ctx, token, pages)
	cancel()
	wg.Wait()
	return reason
}

func (w *watcher) events(ctx context.Context, token string, pages chan string) string {
	for ctx.Err() == nil {
		// The token goes in a header, not the URL: a dial error quotes its URL,
		// and that error is shown to the person watching.
		u := wsBase(w.base) + "/v1/x/sessions/" + url.PathEscape(w.id) + "/events/ws?" + url.Values{"after": {strconv.FormatInt(w.seq, 10)}}.Encode()
		ws, res, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: http.Header{"X-OpenBase-Embed-Token": {token}}})
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if err != nil {
			if res != nil && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusConflict) {
				return "ended"
			}
			w.em.emit(map[string]any{"type": "error", "message": "events: " + err.Error()})
			if sleepCtx(ctx, 2*time.Second) != nil {
				break
			}
			continue
		}
		ws.SetReadLimit(1 << 20)
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				_ = ws.CloseNow()
				switch websocket.CloseStatus(err) {
				case 4000:
					return "ended"
				case 4001:
					return "revoked"
				case 4002:
					return "expired"
				}
				break
			}
			var ev struct {
				Seq  int64  `json:"seq"`
				Type string `json:"type"`
				Data struct {
					PageID string `json:"pageId"`
					Tab    string `json:"tab"`
				} `json:"data"`
			}
			if json.Unmarshal(data, &ev) != nil {
				continue
			}
			w.seq = max(w.seq, ev.Seq)
			w.em.emit(map[string]any{"type": "event", "event": json.RawMessage(data)})
			switch ev.Type {
			case "tab.activated":
				page := ev.Data.PageID
				if page == "" {
					page = ev.Data.Tab
				}
				select {
				case <-pages:
				default:
				}
				pages <- page
			case "session.ended":
				_ = ws.CloseNow()
				return "ended"
			}
		}
		if sleepCtx(ctx, time.Second) != nil {
			break
		}
	}
	return "stopped"
}

type livePage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

func (w *watcher) firstPage(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(w.base, "/")+"/live/"+url.PathEscape(w.id)+"/pages", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-OpenBase-Embed-Token", token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close() //nolint:errcheck // read-only
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("pages: %s", res.Status)
	}
	var list []livePage
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&list); err != nil {
		return "", err
	}
	w.em.emit(map[string]any{"type": "pages", "pages": list})
	if len(list) == 0 {
		return "", nil
	}
	return list[0].ID, nil
}

// screencast draws the active tab until ctx ends, following tab switches.
func (w *watcher) screencast(ctx context.Context, token string, pages chan string) {
	page := ""
	for ctx.Err() == nil {
		select {
		case p := <-pages:
			page = p
		default:
		}
		if page == "" {
			p, err := w.firstPage(ctx, token)
			if err != nil || p == "" {
				if sleepCtx(ctx, 1500*time.Millisecond) != nil {
					return
				}
				continue
			}
			page = p
		}
		u := wsBase(w.base) + "/live/" + url.PathEscape(w.id) + "/ws?" + url.Values{"live": {token}, "pageId": {page}}.Encode()
		conn, err := term.Dial(ctx, u)
		if err != nil {
			page = ""
			if sleepCtx(ctx, 1500*time.Millisecond) != nil {
				return
			}
			continue
		}
		if next, ok := w.frames(ctx, conn, page, pages); ok {
			page = next
		} else {
			page = ""
			if sleepCtx(ctx, time.Second) != nil {
				return
			}
		}
	}
}

// frames reads one page's screencast. It returns the page to switch to, or
// false when the socket closed.
func (w *watcher) frames(ctx context.Context, conn *term.Conn, page string, pages chan string) (string, bool) {
	defer conn.Close()
	start := map[string]any{"format": "jpeg", "quality": 60, "maxWidth": 1280, "maxHeight": 800, "everyNthFrame": 1}
	if err := conn.Call(ctx, "Page.startScreencast", start, nil); err != nil {
		return "", false
	}
	tick := time.NewTicker(w.every)
	defer tick.Stop()
	pending := ""
	for {
		select {
		case <-ctx.Done():
			return "", false
		case <-conn.Done():
			return "", false
		case p := <-pages:
			if p != page && p != "" {
				return p, true
			}
		case ev := <-conn.Events():
			if ev.Method != "Page.screencastFrame" {
				continue
			}
			var fr struct {
				Data      string `json:"data"`
				SessionID int64  `json:"sessionId"`
			}
			if json.Unmarshal(ev.Params, &fr) != nil {
				continue
			}
			_ = conn.Send(ctx, "Page.screencastFrameAck", map[string]any{"sessionId": fr.SessionID})
			pending = fr.Data
		case <-tick.C:
			if pending == "" {
				continue
			}
			img, err := decodePicture([]byte(pending))
			pending = ""
			if err != nil {
				continue
			}
			if out, err := render(img, w.opts); err == nil {
				out.Page = page
				w.em.emit(out)
			}
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
