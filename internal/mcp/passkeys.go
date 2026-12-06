// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/passkey"
)

// passkeyRelay reaches sessions' passkey relays through the driver's
// browser connections (api.PasskeyRelay).
type passkeyRelay struct{ d *browser.Driver }

func (p passkeyRelay) Passkeys(ctx context.Context, session string) ([]passkey.Request, error) {
	b, err := p.d.Get(ctx, session)
	if err != nil {
		return nil, err
	}
	return b.Passkeys(ctx)
}

func (p passkeyRelay) Passkey(ctx context.Context, session string, id int64) (passkey.Request, error) {
	b, err := p.d.Get(ctx, session)
	if err != nil {
		return passkey.Request{}, err
	}
	return b.Passkey(ctx, id)
}

func (p passkeyRelay) AnswerPasskey(ctx context.Context, session string, id int64, response []byte, appOrigins []string) error {
	b, err := p.d.Get(ctx, session)
	if err != nil {
		return err
	}
	return b.AnswerPasskey(ctx, id, response, appOrigins...)
}

func (p passkeyRelay) RefusePasskeys(ctx context.Context, session string) error {
	b, err := p.d.Get(ctx, session)
	if err != nil {
		return err
	}
	return b.RefusePasskeys(ctx)
}

func (p passkeyRelay) DeclinePasskey(ctx context.Context, session string, id int64) error {
	b, err := p.d.Get(ctx, session)
	if err != nil {
		return err
	}
	return b.DeclinePasskey(ctx, id)
}
