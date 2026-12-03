// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows && !darwin

package logins

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
)

// keyring keeps the key in the desktop keyring (libsecret) with secret-tool.
type keyring struct{ tool safeexec.Program }

func systemStore() keyStore {
	tool, err := safeexec.Fixed("secret-tool")
	if err != nil {
		return nil
	}
	return keyring{tool}
}

var keyAttrs = []string{"service", "openbase-saved-logins", "account", "openbase"}

func (k keyring) get() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	cmd := k.tool.Command(ctx, append([]string{"lookup"}, keyAttrs...)...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if err != nil {
		// lookup fails without a word when there is no such item.
		if out.Len() == 0 && strings.TrimSpace(errOut.String()) == "" {
			return nil, errNoKey
		}
		return nil, errors.New("the desktop keyring cannot be reached (secret-tool lookup failed)")
	}
	return decodeKey(out.String())
}

// set stores the key; secret-tool reads it from stdin.
func (k keyring) set(key []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := k.tool.Command(ctx, append([]string{"store", "--label=OpenBase saved logins"}, keyAttrs...)...)
	cmd.Stdin = strings.NewReader(encodeKey(key))
	if err := cmd.Run(); err != nil {
		return errors.New("the desktop keyring did not take the key (secret-tool store failed)")
	}
	return nil
}
