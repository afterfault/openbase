// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package logins

import (
	"bytes"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Plain is "": on Windows saved logins are always encrypted (DPAPI).
func Plain() string { return "" }

// dpapiMagic starts a file protect wrote.
var dpapiMagic = []byte("OBDPAPI1")

// protect encrypts b for the Windows user with DPAPI.
func protect(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return b, nil
	}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]} //nolint:gosec // length of an in-memory file
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, errors.New("windows could not protect the login profile (DPAPI)")
	}
	defer func() { _, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) }()       //nolint:gosec // DPAPI-allocated buffer
	return append(append([]byte(nil), dpapiMagic...), unsafe.Slice(out.Data, out.Size)...), nil //nolint:gosec // DPAPI-allocated buffer of out.Size bytes
}

// unprotect reverses protect; a file without the mark is read as it is.
func unprotect(b []byte) ([]byte, error) {
	if !bytes.HasPrefix(b, dpapiMagic) {
		return b, nil
	}
	b = b[len(dpapiMagic):]
	if len(b) == 0 {
		return nil, errors.New("empty")
	}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]} //nolint:gosec // length of an in-memory file
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, errors.New("windows could not unprotect it (DPAPI): it was saved by another Windows user")
	}
	defer func() { _, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) }() //nolint:gosec // DPAPI-allocated buffer
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil                  //nolint:gosec // DPAPI-allocated buffer of out.Size bytes
}
