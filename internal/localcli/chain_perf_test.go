// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/local"
)

func TestRunChainReusesConnectionAndFind(t *testing.T) {
	dir := t.TempDir()
	fakeChrome := filepath.Join(dir, "chrome")
	if err := os.WriteFile(fakeChrome, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_LOCAL_DIR", dir)
	t.Setenv("OPENBASE_CHROME", fakeChrome)

	var ran atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = local.RunDaemon(ctx, local.DaemonOptions{
			Dir:   dir,
			Idle:  time.Minute,
			Ready: func() { close(ready) },
			Run: func(_ context.Context, req *local.RunRequest) *local.RunReply {
				ran.Add(1)
				return &local.RunReply{Output: req.Args[0]}
			},
		})
	}()
	<-ready
	defer func() {
		cancel()
		<-done
	}()

	var dials, finds atomic.Int32
	origDial, origFind := dialDaemon, findBrowser
	dialDaemon = func(ctx context.Context, o local.ClientOptions) (*local.Client, error) {
		dials.Add(1)
		return origDial(ctx, o)
	}
	findBrowser = func() (local.Found, error) {
		finds.Add(1)
		return origFind()
	}
	defer func() {
		dialDaemon, findBrowser = origDial, origFind
	}()

	lines := []string{"url", "title", "url", "title", "url", "title"}
	var out, errBuf bytes.Buffer
	code := runChain(ctx, local.RunRequest{Session: "s1", JSON: true}, Caller{Session: "s1"}, lines, &out, &errBuf)
	if code != 0 {
		t.Fatalf("runChain failed (%d): %s", code, errBuf.String())
	}
	if ran.Load() != int32(len(lines)) {
		t.Fatalf("ran = %d, want %d", ran.Load(), len(lines))
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1", dials.Load())
	}
	if finds.Load() != 1 {
		t.Fatalf("finds = %d, want 1", finds.Load())
	}

	// A stop command must close the cached socket so a follow-up command redials.
	dials.Store(0)
	out.Reset()
	errBuf.Reset()
	code = runChain(ctx, local.RunRequest{Session: "s1", JSON: true}, Caller{Session: "s1"}, []string{"url", "stop", "status"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("stop chain failed (%d): %s", code, errBuf.String())
	}
	if dials.Load() != 2 {
		t.Fatalf("dials across stop = %d, want 2", dials.Load())
	}
}

func BenchmarkRunChain10(b *testing.B) {
	dir := b.TempDir()
	fakeChrome := filepath.Join(dir, "chrome")
	if err := os.WriteFile(fakeChrome, []byte("x"), 0o600); err != nil {
		b.Fatal(err)
	}
	b.Setenv("OPENBASE_LOCAL_DIR", dir)
	b.Setenv("OPENBASE_CHROME", fakeChrome)

	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = local.RunDaemon(ctx, local.DaemonOptions{
			Dir:   dir,
			Idle:  time.Minute,
			Ready: func() { close(ready) },
			Run: func(_ context.Context, req *local.RunRequest) *local.RunReply {
				return &local.RunReply{Output: "ok"}
			},
		})
	}()
	<-ready
	defer func() {
		cancel()
		<-done
	}()

	lines := []string{
		"url", "title", "url", "title", "url",
		"title", "url", "title", "url", "title",
	}
	base := local.RunRequest{Session: "bench", Why: "test", JSON: true}
	caller := Caller{Session: "bench", Why: "test"}
	var out, errBuf bytes.Buffer

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out.Reset()
		errBuf.Reset()
		if code := runChain(ctx, base, caller, lines, &out, &errBuf); code != 0 {
			b.Fatalf("runChain failed (%d): %s", code, errBuf.String())
		}
	}
}
