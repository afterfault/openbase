// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Command audio-stream talks to an OpenBase session's duplex audio stream
// (docs/audio.md): it writes what the session's pages play to a file and
// plays a file of PCM into the session's microphone, at real time, over one
// WebSocket. Every second it prints how many frames arrived, how many were
// dropped, the loudest sample, and how old the newest frame was.
//
//	eval "$(openbase up | grep '^  export')"
//	go run ./examples/audio-stream -page https://example.com -seconds 10 -out speaker.raw
//	go run ./examples/audio-stream -session $SESSION -in hello-16k.raw
//
// Files are raw PCM: signed 16-bit little-endian mono at -rate. Convert
// with ffmpeg, for example "ffmpeg -i hello.mp3 -f s16le -ar 16000 -ac 1 hello-16k.raw".
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// headerBytes is the size of the header before each speaker frame's PCM.
const headerBytes = 16

// frame is one speaker frame as the stream sends it.
type frame struct {
	seq, dropped uint32
	captured     time.Time // when the session's agent read its last sample
	pcm          []byte
}

func parseFrame(b []byte) (frame, error) {
	if len(b) < headerBytes {
		return frame{}, fmt.Errorf("frame of %d bytes", len(b))
	}
	le := binary.LittleEndian
	return frame{
		seq:      le.Uint32(b[0:]),
		dropped:  le.Uint32(b[4:]),
		captured: time.UnixMicro(int64(le.Uint64(b[8:]))), // #nosec G115 -- a Unix time
		pcm:      b[headerBytes:],
	}, nil
}

// message is a text message on the stream.
type message struct {
	Type         string `json:"type"`
	Rate         int    `json:"rate,omitempty"`
	FrameMS      int    `json:"frameMs,omitempty"`
	FrameSamples int    `json:"frameSamples,omitempty"`
	QueueMS      int    `json:"queueMs,omitempty"`
	ID           int64  `json:"id,omitempty"`
	ServerUS     int64  `json:"serverUs,omitempty"`
}

func main() {
	session := flag.String("session", "", "session id; empty creates an audio session and releases it at the end")
	page := flag.String("page", "", "open this URL in a new tab of the session first")
	rate := flag.Int("rate", 16000, "sample rate: 8000, 16000, 24000 or 48000")
	frameMS := flag.Int("frame", 20, "frame length in ms: 10 or 20")
	queueMS := flag.Int("queue", 200, "speaker audio the server holds for a slow client, in ms")
	seconds := flag.Float64("seconds", 10, "how long to stream")
	out := flag.String("out", "", "write the speaker's PCM to this file")
	in := flag.String("in", "", "play this file of PCM into the microphone")
	flag.Parse()
	log.SetFlags(0)

	base := strings.TrimRight(env("BROWSERBASE_BASE_URL", "http://localhost:8080"), "/")
	key := env("OPENBASE_API_KEY", os.Getenv("BROWSERBASE_API_KEY"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*seconds*float64(time.Second)))
	defer cancel()

	id := *session
	if id == "" {
		created, err := createSession(base, key)
		if err != nil {
			log.Fatal(err)
		}
		id = created.ID
		defer release(base, key, id)
		if *page != "" {
			if err := openTab(created.ConnectURL, *page); err != nil {
				log.Fatal(err)
			}
		}
		log.Printf("session %s", id)
	} else if *page != "" {
		log.Fatal("-page needs a session this program creates")
	}

	u := "ws" + strings.TrimPrefix(base, "http") + "/v1/x/sessions/" + id + "/audio/stream?rate=" + strconv.Itoa(*rate) +
		"&frameMs=" + strconv.Itoa(*frameMS) + "&queueMs=" + strconv.Itoa(*queueMS)
	c, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: http.Header{"X-BB-API-Key": {key}}}) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		if resp != nil {
			log.Fatalf("audio stream: HTTP %d: %v", resp.StatusCode, err)
		}
		log.Fatalf("audio stream: %v", err)
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	c.SetReadLimit(1 << 20)

	var sink io.Writer
	sink = io.Discard
	if *out != "" {
		f, err := os.Create(*out) //nolint:forbidigo // a standalone client writes the file its user names
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close() //nolint:errcheck // written through w below
		sink = f
	}
	if *in != "" {
		pcm, err := os.ReadFile(*in)
		if err != nil {
			log.Fatal(err)
		}
		go speak(ctx, c, pcm, *rate, *frameMS)
	}
	go ping(ctx, c)
	if err := listen(ctx, c, sink); ctx.Err() == nil {
		log.Fatal(err)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

// offsetUS is the server clock minus this machine's, in microseconds, from
// the last ping; it turns a frame's capture time into an age.
var offsetUS atomic.Int64

// listen reads the stream until ctx ends, writing the PCM to sink and a
// line of statistics every second.
func listen(ctx context.Context, c *websocket.Conn, sink io.Writer) error {
	var frames, peak int
	var dropped uint32
	var age time.Duration
	tick := time.Now()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return err
		}
		if typ == websocket.MessageText {
			var m message
			if err := json.Unmarshal(data, &m); err != nil {
				return err
			}
			switch m.Type {
			case "format":
				log.Printf("format: %d Hz, %d ms frames (%d samples), server queue %d ms", m.Rate, m.FrameMS, m.FrameSamples, m.QueueMS)
			case "pong":
				now := time.Now().UnixMicro()
				offsetUS.Store(m.ServerUS - (m.ID+now)/2)
			}
			continue
		}
		f, err := parseFrame(data)
		if err != nil {
			return err
		}
		if _, err := sink.Write(f.pcm); err != nil {
			return err
		}
		frames++
		dropped = f.dropped
		age = time.Since(f.captured.Add(-time.Duration(offsetUS.Load()) * time.Microsecond))
		for i := 0; i+1 < len(f.pcm); i += 2 {
			v := int(int16(binary.LittleEndian.Uint16(f.pcm[i:]))) // #nosec G115 -- a sample's bits
			peak = max(peak, v, -v)
		}
		if time.Since(tick) >= time.Second {
			log.Printf("frames %d, dropped %d in all, peak %d, newest frame %d ms old", frames, dropped, peak, age.Milliseconds())
			frames, peak, tick = 0, 0, time.Now()
		}
	}
}

// speak sends pcm into the microphone one frame at a time, at real time.
// Sending faster works too: the server holds the socket back while it
// plays, and a {"type":"clear"} message drops what it has not played yet.
func speak(ctx context.Context, c *websocket.Conn, pcm []byte, rate, frameMS int) {
	size := rate * frameMS / 1000 * 2
	t := time.NewTicker(time.Duration(frameMS) * time.Millisecond)
	defer t.Stop()
	for i := 0; i < len(pcm); i += size {
		if err := c.Write(ctx, websocket.MessageBinary, pcm[i:min(i+size, len(pcm))]); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
	log.Printf("sent %.1f s into the microphone", float64(len(pcm))/float64(2*rate))
}

// ping asks for the server's clock every second; the id is this
// machine's clock when it was sent.
func ping(ctx context.Context, c *websocket.Conn) {
	for {
		b, _ := json.Marshal(message{Type: "ping", ID: time.Now().UnixMicro()})
		if c.Write(ctx, websocket.MessageText, b) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

type created struct {
	ID         string `json:"id"`
	ConnectURL string `json:"connectUrl"`
}

func createSession(base, key string) (created, error) {
	var s created
	body, status, err := call(http.MethodPost, base+"/v1/sessions", key, `{"browserSettings":{"audio":true}}`)
	if err != nil {
		return s, err
	}
	if status != http.StatusCreated {
		return s, fmt.Errorf("create session: HTTP %d: %s", status, body)
	}
	return s, json.Unmarshal(body, &s)
}

func release(base, key, id string) {
	if _, status, err := call(http.MethodPost, base+"/v1/sessions/"+id, key, `{"status":"REQUEST_RELEASE"}`); err != nil || status != http.StatusOK {
		log.Printf("release session %s: HTTP %d %v", id, status, err)
	}
}

func call(method, url, key, body string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-BB-API-Key", key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close() //nolint:errcheck // read in full
	b, err := io.ReadAll(resp.Body)
	return b, resp.StatusCode, err
}

// openTab opens url in a new tab over the session's CDP socket.
func openTab(connect, url string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, connect, nil) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		return err
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	cmd, _ := json.Marshal(map[string]any{"id": 1, "method": "Target.createTarget", "params": map[string]any{"url": url}})
	if err := c.Write(ctx, websocket.MessageText, cmd); err != nil {
		return err
	}
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return err
		}
		var r struct {
			ID    int
			Error *struct{ Message string }
		}
		if json.Unmarshal(data, &r) == nil && r.ID == 1 {
			if r.Error != nil {
				return errors.New("open tab: " + r.Error.Message)
			}
			return nil
		}
	}
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
