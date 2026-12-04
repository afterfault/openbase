// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/base64"
)

// ResponseBody returns the body of a finished request the tab made, when
// Chromium still has it and it is at most limit bytes; ok is false
// otherwise. It does not wait for the tab, so it can run beside an action.
func (b *Browser) ResponseBody(ctx context.Context, tabID, requestID string, limit int) ([]byte, bool) {
	tab, err := b.tab(tabID)
	if err != nil || requestID == "" {
		return nil, false
	}
	var r struct {
		Body          string `json:"body"`
		Base64Encoded bool   `json:"base64Encoded"`
	}
	if err := b.call(ctx, tab, "Network.getResponseBody", map[string]any{"requestId": requestID}, &r); err != nil {
		return nil, false
	}
	if len(r.Body) > limit*4/3+4 {
		return nil, false
	}
	body := []byte(r.Body)
	if r.Base64Encoded {
		if body, err = base64.StdEncoding.DecodeString(r.Body); err != nil {
			return nil, false
		}
	}
	if len(body) > limit {
		return nil, false
	}
	return body, true
}
