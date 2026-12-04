// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/store"
)

// errCameraOff answers a camera request for a session created without one.
var errCameraOff = problem{http.StatusConflict, "the camera is off for this session: create it with browserSettings.camera true"}

// cameraRoutes are a session's camera and its pages' permissions
// (docs/camera.md).
func (a *API) cameraRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/sessions/{id}/camera":         a.camera,
		"PUT /v1/x/sessions/{id}/camera":         a.camera,
		"GET /v1/x/sessions/{id}/camera/frames":  a.cameraFrames,
		"POST /v1/x/sessions/{id}/permissions":   a.sessionPermissions,
		"DELETE /v1/x/sessions/{id}/permissions": a.sessionPermissions,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
}

// runningSession is the project's running session named in the path.
func (a *API) runningSession(r *http.Request, p store.Project) (store.Session, error) {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return record, err
	}
	if record.Status != store.Running || record.AgentURL == "" {
		return record, contract.ErrNotRunning
	}
	return record, nil
}

// camera shows a file on the session's camera (PUT) or says what it
// shows (GET).
func (a *API) camera(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.runningSession(r, p)
	if err != nil {
		return err
	}
	if !record.Camera {
		return errCameraOff
	}
	q := url.Values{}
	var body io.Reader
	if r.Method == http.MethodPut {
		if fps := r.URL.Query().Get("fps"); fps != "" {
			q.Set("fps", fps)
		}
		body = http.MaxBytesReader(w, r.Body, contract.CameraFileLimit+1)
	}
	return a.mediaCall(w, r, record, r.Method, contract.AgentPathCamera, q, body)
}

// sessionPermissions grants a page origin permissions (POST) or resets
// every grant (DELETE) in a running session's browser.
func (a *API) sessionPermissions(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.runningSession(r, p)
	if err != nil {
		return err
	}
	q := url.Values{}
	var body io.Reader
	if r.Method == http.MethodPost {
		var g contract.PermissionGrant
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&g); err != nil {
			return bad("the body must be JSON: {\"origin\": \"https://...\", \"permissions\": [\"camera\", \"microphone\"]}")
		}
		if g, err = g.Normalize(); err != nil {
			return bad(err.Error())
		}
		raw, _ := json.Marshal(g)
		body = strings.NewReader(string(raw))
	} else if id := r.URL.Query().Get("browserContextId"); id != "" {
		q.Set("browserContextId", id)
	}
	return a.mediaCall(w, r, record, r.Method, contract.AgentPathPermissions, q, body)
}

// mediaCall relays one request to the session agent and its answer back.
func (a *API) mediaCall(w http.ResponseWriter, r *http.Request, record store.Session, method, path string, q url.Values, body io.Reader) error {
	resp, err := a.service.Media(r.Context(), record, method, path, q, body)
	if err != nil {
		if errors.Is(err, contract.ErrNotRunning) {
			return err
		}
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return problem{http.StatusRequestEntityTooLarge, "the file must be at most 64 MiB"}
		}
		return problem{http.StatusBadGateway, "the session's browser is unavailable"}
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return problem{http.StatusBadGateway, "the session's browser is unavailable"}
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Message string }
		if resp.StatusCode == http.StatusNotFound && !contract.HasCapability(resp.Header, contract.AgentCapabilityCamera) {
			return problem{http.StatusNotImplemented, "this session's browser image is too old for the camera and permissions; update it"}
		}
		if json.Unmarshal(out, &e) == nil && e.Message != "" {
			return problem{resp.StatusCode, e.Message}
		}
		return problem{http.StatusBadGateway, "the session's browser answered HTTP " + resp.Status}
	}
	if resp.StatusCode == http.StatusNoContent {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out)
	return nil
}

// cameraFrames relays a WebSocket of JPEG or PNG frames from the client to
// the session agent's camera. Closing it leaves the last frame showing.
func (a *API) cameraFrames(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.runningSession(r, p)
	if err != nil {
		return err
	}
	if !record.Camera {
		return errCameraOff
	}
	if !wsrelay.Upgrade(r) {
		return bad("WebSocket upgrade required")
	}
	target, err := url.Parse(record.AgentURL)
	if err != nil || target.Host == "" {
		return contract.ErrNotRunning
	}
	target.Scheme = "ws" + strings.TrimPrefix(target.Scheme, "http")
	target.Path = strings.TrimRight(target.Path, "/") + contract.AgentPathCameraFrames
	dial, cancel := context.WithTimeout(r.Context(), wsrelay.HandshakeTimeout(target.String()))
	header := http.Header{"Authorization": {"Bearer " + a.signer.AgentToken(record.ID)}}
	up, resp, err := websocket.Dial(dial, target.String(), &websocket.DialOptions{HTTPClient: wsrelay.PrivateHTTP, HTTPHeader: header}) //nolint:bodyclose // Dial owns the response body.
	cancel()
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
			return problem{http.StatusTooManyRequests, "a frame stream is already open on this session's camera"}
		}
		return problem{http.StatusBadGateway, "the session's camera is unavailable"}
	}
	defer up.CloseNow() //nolint:errcheck // teardown
	up.SetReadLimit(64 << 10)
	client, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil
	}
	defer client.CloseNow() //nolint:errcheck // teardown
	client.SetReadLimit(8 << 20)
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	var wg sync.WaitGroup
	wg.Go(func() {
		defer stop()
		if srcFailed, _ := wsrelay.Copy(ctx, client, up, nil, nil); srcFailed {
			_ = client.Close(websocket.StatusGoingAway, "camera stream ended")
		}
	})
	wg.Go(func() {
		defer stop()
		if srcFailed, _ := wsrelay.Copy(ctx, up, client, nil, nil); srcFailed {
			_ = up.Close(websocket.StatusNormalClosure, "")
		}
	})
	wg.Wait()
	return nil
}
