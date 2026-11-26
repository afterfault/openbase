// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// stateClient has no overall timeout because profiles and uploads stream large
// bodies; every request carries its own deadline instead.
var stateClient = &http.Client{
	Transport:     &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// ErrTooLarge means a streamed body exceeded its configured limit.
var ErrTooLarge = errors.New("content exceeds the configured size limit")

// ErrUploadRejected means the agent refused an upload, for example an unsafe name.
var ErrUploadRejected = errors.New("the session rejected the uploaded file")

// Capped fails a read once more than n bytes have been read.
type Capped struct {
	R io.Reader
	N int64
}

func (c *Capped) Read(p []byte) (int, error) {
	n, err := c.R.Read(p)
	c.N -= int64(n)
	if c.N < 0 {
		return n, ErrTooLarge
	}
	return n, err
}

func (s *Service) contextKey() ([]byte, error) { return blob.DeriveKey(s.cfg.SecretKey, "contexts v1") }

// stateLaunch adds the saved profile and CA certificates to a launch.
func (s *Service) stateLaunch(ctx context.Context, r store.Session, cfg *contract.SessionConfig) error {
	if r.ContextID != "" {
		id, err := s.db.ContextBlob(ctx, r.ContextID)
		if err != nil {
			return err
		}
		if id != "" {
			cfg.Context = &contract.ContextRef{ArchiveURL: s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/context"}
		}
	}
	if err := s.egressLaunch(r, cfg); err != nil {
		return err
	}
	s.observeLaunch(r, cfg)
	s.botAuthLaunch(r, cfg)
	if len(r.CACertificates) > 0 {
		pems, err := s.db.CertificatePEMs(ctx, r.CACertificates)
		if err != nil {
			return err
		}
		cfg.CACertificates = pems
	}
	return nil
}

// OpenContext decrypts the saved profile of a session's context for its agent.
func (s *Service) OpenContext(ctx context.Context, r store.Session) (io.ReadCloser, error) {
	if r.ContextID == "" {
		return nil, contract.ErrNotFound
	}
	id, err := s.db.ContextBlob(ctx, r.ContextID)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, contract.ErrNotFound
	}
	key, err := s.contextKey()
	if err != nil {
		return nil, err
	}
	f, err := s.blobs.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	plain, err := blob.Open(key, f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{plain, f}, nil
}

func (s *Service) agentRequest(ctx context.Context, r store.Session, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.AgentURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.signer.AgentToken(r.ID))
	return stateClient.Do(req) // #nosec G704 -- address comes from trusted Docker IPAM, redirects disabled.
}

// Upload streams one file into a running session's /tmp/.uploads directory.
func (s *Service) Upload(ctx context.Context, r store.Session, name string, body io.Reader) error {
	if r.Status != store.Running || r.AgentURL == "" {
		return contract.ErrNotRunning
	}
	resp, err := s.agentRequest(ctx, r, http.MethodPut, contract.AgentPathUploads+url.PathEscape(name), body)
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			return ErrTooLarge
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusBadRequest:
		return ErrUploadRejected
	default:
		return fmt.Errorf("agent upload returned HTTP %d", resp.StatusCode)
	}
}

// saveState runs as a session ends, after its clients are closed and before
// its sandbox is removed. It collects the last downloads and, for a session
// that persists its context, saves the browser profile.
func (s *Service) saveState(id string, end ending) {
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	r, err := s.db.Lookup(ctx, id)
	if err != nil {
		return
	}
	if r.AgentURL != "" {
		flush, stop := context.WithTimeout(ctx, 15*time.Second)
		resp, err := s.agentRequest(flush, r, http.MethodPost, contract.AgentPathFlushDownloads, nil)
		if err == nil {
			_ = resp.Body.Close()
		}
		stop()
		if err != nil || resp.StatusCode != http.StatusOK {
			s.logger.Warn("final download collection did not complete", "session_id", id)
		}
	}
	if r.RecordSession {
		if err := s.db.QueueReplay(ctx, id); err != nil {
			s.logger.Warn("replay was not queued", "session_id", id)
		} else {
			s.nudgeReplays()
		}
	}
	if r.ContextID == "" || !r.ContextPersist {
		return
	}
	defer func() {
		unlock, stop := context.WithTimeout(s.ctx, 5*time.Second)
		defer stop()
		if err := s.db.UnlockContexts(unlock, id); err != nil {
			s.logger.Warn("context lock release will retry", "session_id", id)
		}
	}()
	if end.status == store.Failed || r.AgentURL == "" {
		s.logger.Info("context not saved because the session did not end cleanly", "session_id", id, "context_id", r.ContextID)
		return
	}
	if ok, err := s.db.ContextSaveAllowed(ctx, id); err != nil || !ok {
		s.logger.Info("context not saved because the client did not confirm the save", "session_id", id, "context_id", r.ContextID)
		return
	}
	if err := s.saveContext(ctx, r); err != nil {
		s.logger.Warn("context save failed; the previous version is kept", "session_id", id, "context_id", r.ContextID, "error", err.Error())
	}
}

func (s *Service) saveContext(ctx context.Context, r store.Session) error {
	key, err := s.contextKey()
	if err != nil {
		return err
	}
	resp, err := s.agentRequest(ctx, r, http.MethodGet, contract.AgentPathProfile, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("agent profile export returned HTTP %d", resp.StatusCode)
	}
	sealed, err := blob.Seal(key, &Capped{R: resp.Body, N: s.cfg.ContextMaxBytes})
	if err != nil {
		return err
	}
	id := uuid.NewString()
	if err := s.blobs.Put(ctx, id, sealed); err != nil {
		_ = s.blobs.Remove(context.WithoutCancel(ctx), id)
		return err
	}
	old, err := s.db.SaveContext(ctx, r.ContextID, r.ID, id)
	if err != nil {
		_ = s.blobs.Remove(context.WithoutCancel(ctx), id)
		return err
	}
	if old != "" {
		_ = s.blobs.Remove(ctx, old)
	}
	return nil
}
