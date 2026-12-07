// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build darwin

package cookies

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"

	"github.com/afterfault/openbase/internal/safeexec"
)

func defaultProfile(home, browser string) (string, error) {
	dir := filepath.Join("Google", "Chrome")
	switch browser {
	case "chromium":
		dir = "Chromium"
	case "edge":
		dir = "Microsoft Edge"
	case "brave":
		dir = filepath.Join("BraveSoftware", "Brave-Browser")
	}
	return filepath.Join(home, "Library", "Application Support", dir, "Default"), nil
}

// keyring reads Chrome's Safe Storage password from the login Keychain; macOS
// asks the user to allow it.
func keyring(ctx context.Context, src Source) (Decrypter, error) {
	service := "Chrome Safe Storage"
	switch src.Browser {
	case "chromium":
		service = "Chromium Safe Storage"
	case "edge":
		service = "Microsoft Edge Safe Storage"
	case "brave":
		service = "Brave Safe Storage"
	}
	security, err := safeexec.Fixed("security")
	if err != nil {
		return nil, err
	}
	out, err := security.Command(ctx, "find-generic-password", "-w", "-s", service).Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return nil, errors.New("could not read " + service + " from the Keychain (access denied or Chrome not set up)")
	}
	pw := bytes.TrimSpace(out)
	get := func() ([]byte, error) { return pw, nil }
	return &CBC{Iterations: 1003, V10: get, V11: get}, nil
}
