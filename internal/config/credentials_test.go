// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSavedCredentials(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"OPENBASE_API_KEY", "BROWSERBASE_API_KEY", "OPENBASE_URL", "OPENBASE_BASE_URL", "BROWSERBASE_BASE_URL"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPENBASE_HOME", home)
	if _, err := LoadClient(); err == nil {
		t.Fatal("LoadClient without a key or saved credentials succeeded")
	}
	if err := SaveCredentials(Credentials{URL: "http://127.0.0.1:18899", APIKey: "saved-key"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(home, "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("credentials mode %v, want 0600", st.Mode().Perm())
	}
	c, err := LoadClient()
	if err != nil || c.URL != "http://127.0.0.1:18899" || c.APIKey.Reveal() != "saved-key" {
		t.Fatalf("LoadClient = %+v, %v", c, err)
	}
	tc, err := TermSettings()
	if err != nil || tc.BaseURL != "http://127.0.0.1:18899" || tc.APIKey != "saved-key" {
		t.Fatalf("TermSettings = %+v, %v", tc, err)
	}
	// The saved key never goes to another server.
	t.Setenv("OPENBASE_URL", "https://elsewhere.example")
	if _, err := LoadClient(); err == nil {
		t.Fatal("LoadClient sent the saved key to a different server")
	}
	if _, err := TermSettings(); err == nil {
		t.Fatal("TermSettings sent the saved key to a different server")
	}
	t.Setenv("OPENBASE_URL", "http://127.0.0.1:18899/")
	if c, err = LoadClient(); err != nil || c.APIKey.Reveal() != "saved-key" {
		t.Fatalf("same server with a trailing slash: %+v, %v", c, err)
	}
	// A key in the environment wins over the file.
	t.Setenv("OPENBASE_API_KEY", "env-key")
	if c, err = LoadClient(); err != nil || c.APIKey.Reveal() != "env-key" {
		t.Fatalf("environment key: %+v, %v", c, err)
	}
	t.Setenv("OPENBASE_API_KEY", "")
	t.Setenv("OPENBASE_URL", "")
	if err = os.WriteFile(filepath.Join(home, "credentials.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadClient(); err == nil {
		t.Fatal("accepted a corrupt credentials file")
	}
}
