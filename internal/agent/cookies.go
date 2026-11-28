// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/afterfault/openbase/internal/safefile"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Chromium never writes session cookies (no expiry) to its cookie database, but
// a saved context must keep them, as Browserbase contexts do. The agent copies
// them through CDP into this profile file before closing the browser and
// replays them after the next launch.
const sessionCookies = "openbase-session-cookies.json"

type cdpCookie struct {
	Name         string          `json:"name"`
	Value        string          `json:"value"`
	Domain       string          `json:"domain"`
	Path         string          `json:"path"`
	Secure       bool            `json:"secure"`
	HTTPOnly     bool            `json:"httpOnly"`
	SameSite     string          `json:"sameSite,omitempty"`
	Priority     string          `json:"priority,omitempty"`
	SourceScheme string          `json:"sourceScheme,omitempty"`
	SourcePort   int             `json:"sourcePort,omitempty"`
	PartitionKey json.RawMessage `json:"partitionKey,omitempty"`
	Expires      float64         `json:"expires,omitempty"`
	Session      bool            `json:"session,omitempty"`
}

func saveSessionCookies(endpoint, profile string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	defer conn.CloseNow() //nolint:errcheck // private connection
	var res struct {
		Cookies []cdpCookie `json:"cookies"`
	}
	if err := call(ctx, conn, 1, "Storage.getCookies", map[string]any{}, &res); err != nil {
		return err
	}
	keep := res.Cookies[:0]
	for _, c := range res.Cookies {
		if c.Session {
			c.Session, c.Expires = false, 0
			keep = append(keep, c)
		}
	}
	return writeSessionCookies(profile, keep)
}

// writeSessionCookies stores session cookies in the profile, where the
// keep-list saves them with the context.
func writeSessionCookies(profile string, keep []cdpCookie) error {
	b, err := json.Marshal(keep)
	if err != nil {
		return err
	}
	return safefile.WriteSecret(filepath.Join(profile, sessionCookies), b)
}

func restoreSessionCookies(ctx context.Context, endpoint, profile string) error {
	file := filepath.Join(profile, sessionCookies)
	b, err := os.ReadFile(file) // #nosec G304 -- the agent's own profile.
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer os.Remove(file) //nolint:errcheck // consumed once
	var list []cdpCookie
	if err := json.Unmarshal(b, &list); err != nil || len(list) == 0 {
		return err
	}
	return setCookieJar(ctx, endpoint, list, false)
}
