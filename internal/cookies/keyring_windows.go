// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package cookies

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func defaultProfile(home, browser string) (string, error) {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		local = filepath.Join(home, "AppData", "Local")
	}
	dir := filepath.Join("Google", "Chrome")
	switch browser {
	case "chromium":
		dir = "Chromium"
	case "edge":
		dir = filepath.Join("Microsoft", "Edge")
	case "brave":
		dir = filepath.Join("BraveSoftware", "Brave-Browser")
	}
	return filepath.Join(local, dir, "User Data", "Default"), nil
}

// keyring unwraps the AES key in Local State with DPAPI, which works only as
// the Windows user who owns the profile.
func keyring(_ context.Context, src Source) (Decrypter, error) {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(src.Profile), "Local State")) //nolint:gosec // the profile the user named
	if err != nil {
		return nil, errors.New("could not read Chrome's Local State next to the profile")
	}
	var state struct {
		OSCrypt struct {
			EncryptedKey string `json:"encrypted_key"`
		} `json:"os_crypt"`
	}
	if json.Unmarshal(b, &state) != nil {
		return nil, errors.New("chrome's Local State is not valid JSON")
	}
	wrapped, err := base64.StdEncoding.DecodeString(state.OSCrypt.EncryptedKey)
	if err != nil || len(wrapped) < 6 || string(wrapped[:5]) != "DPAPI" {
		return nil, errors.New("chrome's Local State has no DPAPI cookie key")
	}
	wrapped = wrapped[5:]
	in := windows.DataBlob{Size: uint32(len(wrapped)), Data: &wrapped[0]} //nolint:gosec // length of an in-memory key
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, 0, &out); err != nil {
		return nil, errors.New("windows could not unprotect Chrome's cookie key (DPAPI)")
	}
	defer func() { _, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) }() //nolint:gosec // DPAPI-allocated buffer
	key := append([]byte(nil), unsafe.Slice(out.Data, out.Size)...)
	return GCM{Key: key}, nil
}
