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
func TermSettings() (TermClient, error) {
	c := TermClient{APIKey: setting("API_KEY", os.Getenv("BROWSERBASE_API_KEY"))}
	base, err := baseURL("BASE_URL", setting("BASE_URL", setting("URL", first(os.Getenv("BROWSERBASE_BASE_URL"), "http://localhost:8080"))), "http", "https")
	if err != nil {
		return c, err
	}
	c.BaseURL = base
	if c.APIKey == "" {
		return c, errors.New("OPENBASE_API_KEY or BROWSERBASE_API_KEY is required")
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
