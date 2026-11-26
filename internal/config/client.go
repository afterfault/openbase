// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"os"
)

// TermClient holds the settings of openbase term. Browserbase's variable names are accepted so the same
// environment works against either service.
type TermClient struct {
	APIKey, BaseURL string
}

// TermSettings reads OPENBASE_API_KEY (or BROWSERBASE_API_KEY) and
// OPENBASE_BASE_URL (or OPENBASE_URL, then BROWSERBASE_BASE_URL, default
// http://localhost:8080).
//
// Without a key in the environment it uses the credentials openbase up saved,
// when no base URL is set or the one set names the same server.
func TermSettings() (TermClient, error) {
	c := TermClient{APIKey: setting("API_KEY", os.Getenv("BROWSERBASE_API_KEY"))}
	env := setting("BASE_URL", setting("URL", os.Getenv("BROWSERBASE_BASE_URL")))
	base, err := baseURL("BASE_URL", first(env, "http://localhost:8080"), "http", "https")
	if err != nil {
		return c, err
	}
	c.BaseURL = base
	if c.APIKey == "" {
		if env == "" {
			base = ""
		}
		s, ok, err := saved(base)
		if err != nil {
			return c, err
		}
		if !ok {
			return c, errors.New("OPENBASE_API_KEY or BROWSERBASE_API_KEY is required (or run openbase up)")
		}
		return TermClient{APIKey: s.APIKey, BaseURL: s.URL}, nil
	}
	return c, nil
}

func first(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// terminalHints are the variables terminals set to identify themselves.
var terminalHints = map[string]bool{
	"TERM": true, "TERM_PROGRAM": true, "TERM_PROGRAM_VERSION": true, "LC_TERMINAL": true, "COLORTERM": true,
	"TMUX": true, "WT_SESSION": true, "KITTY_WINDOW_ID": true, "WEZTERM_EXECUTABLE": true, "VTE_VERSION": true,
	"KONSOLE_VERSION": true, "GHOSTTY_RESOURCES_DIR": true,
}

// TerminalHint returns one of the environment variables terminals use to
// identify themselves, and "" for any other name.
func TerminalHint(name string) string {
	if !terminalHints[name] {
		return ""
	}
	return os.Getenv(name)
}
