// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/store"
)

type cameraSetIn struct {
	SessionID string  `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	URL       string  `json:"url,omitempty" jsonschema:"http or https URL of a PNG, JPEG or GIF image (an animated GIF loops), a YUV4MPEG2 (.y4m) video or an MJPEG video; at most 64 MiB"`
	Base64    string  `json:"base64,omitempty" jsonschema:"the file's bytes as base64, instead of url"`
	FPS       float64 `json:"fps,omitempty" jsonschema:"frame rate of an MJPEG video, 1 to 60 (default 10); other formats carry their own"`
}

type permissionsGrantIn struct {
	SessionID   string   `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	Origin      string   `json:"origin" jsonschema:"the site's origin, such as https://meet.example.com (a full URL is cut to its origin)"`
	Permissions []string `json:"permissions" jsonschema:"camera, microphone, notifications, clipboard or geolocation"`
}

func (s *Server) cameraTools() {
	add(s, &sdk.Tool{Name: "camera_set", Description: "Show an image or a looping video on the session's camera, so a page that uses the camera (a web call, a video check) sees it. Pages already using the camera switch at once. Needs a session created with camera true; the page's site may need permissions_grant first."},
		func(ctx context.Context, k *call, in cameraSetIn) (result, error) {
			if (in.URL == "") == (in.Base64 == "") {
				return result{}, errors.New("pass url or base64, not both")
			}
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			if !r.Camera {
				return result{}, fmt.Errorf("session %s has no camera: start one with session_create camera true", r.ID)
			}
			var data []byte
			if in.URL != "" {
				if data, err = s.fetchCameraFile(ctx, in.URL); err != nil {
					return result{}, err
				}
			} else if data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(in.Base64)); err != nil {
				return result{}, errors.New("base64 is not valid standard base64")
			}
			if len(data) == 0 || len(data) > contract.CameraFileLimit {
				return result{}, errors.New("the file must be 1 byte to 64 MiB")
			}
			q := url.Values{}
			if in.FPS != 0 {
				q.Set("fps", strconv.FormatFloat(in.FPS, 'f', -1, 64))
			}
			body, err := s.mediaCall(ctx, r, http.MethodPut, contract.AgentPathCamera, q, bytes.NewReader(data))
			if err != nil {
				return result{}, err
			}
			var shown contract.CameraShown
			_ = json.Unmarshal(body, &shown)
			if shown.Source == "video" {
				return result{text: fmt.Sprintf("session %s's camera loops a %s video: %d frames at %.4g fps, shown at %dx%d", r.ID, shown.Format, shown.Frames, shown.FPS, shown.Width, shown.Height)}, nil
			}
			return result{text: fmt.Sprintf("session %s's camera shows the %s image at %dx%d", r.ID, shown.Format, shown.Width, shown.Height)}, nil
		})

	add(s, &sdk.Tool{Name: "permissions_grant", Description: "Let a site's pages use the camera and microphone (or notifications, clipboard, geolocation) without a permission prompt, for the rest of the session. Call it before opening a web call that asks for them."},
		func(ctx context.Context, k *call, in permissionsGrantIn) (result, error) {
			g, err := contract.PermissionGrant{Origin: in.Origin, Permissions: in.Permissions}.Normalize()
			if err != nil {
				return result{}, err
			}
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			if s.local != nil {
				// The person's own browser: the grant lasts while this connection does.
				if err := b.GrantPermissions(ctx, g.Origin, g.Permissions); err != nil {
					return result{}, err
				}
				return result{text: fmt.Sprintf("granted %s to %s", strings.Join(in.Permissions, ", "), g.Origin)}, nil
			}
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			// The grant is made in the browser context this connection drives.
			g.BrowserContextID = b.BrowserContext()
			raw, _ := json.Marshal(g)
			if _, err := s.mediaCall(ctx, r, http.MethodPost, contract.AgentPathPermissions, nil, bytes.NewReader(raw)); err != nil {
				return result{}, err
			}
			return result{text: fmt.Sprintf("granted %s to %s in session %s", strings.Join(in.Permissions, ", "), g.Origin, r.ID)}, nil
		})
}

// mediaCall makes a camera or permissions request of the session's agent
// and returns the answer's body, or the agent's message as the error.
func (s *Server) mediaCall(ctx context.Context, r store.Session, method, path string, q url.Values, body io.Reader) ([]byte, error) {
	resp, err := s.d.Sessions.Media(ctx, r, method, path, q, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		if resp.StatusCode == http.StatusNotFound && !contract.HasCapability(resp.Header, contract.AgentCapabilityCamera) {
			return nil, errors.New("this session's browser image is too old for the camera and permissions; update it")
		}
		var e struct{ Message string }
		if json.Unmarshal(out, &e) == nil && e.Message != "" {
			return nil, errors.New(e.Message)
		}
		return nil, fmt.Errorf("the session's browser answered HTTP %d", resp.StatusCode)
	}
	return out, nil
}

// fetchCameraFile downloads a file the way server-side fetches do: only
// to public addresses (and OPENBASE_EGRESS_ALLOW), at most
// contract.CameraFileLimit.
func (s *Server) fetchCameraFile(ctx context.Context, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("url must be an http or https URL")
	}
	guard, err := netguard.New(s.d.Config.EgressAllow)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{DialContext: guard.DialContext, Proxy: nil}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req) // #nosec G704 -- every address is checked by netguard, redirects included.
	if err != nil {
		if errors.Is(err, netguard.ErrDenied) {
			return nil, errors.New("the url's address may not be fetched from the server (private or local)")
		}
		return nil, fmt.Errorf("could not download the file: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not download the file: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, contract.CameraFileLimit+1))
	if err != nil {
		return nil, fmt.Errorf("could not download the file: %w", err)
	}
	return data, nil
}
