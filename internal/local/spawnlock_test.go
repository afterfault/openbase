// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Clients that start at the same moment start one daemon between them, and
// every one of them connects to it.
func TestDialStartsOneDaemon(t *testing.T) {
	dir, err := os.MkdirTemp("", "obl") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	var spawns atomic.Int32
	var mu sync.Mutex
	var ln net.Listener
	spawn := func(dir string) error {
		spawns.Add(1)
		time.Sleep(200 * time.Millisecond) // a daemon takes a moment to listen
		l, err := net.Listen("unix", mustSocket(t, dir))
		if err != nil {
			return err
		}
		mu.Lock()
		ln = l
		mu.Unlock()
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				defer c.Close() //nolint:errcheck // test
				go answerHello(c)
			}
		}()
		return nil
	}
	const clients = 8
	errs := make(chan error, clients)
	var wg sync.WaitGroup
	for range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := Dial(t.Context(), ClientOptions{Dir: dir, Spawn: spawn})
			if err == nil {
				_ = c.conn.Close()
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("dial: %v", err)
		}
	}
	if n := spawns.Load(); n != 1 {
		t.Fatalf("%d clients started %d daemons, want 1", clients, n)
	}
	if _, err := os.Stat(filepath.Join(dir, "spawn.lock")); !os.IsNotExist(err) {
		t.Fatalf("spawn lock left behind: %v", err)
	}
	mu.Lock()
	_ = ln.Close()
	mu.Unlock()
}

// answerHello answers what a daemon of this openbase answers to hello, and
// nothing else.
func answerHello(c net.Conn) {
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var req Request
		if json.Unmarshal(line, &req) != nil || req.Op != "hello" {
			continue
		}
		b, _ := json.Marshal(Reply{Hello: &Hello{Protocol: ProtocolVersion, Name: "test daemon"}})
		_, _ = c.Write(append(b, '\n'))
	}
}

func TestSpawnLockStale(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spawn.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := spawnLock(dir); ok {
		t.Fatal("took a fresh lock another client holds")
	}
	old := time.Now().Add(-2 * spawnLockStale)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	release, ok := spawnLock(dir)
	if !ok {
		t.Fatal("a stale lock blocked the start")
	}
	release()
}
