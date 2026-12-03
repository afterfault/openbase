// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package logins keeps local mode's saved login profiles (openbase b
// --profile NAME): a profile's cookies and localStorage, in one file under
// the local state directory, so a session that names the profile starts
// signed in where an earlier one left off. The file is readable by its
// owner only, and encrypted: on Windows for the user with DPAPI, on macOS
// and Linux with a key kept in the system keyring (plain JSON where there
// is none; Plain says so).
package logins

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/safefile"
)

var name = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// Valid checks a login profile name: 1-40 lowercase letters, digits, - and
// _, starting with a letter or digit.
func Valid(profile string) error {
	if !name.MatchString(profile) {
		return fmt.Errorf("--profile %q: use 1-40 lowercase letters, digits, - and _", profile)
	}
	return nil
}

// Path is a profile's file in the local state directory dir.
func Path(dir, profile string) string { return filepath.Join(dir, "logins", profile+".json") }

// locks serialises the updates of each file: one daemon serves every
// session that uses it.
var locks sync.Map

func lock(path string) func() {
	m, _ := locks.LoadOrStore(path, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// Load reads a profile; one never saved is empty. Expired cookies are left
// out.
func Load(dir, profile string) (browser.State, error) {
	if err := Valid(profile); err != nil {
		return browser.State{}, err
	}
	p := Path(dir, profile)
	defer lock(p)()
	return load(p)
}

func load(path string) (browser.State, error) {
	var st browser.State
	b, err := os.ReadFile(path) //nolint:gosec // our own state file
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if b, err = unprotect(b); err != nil {
		return st, fmt.Errorf("read login profile %s: %w", filepath.Base(path), err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("login profile %s is damaged (%w); delete it to start over", path, err)
	}
	now := time.Now()
	live := st.Cookies[:0]
	for _, c := range st.Cookies {
		if !c.Expired(now) {
			live = append(live, c)
		}
	}
	st.Cookies = live
	return st, nil
}

// Update writes into the profile what changed from before to after: the
// cookies after added, changed or removed, and the localStorage of each
// origin after holds that differs. What other sessions saved meanwhile
// stays. It reports whether the file changed.
func Update(dir, profile string, before, after browser.State) (bool, error) {
	if err := Valid(profile); err != nil {
		return false, err
	}
	p := Path(dir, profile)
	defer lock(p)()
	cur, err := load(p)
	if err != nil {
		return false, err
	}
	changed := false
	old := map[string]browser.StateCookie{}
	for _, c := range before.Cookies {
		old[c.Key()] = c
	}
	now := map[string]browser.StateCookie{}
	for _, c := range after.Cookies {
		now[c.Key()] = c
	}
	idx := map[string]int{}
	for i, c := range cur.Cookies {
		idx[c.Key()] = i
	}
	for k, c := range now {
		if o, ok := old[k]; ok && o == c {
			continue
		}
		if i, ok := idx[k]; ok {
			if cur.Cookies[i] != c {
				cur.Cookies[i], changed = c, true
			}
		} else {
			idx[k] = len(cur.Cookies)
			cur.Cookies, changed = append(cur.Cookies, c), true
		}
	}
	var gone = map[string]bool{}
	for k := range old {
		if _, ok := now[k]; !ok {
			gone[k] = true
		}
	}
	if len(gone) > 0 {
		kept := cur.Cookies[:0]
		for _, c := range cur.Cookies {
			if gone[c.Key()] {
				changed = true
				continue
			}
			kept = append(kept, c)
		}
		cur.Cookies = kept
	}
	oldOrigins := map[string]string{}
	for _, o := range before.Origins {
		b, _ := json.Marshal(o.LocalStorage)
		oldOrigins[o.Origin] = string(b)
	}
	for _, o := range after.Origins {
		b, _ := json.Marshal(o.LocalStorage)
		if oldOrigins[o.Origin] == string(b) {
			continue
		}
		found := false
		for i := range cur.Origins {
			if cur.Origins[i].Origin == o.Origin {
				found = true
				cb, _ := json.Marshal(cur.Origins[i].LocalStorage)
				if string(cb) != string(b) {
					cur.Origins[i], changed = o, true
				}
			}
		}
		if !found && len(o.LocalStorage) > 0 {
			cur.Origins, changed = append(cur.Origins, o), true
		}
	}
	if !changed {
		return false, nil
	}
	if cur.Cookies == nil {
		cur.Cookies = []browser.StateCookie{}
	}
	b, err := json.Marshal(cur)
	if err != nil {
		return false, err
	}
	if b, err = protect(b); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return false, err
	}
	// MkdirAll leaves a folder that already exists as it was.
	if err := os.Chmod(filepath.Dir(p), 0o700); err != nil { //nolint:gosec // a directory: its owner needs x to enter it
		return false, err
	}
	return true, safefile.WriteAtomic(p, b, 0o600)
}

// Delete removes a saved profile.
func Delete(dir, profile string) error {
	if err := Valid(profile); err != nil {
		return err
	}
	p := Path(dir, profile)
	defer lock(p)()
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
