// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"testing"
	"time"
)

// spinHTML loads, then its script never yields, as some bot-check pages do.
const spinHTML = `<!doctype html><title>Spin</title><p>checking your browser</p>
<script>setTimeout(() => { for (;;) {} }, 300)</script>`

// TestRealStuckPageHonoursDeadline: on a page whose script never yields,
// page calls end when their context does, so a caller's deadline (the MCP
// page deadline) turns a hang into an answer.
func TestRealStuckPageHonoursDeadline(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/spin": spinHTML})
	open(t, b, base+"/spin")
	time.Sleep(800 * time.Millisecond) // the loop has started
	for name, f := range map[string]func(ctx context.Context) error{
		"screenshot": func(ctx context.Context) error { _, err := b.Screenshot(ctx, "", ScreenshotOptions{}); return err },
		"snapshot":   func(ctx context.Context) error { _, _, err := b.Snapshot(ctx, "", SnapshotOptions{}); return err },
	} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		start := time.Now()
		err := f(ctx)
		cancel()
		d := time.Since(start)
		if err == nil {
			t.Errorf("%s on a stuck page succeeded", name)
		}
		if d > 5*time.Second {
			t.Errorf("%s on a stuck page took %v with a 1 s deadline", name, d)
		}
		t.Logf("%s on a stuck page: %v after %v", name, err, d.Round(10*time.Millisecond))
	}
}
