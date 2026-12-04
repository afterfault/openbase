// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

const cw, ch = contract.CameraWidth, contract.CameraHeight

func solid(w, h int, c color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	return img
}

// yuvAt is a frame's Y, U and V at a pixel.
func yuvAt(f []byte, x, y int) [3]int {
	c := (y/2)*(cw/2) + x/2
	return [3]int{int(f[y*cw+x]), int(f[cw*ch+c]), int(f[cw*ch*5/4+c])}
}

func near(t *testing.T, what string, got, want [3]int, tol int) {
	t.Helper()
	for i := range 3 {
		if d := got[i] - want[i]; d > tol || d < -tol {
			t.Fatalf("%s: YUV %v, want %v (±%d)", what, got, want, tol)
		}
	}
}

// Limited-range BT.601 of pure red, green and blue, and black.
var red, green, blue, black = [3]int{81, 90, 240}, [3]int{145, 54, 34}, [3]int{41, 240, 110}, [3]int{16, 128, 128}

func encode(t *testing.T, img image.Image, format string) []byte {
	t.Helper()
	var b bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, &jpeg.Options{Quality: 95})
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestCameraPictures(t *testing.T) {
	// A 4:3 PNG is centred between black bars.
	frames, shown, err := decodeCamera(encode(t, solid(640, 480, color.RGBA{255, 0, 0, 255}), "png"), 0)
	if err != nil || len(frames) != 1 || shown.Source != "image" || shown.Format != "png" {
		t.Fatalf("png: %d frames, %+v, %v", len(frames), shown, err)
	}
	near(t, "png centre", yuvAt(frames[0].data, cw/2, ch/2), red, 1)
	near(t, "png bar", yuvAt(frames[0].data, 20, ch/2), black, 0)
	near(t, "png edge", yuvAt(frames[0].data, 170, ch/2), red, 1)

	// A JPEG at the camera's size takes the plane copy.
	frames, _, err = decodeCamera(encode(t, solid(cw, ch, color.RGBA{0, 255, 0, 255}), "jpeg"), 0)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "jpeg", yuvAt(frames[0].data, 300, 300), green, 4)

	// A small picture is enlarged.
	frames, _, err = decodeCamera(encode(t, solid(32, 18, color.RGBA{0, 0, 255, 255}), "png"), 0)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "enlarged", yuvAt(frames[0].data, 5, 5), blue, 1)

	if _, _, err := decodeCamera([]byte("hello"), 0); err == nil {
		t.Fatal("text was accepted as a picture")
	}
}

func TestCameraVideos(t *testing.T) {
	// An animated GIF loops at its delays.
	g := &gif.GIF{}
	for _, c := range []color.Color{color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}} {
		p := image.NewPaletted(image.Rect(0, 0, 160, 90), palette.Plan9)
		for i := range p.Pix {
			p.Pix[i] = uint8(p.Palette.Index(c)) // #nosec G115 -- a palette index
		}
		g.Image, g.Delay = append(g.Image, p), append(g.Delay, 5)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	if n, err := gifFrames(b.Bytes()); err != nil || n != 2 {
		t.Fatalf("gifFrames: %d %v", n, err)
	}
	frames, shown, err := decodeCamera(b.Bytes(), 0)
	if err != nil || len(frames) != 2 || shown.Source != "video" || shown.FPS != 20 || frames[1].d != 50*time.Millisecond {
		t.Fatalf("gif: %d frames, %+v, %v", len(frames), shown, err)
	}
	near(t, "gif 1", yuvAt(frames[0].data, cw/2, ch/2), red, 3)
	near(t, "gif 2", yuvAt(frames[1].data, cw/2, ch/2), blue, 3)

	// Too many frames are refused before they are decoded.
	for len(g.Image) <= contract.CameraLoopFrames {
		g.Image, g.Delay = append(g.Image, g.Image[0]), append(g.Delay, 5)
	}
	b.Reset()
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	if _, _, err := decodeCamera(b.Bytes(), 0); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("a %d-frame GIF: %v", len(g.Image), err)
	}

	// MJPEG: concatenated JPEG images at the given rate.
	mjpeg := append(encode(t, solid(320, 180, color.RGBA{255, 0, 0, 255}), "jpeg"), encode(t, solid(320, 180, color.RGBA{0, 255, 0, 255}), "jpeg")...)
	frames, shown, err = decodeCamera(mjpeg, 5)
	if err != nil || len(frames) != 2 || shown.Format != "mjpeg" || frames[0].d != 200*time.Millisecond {
		t.Fatalf("mjpeg: %d frames, %+v, %v", len(frames), shown, err)
	}
	near(t, "mjpeg 2", yuvAt(frames[1].data, cw/2, ch/2), green, 4)

	// YUV4MPEG2 in limited range keeps its colours.
	var y4m bytes.Buffer
	y4m.WriteString("YUV4MPEG2 W320 H180 F15:1 Ip A1:1 C420jpeg\n")
	for _, c := range [][3]int{red, blue, green} {
		y4m.WriteString("FRAME\n")
		y4m.Write(bytes.Repeat([]byte{byte(c[0])}, 320*180))
		y4m.Write(bytes.Repeat([]byte{byte(c[1])}, 320*180/4))
		y4m.Write(bytes.Repeat([]byte{byte(c[2])}, 320*180/4))
	}
	frames, shown, err = decodeCamera(y4m.Bytes(), 0)
	if err != nil || len(frames) != 3 || shown.FPS != 15 || shown.Format != "y4m" {
		t.Fatalf("y4m: %d frames, %+v, %v", len(frames), shown, err)
	}
	near(t, "y4m 1", yuvAt(frames[0].data, cw/2, ch/2), red, 3)
	near(t, "y4m 3", yuvAt(frames[2].data, cw/2, ch/2), green, 3)
}

func TestCameraDevice(t *testing.T) {
	c, err := startCamera(t.Context(), t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	info, err := os.Stat(c.file)
	if err != nil || info.Size() != cameraFrameAt+cameraFrameSize {
		t.Fatalf("camera file: %v %v", info, err)
	}
	head := make([]byte, cameraFrameAt)
	f, _ := os.Open(c.file) // #nosec G304 -- the test's file
	defer f.Close()         //nolint:errcheck // test
	_, _ = f.ReadAt(head, 0)
	if !strings.HasPrefix(string(head), "YUV4MPEG2 W1280 H720 F30:1") || !strings.HasSuffix(string(head), "\nFRAME\n") {
		t.Fatalf("header %q", head)
	}
	script, _ := os.ReadFile(c.wrapper) // #nosec G304 -- the test's file
	if !strings.Contains(string(script), "--use-file-for-fake-video-capture="+c.file) || !strings.Contains(string(script), "VideoCaptureService") {
		t.Fatalf("wrapper:\n%s", script)
	}
	if fl := c.flags(); len(fl) != 1 || fl[0] != "--utility-cmd-prefix=/bin/sh "+c.wrapper {
		t.Fatalf("flags %v", fl)
	}
	read := func() [3]int {
		buf := make([]byte, cameraFrameSize)
		_, _ = f.ReadAt(buf, cameraFrameAt)
		return yuvAt(buf, cw/2, ch/2)
	}
	if err := c.show([]cameraFrame{{data: solidFrame(81, 90, 240)}}, contract.CameraShown{Source: "image"}); err != nil {
		t.Fatal(err)
	}
	near(t, "still", read(), red, 0)
	// A loop alternates; a new picture stops it.
	loop := []cameraFrame{{data: solidFrame(41, 240, 110), d: 20 * time.Millisecond}, {data: solidFrame(145, 54, 34), d: 20 * time.Millisecond}}
	if err := c.show(loop, contract.CameraShown{Source: "video"}); err != nil {
		t.Fatal(err)
	}
	seen := map[[3]int]bool{}
	for deadline := time.Now().Add(2 * time.Second); len(seen) < 2 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		seen[read()] = true
	}
	if !seen[blue] || !seen[green] {
		t.Fatalf("loop showed %v", seen)
	}
	if err := c.show([]cameraFrame{{data: solidFrame(81, 90, 240)}}, contract.CameraShown{Source: "image"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	near(t, "after the loop", read(), red, 0)
	if info, _ := os.Stat(c.file); info.Size() != cameraFrameAt+cameraFrameSize {
		t.Fatalf("the camera file changed size: %d", info.Size())
	}
}
