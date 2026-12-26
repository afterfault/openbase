// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"regexp"
	"strings"
	"testing"
)

// An iframe of the page's own site is part of the page: every view shows
// what is in it, and a report says what an action changed in it.
func TestRealSameSiteFrameIsPartOfThePage(t *testing.T) {
	b, site := realBrowser(t, map[string]string{
		"/":     `<title>Quiz</title><h1>Quiz</h1><iframe src="/quiz" width=500 height=300></iframe><button>Help</button>`,
		"/quiz": `<p>Question 1</p><button id=a>Seven</button><div role=status id=s></div><iframe src="/deep" width=300 height=100></iframe><script>a.onclick = () => { s.textContent = "Correct"; a.textContent = "Next"; }</script>`,
		"/deep": `<button>Deep button</button>`,
	})
	ctx := t.Context()
	if _, err := b.Navigate(ctx, "", site+"/", 0); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]SnapshotOptions{"full": {}, "compact": {Compact: true}, "find": {Compact: true, Find: "Seven|Deep"}} {
		s, _, err := b.Snapshot(ctx, "", o)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Seven", "Deep button"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s snapshot lacks %q:\n%s", name, want, s)
			}
		}
		if name == "compact" && strings.Index(s, "Deep button") > strings.Index(s, "Help") {
			t.Errorf("the frame's content is not in its place:\n%s", s)
		}
	}
	seq := b.Seq()
	if err := b.Click(ctx, "", Target{Selector: "#a"}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Changes(ctx, "", seq, 1500, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Correct") || !strings.Contains(got, `button "Next"`) {
		t.Errorf("the report misses what changed in the frame:\n%s", got)
	}
	// The ref the report gives works.
	ref := regexp.MustCompile(`button "Next".*\[ref=(e\d+)\]`).FindStringSubmatch(got)
	if ref == nil {
		t.Fatalf("no ref for the button in:\n%s", got)
	}
	if err := b.Click(ctx, "", Target{Ref: ref[1]}, ClickOptions{}); err != nil {
		t.Error(err)
	}
	if s, _, err := b.Snapshot(ctx, "", SnapshotOptions{Ref: ref[1]}); err != nil || !strings.Contains(s, "Next") {
		t.Errorf("snapshot of an element in the frame: %q, %v", s, err)
	}
}
