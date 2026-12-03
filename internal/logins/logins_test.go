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
