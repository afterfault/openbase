// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build darwin

package logins

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
)

// keychain keeps the key in the login Keychain with the security tool.
type keychain struct{ tool safeexec.Program }

const (
	keyService = "openbase-saved-logins"
	keyAccount = "openbase"
)

func systemStore() keyStore {
	tool, err := safeexec.Fixed("security")
	if err != nil {
		return nil
	}
	return keychain{tool}
}

func (k keychain) get() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // macOS may ask the person
	defer cancel()
	out, err := k.tool.Command(ctx, "find-generic-password", "-s", keyService, "-a", keyAccount, "-w").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 44 { // errSecItemNotFound
		return nil, errNoKey
	}
	if err != nil {
		return nil, errors.New("the Keychain did not give the key (security find-generic-password failed)")
	}
	return decodeKey(string(out))
}

// set adds the key through security's interactive mode, so the key is
// written to its stdin and never appears in a command line.
func (k keychain) set(key []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := k.tool.Command(ctx, "-i")
	line := strings.Join([]string{"add-generic-password", "-U", "-s", keyService, "-a", keyAccount, "-w", encodeKey(key)}, " ")
	cmd.Stdin = bytes.NewBufferString(line + "\n")
	if err := cmd.Run(); err != nil {
		return errors.New("the Keychain did not take the key (security add-generic-password failed)")
	}
	return nil
}
