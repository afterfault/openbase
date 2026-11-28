// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"slices"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// A fork takes the source's network and browser settings, so its cookies are
// not replayed from another IP or proxy, and never its context or recording.
func TestForkParams(t *testing.T) {
	now := time.Now()
	src := store.Session{Viewport: contract.Viewport{Width: 800, Height: 600}, Region: "eu", KeepAlive: true, SoftwareWebGL: true,
		CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute), Egress: []byte("sealed"), BlockResources: []string{"image"},
		CACertificates: []string{"ca"}, ExtensionID: "ext", ContextID: "cx", ContextPersist: true, RecordSession: true}
	got := forkParams(src, store.CreateParams{RecordSession: true})
	if got.Viewport != src.Viewport || got.Region != "eu" || !got.KeepAlive || !got.SoftwareWebGL || got.Timeout != 600 {
		t.Errorf("browser settings not copied: %+v", got)
	}
	if string(got.Egress) != "sealed" || !slices.Equal(got.BlockResources, src.BlockResources) ||
		!slices.Equal(got.CACertificates, src.CACertificates) || got.ExtensionID != "ext" {
		t.Errorf("network settings not copied: %+v", got)
	}
	if got.RecordSession || got.ContextID != "" || got.ContextPersist {
		t.Errorf("fork records or persists: %+v", got)
	}
}
