// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Credentials are the server URL and API key openbase up saves, so later
// commands (login, contexts, mcp, term) work without exporting variables.
type Credentials struct {
	URL    string `json:"url"`
	APIKey string `json:"apiKey"`
}

// Home is OPENBASE_HOME, or ~/.openbase: the CLI's saved credentials and the
// compose files of stacks started with openbase up.
func Home() (string, error) {
	if h := os.Getenv("OPENBASE_HOME"); h != "" {
		return filepath.Abs(h)
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot find the home directory; set OPENBASE_HOME")
	}
	return filepath.Join(dir, ".openbase"), nil
}

func credentialsPath() (string, error) {
	h, err := Home()
	return filepath.Join(h, "credentials.json"), err
}

// SaveCredentials writes the credentials file readable by the user only.
func SaveCredentials(c Credentials) error {
	p, err := credentialsPath()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ") // #nosec G117 -- this is the user's 0600 credential file
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".credentials-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(append(b, '\n'))
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// LoadCredentials reads the saved credentials; ok is false when there are none.
func LoadCredentials() (c Credentials, ok bool, err error) {
	p, err := credentialsPath()
	if err != nil {
		return c, false, err
	}
	b, err := os.ReadFile(p) //nolint:gosec // the user's own configuration file
	if errors.Is(err, fs.ErrNotExist) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	if json.Unmarshal(b, &c) != nil || c.APIKey == "" {
		return c, false, fmt.Errorf("%s is not valid; run openbase up again or set OPENBASE_API_KEY", p)
	}
	if c.URL, err = baseURL("URL", c.URL, "http", "https"); err != nil {
		return c, false, fmt.Errorf("%s: %w", p, err)
	}
	return c, true, nil
}

// saved returns the saved key for a command that found no key in the
// environment. The key is used only with the server it was saved for: url is
// the server the environment names, or "" to take the saved one.
func saved(url string) (Credentials, bool, error) {
	c, ok, err := LoadCredentials()
	if err != nil || !ok {
		return c, false, err
	}
	if url != "" && url != c.URL {
		return c, false, nil
	}
	return c, true, nil
}
