// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/browser"
)

// refTable numbers the elements a tab's snapshots showed @e1, @e2... in the
// order they first appeared, so a ref keeps its number across snapshots of
// one page. A navigation starts a new table: refs from before it are stale.
type refTable struct {
	navs int // the tab's navigation count when the table started
	seq  map[int]int64
	num  map[int64]int
	next int
	// cseq, cnum and cnext number the @c refs (snapshot -C) the same way.
	cseq  map[int]int64
	cnum  map[int64]int
	cnext int
}

func newRefTable(navs int) *refTable {
	return &refTable{navs: navs, seq: map[int]int64{}, num: map[int64]int{}, cseq: map[int]int64{}, cnum: map[int64]int{}}
}

// table returns a tab's current ref table, starting a new one after a
// navigation.
func (s *session) table(tab string) *refTable {
	navs := s.b.Navs(tab)
	t := s.refs[tab]
	if t == nil || t.navs != navs {
		t = newRefTable(navs)
		s.refs[tab] = t
	}
	return t
}

func (t *refTable) label(backend int64) string {
	n, ok := t.num[backend]
	if !ok {
		t.next++
		n = t.next
		t.num[backend], t.seq[n] = n, backend
	}
	return "@e" + strconv.Itoa(n)
}

// cursorLabel numbers an element snapshot -C found: @c1, @c2...
func (t *refTable) cursorLabel(backend int64) string {
	n, ok := t.cnum[backend]
	if !ok {
		t.cnext++
		n = t.cnext
		t.cnum[backend], t.cseq[n] = n, backend
	}
	return "@c" + strconv.Itoa(n)
}

var snapshotRef = regexp.MustCompile(`\[ref=e(\d+)\]`)

// compactRef is how the compact view (snapshot -c) starts an element's line.
// Page text never starts one: it is quoted, or follows a role or a #.
var compactRef = regexp.MustCompile(`^\[e(\d+)\] `)

// rewrite turns a snapshot's [ref=e123] marks, and the compact view's [e123],
// into @eN refs at the start of each line, and returns the refs it shows (backend node ID to @eN).
func (t *refTable) rewrite(text string) (string, map[int64]string) {
	shown := map[int64]string{}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if m := compactRef.FindStringSubmatch(line); m != nil {
			backend, _ := strconv.ParseInt(m[1], 10, 64)
			ref := t.label(backend)
			shown[backend] = ref
			lines[i] = ref + " " + line[len(m[0]):]
			continue
		}
		m := snapshotRef.FindAllStringSubmatchIndex(line, -1)
		if len(m) == 0 {
			continue
		}
		if len(m) > 1 {
			lines[i] = snapshotRef.ReplaceAllStringFunc(line, func(s string) string {
				backend, _ := strconv.ParseInt(s[len("[ref=e"):len(s)-1], 10, 64)
				ref := t.label(backend)
				shown[backend] = ref
				return "[" + ref + "]"
			})
			continue
		}
		backend, _ := strconv.ParseInt(line[m[0][2]:m[0][3]], 10, 64)
		ref := t.label(backend)
		shown[backend] = ref
		rest := strings.TrimRight(line[:m[0][0]], " ") + line[m[0][1]:]
		body := strings.TrimLeft(rest, " ")
		indent := rest[:len(rest)-len(body)]
		lines[i] = indent + ref + " " + strings.TrimPrefix(body, "- ")
	}
	return strings.Join(lines, "\n"), shown
}

var backendRef = regexp.MustCompile(`(^|[^@\w])e(\d+)\b`)

// named rewrites the backend refs (e123) a message names as @eN.
func (t *refTable) named(msg string) string {
	return backendRef.ReplaceAllStringFunc(msg, func(s string) string {
		i := strings.LastIndex(s, "e")
		backend, err := strconv.ParseInt(s[i+1:], 10, 64)
		if err != nil {
			return s
		}
		if n, ok := t.num[backend]; ok {
			return s[:i] + "@e" + strconv.Itoa(n)
		}
		return s
	})
}

// target reads an element argument: @eN from a snapshot, or a CSS or
// Playwright-style selector.
func (s *session) target(arg string) (browser.Target, error) {
	if !strings.HasPrefix(arg, "@") {
		if arg == "" {
			return browser.Target{}, fmt.Errorf("give an element: @eN from `openbase b snapshot`, or a CSS selector")
		}
		return browser.Target{Selector: arg}, nil
	}
	if strings.HasPrefix(arg, "@c") {
		return s.cursorTarget(arg)
	}
	if !strings.HasPrefix(arg, "@e") {
		return browser.Target{}, fmt.Errorf("%s: refs are @eN and @cN; take them from `openbase b snapshot -i`, or pass a CSS selector", arg)
	}
	n, err := strconv.Atoi(arg[2:])
	if err != nil || n <= 0 {
		return browser.Target{}, fmt.Errorf("%s is not a ref: refs look like @e3 and come from `openbase b snapshot`", arg)
	}
	_, active := s.b.Tabs()
	if last := s.refs[s.lastSnap]; s.lastSnap != active && last != nil && last.seq[n] != 0 && last.navs == s.b.Navs(s.lastSnap) {
		id := s.lastSnap
		return browser.Target{}, fmt.Errorf("%s is a ref from tab %s, where the latest snapshot was taken; switch with `openbase b tab %s`, or run `openbase b snapshot` for this tab's refs", arg, tabNumber(id), tabNumber(id))
	}
	t := s.refs[active]
	if t == nil || t.seq[n] == 0 {
		for id, other := range s.refs {
			if id != active && other.seq[n] != 0 {
				return browser.Target{}, fmt.Errorf("%s is a ref from tab %s; switch with `openbase b tab %s`, or run `openbase b snapshot` for this tab's refs", arg, tabNumber(id), tabNumber(id))
			}
		}
		return browser.Target{}, fmt.Errorf("%s is not a ref on this page: run `openbase b snapshot` (or snapshot -i) first and use the refs it prints", arg)
	}
	if t.navs != s.b.Navs(active) {
		return browser.Target{}, fmt.Errorf("%s is stale: the page navigated after the snapshot that gave it; run `openbase b snapshot` for fresh refs", arg)
	}
	return browser.Target{Ref: browser.Ref(t.seq[n])}, nil
}

// cursorTarget reads an @cN ref from snapshot -C.
func (s *session) cursorTarget(arg string) (browser.Target, error) {
	n, err := strconv.Atoi(arg[2:])
	if err != nil || n <= 0 {
		return browser.Target{}, fmt.Errorf("%s is not a ref: @c refs look like @c3 and come from `openbase b snapshot -C`", arg)
	}
	_, active := s.b.Tabs()
	t := s.refs[active]
	if t == nil || t.cseq[n] == 0 {
		return browser.Target{}, fmt.Errorf("%s is not a ref on this page: run `openbase b snapshot -C` (or -i) first and use the @c refs it prints", arg)
	}
	if t.navs != s.b.Navs(active) {
		return browser.Target{}, fmt.Errorf("%s is stale: the page navigated after the snapshot that gave it; run `openbase b snapshot -C` for fresh refs", arg)
	}
	return browser.Target{Ref: browser.Ref(t.cseq[n])}, nil
}

// tabNumber is a tab's number as the commands show it (t3 is 3).
func tabNumber(id string) string { return strings.TrimPrefix(id, "t") }
