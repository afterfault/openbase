// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// AgentPost posts body as JSON to an agent with a bearer token, retrying
// while it answers 503 (Chromium not ready yet) or cannot be reached. The
// guest init uses it to claim its warm agent from inside the microVM.
func AgentPost(ctx context.Context, agent, token, path string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var last error
	for wait := time.Millisecond; ; wait = min(wait*2, 50*time.Millisecond) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, agent+path, bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
			if resp.StatusCode != http.StatusServiceUnavailable {
				return last
			}
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last: %w)", ctx.Err(), last)
		case <-time.After(wait):
		}
	}
}
