// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"sort"
	"strings"
	"unicode"
)

// A selector that matches nothing usually still says what the agent was
// after: the text in quotes, the words in an id or class, the role it named.
// closest reads those words and finds the elements on the page whose
// accessible role and name share them, so the error can offer refs to use
// instead of sending the agent off to take a snapshot.

// maxClosest bounds the elements a miss suggests.
const maxClosest = 3

// selectorNoise are words of selector syntax and common attribute names:
// they say how to find an element, not which one.
var selectorNoise = map[string]bool{
	"has": true, "text": true, "visible": true, "nth": true, "child": true, "first": true, "last": true,
	"of": true, "type": true, "not": true, "is": true, "where": true, "role": true, "name": true,
	"exact": true, "xpath": true, "contains": true, "normalize": true, "space": true, "data": true,
	"testid": true, "test": true, "id": true, "aria": true, "label": true, "class": true, "div": true,
	"span": true, "li": true, "ul": true, "ol": true, "css": true, "href": true, "value": true,
	"placeholder": true, "include": true, "hidden": true, "true": true, "false": true, "el": true,
	"qa": true, "cy": true, "js": true, "container": true, "wrapper": true, "inner": true, "outer": true,
	"item": true, "section": true, "body": true, "html": true, "svg": true, "path": true, "td": true,
	"tr": true, "th": true, "tbody": true, "the": true, "an": true, "and": true, "to": true,
	"for": true, "or": true, "with": true,
}

// roleWords are words of a selector that name the kind of element wanted,
// as the accessibility roles that kind has.
var roleWords = map[string][]string{
	"button": {"button"}, "btn": {"button"}, "a": {"link"}, "link": {"link"},
	"input":   {"textbox", "searchbox", "combobox", "checkbox", "radio", "spinbutton"},
	"textbox": {"textbox"}, "field": {"textbox", "searchbox", "combobox"}, "textarea": {"textbox"},
	"search": {"searchbox", "search"}, "searchbox": {"searchbox"},
	"select": {"combobox", "listbox"}, "dropdown": {"combobox", "listbox", "button"}, "combobox": {"combobox"},
	"checkbox": {"checkbox"}, "radio": {"radio"}, "img": {"image", "img"}, "image": {"image", "img"},
	"h1": {"heading"}, "h2": {"heading"}, "h3": {"heading"}, "h4": {"heading"}, "h5": {"heading"},
	"h6": {"heading"}, "heading": {"heading"}, "nav": {"navigation"}, "navigation": {"navigation"},
	"tab": {"tab"}, "menu": {"menu", "menuitem"}, "menuitem": {"menuitem"}, "option": {"option"},
	"dialog": {"dialog"}, "modal": {"dialog"}, "form": {"form"}, "table": {"table"}, "row": {"row"},
	"cell": {"cell", "gridcell"}, "switch": {"switch"}, "slider": {"slider"},
}

// skipRoles are roles that are never worth suggesting.
var skipRoles = map[string]bool{"RootWebArea": true, "generic": true, "none": true, "LineBreak": true, "WebArea": true}

// words splits s into lowercase words, breaking camelCase and anything
// that is not a letter or digit.
func words(s string) []string {
	var b strings.Builder
	prev := rune(0)
	for _, r := range s {
		if unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)) {
			b.WriteRune(' ')
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(' ')
		}
		prev = r
	}
	return strings.Fields(b.String())
}

// selectorWords returns the words of a selector that describe the element
// it wants (quoted text, ids, classes, attribute values) and the roles its
// tag or role names point at.
func selectorWords(sel string) (want []string, roles map[string]bool) {
	roles = map[string]bool{}
	seen := map[string]bool{}
	keep := func(w string, quoted bool) {
		if len([]rune(w)) < 2 || seen[w] || (!quoted && selectorNoise[w]) || (quoted && (w == "the" || w == "an")) {
			return
		}
		seen[w] = true
		want = append(want, w)
	}
	// Quoted text is what the agent read on the page: every word counts.
	var structure strings.Builder
	for i := 0; i < len(sel); i++ {
		q := sel[i]
		if q != '"' && q != '\'' {
			structure.WriteByte(q)
			continue
		}
		end := strings.IndexByte(sel[i+1:], q)
		if end < 0 {
			structure.WriteString(sel[i+1:])
			break
		}
		for _, w := range words(sel[i+1 : i+1+end]) {
			keep(w, true)
		}
		structure.WriteByte(' ')
		i += end + 1
	}
	for _, w := range words(structure.String()) {
		if rs, ok := roleWords[w]; ok {
			for _, r := range rs {
				roles[r] = true
			}
			continue
		}
		if len(w) > 1 && w[0] == 'h' && w[1] >= '1' && w[1] <= '6' {
			continue
		}
		keep(w, false)
	}
	return want, roles
}

// closeMatch is one element a miss suggests.
type closeMatch struct {
	backend    int64
	role, name string
	score      float64
}

func (m closeMatch) String() string {
	return refMeta{role: m.role, name: m.name}.String() + " [ref=" + Ref(m.backend) + "]"
}

// closestNodes ranks a tree's named nodes by how many of the selector's
// words their name shares, and returns at most n. A node must share at
// least half of the words, so a long selector does not suggest an element
// that happens to share one common word.
func closestNodes(t *axTree, sel string, n int) []closeMatch {
	want, roles := selectorWords(sel)
	if len(want) == 0 {
		return nil
	}
	var out []closeMatch
	shown := map[[2]string]bool{}
	for _, node := range t.order {
		if node.Ignored || node.Backend == 0 {
			continue
		}
		role := node.Role.str()
		name := strings.TrimSpace(node.Name.str())
		if name == "" || skipRoles[role] || role == "StaticText" || role == "InlineTextBox" {
			continue
		}
		if r := []rune(name); len(r) > 200 {
			name = string(r[:200])
		}
		nw := words(name)
		set := make(map[string]bool, len(nw))
		for _, w := range nw {
			set[w] = true
		}
		joined := strings.Join(nw, "")
		matched, score := 0, 0.0
		for _, w := range want {
			switch {
			case set[w]:
				matched++
				score += 2
			case len(w) >= 3 && partial(w, nw, joined):
				matched++
				score++
			}
		}
		if matched == 0 || matched*2 < len(want) {
			continue
		}
		if roles[role] {
			score++
		}
		if interactiveRoles[role] {
			score += 0.5
		}
		// Of two equal matches, the one whose name has fewer extra words is
		// closer.
		score -= float64(len(nw)) / 100
		k := [2]string{role, name}
		if shown[k] {
			continue
		}
		shown[k] = true
		out = append(out, closeMatch{backend: node.Backend, role: role, name: strings.TrimSpace(node.Name.str()), score: score})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	// Keep only matches near the best one: a weak match next to a strong one
	// is more likely a wrong click than a help.
	for i, m := range out {
		if m.score < out[0].score*0.6 {
			out = out[:i]
			break
		}
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// partial reports whether w is part of the name without being one of its
// words: "signin" in "Sign in", or the start of a longer word, as "addr" is
// of "Address". A name word that only starts w ("sign" of "signin") does not
// count: "Sign up" is not close to #signin.
func partial(w string, nameWords []string, joined string) bool {
	if strings.Contains(joined, w) {
		return true
	}
	for _, nw := range nameWords {
		if len(nw) > len(w) && strings.HasPrefix(nw, w) {
			return true
		}
	}
	return false
}

// closest finds the elements on a tab nearest to what a selector that
// matched nothing asked for, and remembers their refs so the agent can use
// them in its next call.
func (b *Browser) closest(tree *axTree, tab *Tab, sel string) []string {
	matches := closestNodes(tree, sel, maxClosest)
	if len(matches) == 0 {
		return nil
	}
	all := treeRefs(tree)
	refs := make(map[int64]refMeta, len(matches))
	out := make([]string, len(matches))
	for i, m := range matches {
		refs[m.backend] = all[m.backend]
		out[i] = m.String()
	}
	b.remember(tab, refs)
	return out
}
