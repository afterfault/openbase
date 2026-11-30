// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// stealthLaunch gives a stealth session (docs/stealth.md) a desktop-sized
// display and its person's locale and timezone, and makes the egress proxy
// relay its traffic untouched, so the diet changes nothing a site sees.
func stealthLaunch(r store.Session, cfg *contract.SessionConfig) {
	o := r.Observe.Stealth
	if o == nil {
		return
	}
	cfg.Stealth = &contract.Stealth{Screen: contract.StealthScreen(r.Viewport)}
	if o.Locale != "" {
		cfg.Locale = o.Locale
	}
	if o.Timezone != "" {
		cfg.Timezone = o.Timezone
	}
	if cfg.Egress != nil {
		cfg.Egress.Stealth = true
	}
}
