// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"bytes"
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
	"sync"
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
	// audioMicLatencyMS is the microphone stream's playback buffer;
	// audioStreamMicLatencyMS the duplex stream's, which trades some
	// tolerance of a client's jitter for a shorter delay.
	audioMicLatencyMS       = 60
	audioStreamMicLatencyMS = 30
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
	case path == contract.AgentPathAudioStream && r.Method == http.MethodGet:
		p, err := contract.ParseAudioStream(r.URL.Query())
		if err != nil {
			wsrelay.HTTPError(w, 400, err.Error())
			return
		}
		a.stream(w, r, p)
	case path == contract.AgentPathAudioRecord && r.Method == http.MethodGet:
		a.record(w, r, rate)
	case path == contract.AgentPathAudioPlay && r.Method == http.MethodPost:
		a.play(w, r)
	default:
		wsrelay.HTTPError(w, http.StatusNotFound, "Unknown agent endpoint")
	}
}

var errTooManyAudio = "too many audio streams are open on this session"

// audioFrame is frameMs of speaker PCM after AudioFrameHeader bytes of
// room for the duplex stream's header.
type audioFrame struct {
	// seq counts the frames captured before this one, delivered or not.
	seq uint32
	// at is when the frame's last sample was read, in Unix microseconds.
	at   int64
	data []byte
}

func (f audioFrame) pcm() []byte { return f.data[contract.AudioFrameHeader:] }

// capture starts parec on the speaker at rate; frames receives frames of
// frameMS until ctx ends or the process fails. When the consumer falls
// cap(frames) frames behind, the oldest is dropped.
func (a *audioServer) capture(ctx context.Context, rate, frameMS int, frames chan audioFrame) (*exec.Cmd, error) {
	cmd, err := a.command(ctx, "parec", append(pcmArgs(rate, audioSpeaker+".monitor"), "--latency-msec="+strconv.Itoa(frameMS), "--client-name=openbase-speaker")...)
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
		size := rate * frameMS / 1000 * 2
		rd := bufio.NewReaderSize(out, 4*size)
		for seq := uint32(0); ; seq++ {
			f := audioFrame{seq: seq, data: make([]byte, contract.AudioFrameHeader+size)}
			if _, err := io.ReadFull(rd, f.pcm()); err != nil {
				return
			}
			f.at = time.Now().UnixMicro()
			select {
			case frames <- f:
			default:
				// The consumer is a queue behind: live audio drops the oldest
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
	frames := make(chan audioFrame, audioQueueFrames)
	cmd, err := a.capture(ctx, rate, 20, frames)
	if err != nil {
		a.log.Warn("speaker capture could not start", "error", err.Error())
		_ = c.Close(websocket.StatusInternalError, "speaker capture unavailable")
		return
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	for f := range frames {
		wctx, wcancel := context.WithTimeout(ctx, audioWriteTimeout)
		err := c.Write(wctx, websocket.MessageBinary, f.pcm())
		wcancel()
		if err != nil {
			return
		}
	}
	if ctx.Err() == nil {
		_ = c.Close(websocket.StatusInternalError, "speaker capture stopped")
	}
}

// micPlayer plays raw PCM into the microphone through pacat, which takes it
// at the stream's real-time pace, so a writer sending faster is held back.
type micPlayer struct {
	in     *os.File
	cancel context.CancelFunc
	exited chan struct{}
	odd    []byte // a sample split across writes
	// written counts the bytes written to pacat.
	written int
}

// micReady is what pacat --verbose prints once its stream is playing into
// the server; startMic waits for it so nothing a client sends waits behind
// pacat's start.
const micReady = "Stream successfully created"

// startMic starts playback into the microphone at rate with a buffer of
// latencyMS and returns once pacat is ready; it ends with ctx.
func (a *audioServer) startMic(ctx context.Context, rate, latencyMS int) (*micPlayer, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd, err := a.command(ctx, "pacat", append(pcmArgs(rate, audioMicInput), "--playback", "--verbose", "--latency-msec="+strconv.Itoa(latencyMS), "--client-name=openbase-microphone")...)
	if err != nil {
		cancel()
		return nil, err
	}
	out, in, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Stdin = out
	status, err := cmd.StderrPipe()
	if err == nil {
		err = cmd.Start()
	}
	_ = out.Close()
	if err != nil {
		_ = in.Close()
		cancel()
		return nil, err
	}
	p := &micPlayer{in: in, cancel: cancel, exited: make(chan struct{})}
	ready := make(chan bool, 1)
	go func() {
		// Status lines end in \r or \n; once ready the rest is discarded.
		seen := []byte{}
		buf := make([]byte, 512)
		for {
			n, err := status.Read(buf)
			if seen != nil {
				seen = append(seen, buf[:n]...)
				if bytes.Contains(seen, []byte(micReady)) {
					ready <- true
					seen = nil
				} else if len(seen) > 4096 {
					seen = seen[len(seen)-64:]
				}
			}
			if err != nil {
				if seen != nil {
					ready <- false
				}
				_ = cmd.Wait()
				close(p.exited)
				return
			}
		}
	}()
	select {
	case ok := <-ready:
		if ok {
			return p, nil
		}
		err = errors.New("pacat exited before its stream was ready")
	case <-time.After(10 * time.Second):
		err = errors.New("pacat was not ready in 10 seconds")
	}
	cancel()
	<-p.exited
	return nil, err
}

// write queues PCM; it may end in the middle of a sample.
func (p *micPlayer) write(data []byte) error {
	data = append(p.odd, data...)
	p.odd = nil
	if len(data)%2 == 1 {
		p.odd = []byte{data[len(data)-1]}
		data = data[:len(data)-1]
	}
	n, err := p.in.Write(data)
	p.written += n
	return err
}

// finish lets what was written play out, for at most 5 seconds.
func (p *micPlayer) finish() {
	_ = p.in.Close()
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
		p.cancel()
		<-p.exited
	}
	p.cancel()
}

// mic plays PCM a WebSocket client sends into the microphone. A client
// sending faster than real time is held back by the socket.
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
	player, err := a.startMic(r.Context(), rate, audioMicLatencyMS)
	if err != nil {
		a.log.Warn("microphone playback could not start", "error", err.Error())
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "microphone unavailable")
		return
	}
	defer player.cancel()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	c.SetReadLimit(audioMicMessage)
	for {
		typ, data, err := c.Read(r.Context())
		if err != nil {
			break
		}
		if typ != websocket.MessageBinary {
			continue
		}
		if err := player.write(data); err != nil {
			player.cancel()
			_ = c.Close(websocket.StatusInternalError, "microphone playback stopped")
			return
		}
	}
	// What was sent still plays out; the session's end or a later stream
	// does not wait for it.
	player.finish()
}

// stream is the duplex stream: the speaker goes out as binary messages of
// one frame each (an AudioFrameHeader, then frameMs of PCM), and the PCM of
// each binary message the client sends plays into the microphone through
// a micFeed. Text messages carry contract.AudioStreamMessage both ways.
func (a *audioServer) stream(w http.ResponseWriter, r *http.Request, p contract.AudioStreamParams) {
	if !wsrelay.Upgrade(r) {
		wsrelay.HTTPError(w, 400, "WebSocket upgrade required")
		return
	}
	doneSpeaker, ok := a.open(&a.speakers, audioSpeakerStreams)
	if !ok {
		wsrelay.HTTPError(w, http.StatusTooManyRequests, errTooManyAudio)
		return
	}
	defer doneSpeaker()
	doneMic, ok := a.open(&a.mics, audioMicStreams)
	if !ok {
		wsrelay.HTTPError(w, http.StatusTooManyRequests, errTooManyAudio)
		return
	}
	defer doneMic()
	// Both ends start before the upgrade, so the client's first audio
	// plays at once and the first frame is live.
	player, err := a.startMic(r.Context(), p.Rate, audioStreamMicLatencyMS)
	if err != nil {
		a.log.Warn("microphone playback could not start", "error", err.Error())
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "microphone unavailable")
		return
	}
	defer player.cancel()
	// ctx is the speaker's; the microphone's outlives it so what the client
	// sent plays out after it closes.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	frames := make(chan audioFrame, p.QueueMS/p.FrameMS)
	capture, err := a.capture(ctx, p.Rate, p.FrameMS, frames)
	if err != nil {
		a.log.Warn("speaker capture could not start", "error", err.Error())
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "speaker capture unavailable")
		return
	}
	defer func() { cancel(); _ = capture.Wait() }()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	c.SetReadLimit(audioMicMessage)
	feed := newMicFeed(p.Rate)
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		feed.run(r.Context(), player)
	}()
	replies := make(chan contract.AudioStreamMessage, 8)
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		defer cancel()
		a.streamOut(ctx, c, p, frames, replies)
	}()
	var ended error
	for {
		typ, data, err := c.Read(ctx)
		if err == nil {
			if typ == websocket.MessageBinary {
				err = feed.push(ctx, data)
			} else {
				streamControl(feed, data, replies)
			}
		}
		if err != nil {
			ended = err
			break
		}
	}
	cancel()
	<-wrote
	feed.close()
	if websocket.CloseStatus(ended) == websocket.StatusNormalClosure {
		// The client closed the stream: what it sent still plays out.
		<-fed
		player.finish()
		return
	}
	// The client vanished (a dropped call): its audio stops at once, as if
	// it had sent clear, and its slots are free for its reconnect.
	feed.clear()
	<-fed
	player.cancel()
	<-player.exited
}

// streamOut writes the duplex stream's format message, then each speaker
// frame and each reply, until ctx ends or a write fails.
func (a *audioServer) streamOut(ctx context.Context, c *websocket.Conn, p contract.AudioStreamParams, frames chan audioFrame, replies chan contract.AudioStreamMessage) {
	text := func(m contract.AudioStreamMessage) error {
		b, _ := json.Marshal(m)
		wctx, wcancel := context.WithTimeout(ctx, audioWriteTimeout)
		defer wcancel()
		return c.Write(wctx, websocket.MessageText, b)
	}
	if text(contract.AudioStreamMessage{Type: "format", Encoding: "s16le", Rate: p.Rate, Channels: 1, FrameMS: p.FrameMS,
		FrameSamples: p.Rate * p.FrameMS / 1000, HeaderBytes: contract.AudioFrameHeader, QueueMS: p.QueueMS}) != nil {
		return
	}
	var sent uint32
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-replies:
			if text(m) != nil {
				return
			}
		case f, ok := <-frames:
			if !ok {
				if ctx.Err() == nil {
					_ = c.Close(websocket.StatusInternalError, "speaker capture stopped")
				}
				return
			}
			le := binary.LittleEndian
			le.PutUint32(f.data[0:], f.seq)
			le.PutUint32(f.data[4:], f.seq-sent)   // dropped so far
			le.PutUint64(f.data[8:], uint64(f.at)) // #nosec G115 -- a Unix time
			sent++
			wctx, wcancel := context.WithTimeout(ctx, audioWriteTimeout)
			err := c.Write(wctx, websocket.MessageBinary, f.data)
			wcancel()
			if err != nil {
				return
			}
		}
	}
}

// streamControl acts on one text message from a duplex stream's client.
// Unknown messages are ignored, so clients may send newer ones.
func streamControl(feed *micFeed, data []byte, replies chan contract.AudioStreamMessage) {
	var m contract.AudioStreamMessage
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch m.Type {
	case "ping":
		select {
		case replies <- contract.AudioStreamMessage{Type: "pong", ID: m.ID, ServerUS: time.Now().UnixMicro(), MicQueuedMS: feed.queuedMS()}:
		default: // a client pinging faster than it reads loses pongs
		}
	case "clear":
		feed.clear()
	}
}

// Microphone feed timing: the feed writes 10 ms chunks and keeps
// micFeedLead ahead of real time.
const (
	micFeedChunk = 10 * time.Millisecond
	micFeedLead  = 20 * time.Millisecond
	// micFeedLimit is how much audio a client may send ahead of real time
	// before the stream stops reading from it. Below it the stream reads at
	// once whatever the client sends, so a clear or a ping sent behind a
	// whole text-to-speech reply takes effect at once.
	micFeedLimit = 2 * time.Minute
	// micQuiet is the peak below which a chunk counts as quiet.
	micQuiet = 328 // -40 dBFS
)

// micFeed queues a duplex stream's microphone audio and plays it at real
// time, writing silence when the queue is empty so playback never stalls.
// Silence written while the client was streaming (its audio arrived late)
// would delay everything after it for good; the feed repays that debt by
// skipping as much quiet audio when the queue holds some.
type micFeed struct {
	bytesPerSec int
	mu          sync.Mutex
	buf         []byte
	odd         []byte
	closed      bool
	failed      bool
	lastPush    time.Time
	debt        time.Duration
	space       chan struct{}
}

func newMicFeed(rate int) *micFeed {
	return &micFeed{bytesPerSec: 2 * rate, space: make(chan struct{}, 1)}
}

func (f *micFeed) bytes(d time.Duration) int {
	return int(d.Milliseconds()) * f.bytesPerSec / 1000
}

func (f *micFeed) duration(n int) time.Duration {
	return time.Duration(n) * time.Second / time.Duration(f.bytesPerSec)
}

// push queues data, waiting while the queue is over micFeedLimit.
func (f *micFeed) push(ctx context.Context, data []byte) error {
	for {
		f.mu.Lock()
		if f.failed {
			f.mu.Unlock()
			return errors.New("microphone playback stopped")
		}
		if len(f.buf) < f.bytes(micFeedLimit) {
			data = append(f.odd, data...)
			f.odd = nil
			if len(data)%2 == 1 {
				f.odd = []byte{data[len(data)-1]}
				data = data[:len(data)-1]
			}
			f.buf = append(f.buf, data...)
			f.lastPush = time.Now()
			f.mu.Unlock()
			return nil
		}
		f.mu.Unlock()
		select {
		case <-f.space:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// take removes up to n bytes, skipping quiet chunks while there is debt.
func (f *micFeed) take(n int) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.debt > 0 && len(f.buf) > n && quiet(f.buf[:n]) {
		f.buf = f.buf[n:]
		f.debt -= f.duration(n)
	}
	n = min(n, len(f.buf))
	out := append([]byte(nil), f.buf[:n]...)
	f.buf = f.buf[n:]
	if len(f.buf) == 0 {
		f.buf = nil
		f.debt = 0 // nothing waits, so nothing is late
	}
	select {
	case f.space <- struct{}{}:
	default:
	}
	return out
}

// owe records silence written in place of late audio: the client sent
// something in the last 100 ms, so more is on its way.
func (f *micFeed) owe(d time.Duration) {
	f.mu.Lock()
	if time.Since(f.lastPush) < 100*time.Millisecond {
		f.debt += d
	}
	f.mu.Unlock()
}

func quiet(pcm []byte) bool {
	for i := 0; i+1 < len(pcm); i += 2 {
		if v := int16(binary.LittleEndian.Uint16(pcm[i:])); v > micQuiet || v < -micQuiet { // #nosec G115 -- a sample's bits
			return false
		}
	}
	return true
}

// clear drops the queued audio.
func (f *micFeed) clear() {
	f.mu.Lock()
	f.buf, f.odd, f.debt = nil, nil, 0
	f.mu.Unlock()
	select {
	case f.space <- struct{}{}:
	default:
	}
}

func (f *micFeed) queuedMS() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return int(f.duration(len(f.buf)).Milliseconds())
}

// close makes run return once the queue is empty.
func (f *micFeed) close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

// run writes the queue to player until ctx ends, a write fails, or the feed
// is closed and empty. It keeps micFeedLead written ahead of playback, not
// of the clock: when the host is busy, the audio server may play silence
// for a while (pacat or this loop was late), and audio written on the
// clock would then wait in pacat's pipe for good, so the delay would grow
// with every stall. The time playback lost behind the clock is owed like
// silence written, and repaid from quiet audio.
func (f *micFeed) run(ctx context.Context, player *micPlayer) {
	chunk, lead := f.bytes(micFeedChunk), f.bytes(micFeedLead)
	silence := make([]byte, chunk)
	tick := time.NewTicker(micFeedChunk / 2)
	defer tick.Stop()
	start := time.Now()
	var behind time.Duration // the most playback has lagged the clock
	for {
		unread, err := player.unread()
		if err != nil { // pace on the clock instead
			unread = max(0, player.written-f.bytes(time.Since(start)))
		}
		if lag := time.Since(start) - f.duration(player.written-unread); lag > behind {
			f.owe(lag - behind)
			behind = lag
		}
		for unread < lead {
			data := f.take(chunk)
			if len(data) == 0 {
				f.mu.Lock()
				closed := f.closed
				f.mu.Unlock()
				if closed {
					return
				}
				data = silence
				f.owe(micFeedChunk)
			}
			if player.write(data) != nil {
				f.closeWith()
				return
			}
			unread += len(data)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// closeWith ends a feed whose playback failed: queued audio is dropped and
// pushes no longer wait.
func (f *micFeed) closeWith() {
	f.mu.Lock()
	f.closed, f.failed = true, true
	f.buf = nil
	f.mu.Unlock()
	select {
	case f.space <- struct{}{}:
	default:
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
	frames := make(chan audioFrame, audioQueueFrames)
	cmd, err := a.capture(ctx, rate, 20, frames)
	if err != nil {
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "speaker capture unavailable")
		return
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	want := int(seconds*float64(rate)) * 2
	pcm := make([]byte, 0, want)
	for f := range frames {
		pcm = append(pcm, f.pcm()...)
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
