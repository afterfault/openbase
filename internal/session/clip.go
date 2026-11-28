// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/afterfault/openbase/internal/safefile"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// EncodeClip encodes JPEG frames named f000000.jpg, f000001.jpg... in dir,
// shown at stamps (milliseconds), into dir/flow.mp4 and, when gif is set,
// dir/flow.gif. It reuses the replay encoder's concat timing.
func (s *Service) EncodeClip(ctx context.Context, dir string, stamps []float64, gif bool) error {
	if len(stamps) == 0 {
		return errors.New("no frames to encode")
	}
	if err := safefile.WriteAtomic(filepath.Join(dir, "list.txt"), []byte(concatList(stamps)), 0o600); err != nil {
		return err
	}
	err := s.ffmpeg(ctx, dir, "-f", "concat", "-safe", "0", "-i", "list.txt",
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2,format=yuv420p", "-r", "15",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "28", "-movflags", "+faststart", "flow.mp4")
	if err != nil || !gif {
		return err
	}
	return s.ffmpeg(ctx, dir, "-i", "flow.mp4", "-vf",
		"fps=8,scale='min(800,iw)':-2:flags=lanczos,split[a][b];[a]palettegen=max_colors=128[p];[b][p]paletteuse=dither=bayer:bayer_scale=3",
		"-loop", "0", "flow.gif")
}

// BrowserEndpoint returns the browser-level CDP WebSocket of a running
// session's agent and the token for it. The connection bypasses the gateway,
// so it neither counts as a client nor keeps the session alive.
func (s *Service) BrowserEndpoint(ctx context.Context, id string) (string, string, error) {
	r, err := s.db.Lookup(ctx, id)
	if err != nil {
		return "", "", err
	}
	if r.Status != store.Running || r.AgentURL == "" {
		return "", "", contract.ErrNotRunning
	}
	return "ws" + strings.TrimPrefix(r.AgentURL, "http") + contract.AgentPathBrowserCDP, s.signer.AgentToken(r.ID), nil
}

// FlushDownloads asks a running session's agent to push finished downloads
// to the control plane now rather than at the end of the session.
func (s *Service) FlushDownloads(ctx context.Context, r store.Session) error {
	resp, err := s.agentRequest(ctx, r, http.MethodPost, contract.AgentPathFlushDownloads, nil)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("the session could not flush its downloads")
	}
	return nil
}

// Agent resolves a running session of the project to its agent base URL and
// bearer token, for the tunnel registry.
func (s *Service) Agent(ctx context.Context, projectID, sessionID string) (string, string, error) {
	r, err := s.db.Get(ctx, projectID, sessionID)
	if err != nil {
		return "", "", err
	}
	if r.Status != store.Running || r.AgentURL == "" {
		return "", "", contract.ErrNotRunning
	}
	return r.AgentURL, s.signer.AgentToken(r.ID), nil
}

// AgentProject authenticates a session agent's bearer token and returns the
// session's project.
func (s *Service) AgentProject(ctx context.Context, sessionID, token string) (string, error) {
	if !s.signer.VerifyAgent(sessionID, token) {
		return "", contract.ErrUnauthorized
	}
	r, err := s.db.Lookup(ctx, sessionID)
	if err != nil {
		return "", err
	}
	return r.ProjectID, nil
}
