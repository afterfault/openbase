// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every file the agent itself writes into the profile is on the keep-list:
// a keep-list that forgets the agent's own files silently drops them from
// saved contexts. The source scan fails when a new writer into the profile
// appears without being added here.
func TestAgentProfileFilesAreKept(t *testing.T) {
	st := testState(t, "http://control.test")
	if err := st.preferences("en-US"); err != nil {
		t.Fatal(err)
	}
	if err := writeSessionCookies(st.profile, []cdpCookie{{Name: "s", Value: "v", Domain: "a.test", Path: "/"}}); err != nil {
		t.Fatal(err)
	}
	n := 0
	_ = filepath.WalkDir(st.profile, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(st.profile, p)
		rel = filepath.ToSlash(rel)
		n++
		if !keepProfile(rel) || skipProfile(rel, d) {
			t.Errorf("the agent writes %s into the profile but saved contexts leave it out", rel)
		}
		return nil
	})
	if n < 2 {
		t.Fatalf("only %d agent files found in the profile", n)
	}

	// Known writers into the profile: Preferences (via Default) and the
	// session cookie file.
	known := map[string]int{"cookies.go": 2, "state.go": 1}
	re := regexp.MustCompile(`filepath\.Join\((st\.)?profile\b`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(re.FindAll(b, -1)); got != known[f] {
			t.Errorf("%s joins the profile path %d times (want %d): add its files to this test and to the keep-list", f, got, known[f])
		}
	}
}
