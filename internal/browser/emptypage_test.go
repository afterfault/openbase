// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"strings"
	"testing"
	"time"
)

// A page that its scripts draw after it loads is reported once it is drawn,
// not as empty.
func TestRealReportWaitsForDrawnPage(t *testing.T) {
	b, site := realBrowser(t, map[string]string{
		"/":      `<title>App</title><div id=root></div><script>setTimeout(() => { root.innerHTML = "<button>Search</button>"; }, 1200)</script>`,
		"/blank": `<title>Blank</title>`,
	})
	ctx := t.Context()
	open := func(path string) (string, time.Duration) {
		t.Helper()
		seq := b.Seq()
		if _, err := b.Navigate(ctx, "", site+path, 0); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		out, err := b.Changes(ctx, "", seq, 1500, true)
		if err != nil {
			t.Fatal(err)
		}
		return out, time.Since(at)
	}
	if got, _ := open("/"); !strings.Contains(got, "button Search") {
		t.Errorf("the report on a page drawn late: %s", got)
	}
	// A page that stays empty does not hold the call for long.
	if got, took := open("/blank"); !strings.Contains(got, "0 elements") || took > 15*time.Second {
		t.Errorf("a blank page: %s after %s", got, took)
	}
}
