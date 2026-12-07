// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows && !darwin

package cookies

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"

	"github.com/afterfault/openbase/internal/safeexec"
)

func defaultProfile(home, browser string) (string, error) {
	dir := "google-chrome"
	switch browser {
	case "chromium":
		dir = "chromium"
	case "edge":
		dir = "microsoft-edge"
	case "brave":
		dir = filepath.Join("BraveSoftware", "Brave-Browser")
	}
	return filepath.Join(home, ".config", dir, "Default"), nil
}

// keyring returns Chrome's Linux decrypter: v10 uses a fixed password, v11
// the one Chrome keeps in the desktop keyring (read with secret-tool).
func keyring(ctx context.Context, src Source) (Decrypter, error) {
	app := "chrome"
	switch src.Browser {
	case "chromium":
		app = "chromium"
	case "edge":
		app = "microsoft-edge"
	case "brave":
		app = "brave"
	}
	return &CBC{Iterations: 1, V10: func() ([]byte, error) { return LinuxV10Password, nil }, V11: func() ([]byte, error) {
		tool, _ := safeexec.Fixed("secret-tool") // when missing, the zero Program fails below
		out, err := tool.Command(ctx, "lookup", "application", app).Output()
		if err != nil || len(bytes.TrimSpace(out)) == 0 {
			return nil, errors.New("the profile's cookies are protected by the desktop keyring; install secret-tool (libsecret-tools) and unlock the keyring")
		}
		return bytes.TrimSpace(out), nil
	}}, nil
}
