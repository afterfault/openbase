// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/secret"

	"github.com/afterfault/openbase/internal/botauth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

const (
	// botAuthRefresh is how often the agent asks for its signing key again,
	// so a rotation or a revocation reaches a running session.
	botAuthRefresh = 10 * time.Second
	// botAuthKeyTTL is how long a key signs after the control plane last
	// confirmed it. A revoked key stops signing within botAuthKeyTTL even
	// when the control plane cannot be reached: requests go unsigned until
	// it answers again.
	botAuthKeyTTL = 15 * time.Second
)

// botSigner signs requests in its scope with the session's current key. The
// key lives in memory only and is never logged.
type botSigner struct {
	scope   *botauth.Scope
	agent   string
	format  botauth.Format
	fetch   func(context.Context) (*botauth.Signer, error)
	key     atomic.Pointer[signingKey]
	log     *slog.Logger
	signed  atomic.Int64
	skipped atomic.Int64 // in scope, but no key to sign with, or headers CDP cannot pass on intact
	stale   atomic.Bool  // a refresh failed and was logged
	now     func() time.Time
}

type signingKey struct {
	signer  *botauth.Signer
	fetched time.Time
}

// errNoBotAuthKey is the control plane's answer when the session has no
// key to sign with: none active, or the pinned one revoked or retired.
var errNoBotAuthKey = errors.New("no active bot auth key")

// newBotSigner prepares signing for cfg and fetches the first key. It fails
// when the key cannot be fetched, so a session never starts unsigned.
func newBotSigner(ctx context.Context, st *state, cfg *contract.BotAuth) (*botSigner, error) {
	if cfg == nil {
		return nil, nil
	}
	scope, err := botauth.NewScope(cfg.All, cfg.Hosts)
	if err != nil {
		return nil, err
	}
	if scope.Empty() {
		return nil, errors.New("bot auth scope is empty")
	}
	if cfg.InsecureHTTP {
		scope.AllowInsecureHTTP()
	}
	format, err := botauth.ParseFormat(cfg.Format)
	if err != nil {
		return nil, err
	}
	if _, err := botauth.CheckAgentURL(cfg.SignatureAgent); err != nil {
		return nil, err
	}
	s := &botSigner{scope: scope, agent: cfg.SignatureAgent, format: format, log: st.log, now: time.Now}
	s.fetch = func(ctx context.Context) (*botauth.Signer, error) { return s.download(ctx, st, cfg.KeyURL) }
	at := s.now()
	signer, err := s.fetch(ctx)
	if err != nil {
		return nil, err
	}
	s.key.Store(&signingKey{signer: signer, fetched: at})
	return s, nil
}

func (s *botSigner) download(ctx context.Context, st *state, keyURL string) (*botauth.Signer, error) {
	target, err := st.controlURL(keyURL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return nil, errors.New("bot auth key download failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNoBotAuthKey
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bot auth key download returned HTTP %d", resp.StatusCode)
	}
	var v contract.BotAuthKey
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&v); err != nil {
		return nil, errors.New("bot auth key response is invalid")
	}
	seed, err := base64.RawURLEncoding.DecodeString(v.Seed)
	if err != nil {
		return nil, errors.New("bot auth key response is invalid")
	}
	priv, err := botauth.KeyFromSeed(seed, v.KeyID)
	if err != nil {
		return nil, errors.New("bot auth key does not match its id")
	}
	return &botauth.Signer{Key: secret.New(priv), KeyID: v.KeyID, Agent: s.agent, Format: s.format}, nil
}

// run refreshes the key until ctx ends. A key the control plane no longer
// gives out (revoked, retired) stops signing at once; one it cannot confirm
// stops botAuthKeyTTL after its last confirmation (see headers).
func (s *botSigner) run(ctx context.Context) {
	tick := time.NewTicker(botAuthRefresh)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.refresh(ctx)
		}
	}
}

func (s *botSigner) refresh(ctx context.Context) {
	// The key is confirmed as of the request, not the answer.
	at := s.now()
	signer, err := s.fetch(ctx)
	if ctx.Err() != nil {
		return
	}
	old := s.key.Load()
	switch {
	case err == nil:
		if old == nil || old.signer == nil {
			s.log.Info("bot auth signing resumed", "keyId", signer.KeyID)
		} else if old.signer.KeyID != signer.KeyID {
			s.log.Info("bot auth signing key changed", "keyId", signer.KeyID)
		}
		s.stale.Store(false)
		s.key.Store(&signingKey{signer: signer, fetched: at})
	case errors.Is(err, errNoBotAuthKey):
		if old != nil && old.signer != nil {
			s.log.Warn("no active bot auth key; requests in scope go unsigned")
		}
		s.stale.Store(false)
		s.key.Store(&signingKey{fetched: at})
	default:
		if old != nil && old.signer != nil && !s.stale.Swap(true) {
			s.log.Warn("bot auth key could not be refreshed; requests in scope go unsigned once it is 15 s old", "error", err.Error())
		}
	}
}

// signatureHeaders are the headers a signature sets; a request that already
// carries one (set by the page or a client) is left as it is.
var signatureHeaders = []string{"signature", "signature-input", "signature-agent"}

// headers returns the request's headers with a signature added, or nil when
// the request is not signed: out of scope, already signed, no key confirmed
// in the last botAuthKeyTTL, or a header value CDP cannot pass on intact.
func (s *botSigner) headers(raw string, have map[string]string) []map[string]string {
	if s == nil || !s.scope.Match(raw) {
		return nil
	}
	intact := true
	for name, value := range have {
		for _, h := range signatureHeaders {
			if strings.EqualFold(name, h) {
				return nil
			}
		}
		intact = intact && plainHeaderValue(value)
	}
	if !intact {
		// Continuing with headers replaces all of them, and CDP reports a
		// value that is not UTF-8 (a Latin-1 byte such as 0xE9) as "", so
		// signing would change the request. It goes as it is, unsigned.
		s.skipped.Add(1)
		return nil
	}
	k := s.key.Load()
	if k == nil || k.signer == nil || s.now().Sub(k.fetched) > botAuthKeyTTL {
		s.skipped.Add(1)
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	sig, err := k.signer.Sign(u)
	if err != nil {
		s.skipped.Add(1)
		return nil
	}
	out := make([]map[string]string, 0, len(have)+3)
	for name, value := range have {
		out = append(out, map[string]string{"name": name, "value": value})
	}
	out = append(out,
		map[string]string{"name": "Signature-Agent", "value": sig.SignatureAgent},
		map[string]string{"name": "Signature-Input", "value": sig.SignatureInput},
		map[string]string{"name": "Signature", "value": sig.Signature})
	s.signed.Add(1)
	return out
}

// plainHeaderValue reports whether CDP passes value back byte for byte:
// non-empty printable ASCII. An empty value may be one CDP blanked, and a
// non-ASCII one may not round-trip through CDP's UTF-8 strings.
func plainHeaderValue(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; (c < 0x20 && c != '\t') || c >= 0x7f {
			return false
		}
	}
	return true
}

// patterns are the Fetch patterns that pause the requests the scope may sign.
func (s *botSigner) patterns() []map[string]string {
	if s == nil {
		return nil
	}
	list := s.scope.Patterns()
	out := make([]map[string]string, 0, len(list))
	for _, p := range list {
		out = append(out, map[string]string{"urlPattern": p, "requestStage": "Request"})
	}
	return out
}
