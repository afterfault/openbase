// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"image/jpeg"
	"testing"
	"time"
)

// A still scaled down for a wide page shows what the page is scrolled to,
// not its top.
func TestLiveStillOfAScrolledPage(t *testing.T) {
	b, base := realBrowserArgs(t, map[string]string{"/": `<body style="margin:0"><div style="height:3000px;background:#f00"></div><div style="height:3000px;background:#00f"></div>`}, "--window-size=1600,900")
	if _, err := b.Navigate(t.Context(), "", base+"/", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Evaluate(t.Context(), "", "scrollTo(0, 4000)"); err != nil {
		t.Fatal(err)
	}
	for name, still := range map[string]func() ([]byte, FrameInfo, error){
		"still": func() ([]byte, FrameInfo, error) { return b.Still(t.Context(), "", 800) },
		"sharp": func() ([]byte, FrameInfo, error) { return b.SharpStill(t.Context(), "", 2560) },
	} {
		img, info, err := still()
		if err != nil {
			t.Fatal(err)
		}
		m, err := jpeg.Decode(bytes.NewReader(img))
		if err != nil {
			t.Fatal(err)
		}
		r, _, bl, _ := m.At(m.Bounds().Dx()/2, m.Bounds().Dy()/2).RGBA()
		if bl < 0xf000 || r > 0x1000 {
			t.Errorf("%s: %v of a %.0f wide page shows its top", name, m.Bounds(), info.DeviceWidth)
		}
	}
}
