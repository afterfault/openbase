// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package logins

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

func ck(name, value string) browser.StateCookie {
	return browser.StateCookie{Name: name, Value: value, Domain: ".example.com", Path: "/"}
}

// Two sessions on one profile each write what they changed, so neither
// undoes the other's cookies.
func TestUpdateMergesChanges(t *testing.T) {
	dir := t.TempDir()
	if err := Valid("work"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "Work", "../x", "a/b", strings.Repeat("a", 41)} {
		if Valid(bad) == nil {
			t.Errorf("%q is valid", bad)
		}
	}
	base := browser.State{Cookies: []browser.StateCookie{ck("a", "1"), ck("b", "1")}}
	if _, err := Update(dir, "work", browser.State{}, base); err != nil {
		t.Fatal(err)
	}
	// Session 1 changes a; session 2, which started from the same state,
	// removes b and adds c.
	if _, err := Update(dir, "work", base, browser.State{Cookies: []browser.StateCookie{ck("a", "2"), ck("b", "1")}}); err != nil {
		t.Fatal(err)
	}
	changed, err := Update(dir, "work", base, browser.State{Cookies: []browser.StateCookie{ck("a", "1"), ck("c", "1")},
		Origins: []browser.OriginStorage{{Origin: "https://example.com", LocalStorage: [][2]string{{"k", "v"}}}}})
	if err != nil || !changed {
		t.Fatalf("update: %v %v", changed, err)
	}
	st, err := Load(dir, "work")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range st.Cookies {
		got[c.Name] = c.Value
	}
	if len(got) != 2 || got["a"] != "2" || got["c"] != "1" {
		t.Fatalf("merged cookies: %v", got)
	}
	if len(st.Origins) != 1 || st.Origins[0].LocalStorage[0][1] != "v" {
		t.Fatalf("origins: %+v", st.Origins)
	}
	if changed, _ := Update(dir, "work", st, st); changed {
		t.Fatal("no change rewrote the profile")
	}
	fi, err := os.Stat(Path(dir, "work"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if err := Delete(dir, "work"); err != nil {
		t.Fatal(err)
	}
	if st, err := Load(dir, "work"); err != nil || len(st.Cookies) != 0 {
		t.Fatalf("after delete: %+v %v", st, err)
	}
}

func TestLoadDropsExpired(t *testing.T) {
	dir := t.TempDir()
	old := ck("old", "1")
	old.Expires = float64(time.Now().Add(-time.Hour).Unix())
	live := ck("live", "1")
	live.Expires = float64(time.Now().Add(time.Hour).Unix())
	if _, err := Update(dir, "p", browser.State{}, browser.State{Cookies: []browser.StateCookie{old, live, ck("session", "1")}}); err != nil {
		t.Fatal(err)
	}
	st, err := Load(dir, "p")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cookies) != 2 {
		t.Fatalf("loaded %+v", st.Cookies)
	}
	for _, c := range st.Cookies {
		if c.Name == "old" {
			t.Fatal("an expired cookie came back")
		}
	}
}

// Two sessions that set different localStorage keys of one origin both keep
// theirs; a key one session removes is removed.
func TestUpdateMergesStorageKeys(t *testing.T) {
	dir := t.TempDir()
	const site = "https://example.com"
	st := func(kv ...string) browser.State {
		var list [][2]string
		for i := 0; i+1 < len(kv); i += 2 {
			list = append(list, [2]string{kv[i], kv[i+1]})
		}
		return browser.State{Origins: []browser.OriginStorage{{Origin: site, LocalStorage: list}}}
	}
	base := st("theme", "dark", "old", "1")
	if _, err := Update(dir, "work", browser.State{}, base); err != nil {
		t.Fatal(err)
	}
	// Both start from base; one adds a and drops old, the other adds b.
	if _, err := Update(dir, "work", base, st("theme", "dark", "a", "1")); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(dir, "work", base, st("theme", "dark", "old", "1", "b", "2")); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir, "work")
	if err != nil || len(got.Origins) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	m := items(got.Origins[0].LocalStorage)
	if m["theme"] != "dark" || m["a"] != "1" || m["b"] != "2" || len(m) != 3 {
		t.Fatalf("merged storage: %v", m)
	}
}

// Updates from separate processes are serialised by a lock file next to the
// login, so none is lost.
func TestLockFile(t *testing.T) {
	p := t.TempDir() + "/x.lock"
	unlock := lockFile(p)
	done := make(chan struct{})
	go func() {
		lockFile(p)()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("a second lock did not wait")
	case <-time.After(200 * time.Millisecond):
	}
	unlock()
	<-done
}
