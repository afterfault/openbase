// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/contract"
)

// sealEgress encrypts a session's proxy settings, which can hold proxy
// credentials, for storage until the session launches.
func sealEgress(secret string, e *contract.Egress) ([]byte, error) {
	key, err := blob.DeriveKey(secret, "egress v1")
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	r, err := blob.Seal(key, bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}
