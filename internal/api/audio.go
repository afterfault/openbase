// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/store"
)

// errAudioOff answers an audio request for a session created without audio.
var errAudioOff = problem{http.StatusConflict, "audio is off for this session: create it with browserSettings.audio true"}

// audioRoutes are the audio streams of a session (docs/audio.md).
func (a *API) audioRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/sessions/{id}/audio/speaker": a.audioStream(contract.AgentPathAudioSpeaker),
		"GET /v1/x/sessions/{id}/audio/mic":     a.audioStream(contract.AgentPathAudioMic),
		"GET /v1/x/sessions/{id}/audio/stream":  a.audioStream(contract.AgentPathAudioStream),
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
}

// audioStream relays a WebSocket between the client and the session
// agent's audio endpoint at path. Closing it leaves the session running.
func (a *API) audioStream(path string) endpoint {
	return func(w http.ResponseWriter, r *http.Request, p store.Project) error {
		record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			return err
		}
		if record.Status != store.Running || record.AgentURL == "" {
			return contract.ErrNotRunning
		}
		if !record.Audio {
			return errAudioOff
		}
		query := url.Values{}
		var stream contract.AudioStreamParams
		if path == contract.AgentPathAudioStream {
			p, err := contract.ParseAudioStream(r.URL.Query())
			if err != nil {
				return bad(err.Error())
			}
			query, stream = p.Query(), p
		} else {
			rate, err := contract.ParseAudioRate(r.URL.Query().Get("rate"))
			if err != nil {
				return bad(err.Error())
			}
			query.Set("rate", strconv.Itoa(rate))
		}
		if !wsrelay.Upgrade(r) {
			return bad("WebSocket upgrade required")
		}
		target, err := url.Parse(record.AgentURL)
		if err != nil || target.Host == "" {
			return contract.ErrNotRunning
		}
		target.Scheme = "ws" + strings.TrimPrefix(target.Scheme, "http")
		target.Path = strings.TrimRight(target.Path, "/") + path
		target.RawQuery = query.Encode()
		dial, cancel := context.WithTimeout(r.Context(), wsrelay.HandshakeTimeout(target.String()))
		header := http.Header{"Authorization": {"Bearer " + a.signer.AgentToken(record.ID)}}
		up, resp, err := websocket.Dial(dial, target.String(), &websocket.DialOptions{HTTPClient: wsrelay.PrivateHTTP, HTTPHeader: header}) //nolint:bodyclose // Dial owns the response body.
		cancel()
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
				return problem{http.StatusTooManyRequests, "too many audio streams are open on this session"}
			}
			return problem{http.StatusBadGateway, "the session's audio is unavailable"}
		}
		defer up.CloseNow() //nolint:errcheck // teardown
		up.SetReadLimit(64 << 10)
		client, err := websocket.Accept(w, r, nil)
		if err != nil {
			return nil
		}
		defer client.CloseNow() //nolint:errcheck // teardown
		client.SetReadLimit(64 << 10)
		if path == contract.AgentPathAudioStream {
			relayAudioStream(r.Context(), client, up, stream)
			return nil
		}
		ctx, stop := context.WithCancel(r.Context())
		defer stop()
		var wg sync.WaitGroup
		wg.Go(func() {
			defer stop()
			if srcFailed, _ := wsrelay.Copy(ctx, client, up, nil, nil); srcFailed {
				_ = client.Close(websocket.StatusGoingAway, "audio stream ended")
			}
		})
		wg.Go(func() {
			defer stop()
			if srcFailed, _ := wsrelay.Copy(ctx, up, client, nil, nil); srcFailed {
				// The client is done: the agent lets what it sent play out.
				_ = up.Close(websocket.StatusNormalClosure, "")
			}
		})
		wg.Wait()
		return nil
	}
}
