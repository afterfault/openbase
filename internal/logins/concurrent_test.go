// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package logins

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// writerEnv makes the test binary a writer process for
// TestUpdateFromManyProcesses: "dir|index|rounds".
const writerEnv = "OPENBASE_LOGINS_TEST_WRITER"

const writerSite = "https://example.com"

// writerState is what writer i holds after round n: a cookie and a
// localStorage key per round, as a session that signs in and sets
// preferences writes them.
func writerState(i, n int) browser.State {
	st := browser.State{Cookies: []browser.StateCookie{}}
	var items [][2]string
	for j := range n {
		st.Cookies = append(st.Cookies, browser.StateCookie{Name: fmt.Sprintf("c%d_%d", i, j), Value: "v", Domain: "example.com", Path: "/", Expires: -1})
		items = append(items, [2]string{fmt.Sprintf("k%d_%d", i, j), "v"})
	}
	if len(items) > 0 {
		st.Origins = []browser.OriginStorage{{Origin: writerSite, LocalStorage: items}}
	}
	return st
}

// writer is one connection writing back to the saved login round after
// round. Like a Sync, it only knows what it wrote itself.
func writer(spec string) error {
	parts := strings.Split(spec, "|")
	if len(parts) != 3 {
		return fmt.Errorf("bad %s %q", writerEnv, spec)
	}
	i, _ := strconv.Atoi(parts[1])
	rounds, _ := strconv.Atoi(parts[2])
	before := browser.State{}
	for n := 1; n <= rounds; n++ {
		after := writerState(i, n)
		if _, err := Update(parts[0], "work", before, after); err != nil {
			return err
		}
		before = after
	}
	return nil
}

// Connections in separate processes (each openbase mcp is one) that write
// the same saved login at once lose none of each other's cookies or
// storage keys: the lock file serialises their read-merge-write. Without
// it, a write that read the file before another's write landed puts the
// older contents back.
func TestUpdateFromManyProcesses(t *testing.T) {
	shareMachineKey(t)
	if spec := os.Getenv(writerEnv); spec != "" {
		if err := writer(spec); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	dir := t.TempDir()
	const procs, rounds = 6, 30
	var wg sync.WaitGroup
	errs := make([]error, procs)
	outs := make([][]byte, procs)
	start := time.Now()
	for i := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUpdateFromManyProcesses$", "-test.count=1") //nolint:gosec // the test binary itself
			cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%s|%d|%d", writerEnv, dir, i, rounds))
			outs[i], errs[i] = cmd.CombinedOutput()
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v\n%s", i, err, outs[i])
		}
	}
	got, err := Load(dir, "work")
	if err != nil {
		t.Fatal(err)
	}
	cookies := map[string]bool{}
	for _, c := range got.Cookies {
		cookies[c.Name] = true
	}
	keys := map[string]bool{}
	for _, o := range got.Origins {
		if o.Origin == writerSite {
			for _, kv := range o.LocalStorage {
				keys[kv[0]] = true
			}
		}
	}
	var lost []string
	for i := range procs {
		for j := range rounds {
			if c := fmt.Sprintf("c%d_%d", i, j); !cookies[c] {
				lost = append(lost, c)
			}
			if k := fmt.Sprintf("k%d_%d", i, j); !keys[k] {
				lost = append(lost, k)
			}
		}
	}
	if len(lost) > 0 {
		t.Fatalf("%d of %d writes were lost by concurrent writers (%s): %v", len(lost), 2*procs*rounds, time.Since(start).Round(time.Millisecond), lost)
	}
}
