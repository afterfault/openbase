// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/safefile"
)

// A camera session gives Chromium a camera that reads a YUV4MPEG2 file
// (docs/camera.md). Chromium re-reads the file's frames at the camera's
// frame rate, so the file holds one frame and the agent writes each new
// picture over it in place: its size never changes, and a live camera
// track shows the new picture without the page asking again. A looping
// video is a goroutine that writes its frames in turn.
//
// Chromium only reads a file as a camera with --use-fake-device-for-media-stream,
// which on the browser process also replaces the microphone with a beep.
// A wrapper given as --utility-cmd-prefix adds the switches to the video
// capture service alone, so an audio session keeps its real microphone.
const (
	// cameraFrameSize is one I420 frame at the camera's size.
	cameraFrameSize = contract.CameraWidth * contract.CameraHeight * 3 / 2
	// cameraMaxPixels caps a picture's decoded size: 4K.
	cameraMaxPixels = 3840 * 2160
	// cameraMaxSide caps a video's width and height, read before they are
	// multiplied so the product cannot overflow.
	cameraMaxSide = 7680
	// cameraGIFPixels caps the pixels of all of a GIF's frames together,
	// which decoding holds at once: a loop of camera-sized frames.
	cameraGIFPixels = contract.CameraLoopFrames * contract.CameraWidth * contract.CameraHeight
	// cameraMessage caps one frame sent over AgentPathCameraFrames.
	cameraMessage = 8 << 20
	// The black of a letterbox, in limited-range BT.601.
	blackY, blackC = 16, 128
)

// y4mHeader is the camera file's header; Chromium reads it once.
var y4mHeader = fmt.Sprintf("YUV4MPEG2 W%d H%d F%d:1 Ip A1:1 C420jpeg\n", contract.CameraWidth, contract.CameraHeight, contract.CameraFPS)

// cameraFrameAt is where the file's one frame starts: after the header and
// the frame's "FRAME\n" line.
var cameraFrameAt = int64(len(y4mHeader) + len("FRAME\n"))

var errCameraOff = errors.New("the camera is off for this session: create it with browserSettings.camera true")

// cameraDevice is the session's camera file and what it shows.
type cameraDevice struct {
	dir, file, wrapper string
	log                *slog.Logger
	f                  *os.File
	// mu orders changes to what the camera shows; a loop's player writes
	// without it, and a change stops the player before writing.
	mu    sync.Mutex
	shown contract.CameraShown
	// stop ends the current loop's player and waits for it.
	stop func()
	// streams counts open frame streams (at most one).
	streams atomic.Int32
	// decoding is held while a put reads and decodes its file: one at a time.
	decoding sync.Mutex
	ctx      context.Context
}

// startCamera writes the camera file, showing a dark frame, and the
// capture service wrapper in work.
func startCamera(ctx context.Context, work string, logger *slog.Logger) (*cameraDevice, error) {
	dir := filepath.Join(work, "camera")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	c := &cameraDevice{dir: dir, file: filepath.Join(dir, "openbase-camera.y4m"), wrapper: filepath.Join(dir, "capture.sh"), log: logger, ctx: ctx}
	if strings.ContainsAny(c.file, "'\\ ") {
		return nil, errors.New("the session directory cannot be quoted for the capture wrapper")
	}
	body := make([]byte, 0, int(cameraFrameAt)+cameraFrameSize)
	body = append(append(body, y4mHeader...), "FRAME\n"...)
	body = append(body, solidFrame(32, blackC, blackC)...)
	f, err := safefile.CreateFile(c.file, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return nil, err
	}
	script := "#!/bin/sh\n# Chromium's video capture service alone reads the camera file.\n" +
		"case \"$*\" in\n*video_capture.mojom.VideoCaptureService*) exec \"$@\" --use-fake-device-for-media-stream '--use-file-for-fake-video-capture=" + c.file + "' ;;\nesac\nexec \"$@\"\n"
	if err := safefile.Create(c.wrapper, []byte(script), 0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	// The file is rewritten in place through this handle, frame by frame.
	c.f = f
	c.shown = contract.CameraShown{Source: "default", Width: contract.CameraWidth, Height: contract.CameraHeight}
	return c, nil
}

// flags are Chromium's flags in a camera session.
func (c *cameraDevice) flags() []string {
	return []string{"--utility-cmd-prefix=/bin/sh " + c.wrapper}
}

// close stops a playing loop and closes the file.
func (c *cameraDevice) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stop != nil {
		c.stop()
		c.stop = nil
	}
	_ = c.f.Close()
}

// streaming reports whether a client is sending frames: the session is in use.
func (c *cameraDevice) streaming() bool { return c != nil && c.streams.Load() > 0 }

// write puts one frame in the file.
func (c *cameraDevice) write(frame []byte) error {
	_, err := c.f.WriteAt(frame, cameraFrameAt)
	return err
}

// show replaces what the camera shows: one frame, or a loop of frames
// played at their durations.
func (c *cameraDevice) show(frames []cameraFrame, shown contract.CameraShown) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stop != nil {
		c.stop()
		c.stop = nil
	}
	shown.Width, shown.Height = contract.CameraWidth, contract.CameraHeight
	c.shown = shown
	if err := c.write(frames[0].data); err != nil || len(frames) == 1 {
		return err
	}
	ctx, cancel := context.WithCancel(c.ctx)
	done := make(chan struct{})
	c.stop = func() { cancel(); <-done }
	go func() {
		defer close(done)
		t := time.NewTimer(frames[0].d)
		defer t.Stop()
		for i := 1; ; i = (i + 1) % len(frames) {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if err := c.write(frames[i].data); err != nil {
				c.log.Warn("camera loop stopped", "error", err.Error())
				return
			}
			t.Reset(frames[i].d)
		}
	}()
	return nil
}

func (c *cameraDevice) serve(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case path == contract.AgentPathCamera && r.Method == http.MethodGet:
		c.mu.Lock()
		shown := c.shown
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(shown)
	case path == contract.AgentPathCamera && r.Method == http.MethodPut:
		c.put(w, r)
	case path == contract.AgentPathCameraFrames && r.Method == http.MethodGet:
		c.frames(w, r)
	default:
		wsrelay.HTTPError(w, http.StatusNotFound, "Unknown agent endpoint")
	}
}

// put shows the image or video file in the request body.
func (c *cameraDevice) put(w http.ResponseWriter, r *http.Request) {
	if !c.decoding.TryLock() {
		wsrelay.HTTPError(w, http.StatusTooManyRequests, "another file is being shown on this session's camera; send the next one when it answers")
		return
	}
	defer c.decoding.Unlock()
	data, err := io.ReadAll(io.LimitReader(r.Body, contract.CameraFileLimit+1))
	if err != nil {
		wsrelay.HTTPError(w, 400, "could not read the file")
		return
	}
	if len(data) == 0 || len(data) > contract.CameraFileLimit {
		wsrelay.HTTPError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the file must be 1 byte to %d MiB", contract.CameraFileLimit>>20))
		return
	}
	fps := 0.0
	if s := r.URL.Query().Get("fps"); s != "" {
		if fps, err = strconv.ParseFloat(s, 64); err != nil || fps < 1 || fps > 60 {
			wsrelay.HTTPError(w, 400, "fps must be from 1 to 60")
			return
		}
	}
	frames, shown, err := decodeCamera(data, fps)
	if err != nil {
		wsrelay.HTTPError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	if err := c.show(frames, shown); err != nil {
		c.log.Warn("camera write failed", "error", err.Error())
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "the camera could not be written")
		return
	}
	c.mu.Lock()
	shown = c.shown
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(shown)
}

// frames shows each JPEG or PNG image a WebSocket client sends.
func (c *cameraDevice) frames(w http.ResponseWriter, r *http.Request) {
	if !wsrelay.Upgrade(r) {
		wsrelay.HTTPError(w, 400, "WebSocket upgrade required")
		return
	}
	if c.streams.Add(1) > 1 {
		c.streams.Add(-1)
		wsrelay.HTTPError(w, http.StatusTooManyRequests, "a frame stream is already open on this session's camera")
		return
	}
	defer c.streams.Add(-1)
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow() //nolint:errcheck // teardown
	ws.SetReadLimit(cameraMessage)
	first := true
	for {
		typ, data, err := ws.Read(r.Context())
		if err != nil {
			return
		}
		if typ != websocket.MessageBinary {
			continue
		}
		img, format, err := decodePicture(data)
		if err != nil {
			_ = ws.Close(websocket.StatusUnsupportedData, "each frame must be a JPEG or PNG image")
			return
		}
		frame := toFrame(img)
		if first {
			// The first frame stops a loop and marks the camera as streaming.
			first = false
			err = c.show([]cameraFrame{{data: frame}}, contract.CameraShown{Source: "stream", Format: format})
		} else {
			c.mu.Lock()
			if c.shown.Source == "stream" {
				err = c.write(frame)
			}
			c.mu.Unlock()
		}
		if err != nil {
			_ = ws.Close(websocket.StatusInternalError, "the camera could not be written")
			return
		}
	}
}

// cameraFrame is one I420 frame at the camera's size and how long a loop
// shows it.
type cameraFrame struct {
	data []byte
	d    time.Duration
}

// decodeCamera reads a PNG, JPEG or GIF image (an animated GIF loops), a
// YUV4MPEG2 video or an MJPEG video (concatenated JPEG images, at fps
// frames a second, 10 when 0).
func decodeCamera(data []byte, fps float64) ([]cameraFrame, contract.CameraShown, error) {
	var shown contract.CameraShown
	switch {
	case bytes.HasPrefix(data, []byte("YUV4MPEG2 ")):
		frames, rate, err := decodeY4M(data)
		if err != nil {
			return nil, shown, err
		}
		return frames, loopShown("y4m", frames, rate), nil
	case bytes.HasPrefix(data, []byte("GIF8")):
		frames, err := decodeGIF(data)
		if err != nil {
			return nil, shown, err
		}
		if len(frames) == 1 {
			return frames, contract.CameraShown{Source: "image", Format: "gif"}, nil
		}
		total := time.Duration(0)
		for _, f := range frames {
			total += f.d
		}
		return frames, contract.CameraShown{Source: "video", Format: "gif", Frames: len(frames), FPS: round2(float64(len(frames)) / total.Seconds())}, nil
	case bytes.HasPrefix(data, []byte{0xff, 0xd8}):
		parts := splitJPEG(data)
		if len(parts) > 1 {
			rate := fps
			if rate == 0 {
				rate = 10
			}
			if len(parts) > contract.CameraLoopFrames {
				return nil, shown, loopTooLong(len(parts))
			}
			frames := make([]cameraFrame, 0, len(parts))
			for _, p := range parts {
				img, _, err := decodePicture(p)
				if err != nil {
					return nil, shown, fmt.Errorf("MJPEG frame %d: %w", len(frames)+1, err)
				}
				frames = append(frames, cameraFrame{data: toFrame(img), d: frameTime(rate)})
			}
			return frames, loopShown("mjpeg", frames, rate), nil
		}
	}
	img, format, err := decodePicture(data)
	if err != nil {
		return nil, shown, errors.New("the file must be a PNG, JPEG or GIF image, a YUV4MPEG2 (.y4m) video or an MJPEG video")
	}
	return []cameraFrame{{data: toFrame(img)}}, contract.CameraShown{Source: "image", Format: format}, nil
}

func loopShown(format string, frames []cameraFrame, fps float64) contract.CameraShown {
	if len(frames) == 1 {
		return contract.CameraShown{Source: "image", Format: format}
	}
	return contract.CameraShown{Source: "video", Format: format, Frames: len(frames), FPS: round2(fps)}
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func frameTime(fps float64) time.Duration { return time.Duration(float64(time.Second) / fps) }

func loopTooLong(n int) error {
	return fmt.Errorf("the video has %d frames; a looping video holds at most %d (lower its frame rate or shorten it)", n, contract.CameraLoopFrames)
}

// decodePicture decodes one PNG or JPEG image of at most cameraMaxPixels.
func decodePicture(data []byte) (image.Image, string, error) {
	var config func(io.Reader) (image.Config, error)
	var decode func(io.Reader) (image.Image, error)
	format := ""
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG")):
		config, decode, format = png.DecodeConfig, png.Decode, "png"
	case bytes.HasPrefix(data, []byte{0xff, 0xd8}):
		config, decode, format = jpeg.DecodeConfig, jpeg.Decode, "jpeg"
	default:
		return nil, "", errors.New("not a PNG or JPEG image")
	}
	cfg, err := config(bytes.NewReader(data))
	if err != nil {
		return nil, "", err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > cameraMaxPixels {
		return nil, "", fmt.Errorf("the image is %dx%d; at most %d pixels are shown", cfg.Width, cfg.Height, cameraMaxPixels)
	}
	img, err := decode(bytes.NewReader(data))
	return img, format, err
}

// splitJPEG splits concatenated JPEG images at each end-of-image marker
// followed by a start-of-image marker.
func splitJPEG(data []byte) [][]byte {
	var parts [][]byte
	for {
		i := bytes.Index(data[2:], []byte{0xff, 0xd9, 0xff, 0xd8})
		if i < 0 {
			return append(parts, data)
		}
		parts = append(parts, data[:i+4])
		data = data[i+4:]
	}
}

// decodeGIF composes a GIF's frames on its canvas, honouring each frame's
// disposal, and returns them with their delays.
func decodeGIF(data []byte) ([]cameraFrame, error) {
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("the GIF cannot be read")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > cameraMaxPixels {
		return nil, fmt.Errorf("the GIF is %dx%d; at most %d pixels are shown", cfg.Width, cfg.Height, cameraMaxPixels)
	}
	n, pixels, err := gifFrames(data, cfg.Width, cfg.Height)
	if err != nil {
		return nil, err
	}
	if n > contract.CameraLoopFrames {
		return nil, loopTooLong(n)
	}
	if pixels > cameraGIFPixels {
		return nil, fmt.Errorf("the GIF's frames hold %d pixels; at most %d (%d frames of %dx%d) are decoded", pixels, cameraGIFPixels, contract.CameraLoopFrames, contract.CameraWidth, contract.CameraHeight)
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil || len(g.Image) == 0 {
		return nil, errors.New("the GIF cannot be read")
	}
	canvas := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	frames := make([]cameraFrame, 0, len(g.Image))
	for i, p := range g.Image {
		var before []byte
		disposal := byte(0)
		if i < len(g.Disposal) {
			disposal = g.Disposal[i]
		}
		if disposal == gif.DisposalPrevious {
			before = bytes.Clone(canvas.Pix)
		}
		draw.Draw(canvas, p.Bounds(), p, p.Bounds().Min, draw.Over)
		delay := 100 * time.Millisecond
		if i < len(g.Delay) && g.Delay[i] >= 2 {
			delay = time.Duration(g.Delay[i]) * 10 * time.Millisecond
		}
		frames = append(frames, cameraFrame{data: toFrame(canvas), d: delay})
		switch disposal {
		case gif.DisposalBackground:
			draw.Draw(canvas, p.Bounds(), image.Transparent, image.Point{}, draw.Src)
		case gif.DisposalPrevious:
			copy(canvas.Pix, before)
		}
	}
	return frames, nil
}

// gifFrames counts a GIF's images and adds up their pixels by walking its
// blocks, before any is decoded: a small file can hold very many large
// frames, and decoding keeps each one. A frame outside the w x h canvas
// is refused.
func gifFrames(data []byte, w, h int) (int, int64, error) {
	bad := errors.New("the GIF cannot be read")
	if len(data) < 13 {
		return 0, 0, bad
	}
	var pixels int64
	i := 13
	if data[10]&0x80 != 0 {
		i += 3 << (data[10]&7 + 1)
	}
	skipBlocks := func() bool {
		for i < len(data) {
			n := int(data[i])
			i += 1 + n
			if n == 0 {
				return true
			}
		}
		return false
	}
	n := 0
	for i < len(data) {
		switch data[i] {
		case 0x3b:
			return n, pixels, nil
		case 0x21:
			i += 2
			if !skipBlocks() {
				return n, pixels, nil
			}
		case 0x2c:
			if i+10 > len(data) {
				return n, pixels, nil
			}
			left, top := int(data[i+1])|int(data[i+2])<<8, int(data[i+3])|int(data[i+4])<<8
			fw, fh := int(data[i+5])|int(data[i+6])<<8, int(data[i+7])|int(data[i+8])<<8
			if left+fw > w || top+fh > h {
				return 0, 0, bad
			}
			pixels += int64(fw) * int64(fh)
			flags := data[i+9]
			i += 10
			if flags&0x80 != 0 {
				i += 3 << (flags&7 + 1)
			}
			i++ // LZW minimum code size
			n++
			if !skipBlocks() {
				return n, pixels, nil
			}
		default:
			return n, pixels, nil
		}
	}
	return n, pixels, nil
}

// decodeY4M reads a YUV4MPEG2 video in 4:2:0 and returns its frames at the
// camera's size and its frame rate.
func decodeY4M(data []byte) ([]cameraFrame, float64, error) {
	end := bytes.IndexByte(data, '\n')
	if end < 0 || end > 256 {
		return nil, 0, errors.New("the YUV4MPEG2 header cannot be read")
	}
	var w, h int64
	fps := 25.0
	for _, field := range strings.Fields(string(data[len("YUV4MPEG2 "):end])) {
		v := field[1:]
		switch field[0] {
		case 'W':
			w, _ = strconv.ParseInt(v, 10, 64)
		case 'H':
			h, _ = strconv.ParseInt(v, 10, 64)
		case 'F':
			num, den, ok := strings.Cut(v, ":")
			n, err1 := strconv.Atoi(num)
			d, err2 := strconv.Atoi(den)
			if !ok || err1 != nil || err2 != nil || n <= 0 || d <= 0 {
				return nil, 0, errors.New("the YUV4MPEG2 frame rate cannot be read")
			}
			fps = float64(n) / float64(d)
		case 'C':
			if !strings.HasPrefix(v, "420") {
				return nil, 0, errors.New("the YUV4MPEG2 video must be 4:2:0 (ffmpeg -pix_fmt yuv420p)")
			}
		}
	}
	// Each side is checked before the product, which cannot then overflow.
	if w <= 0 || h <= 0 || w > cameraMaxSide || h > cameraMaxSide || w%2 != 0 || h%2 != 0 || w*h > cameraMaxPixels {
		return nil, 0, errors.New("the YUV4MPEG2 video must have an even width and height of at most 4K")
	}
	if fps < 1 || fps > 60 {
		return nil, 0, errors.New("the YUV4MPEG2 frame rate must be from 1 to 60")
	}
	return y4mFrames(data[end+1:], int(w), int(h), fps) // #nosec G115 -- at most cameraMaxSide
}

// y4mFrames reads the frames of a w x h YUV4MPEG2 video after its header.
func y4mFrames(rest []byte, w, h int, fps float64) ([]cameraFrame, float64, error) {
	size := w * h * 3 / 2
	var frames []cameraFrame
	for len(rest) > 0 {
		line := bytes.IndexByte(rest, '\n')
		if line < 0 || !bytes.HasPrefix(rest, []byte("FRAME")) || len(rest) < line+1+size {
			break
		}
		if len(frames) == contract.CameraLoopFrames {
			return nil, 0, fmt.Errorf("the video has more than %d frames; a looping video holds at most %d (lower its frame rate or shorten it)", contract.CameraLoopFrames, contract.CameraLoopFrames)
		}
		src := fullRange(rest[line+1:line+1+size], w*h)
		img := &image.YCbCr{Y: src[:w*h], Cb: src[w*h : w*h+w*h/4], Cr: src[w*h+w*h/4:], YStride: w, CStride: w / 2,
			SubsampleRatio: image.YCbCrSubsampleRatio420, Rect: image.Rect(0, 0, w, h)}
		frames = append(frames, cameraFrame{data: toFrame(img), d: frameTime(fps)})
		rest = rest[line+1+size:]
	}
	if len(frames) == 0 {
		return nil, 0, errors.New("the YUV4MPEG2 video has no complete frame")
	}
	return frames, fps, nil
}

// fullRange copies a limited-range I420 frame (n luma samples) to full
// range, the YCbCr that Go's image package and JPEG use.
func fullRange(src []byte, n int) []byte {
	out := make([]byte, len(src))
	for i, v := range src {
		if i < n {
			out[i] = clampByte((int(v) - 16) * 255 / 219)
		} else {
			out[i] = clampByte((int(v)-128)*255/224 + 128)
		}
	}
	return out
}

func clampByte(v int) byte { return byte(min(max(v, 0), 255)) } // #nosec G115 -- clamped

// solidFrame is a camera frame of one colour.
func solidFrame(y, u, v byte) []byte {
	f := make([]byte, cameraFrameSize)
	n := contract.CameraWidth * contract.CameraHeight
	fill(f[:n], y)
	fill(f[n:n+n/4], u)
	fill(f[n+n/4:], v)
	return f
}

func fill(b []byte, v byte) {
	for i := range b {
		b[i] = v
	}
}

// toFrame scales img to fit the camera, centred on black, as an I420
// frame in limited-range BT.601, which Chromium reads a YUV4MPEG2 file as.
func toFrame(img image.Image) []byte {
	b := img.Bounds()
	const cw, ch = contract.CameraWidth, contract.CameraHeight
	if y, ok := img.(*image.YCbCr); ok && b.Dx() == cw && b.Dy() == ch && y.SubsampleRatio == image.YCbCrSubsampleRatio420 {
		// A picture at the camera's size in the camera's format: copy its planes.
		// (Go reads JPEG as full-range YCbCr; the camera wants limited range.)
		f := make([]byte, cameraFrameSize)
		for row := range ch {
			o := y.YOffset(b.Min.X, b.Min.Y+row)
			for col := range cw {
				f[row*cw+col] = limitY(y.Y[o+col])
			}
		}
		for row := range ch / 2 {
			o := y.COffset(b.Min.X, b.Min.Y+2*row)
			for col := range cw / 2 {
				f[cw*ch+row*cw/2+col] = limitC(y.Cb[o+col])
				f[cw*ch*5/4+row*cw/2+col] = limitC(y.Cr[o+col])
			}
		}
		return f
	}
	rgba, ok := img.(*image.RGBA)
	if !ok || b.Min != (image.Point{}) {
		rgba = image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
	}
	return rgbaToFrame(scaleToFit(rgba, cw, ch))
}

func limitY(v byte) byte { return byte(16 + int(v)*219/255) } // #nosec G115 -- 16..235
func limitC(v byte) byte { return byte(16 + int(v)*224/255) } // #nosec G115 -- 16..240

// scaleToFit draws src scaled to fit w x h, keeping its aspect ratio and
// centring it on black: an area average when shrinking, bilinear when
// enlarging.
func scaleToFit(src *image.RGBA, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	s := math.Min(float64(w)/float64(sw), float64(h)/float64(sh))
	dw, dh := max(1, int(math.Round(float64(sw)*s))), max(1, int(math.Round(float64(sh)*s)))
	ox, oy := (w-dw)/2, (h-dh)/2
	for i := 3; i < len(dst.Pix); i += 4 {
		dst.Pix[i] = 0xff
	}
	for y := range dh {
		fy0, fy1 := float64(y)/s, float64(y+1)/s
		for x := range dw {
			fx0, fx1 := float64(x)/s, float64(x+1)/s
			var px [3]int
			if s >= 1 {
				px = bilinear(src, (fx0+fx1)/2-0.5, (fy0+fy1)/2-0.5)
			} else {
				px = average(src, int(fx0), int(fy0), max(int(fx0)+1, int(math.Ceil(fx1-1e-9))), max(int(fy0)+1, int(math.Ceil(fy1-1e-9))))
			}
			o := dst.PixOffset(ox+x, oy+y)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2] = byte(px[0]), byte(px[1]), byte(px[2]) // #nosec G115 -- averages of bytes
		}
	}
	return dst
}

func average(src *image.RGBA, x0, y0, x1, y1 int) [3]int {
	x1, y1 = min(x1, src.Rect.Dx()), min(y1, src.Rect.Dy())
	var sum [3]int
	n := 0
	for y := y0; y < y1; y++ {
		o := src.PixOffset(x0, y)
		for x := x0; x < x1; x++ {
			sum[0] += int(src.Pix[o])
			sum[1] += int(src.Pix[o+1])
			sum[2] += int(src.Pix[o+2])
			o += 4
			n++
		}
	}
	if n == 0 {
		return sum
	}
	return [3]int{sum[0] / n, sum[1] / n, sum[2] / n}
}

func bilinear(src *image.RGBA, fx, fy float64) [3]int {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	fx, fy = math.Max(0, math.Min(fx, float64(sw-1))), math.Max(0, math.Min(fy, float64(sh-1)))
	x0, y0 := int(fx), int(fy)
	x1, y1 := min(x0+1, sw-1), min(y0+1, sh-1)
	ax, ay := fx-float64(x0), fy-float64(y0)
	var out [3]int
	for c := range 3 {
		p := func(x, y int) float64 { return float64(src.Pix[src.PixOffset(x, y)+c]) }
		top := p(x0, y0)*(1-ax) + p(x1, y0)*ax
		bottom := p(x0, y1)*(1-ax) + p(x1, y1)*ax
		out[c] = int(math.Round(top*(1-ay) + bottom*ay))
	}
	return out
}

// rgbaToFrame converts a camera-sized picture to I420, averaging each 2x2
// block's colour for its chroma sample. RGBA is premultiplied, so a
// transparent pixel is black.
func rgbaToFrame(img *image.RGBA) []byte {
	const w, h = contract.CameraWidth, contract.CameraHeight
	f := make([]byte, cameraFrameSize)
	u, v := f[w*h:w*h*5/4], f[w*h*5/4:]
	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x += 2 {
			var sr, sg, sb int
			for dy := range 2 {
				for dx := range 2 {
					o := img.PixOffset(x+dx, y+dy)
					r, g, b := int(img.Pix[o]), int(img.Pix[o+1]), int(img.Pix[o+2])
					f[(y+dy)*w+x+dx] = byte((66*r+129*g+25*b+128)>>8 + 16) // #nosec G115 -- 16..235
					sr, sg, sb = sr+r, sg+g, sb+b
				}
			}
			sr, sg, sb = sr/4, sg/4, sb/4
			c := (y/2)*(w/2) + x/2
			u[c] = byte((-38*sr-74*sg+112*sb+128)>>8 + 128) // #nosec G115 -- 16..240
			v[c] = byte((112*sr-94*sg-18*sb+128)>>8 + 128)  // #nosec G115 -- 16..240
		}
	}
	return f
}
