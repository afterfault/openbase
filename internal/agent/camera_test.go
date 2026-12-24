// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"compress/lzw"
	"encoding/binary"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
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
	if n, px, err := gifFrames(b.Bytes(), 160, 90); err != nil || n != 2 || px != 2*160*90 {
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
	// A read can fall in the middle of a write and mix two frames, so wait
	// for both pictures, not for any two readings.
	for deadline := time.Now().Add(2 * time.Second); (!seen[blue] || !seen[green]) && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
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

// bombGIF is a GIF of n blank w x h frames, written by hand so the test
// never holds them decoded: a few KiB a frame.
func bombGIF(t *testing.T, w, h, n int) []byte {
	t.Helper()
	var lz bytes.Buffer
	zw := lzw.NewWriter(&lz, lzw.LSB, 2)
	zeros := make([]byte, 64<<10)
	for left := w * h; left > 0; left -= len(zeros) {
		if _, err := zw.Write(zeros[:min(left, len(zeros))]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	le := func(v int) { _ = binary.Write(&b, binary.LittleEndian, uint16(v)) } // #nosec G115 -- test sizes
	b.WriteString("GIF89a")
	le(w)
	le(h)
	b.Write([]byte{0x80, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff}) // a 2-colour global table
	for range n {
		b.WriteByte(0x2c)
		le(0)
		le(0)
		le(w)
		le(h)
		b.Write([]byte{0, 2})
		for data := lz.Bytes(); len(data) > 0; {
			k := min(len(data), 255)
			b.WriteByte(byte(k))
			b.Write(data[:k])
			data = data[k:]
		}
		b.WriteByte(0)
	}
	b.WriteByte(0x3b)
	return b.Bytes()
}

func TestCameraGIFBomb(t *testing.T) {
	bomb := bombGIF(t, 3840, 2160, contract.CameraLoopFrames)
	if n, px, err := gifFrames(bomb, 3840, 2160); err != nil || n != contract.CameraLoopFrames || px != int64(contract.CameraLoopFrames)*3840*2160 {
		t.Fatalf("gifFrames: %d %d %v", n, px, err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	_, _, err := decodeCamera(bomb, 0)
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "pixels") {
		t.Fatalf("the bomb GIF was not refused: %v", err)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	peak := "unknown"
	if status, err := os.ReadFile("/proc/self/status"); err == nil {
		for line := range strings.Lines(string(status)) {
			if strings.HasPrefix(line, "VmHWM:") {
				peak = strings.Join(strings.Fields(line)[1:], " ")
			}
		}
	}
	t.Logf("%d KiB GIF of %d 3840x2160 frames refused in %v, %d KiB allocated, process peak RSS %s", len(bomb)>>10, contract.CameraLoopFrames, took, alloc>>10, peak)
	if alloc > 1<<20 || took > time.Second {
		t.Fatalf("refusing the bomb took %v and %d bytes", took, alloc)
	}
	// A loop of camera-sized frames is the most a GIF holds; two rows more is refused.
	if n, px, err := gifFrames(bombGIF(t, cw, ch, contract.CameraLoopFrames), cw, ch); err != nil || n != contract.CameraLoopFrames || px != cameraGIFPixels {
		t.Fatalf("gifFrames at the limit: %d %d %v", n, px, err)
	}
	if _, _, err := decodeCamera(bombGIF(t, cw, ch+2, contract.CameraLoopFrames), 0); err == nil || !strings.Contains(err.Error(), "pixels") {
		t.Fatalf("a GIF just over the limit: %v", err)
	}
	if frames, _, err := decodeCamera(bombGIF(t, cw, ch, 4), 0); err != nil || len(frames) != 4 {
		t.Fatalf("a 4-frame %dx%d GIF: %d frames, %v", cw, ch, len(frames), err)
	}
	// A frame larger than its canvas is refused.
	big := bombGIF(t, 64, 64, 1)
	big[6], big[8] = 32, 32 // the canvas is 32x32; the frame stays 64x64
	if _, _, err := decodeCamera(big, 0); err == nil {
		t.Fatal("a frame outside its canvas was decoded")
	}
}

func TestCameraY4MHeaders(t *testing.T) {
	for _, head := range []string{
		"W4294967296 H4294967296", // the product wraps to 0
		"W2 H9223372036854775806", // the product overflows
		"W9223372036854775806 H2",
		"W7682 H2",
		"W-2 H-2",
		"W2 H99999999999999999999", // out of int64
	} {
		data := []byte("YUV4MPEG2 " + head + " F30:1 C420jpeg\nFRAME\n" + strings.Repeat("\x00", 6))
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("%s: panic %v", head, p)
				}
			}()
			if _, _, err := decodeCamera(data, 0); err == nil || !strings.Contains(err.Error(), "width and height") {
				t.Fatalf("%s: %v", head, err)
			}
		}()
	}
}

func TestCameraPutOneAtATime(t *testing.T) {
	c, err := startCamera(t.Context(), t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	img := encode(t, solid(64, 36, color.RGBA{255, 0, 0, 255}), "png")
	put := func(body io.Reader) int {
		w := httptest.NewRecorder()
		c.serve(w, httptest.NewRequestWithContext(t.Context(), http.MethodPut, contract.AgentPathCamera, body), contract.AgentPathCamera)
		return w.Code
	}
	// A put whose file is still arriving holds the decoder: the next gets 429.
	pr, pw := io.Pipe()
	first := make(chan int)
	go func() { first <- put(pr) }()
	if _, err := pw.Write(img[:8]); err != nil { // read inside the first put
		t.Fatal(err)
	}
	if code := put(bytes.NewReader(img)); code != http.StatusTooManyRequests {
		t.Fatalf("a put during another answered %d", code)
	}
	_, _ = pw.Write(img[8:])
	_ = pw.Close()
	if code := <-first; code != http.StatusOK {
		t.Fatalf("the first put answered %d", code)
	}
	if code := put(bytes.NewReader(img)); code != http.StatusOK {
		t.Fatalf("a put after the first answered %d", code)
	}
	// Puts at once: each is shown or gets 429, never two decodes together.
	codes := make([]int, 16)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = put(bytes.NewReader(img))
		}()
	}
	wg.Wait()
	counts := map[int]int{}
	for _, code := range codes {
		counts[code]++
	}
	if counts[http.StatusOK] == 0 || counts[http.StatusOK]+counts[http.StatusTooManyRequests] != len(codes) {
		t.Fatalf("concurrent puts: %v", counts)
	}
	t.Logf("16 puts at once: %d shown, %d got 429", counts[http.StatusOK], counts[http.StatusTooManyRequests])
}
