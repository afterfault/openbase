// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"

	"github.com/afterfault/openbase/internal/privacy"
)

// errStrictShots refuses a tool whose purpose is a stored image.
var errStrictShots = errors.New("this session's privacy setting is strict, which stores no screenshots or recordings")

// strict reports whether the call's session stores no screenshots or
// recordings: the project's current setting or the session's is strict. A
// setting that cannot be read counts as strict.
func (k *call) strict(ctx context.Context) bool {
	if k.s.local != nil {
		return false // privacy levels are project settings on a server
	}
	p, err := k.s.d.DB.ProjectByID(ctx, k.c.project.ID)
	if err != nil {
		return true
	}
	level, err := privacy.Parse(p.Privacy)
	if err != nil {
		return true
	}
	if k.session != "" {
		r, err := k.s.d.DB.Get(ctx, k.c.project.ID, k.session)
		if err != nil {
			return true
		}
		s, err := privacy.Parse(r.Observe.Privacy)
		if err != nil {
			return true
		}
		level = privacy.Effective(level, s)
	}
	return level == privacy.Strict
}
