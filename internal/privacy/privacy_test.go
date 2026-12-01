// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package privacy

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"time"
)

func TestLevels(t *testing.T) {
	for in, want := range map[string]Level{"": Standard, "standard": Standard, "strict": Strict} {
		if got, err := Parse(in); err != nil || got != want {
			t.Errorf("Parse(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"off", "none", "Strict", " strict"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) accepted", in)
		}
	}
	if Effective(Strict, Standard) != Strict || Effective(Standard, Strict) != Strict || Effective(Standard, Standard) != Standard {
		t.Fatal("a session must not lower its project's setting")
	}
}

func white(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range m.Pix {
		m.Pix[i] = 0xff
	}
	return m
}

func encode(t *testing.T, m image.Image, format string) []byte {
	t.Helper()
	var b bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&b, m)
	} else {
		err = jpeg.Encode(&b, m, &jpeg.Options{Quality: 95})
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func grey(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	near := func(v uint32) bool { return v>>8 > 0x60 && v>>8 < 0xa0 }
	return near(r) && near(g) && near(b)
}

func TestMaskPaintsOnlyTheFields(t *testing.T) {
	for _, format := range []string{"png", "jpeg"} {
		t.Run(format, func(t *testing.T) {
			// A 200-pixel-wide image of a 100 CSS pixel viewport (device
			// scale 2): the field at CSS (10,10) 30x5 covers pixels
			// (20,20)-(80,30).
			out, err := Mask(encode(t, white(200, 100), format), 100, []Box{{10, 10, 30, 5}})
			if err != nil {
				t.Fatal(err)
			}
			m, got, err := image.Decode(bytes.NewReader(out))
			if err != nil || got != format {
				t.Fatalf("decoded %q, %v", got, err)
			}
			for _, p := range []image.Point{{20, 20}, {50, 25}, {79, 29}, {18, 18}, {82, 32}} {
				if !grey(m.At(p.X, p.Y)) {
					t.Errorf("field pixel %v not masked: %v", p, m.At(p.X, p.Y))
				}
			}
			for _, p := range []image.Point{{0, 0}, {10, 25}, {90, 25}, {50, 40}, {199, 99}} {
				if grey(m.At(p.X, p.Y)) {
					t.Errorf("pixel %v outside the field was painted", p)
				}
			}
		})
	}
}

func TestMaskEdgeCases(t *testing.T) {
	img := encode(t, white(40, 40), "png")
	if out, err := Mask(img, 40, nil); err != nil || !bytes.Equal(out, img) {
		t.Fatal("no boxes must return the image unchanged")
	}
	if out, err := Mask(img, 40, []Box{{500, 500, 10, 10}}); err != nil || !bytes.Equal(out, img) {
		t.Fatal("a box off the image must return it unchanged")
	}
	if _, err := Mask(img, 0, []Box{{0, 0, 1, 1}}); err == nil {
		t.Fatal("a zero view width must fail, not guess")
	}
	if _, err := Mask([]byte("not an image"), 40, []Box{{0, 0, 1, 1}}); err == nil {
		t.Fatal("an undecodable image must fail")
	}
	out, err := Mask(img, 40, []Box{everything})
	if err != nil {
		t.Fatal(err)
	}
	m, _, _ := image.Decode(bytes.NewReader(out))
	for _, p := range []image.Point{{0, 0}, {39, 39}, {20, 20}} {
		if !grey(m.At(p.X, p.Y)) {
			t.Fatalf("covering box left %v", p)
		}
	}
}

func TestFieldReports(t *testing.T) {
	f, err := ParseFields(`{"w":100,"h":50,"x":0,"y":300,"t":1,"over":false,"c":true,"r":[[1,2,3,4]]}`)
	if err != nil || len(f.R) != 1 {
		t.Fatal(f, err)
	}
	if b := f.Boxes(5, -2); b[0] != (Box{6, 0, 3, 4}) {
		t.Fatal(b)
	}
	for _, bad := range []string{"", "{}", `{"w":0,"h":1}`, "[1]", strings.Repeat(" ", 2<<20)} {
		if _, err := ParseFields(bad); err == nil {
			t.Errorf("ParseFields(%.20q) accepted", bad)
		}
	}
	if b := (Fields{W: 1, H: 1, Over: true, C: true}).Boxes(0, 0); len(b) != 1 || b[0] != everything {
		t.Fatal("a capped report must cover everything")
	}
	if b := (Fields{W: 1, H: 1, R: [][4]float64{{1, 2, 3, 4}}}).Boxes(0, 0); len(b) != 1 || b[0] != everything {
		t.Fatal("a report with no scan of the closed shadow roots must cover everything")
	}
	// A field that scrolled from y=100 to y=10 between two reports is
	// covered along the way.
	before := Fields{W: 100, H: 100, C: true, R: [][4]float64{{0, 100, 50, 10}}}
	after := Fields{W: 100, H: 100, C: true, R: [][4]float64{{0, 10, 50, 10}}}
	got := Between(before, after)
	span := got[len(got)-1]
	if span != (Box{0, 10, 50, 100}) {
		t.Fatalf("span %v", span)
	}
}

// A frame next to a report with no scan of the closed shadow roots (a new
// document) is masked with the scanned report on its other side; with
// neither, it is covered whole.
func TestPickPrefersScannedReports(t *testing.T) {
	reports := []Fields{
		{T: 1, W: 9, H: 9, R: [][4]float64{{1, 1, 1, 1}}},
		{T: 3, W: 9, H: 9, R: [][4]float64{{2, 2, 2, 2}}},
		{T: 5, W: 9, H: 9, C: true, R: [][4]float64{{3, 3, 3, 3}}},
	}
	before, next, scanned := Pick(reports, 2, 2)
	if before.T != 1 || next.T != 3 || scanned.T != 5 {
		t.Fatal(before, next, scanned)
	}
	if b := Between(*before, *scanned); len(b) != 3 || b[0] != (Box{1, 1, 1, 1}) || b[1] != (Box{3, 3, 3, 3}) {
		t.Fatalf("between %v", b)
	}
	if b := Between(*before, *next); len(b) != 1 || b[0] != everything {
		t.Fatalf("two reports with no scan must cover everything: %v", b)
	}
	if _, _, s := Pick(reports, 6, 6); s != nil {
		t.Fatal("a report from before the frame was picked as after it")
	}
}

func TestFieldsScriptIsOneExpression(t *testing.T) {
	for _, all := range []bool{true, false} {
		s := FieldsScript(all)
		if !strings.HasPrefix(s, "(()=>{") || !strings.HasSuffix(s, "})()") || strings.Count(s, "(") != strings.Count(s, ")") {
			t.Fatal(s)
		}
	}
}

// The page of review-51-repro/shadow: one input in an open shadow root, one
// in a closed root, one in a closed root a custom element attached, one in
// an open root nested in a closed one, and an editable region and a button
// in a closed root, as DOMSnapshot.captureSnapshot reports them.
func TestClosedFields(t *testing.T) {
	// strings: 0 "#document" 1 "HTML" 2 "BODY" 3 "DIV" 4 "#document-fragment"
	// 5 "INPUT" 6 "open" 7 "closed" 8 "MY-CARD" 9 "SPAN" 10 "contenteditable"
	// 11 "" 12 "BUTTON"
	snap := `{"strings":["#document","HTML","BODY","DIV","#document-fragment","INPUT","open","closed","MY-CARD","SPAN","contenteditable","","BUTTON"],
	"documents":[{"nodes":{
	  "parentIndex":   [-1, 0, 1, 2, 3, 4, 2, 6, 7, 2, 9, 10, 10, 12, 13, 10, 10, 2],
	  "nodeName":      [ 0, 1, 2, 3, 4, 5, 3, 4, 5, 8, 4, 5,  3,  4,  5,  9, 12, 5],
	  "backendNodeId": [ 1, 2, 3, 4, 5, 6, 7, 8, 9,10,11,12, 13, 14, 15, 16, 17, 18],
	  "attributes":    [[],[],[],[],[],[],[],[],[],[],[],[], [], [], [], [10,11], [], []],
	  "shadowRootType":{"index":[4,5,7,8,10,11,13,14,15,16],"value":[6,6,7,7,7,7,6,6,7,7]}
	}},{"nodes":{"parentIndex":[-1,0],"nodeName":[0,5],"backendNodeId":[90,91],"shadowRootType":{"index":[1],"value":[7]}}}]}`
	ids, over, err := ClosedFields([]byte(snap))
	if err != nil || over {
		t.Fatal(ids, over, err)
	}
	// 9: the closed div's input; 12: the custom element's; 15: the input in
	// the open root inside it; 16: the editable span. Not 17 (a button), not 6 (an open root, which
	// FieldsScript walks itself), not 18 (outside any root), not 91 (a
	// child frame's document: frames are masked whole).
	if fmt.Sprint(ids) != "[9 12 15 16]" {
		t.Fatalf("closed fields %v", ids)
	}
	for _, bad := range []string{"", "{}", `{"documents":[]}`, "[1]"} {
		if _, _, err := ClosedFields([]byte(bad)); err == nil {
			t.Errorf("ClosedFields(%q) accepted", bad)
		}
	}
	// Indexes out of range are ignored, not trusted.
	if ids, _, err := ClosedFields([]byte(`{"strings":["closed","INPUT"],"documents":[{"nodes":{"parentIndex":[-1,0,7],"nodeName":[1,1,99],"backendNodeId":[1],"shadowRootType":{"index":[0,1,40,-3],"value":[0,0,0,0]}}}]}`)); err != nil || fmt.Sprint(ids) != "[1]" {
		t.Fatal(ids, err)
	}
	// More fields than a scan hands over cover the whole page.
	var many strings.Builder
	n := maxClosedFields + 1
	many.WriteString(`{"strings":["closed","INPUT"],"documents":[{"nodes":{"parentIndex":[`)
	for i := range n {
		many.WriteString(map[bool]string{true: "", false: ","}[i == 0] + fmt.Sprint(i-1))
	}
	many.WriteString(`],"nodeName":[`)
	for i := range n {
		many.WriteString(map[bool]string{true: "", false: ","}[i == 0] + "1")
	}
	many.WriteString(`],"backendNodeId":[`)
	for i := range n {
		many.WriteString(map[bool]string{true: "", false: ","}[i == 0] + fmt.Sprint(i+1))
	}
	many.WriteString(`],"shadowRootType":{"index":[0],"value":[0]}}}]}`)
	if ids, over, err := ClosedFields([]byte(many.String())); err != nil || !over || len(ids) != maxClosedFields {
		t.Fatal(len(ids), over, err)
	}
}

func TestScannerPaces(t *testing.T) {
	var s Scanner
	t0 := time.Unix(1000, 0)
	scanned, fresh := Fields{C: true}, Fields{}
	if !s.Start(t0, fresh) {
		t.Fatal("a new document must be scanned at once")
	}
	if s.Start(t0, fresh) {
		t.Fatal("two scans at once")
	}
	s.Done(t0, t0.Add(10*time.Millisecond))
	if s.Start(t0.Add(100*time.Millisecond), scanned) {
		t.Fatal("scanned again before the pause")
	}
	if !s.Start(t0.Add(100*time.Millisecond), fresh) {
		t.Fatal("a document with no scan (a navigation) must not wait")
	}
	s.Done(t0.Add(100*time.Millisecond), t0.Add(2100*time.Millisecond)) // a 2 s scan
	if s.Start(t0.Add(5*time.Second), scanned) {
		t.Fatal("a slow scan must slow the next")
	}
	if !s.Start(t0.Add(12100*time.Millisecond+time.Millisecond), scanned) {
		t.Fatal("the pause is capped at ten seconds")
	}
}
