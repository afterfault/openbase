// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"fmt"
	"time"
)

// Watch streams the tab's screencast to fn, one JPEG at most maxWidth wide
// per frame, until stop is called. Chromium sends a frame when the page's
// look changes, so a still page sends one and then none. It takes no tab
// lock: the agent's calls on the tab go on as before. A tab that is being
// recorded cannot be watched, and the other way round. fn runs on the
// browser's event loop: it must only keep the frame, never block.
func (b *Browser) Watch(ctx context.Context, tabID string, maxWidth int, fn func(jpeg []byte)) (stop func(), err error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if tab.frames != nil || tab.live != nil {
		b.mu.Unlock()
		return nil, fmt.Errorf("tab %s is already being recorded or watched", tab.ID)
	}
	tab.live = fn
	b.mu.Unlock()
	unwatch := func() {
		b.mu.Lock()
		tab.live = nil
		b.mu.Unlock()
	}
	if err := b.call(ctx, tab, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 60, "maxWidth": maxWidth, "maxHeight": maxWidth, "everyNthFrame": 1}, nil); err != nil {
		unwatch()
		return nil, err
	}
	return func() {
		unwatch()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.call(ctx, tab, "Page.stopScreencast", nil, nil)
	}, nil
}
