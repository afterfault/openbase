// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux

package firecracker

import (
	"errors"

	"github.com/afterfault/openbase/internal/runtime"
)

// New fails: microVMs need Linux with KVM.
func New(Config) (runtime.Runtime, error) {
	return nil, errors.New("the firecracker runtime needs Linux with KVM")
}
