// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
)

// oversizeAllows runs the streaming check over msg cut at the given offsets.
func oversizeAllows(t *testing.T, msg []byte, cuts ...int) bool {
	t.Helper()
	f, err := NewCDPFilter(nil)
	if err != nil {
		t.Fatal(err)
	}
	check := f.Oversize()
	prev := 0
	for _, c := range cuts {
		if !check(msg[prev:c]) {
			return false
		}
		prev = c
	}
	return check(msg[prev:]) && check(nil)
}

// referenceAllows is the slow answer: encoding/json validates the message and
// decodes every string token, duplicate keys included.
func referenceAllows(msg []byte) bool {
	if !json.Valid(msg) || !utf8.Valid(msg) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(msg))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		if s, ok := tok.(string); ok && namesPage(s) {
			return false
		}
	}
}

func namesPage(s string) bool {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 'a' - 'A')
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		default:
			b.WriteByte(0)
		}
	}
	return strings.Contains(b.String(), "chrome:") || strings.Contains(b.String(), "chrome-untrusted:")
}

// escapedForms spells s with each character in turn written as a JSON
// escape (lower- and upper-case hex, upper-case letter), plus mixed case and
// escaped tabs and newlines between characters.
func escapedForms(s string) []string {
	forms := []string{s, strings.ToUpper(s)}
	for i := range len(s) {
		c := s[i]
		forms = append(forms,
			s[:i]+fmt.Sprintf("\\u%04x", c)+s[i+1:],
			s[:i]+fmt.Sprintf("\\u%04X", c)+s[i+1:],
			s[:i]+"\\t\\n\\r"+s[i:],
			s[:i]+"\\u0009"+s[i:])
		if c >= 'a' && c <= 'z' {
			forms = append(forms, s[:i]+fmt.Sprintf("\\u%04X", c-'a'+'A')+s[i+1:], s[:i]+strings.ToUpper(s[i:i+1])+s[i+1:])
		}
	}
	all := ""
	for i := range len(s) {
		all += fmt.Sprintf("\\u%04x", s[i])
	}
	return append(forms, all)
}

func TestOversizeRefusesPages(t *testing.T) {
	var msgs []string
	for _, scheme := range []string{"chrome:", "chrome-untrusted:"} {
		for _, form := range escapedForms(scheme) {
			url := form + "//version"
			msgs = append(msgs,
				`{"id":1,"method":"Target.createTarget","params":{"url":"`+url+`"}}`,
				`{"id":2,"method":"Runtime.evaluate","params":{"padding":"`+strings.Repeat("p", 300)+`","nested":{"a":[1,{"b":[null,"`+url+`"]}]}}}`,
				`{"id":3,"params":{"`+url+`":true}}`,
				`{"id":4,"params":{"url":"view-source:`+url+`"}}`)
		}
	}
	for _, m := range msgs {
		msg := []byte(m)
		if !json.Valid(msg) {
			t.Fatalf("fixture is not JSON: %s", m)
		}
		if referenceAllows(msg) {
			t.Fatalf("reference allows %s", m)
		}
		if oversizeAllows(t, msg) {
			t.Errorf("allowed whole: %s", m)
		}
		for i := 1; i < len(msg); i++ {
			if oversizeAllows(t, msg, i) {
				t.Errorf("allowed when cut at %d: %s", i, m)
			}
		}
		one := make([]int, 0, len(msg))
		for i := 1; i < len(msg); i++ {
			one = append(one, i)
		}
		if oversizeAllows(t, msg, one...) {
			t.Errorf("allowed byte by byte: %s", m)
		}
	}
}

func TestOversizeTable(t *testing.T) {
	deep := strings.Repeat("[", maxOversizeDepth) + strings.Repeat("]", maxOversizeDepth)
	for msg, want := range map[string]bool{
		`{"id":1,"method":"Browser.getVersion","params":{"padding":"pppp"}}`: true,
		`{"x":"chrome is a browser","y":"chrome-extension://abc/x"}`:         true,
		`{"s":"chrome\u00e9:","t":"chrom\ud83d\ude00e:"}`:                    true,
		`["chrom","e:"]`: true,
		`{"a":-0.5e+10,"b":[true,false,null,0,12,1E2,"\/\"\\"]}`: true,
		" \r\n\t{}\n ":            true,
		"7":                       true,
		deep:                      true,
		"[" + deep + "]":          false,
		`{"url":"\\chrome:"}`:     false,
		`{"url":"chr\bome:"}`:     true,
		`{"url":"chr\u0000ome:"}`: true,
		`{} {}`:                   false,
		`{"a":1}x`:                false,
		`{"a":1`:                  false,
		`{"a":}`:                  false,
		`{"a" 1}`:                 false,
		`{a:1}`:                   false,
		`[1,]`:                    false,
		`{"a":1,}`:                false,
		`[01]`:                    false,
		`[1.]`:                    false,
		`[-]`:                     false,
		`[1e]`:                    false,
		`[tru]`:                   false,
		`["\x"]`:                  false,
		`["\u12g4"]`:              false,
		"[\"a\tb\"]":              false,
		"[\"\xff\"]":              false,
		"[\"\xe2\x82\"]":          false,
		"[\"\xed\xa0\x80\"]":      false,
		"[1]\xff":                 false,
		"":                        false,
		"   ":                     false,
	} {
		b := []byte(msg)
		if ref := referenceAllows(b); ref != want {
			t.Fatalf("reference says %v for %.80q", ref, msg)
		}
		if got := oversizeAllows(t, b); got != want {
			t.Errorf("%.80q: %v, want %v", msg, got, want)
		}
		for i := 1; i < len(b) && len(b) < 200; i++ {
			if got := oversizeAllows(t, b, i); got != want {
				t.Errorf("%.80q cut at %d: %v, want %v", msg, i, got, want)
			}
		}
	}
}

func TestOversizeStrictSessions(t *testing.T) {
	strict, err := NewCDPFilter(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedURLs: []string{"https://a.test/x*"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if strict.Oversize() != nil {
		t.Fatal("a session with URL rules must refuse messages it cannot parse")
	}
}

func FuzzOversize(f *testing.F) {
	for _, s := range []string{
		`{"id":1,"method":"Target.createTarget","params":{"url":"\u0063hrome://version"}}`,
		`{"a":[1,2.5e3,-0,true,null,"x\ud83d\ude00"]}`,
		`["CHROME-UNTRUSTED:","chrome-extension:"]`,
		`{"a":"c\thr\nome:"}`,
		`[1.]`, `{"a" 1}`, "[\"\xff\"]",
	} {
		f.Add([]byte(s), uint16(3), uint16(9))
	}
	f.Fuzz(func(t *testing.T, msg []byte, c1, c2 uint16) {
		cuts := []int{int(c1) % (len(msg) + 1), int(c2) % (len(msg) + 1)}
		if cuts[0] > cuts[1] {
			cuts[0], cuts[1] = cuts[1], cuts[0]
		}
		want := referenceAllows(msg)
		if got := oversizeAllows(t, msg, cuts...); got != want {
			t.Fatalf("%q cut at %v: %v, reference %v", msg, cuts, got, want)
		}
	})
}
