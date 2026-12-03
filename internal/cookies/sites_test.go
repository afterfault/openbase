// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package cookies

import (
	"testing"
	"time"
)

// Census counts per domain without decrypting: v20 is counted as
// unreadable, expired cookies are left out, and without domains it groups
// by site.
func TestCensus(t *testing.T) {
	future := time.Now().Add(48 * time.Hour)
	dir := profile(t, 24, []row{
		{host: ".example.com", name: "sid", value: "x", path: "/", expires: future},
		{host: "www.example.com", name: "p", value: "y", path: "/", expires: future},
		{host: ".example.com", name: "gone", value: "z", path: "/", expires: time.Now().Add(-time.Hour)},
		{host: "a.other.test", name: "o", value: "w", path: "/", expires: future},
	}, false)
	sites, err := Census(t.Context(), dir, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 || sites[0].Domain != "example.com" || sites[0].Cookies != 2 || sites[0].Unreadable != 0 {
		t.Fatalf("census for example.com: %+v", sites)
	}
	all, err := Census(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, s := range all {
		got[s.Domain] = s.Cookies
	}
	if got["example.com"] != 2 || got["other.test"] != 1 || len(got) != 2 {
		t.Fatalf("census by site: %v", got)
	}
	if Unreadable(append([]byte("v20"), make([]byte, 40)...)) == "" {
		t.Fatal("v20 is not reported as unreadable")
	}
}
