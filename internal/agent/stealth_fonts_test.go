// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/xml"
	"os"
	"slices"
	"strings"
	"testing"
)

// The stealth font configuration hides a font name only when the font it
// falls back to is another font in another metric class: Chromium accepts
// fontconfig's answer when it has the very name asked for, or a name of
// the same metric class (Liberation Mono and Cousine for Courier New,
// Liberation Sans and Arimo for Arial). In the image, "monospace" answers
// with Liberation Mono and "Arial" with Liberation Sans.
func TestStealthFontsHideByName(t *testing.T) {
	data, err := os.ReadFile("../../images/browser/stealth-fonts.conf")
	if err != nil {
		t.Fatal(err)
	}
	var conf struct {
		XMLName xml.Name
		Items   []struct {
			XMLName xml.Name
			Text    string `xml:",chardata"`
			Test    struct {
				Name    string `xml:"name,attr"`
				Compare string `xml:"compare,attr"`
				Value   string `xml:"string"`
			} `xml:"test"`
			Edit struct {
				Name    string   `xml:"name,attr"`
				Mode    string   `xml:"mode,attr"`
				Binding string   `xml:"binding,attr"`
				Values  []string `xml:"string"`
			} `xml:"edit"`
		} `xml:",any"`
	}
	if err := xml.Unmarshal(data, &conf); err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{"monospace": "Liberation Mono", "Arial": "Liberation Sans"}
	class := func(family string) string {
		switch {
		case strings.Contains(family, "Liberation Mono"), strings.Contains(family, "Cousine"):
			return "mono"
		case strings.Contains(family, "Liberation Sans"), strings.Contains(family, "Arimo"):
			return "sans"
		case strings.Contains(family, "Liberation Serif"), strings.Contains(family, "Tinos"):
			return "serif"
		}
		return family
	}
	type rule struct{ name, fallback string }
	var rules []rule
	sawInclude := false
	for _, it := range conf.Items {
		switch it.XMLName.Local {
		case "match":
			if sawInclude {
				t.Errorf("rule for %q comes after the system configuration, whose aliases would see the name first", it.Test.Value)
			}
			e := it.Edit
			if it.Test.Name != "family" || it.Test.Compare != "contains" || e.Name != "family" ||
				e.Mode != "assign" || e.Binding != "strong" || len(e.Values) != 2 || e.Values[0] != "hidden-family" {
				t.Errorf("rule for %q: %+v %+v", it.Test.Value, it.Test, e)
				continue
			}
			rules = append(rules, rule{it.Test.Value, e.Values[1]})
		case "include":
			sawInclude = strings.TrimSpace(it.Text) == "/etc/fonts/fonts.conf"
		}
	}
	if !sawInclude {
		t.Error("the system configuration is not included last")
	}
	// The image's Linux font families (fc-list in the browser image), and
	// the names metric-compatible with them that a page may probe.
	for _, family := range []string{
		"Liberation Sans", "Liberation Serif", "Liberation Mono", "Liberation Sans Narrow",
		"Arimo", "Tinos", "Cousine", "Carlito", "Caladea",
		"DejaVu Sans", "DejaVu Serif", "DejaVu Sans Mono",
		"Noto Color Emoji", "Noto Sans CJK SC", "Noto Sans Mono CJK JP", "Noto Serif CJK KR",
	} {
		// fontconfig applies the first rule whose name the family contains;
		// the later rules no longer see it.
		i := slices.IndexFunc(rules, func(r rule) bool { return strings.Contains(family, r.name) })
		if i < 0 {
			t.Errorf("%q is not hidden", family)
			continue
		}
		answer, ok := answers[rules[i].fallback]
		switch {
		case !ok:
			t.Errorf("%q falls back to %q, whose answer this test does not know", family, rules[i].fallback)
		case answer == family || class(answer) == class(family):
			t.Errorf("%q falls back to %s, which Chromium takes as the font asked for", family, answer)
		}
	}
}
