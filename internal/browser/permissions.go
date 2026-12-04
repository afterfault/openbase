// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import "context"

// GrantPermissions grants origin's pages permissions (Browser.PermissionType
// names such as videoCapture and audioCapture) in this connection's
// browser context. Chromium keeps the grant while this connection is open.
func (b *Browser) GrantPermissions(ctx context.Context, origin string, permissions []string) error {
	params := map[string]any{"origin": origin, "permissions": permissions}
	if b.browserContext != "" {
		params["browserContextId"] = b.browserContext
	}
	return b.c.call(ctx, "", "Browser.grantPermissions", params, nil)
}
