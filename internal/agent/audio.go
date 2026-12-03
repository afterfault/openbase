// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

// An audio session runs a PulseAudio server next to Chromium
// (docs/audio.md): a null sink is Chromium's default output, the speaker,
// and a source fed from a second null sink is its default input, the
// microphone. Streams to and from them run pacat, parec and paplay, which
// convert to and from the client's sample rate.
const (
	// The names Chromium and the stream processes see.
	audioSpeaker  = "speaker"
	audioMicInput = "microphone_input"
	audioMic      = "microphone"
	// Streams open at once per session: speaker streams and recordings
	// share one cap, microphone streams and playbacks another.
	audioSpeakerStreams = 4
	audioMicStreams     = 2
	// audioQueueFrames is how many 20 ms speaker frames wait for a slow
	// client before the oldest are dropped: one second.
	audioQueueFrames = 50
	// audioWriteTimeout ends a speaker stream whose client takes no frame
	// for that long.
	audioWriteTimeout = 10 * time.Second
	// audioMicMessage caps one microphone message.
	audioMicMessage = 64 << 10
	// audioPlayLimit caps a file to play.
	audioPlayLimit = 32 << 20
)

// audioServer is the session's PulseAudio server.
type audioServer struct {
	dir  string
	env  []string
	proc *child
	log  *slog.Logger
	// speakers and mics count open streams; active counts every open stream
	// for idle sleep.
	speakers, mics, active atomic.Int32
	// ctx outlives requests: a playback started without wait runs in it.
	ctx  context.Context
	next atomic.Int64
}

// audioScript is the server's whole configuration: no defaults are read.
func audioScript(socket string) string {
	return fmt.Sprintf(`load-module module-native-protocol-unix socket=%s auth-anonymous=1
load-module module-null-sink sink_name=%s rate=48000 channels=2 sink_properties=device.description=Speaker
load-module module-null-sink sink_name=%s rate=48000 channels=1 sink_properties=device.description=Microphone-input
load-module module-remap-source source_name=%s master=%s.monitor channels=1 source_properties=device.description=Microphone
set-default-sink %s
set-default-source %s
`, socket, audioSpeaker, audioMicInput, audioMic, audioMicInput, audioSpeaker, audioMic)
}

// startAudio starts the audio server in work. It returns once the server
// was started; ready reports when it accepts clients.
func startAudio(ctx context.Context, env []string, work string, logger *slog.Logger) (*audioServer, error) {
	dir := filepath.Join(work, "audio")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "native")
	script := filepath.Join(dir, "server.pa")
	client := filepath.Join(dir, "client.conf")
	if err := safefile.Create(script, []byte(audioScript(socket)), 0o600); err != nil {
		return nil, err
	}
	// Clients never start a server of their own.
	if err := safefile.Create(client, []byte("autospawn = no\n"), 0o600); err != nil {
		return nil, err
	}
	a := &audioServer{dir: dir, log: logger, ctx: ctx,
		env: append(append([]string(nil), env...), "PULSE_SERVER=unix:"+socket, "PULSE_CLIENTCONFIG="+client)}
	p, err := start(a.env, dir, "/usr/bin/pulseaudio", "-n", "-F", script, "--daemonize=no", "--exit-idle-time=-1",
		"--use-pid-file=no", "--realtime=no", "--high-priority=no", "--disallow-module-loading", "--disallow-exit",
		"--log-target=stderr", "--log-level=error")
	if err != nil {
		return nil, err
	}
	a.proc = p
	return a, nil
}

// ready reports whether the server's socket exists.
func (a *audioServer) ready() bool {
	_, err := os.Stat(filepath.Join(a.dir, "native"))
	return err == nil
}

// audioFlags are Chromium's flags in an audio session: media plays without
// a click, and a page asking for the microphone gets it without a prompt.
var audioFlags = []string{"--autoplay-policy=no-user-gesture-required", "--use-fake-ui-for-media-stream"}

// command runs one of the image's PulseAudio clients against the server.
func (a *audioServer) command(ctx context.Context, name string, args ...string) (*exec.Cmd, error) {
	prog, err := safeexec.Abs("/usr/bin/" + name)
	if err != nil {
		return nil, err
	}
	cmd := prog.Command(ctx, args...)
	cmd.Env = a.env
	cmd.Dir = a.dir
	return cmd, nil
}

// pcmArgs are the client arguments for raw 16-bit little-endian mono PCM.
func pcmArgs(rate int, device string) []string {
	return []string{"--raw", "--format=s16le", "--channels=1", "--rate=" + strconv.Itoa(rate), "--device=" + device}
}

// open counts a new stream against limit, or reports false at the cap.
func (a *audioServer) open(n *atomic.Int32, limit int32) (func(), bool) {
	if n.Add(1) > limit {
		n.Add(-1)
		return nil, false
	}
	a.active.Add(1)
	return func() { n.Add(-1); a.active.Add(-1) }, true
}

// streaming reports whether any audio stream is open: the session is in use.
func (a *audioServer) streaming() bool { return a != nil && a.active.Load() > 0 }

func (a *audioServer) serve(w http.ResponseWriter, r *http.Request, path string) {
	if !a.ready() {
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "the session's audio server is not running")
		return
	}
	rate, err := contract.ParseAudioRate(r.URL.Query().Get("rate"))
	if err != nil {
		wsrelay.HTTPError(w, 400, err.Error())
		return
	}
	switch {
	case path == contract.AgentPathAudioSpeaker && r.Method == http.MethodGet:
		a.speaker(w, r, rate)
	case path == contract.AgentPathAudioMic && r.Method == http.MethodGet:
		a.mic(w, r, rate)
	case path == contract.AgentPathAudioRecord && r.Method == http.MethodGet:
		a.record(w, r, rate)
	case path == contract.AgentPathAudioPlay && r.Method == http.MethodPost:
		a.play(w, r)
	default:
		wsrelay.HTTPError(w, http.StatusNotFound, "Unknown agent endpoint")
	}
}

var errTooManyAudio = "too many audio streams are open on this session"

// capture starts parec on the speaker at rate; frames receives 20 ms frames
// until ctx ends or the process fails, dropping the oldest when the
// consumer falls a second behind.
func (a *audioServer) capture(ctx context.Context, rate int, frames chan []byte) (*exec.Cmd, error) {
	cmd, err := a.command(ctx, "parec", append(pcmArgs(rate, audioSpeaker+".monitor"), "--latency-msec=20", "--client-name=openbase-speaker")...)
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		defer close(frames)
		size := rate / 50 * 2
		rd := bufio.NewReaderSize(out, 4*size)
		for {
			f := make([]byte, size)
			if _, err := io.ReadFull(rd, f); err != nil {
				return
			}
			select {
			case frames <- f:
			default:
				// The consumer is a second behind: live audio drops the oldest
				// frame rather than fall further behind.
				select {
				case <-frames:
				default:
				}
				frames <- f
			}
		}
	}()
	return cmd, nil
}

// speaker streams the speaker to a WebSocket client as binary messages of
// 20 ms of PCM each. Messages from the client are ignored.
func (a *audioServer) speaker(w http.ResponseWriter, r *http.Request, rate int) {
	if !wsrelay.Upgrade(r) {
		wsrelay.HTTPError(w, 400, "WebSocket upgrade required")
		return
	}
	done, ok := a.open(&a.speakers, audioSpeakerStreams)
	if !ok {
		wsrelay.HTTPError(w, http.StatusTooManyRequests, errTooManyAudio)
		return
	}
	defer done()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	ctx, cancel := context.WithCancel(c.CloseRead(r.Context()))
	defer cancel()
	frames := make(chan []byte, audioQueueFrames)
	cmd, err := a.capture(ctx, rate, frames)
	if err != nil {
		a.log.Warn("speaker capture could not start", "error", err.Error())
		_ = c.Close(websocket.StatusInternalError, "speaker capture unavailable")
		return
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	for f := range frames {
		wctx, wcancel := context.WithTimeout(ctx, audioWriteTimeout)
		err := c.Write(wctx, websocket.MessageBinary, f)
		wcancel()
		if err != nil {
			return
		}
	}
	if ctx.Err() == nil {
		_ = c.Close(websocket.StatusInternalError, "speaker capture stopped")
	}
}

// mic plays PCM a WebSocket client sends into the microphone. pacat takes
// it at the stream's real-time pace, so a client sending faster is held
// back by the socket.
func (a *audioServer) mic(w http.ResponseWriter, r *http.Request, rate int) {
	if !wsrelay.Upgrade(r) {
		wsrelay.HTTPError(w, 400, "WebSocket upgrade required")
		return
	}
	done, ok := a.open(&a.mics, audioMicStreams)
	if !ok {
		wsrelay.HTTPError(w, http.StatusTooManyRequests, errTooManyAudio)
		return
	}
	defer done()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	c.SetReadLimit(audioMicMessage)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	cmd, err := a.command(ctx, "pacat", append(pcmArgs(rate, audioMicInput), "--playback", "--latency-msec=60", "--client-name=openbase-microphone")...)
	if err != nil {
		_ = c.Close(websocket.StatusInternalError, "microphone unavailable")
		return
	}
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		a.log.Warn("microphone playback could not start", "error", err.Error())
		_ = c.Close(websocket.StatusInternalError, "microphone unavailable")
		return
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	var odd []byte // a sample split across messages
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			break
		}
		if typ != websocket.MessageBinary {
			continue
		}
		data = append(odd, data...)
		odd = nil
		if len(data)%2 == 1 {
			odd = []byte{data[len(data)-1]}
			data = data[:len(data)-1]
		}
		if _, err := in.Write(data); err != nil {
			_ = c.Close(websocket.StatusInternalError, "microphone playback stopped")
			return
		}
	}
	// What was sent still plays out; the session's end or a later stream
	// does not wait for it.
	_ = in.Close()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		cancel()
		<-exited
	}
}

// record answers a WAV file of the next seconds of the speaker.
func (a *audioServer) record(w http.ResponseWriter, r *http.Request, rate int) {
	seconds, err := strconv.ParseFloat(r.URL.Query().Get("seconds"), 64)
	if err != nil || seconds <= 0 || seconds > contract.AudioRecordMaxSeconds {
		wsrelay.HTTPError(w, 400, fmt.Sprintf("seconds must be more than 0 and at most %d", contract.AudioRecordMaxSeconds))
		return
	}
	done, ok := a.open(&a.speakers, audioSpeakerStreams)
	if !ok {
		wsrelay.HTTPError(w, http.StatusTooManyRequests, errTooManyAudio)
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(seconds*float64(time.Second))+10*time.Second)
	defer cancel()
	frames := make(chan []byte, audioQueueFrames)
	cmd, err := a.capture(ctx, rate, frames)
	if err != nil {
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "speaker capture unavailable")
		return
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	want := int(seconds*float64(rate)) * 2
	pcm := make([]byte, 0, want)
	for f := range frames {
		pcm = append(pcm, f...)
		if len(pcm) >= want {
			break
		}
	}
	if len(pcm) < want {
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "speaker capture stopped")
		return
	}
	pcm = pcm[:want]
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Content-Length", strconv.Itoa(44+len(pcm)))
	_, _ = w.Write(WAVHeader(rate, len(pcm)))
	_, _ = w.Write(pcm)
}

// WAVHeader is the 44-byte header of a 16-bit mono PCM WAV file holding n
// bytes of samples.
func WAVHeader(rate, n int) []byte {
	h := make([]byte, 44)
	le := binary.LittleEndian
	copy(h, "RIFF")
	le.PutUint32(h[4:], uint32(36+n)) // #nosec G115 -- bounded by the recording limit
	copy(h[8:], "WAVEfmt ")
	le.PutUint32(h[16:], 16)
	le.PutUint16(h[20:], 1)              // PCM
	le.PutUint16(h[22:], 1)              // mono
	le.PutUint32(h[24:], uint32(rate))   // #nosec G115 -- one of contract.AudioRates
	le.PutUint32(h[28:], uint32(rate*2)) // #nosec G115 -- one of contract.AudioRates
	le.PutUint16(h[32:], 2)
	le.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	le.PutUint32(h[40:], uint32(n)) // #nosec G115 -- bounded by the recording limit
	return h
}

// play plays an audio file (any format libsndfile reads: WAV, MP3, FLAC,
// Ogg) into the microphone. With wait=true it answers when playback ends;
// else once playback has started.
func (a *audioServer) play(w http.ResponseWriter, r *http.Request) {
	wait := r.URL.Query().Get("wait") == "true"
	done, ok := a.open(&a.mics, audioMicStreams)
	if !ok {
		wsrelay.HTTPError(w, http.StatusTooManyRequests, errTooManyAudio)
		return
	}
	release := done
	defer func() {
		if release != nil {
			release()
		}
	}()
	name := filepath.Join(a.dir, "play-"+strconv.FormatInt(a.next.Add(1), 10))
	f, err := safefile.CreateFile(name, 0o600)
	if err != nil {
		wsrelay.HTTPError(w, 500, "cannot store the audio file")
		return
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, audioPlayLimit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || n == 0 || n > audioPlayLimit {
		_ = os.Remove(name)
		wsrelay.HTTPError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the audio file must be 1 byte to %d MiB", audioPlayLimit>>20))
		return
	}
	// A playback that does not wait outlives the request.
	ctx := a.ctx
	if wait {
		ctx = r.Context()
	}
	cmd, err := a.command(ctx, "paplay", "--device="+audioMicInput, "--client-name=openbase-play", name)
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = os.Remove(name)
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "playback could not start")
		return
	}
	began := time.Now()
	exited := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		exited <- cmd.Wait()
		_ = os.Remove(name)
		close(ended)
	}()
	unreadable := func(err error) bool {
		if err != nil {
			wsrelay.HTTPError(w, http.StatusUnsupportedMediaType, "the file is not audio this session can play (WAV, MP3, FLAC or Ogg)")
			return true
		}
		return false
	}
	if !wait {
		// A file paplay cannot read fails at once; give it that moment.
		select {
		case err := <-exited:
			if unreadable(err) {
				return
			}
		case <-time.After(300 * time.Millisecond):
			stop := release
			release = nil
			go func() { <-ended; stop() }()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(contract.AudioPlayed{})
		return
	}
	err = <-exited
	if r.Context().Err() != nil {
		return
	}
	if unreadable(err) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(contract.AudioPlayed{Finished: true, DurationMS: time.Since(began).Milliseconds()})
}

var errAudioOff = errors.New("audio is off for this session: create it with browserSettings.audio true")
