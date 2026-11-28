// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package config reads OpenBase process configuration.
package config

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Agent holds validated configuration for one browser container.
type Agent struct {
	ID, Token string
	Control   *url.URL
	Browser   contract.SessionConfig
}

var localePattern = regexp.MustCompile(`^[a-zA-Z]{2,8}(-[a-zA-Z0-9]{1,8})*$`)

// ReadAgent reads the session contract from the environment.
// When tokenPipe is present, PID 1 has moved the runtime token out of its environment.
func ReadAgent(tokenPipe io.Reader) (Agent, error) {
	if tokenPipe == nil {
		return parseAgent(os.Getenv)
	}
	// A single Linux environment entry is limited to 128 KiB.
	const maxToken = 128 << 10
	b, err := io.ReadAll(io.LimitReader(tokenPipe, maxToken+1))
	if err != nil || len(b) > maxToken {
		return Agent{}, errors.New("invalid session token pipe")
	}
	return parseAgent(func(key string) string {
		if key == contract.EnvAgentToken {
			return string(b)
		}
		return os.Getenv(key)
	})
}

func parseAgent(get func(string) string) (Agent, error) {
	c := Agent{ID: get(contract.EnvSessionID), Token: get(contract.EnvAgentToken)}
	var err error
	c.Control, err = url.Parse(get(contract.EnvControlURL))
	if err != nil || c.Control.Host == "" || c.Control.User != nil ||
		(c.Control.Scheme != "http" && c.Control.Scheme != "https") {
		return Agent{}, errors.New("invalid control URL")
	}
	if c.ID == "" || strings.TrimSpace(c.Token) == "" || strings.ContainsAny(c.Token, "\r\n\x00") {
		return Agent{}, errors.New("missing session identity or invalid token")
	}
	if err := json.Unmarshal([]byte(get(contract.EnvSessionConfig)), &c.Browser); err != nil {
		return Agent{}, errors.New("invalid session configuration JSON")
	}
	v := c.Browser.Viewport
	if v.Width < 1 || v.Height < 1 || v.Width > 32767 || v.Height > 32767 {
		return Agent{}, errors.New("viewport dimensions must be between 1 and 32767")
	}
	if c.Browser.Locale != "" && !localePattern.MatchString(c.Browser.Locale) || strings.ContainsAny(c.Browser.UserAgent, "\r\n\x00") {
		return Agent{}, errors.New("invalid locale or user agent")
	}
	if sc := c.Browser.SelfConnect; sc != nil {
		u, err := url.Parse(sc.ConnectURL)
		if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" || len(sc.SigningKeySHA256) != 64 {
			return Agent{}, errors.New("invalid self-connect settings")
		}
	}
	if len(c.Browser.CACertificates) > 20 || (c.Browser.Context != nil && c.Browser.Context.ArchiveURL == "" && c.Browser.Context.CookiesURL == "") {
		return Agent{}, errors.New("invalid context or certificate settings")
	}
	if c.Browser.StartTimeoutMS < 0 {
		return Agent{}, errors.New("invalid start timeout")
	}
	if _, err := time.LoadLocation(c.Browser.Timezone); err != nil {
		return Agent{}, errors.New("unknown timezone")
	}
	return c, nil
}
