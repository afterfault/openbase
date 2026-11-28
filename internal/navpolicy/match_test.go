// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import "testing"

func TestURLPattern(t *testing.T) {
	p, err := ParseURLPattern(" *://mail.test/unsubscribe* ")
	if err != nil {
		t.Fatal(err)
	}
	if p.String() != "*://mail.test/unsubscribe*" || !p.Match("https://mail.test/unsubscribe?list=1") || p.Match("https://mail.test/inbox") || p.Match("not a url") {
		t.Fatal("match")
	}
	if _, err := ParseURLPattern("mail.test"); err == nil {
		t.Fatal("pattern without scheme accepted")
	}
}
