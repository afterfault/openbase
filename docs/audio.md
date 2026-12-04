# Session audio

An audio session has a virtual speaker and a virtual microphone. Pages play
sound into the speaker, and you can stream it out as raw PCM: to a
speech-to-text program, to a file, or to your own audio pipeline. Whatever you
send into the microphone is what pages hear when they call `getUserMedia`,
so an agent can speak in a web call or test a voice app.

Audio is off unless you ask for it. A session without it runs no audio
server and starts exactly as before.

## Turn it on

REST:

```json
POST /v1/sessions
{"browserSettings": {"audio": true}}
```

MCP: `session_create audio=true`.

In an audio session:

- Chromium plays sound without a user gesture (autoplay is allowed).
- Pages get the microphone without a permission prompt.
- The speaker is the default output and the microphone the default input,
  so pages need no device choice.

An audio session always starts a new browser rather than one from the warm
pool, which adds the browser's normal start time (about a second). It is not
available with the headless-shell image.

## Format

Every stream is raw PCM: signed 16-bit little-endian samples, one channel
(mono), with no header. The sample rate is 48000 Hz unless you pass
`rate`: one of `8000`, `16000`, `24000` or `48000`. Most
speech-to-text services take 16000. OpenBase converts the rate for you.

## Streams

The streams are WebSockets on the API, authenticated like any other call
(`X-BB-API-Key` or `Authorization: Bearer`), and belong to one session.
A voice agent wants the [duplex stream](#duplex-stream): speaker and
microphone on one socket, small frames, and a bound on how stale audio can
get. The speaker and microphone streams below are the simplest way to pipe
audio to or from a program.

### Speaker: `GET /v1/x/sessions/{id}/audio/speaker?rate=16000`

Sends binary messages of 20 ms of audio each (`rate / 50` samples), for as
long as the socket is open. Silence is sent as zeros, so the stream keeps
time. Messages you send are ignored.

If your client reads slower than real time, up to one second of audio waits
for it; past that, the oldest audio is dropped so the stream stays live. A
client that takes nothing for 10 seconds is disconnected.

### Microphone: `GET /v1/x/sessions/{id}/audio/mic?rate=16000`

Send binary messages of PCM in the format above, at most 64 KiB each. They
play into the microphone in order. Playback runs at real time, so a client
that sends faster is held back by the socket (TCP backpressure); nothing is
dropped. A message may end in the middle of a sample. When you close the
socket, what you already sent finishes playing.

### Duplex stream

`GET /v1/x/sessions/{id}/audio/stream?rate=16000&frameMs=20&queueMs=200`

One WebSocket carries the speaker out and the microphone in.

| Parameter | Values | Default |
|---|---|---|
| `rate` | `8000`, `16000`, `24000` or `48000` Hz, both directions | `48000` |
| `frameMs` | `10` or `20`: the length of each speaker frame | `20` |
| `queueMs` | `frameMs` to `2000`: speaker audio held for a client that reads slowly | `200` |

The server starts the speaker capture and the microphone playback before it
answers the upgrade, so the first frame is live and the first audio you send
plays at once.

#### From the server

The first message is text and describes the stream:

```json
{"type":"format","encoding":"s16le","rate":16000,"channels":1,"frameMs":20,"frameSamples":320,"headerBytes":16,"queueMs":200}
```

Then each speaker frame is one binary message: a 16-byte header, then
`frameSamples` samples of PCM (signed 16-bit little-endian, mono).

| Bytes | Type | Field |
|---|---|---|
| 0-3 | uint32, little-endian | `sequence`: the frame's number since the stream opened, from 0. Dropped frames are counted too, so a gap is audio you missed. |
| 4-7 | uint32, little-endian | `dropped`: how many frames were dropped for this client so far. |
| 8-15 | int64, little-endian | `capture time`: when the session read the frame's last sample, in Unix microseconds on the server's clock. Frames read together (at the start of a stream) share it. |
| 16- | int16 samples, little-endian | the PCM |

The server also sends text messages: a `pong` for each `ping` (below).
Ignore types you do not know; later versions may add some.

#### From the client

- **Binary messages** are PCM for the microphone, in the stream's format, at
  most 64 KiB each. A message may end in the middle of a sample. Audio
  plays in order, at real time, as soon as it arrives; you may send faster
  than real time (a whole text-to-speech reply at once) and the server
  queues it. The server reads up to two minutes of queued audio at once,
  so a `clear` or `ping` you send behind a whole reply is acted on at
  once. Past two minutes queued, it stops reading the socket until there is
  room (TCP backpressure): a `clear` or `ping` sent then waits behind that
  audio, and the stream stays open.
- `{"type":"clear"}` drops the microphone audio queued and not yet played,
  for when the person talks over the agent. What is already in the
  browser's input buffer (about 30 ms) still plays.
- `{"type":"ping","id":<any JSON value>}` is answered with
  `{"type":"pong","id":<the same>,"serverUs":<the server's clock, Unix microseconds>,"micQueuedMs":<microphone audio waiting>}`.
  `micQueuedMs` is left out when nothing waits. To turn capture times into
  ages on your machine, estimate the server's clock offset as
  `serverUs - (sent + received) / 2`, with `sent` and `received` your
  own clock when you sent the ping and got the pong.

Other text messages are ignored.

When you close the socket, the microphone audio you already sent finishes
playing (send `clear` first to stop it), and the stream's slots stay taken
until it has. If the connection drops instead (the socket ends with no
close message, or the client answers no ping for 10 seconds), the queued
audio stops at once, as if you had sent `clear`, and the slots are free
for your reconnect.

#### Slow clients

A client that reads the speaker slower than real time loses the oldest
frames, never the newest:

- The server pings the client every 50 ms. A WebSocket client answers a
  ping only after reading everything sent before it, so each answer says
  how far the client has read. At most `queueMs`, plus a round trip, plus
  100 ms of audio is sent and unread; the rest waits in a queue of
  `queueMs`, which drops its oldest frame when full. Operating-system
  socket buffers along the way never fill with seconds of old audio.
- `sequence` gaps and `dropped` show what was dropped.
- A client that answers no ping, or takes no message, for 10 seconds is
  disconnected. A client whose microphone audio the server is not reading
  yet (past two minutes queued) cannot answer pings, so it is not
  disconnected while it is still sending.

Every common WebSocket library, and every browser, answers pings by
itself; nothing is needed in your code.

The microphone direction drops nothing. If your audio arrives late (the
network stalled), the server plays silence meanwhile rather than wait;
later, while the audio queued behind that silence is quiet (below
-40 dBFS), it skips as much of it, so a live microphone stream does not
drift further and further behind. Audio you send ahead of real time is
never skipped.

#### Latency

Measured by `TestSessionAudioStream` (`cmd/openbase`) on one Linux host,
with the client on the same host as the server, and the session's browser
in its container. Each figure is the median of 12 trials (p90 in
brackets) in two runs on a busy shared host; the network between your
client and the server adds to it.

| Direction | 10 ms frames | 20 ms frames |
|---|---|---|
| Page tone to client (speaker) | 46 ms (47 ms); 45 ms (52 ms) | 54 ms (54 ms); 53 ms (59 ms) |
| Client audio to the page's `getUserMedia`, a live stream (audio sent all the time) | | 111 ms (124 ms); 102 ms (107 ms) |
| Client audio to the page's `getUserMedia`, bursts (audio sent only while speaking) | | 98 ms (109 ms); 93 ms (100 ms) |
| `clear` to silence in the page | | 156 ms; 143 ms |
| `clear` behind 90 seconds of queued audio to silence in the page | | 159 ms; 130 ms |

Within a stream the microphone figure holds steady: over a 60-second
stream with a trial every 2 seconds, the median of the first six trials
and of the last six differed by under 10 ms (live stream: 193 and 201 ms;
bursts: 197 and 191 ms). It differs between runs with the host's load: earlier
runs on the same host measured 145 to 340 ms, and the 60-second stream
about 190 ms, so plan for 100 to 350 ms on a loaded host. When the host starves the session
of CPU, the microphone falls behind; the server then skips quiet audio to
catch up instead of keeping the backlog. In a test that held the session
to a third of a CPU for 15 seconds, a live stream's latency rose from
about 110 ms to about 225 ms and stayed there, and bursts barely moved
(about 190 to 200 ms), where before this fix both kept climbing (to 456
and 624 ms).

The speaker figure runs from the moment a page starts a Web Audio tone to
the moment the client has the frame holding its start. The microphone
figure runs from the moment the client writes the first frame of a tone to
the moment an AudioWorklet on the page sees it in its `getUserMedia`
input. Almost all of it is buffering inside the session: the server keeps
about 20 ms of microphone audio ahead of what the audio server has played and the audio server about
30 ms, so a busy host never runs dry, and Chromium adds its own capture
buffering and input processing. The WebSocket itself adds little: a ping
on the same host comes back in about 3 ms. 20 ms frames are the safer
choice; 10 ms frames send twice the messages for the same latency.

#### Why a WebSocket and not WebRTC

The speaker direction meets the target of about 100 ms one way, and the
microphone's extra time is spent inside the session, where WebRTC would
not change it. WebRTC (with Opus over UDP) would help on lossy
long-distance links, where
a lost TCP packet holds up the audio behind it, but it needs UDP between
your client and the server (sessions send no direct UDP; a server behind
a TCP-only load balancer has none), ICE and TURN, and an Opus encoder and
jitter buffer on your side. Speech-to-text and text-to-speech services and
voice agent frameworks take raw PCM over a WebSocket, so this stream fits
them with no glue. Since stale speaker audio is dropped on the server, a
loss holds the stream back by a retransmission, not by a growing backlog.

#### Example client

[examples/audio-stream](../examples/audio-stream/main.go) is a complete Go
client: it opens a duplex stream, writes the speaker to a file, plays a
file into the microphone at real time, and prints frames, drops, the peak
level and the age of the newest frame every second.

```sh
eval "$(openbase up | grep '^  export')"
go run ./examples/audio-stream -page https://example.com -seconds 10 -out speaker.raw
go run ./examples/audio-stream -session $SESSION -in hello-16k.raw
```

### Errors

| Status | When |
|---|---|
| `409` | The session was created without audio. |
| `404` | No such session in your project. |
| `400` | `rate` is not one of the four rates, `frameMs` or `queueMs` is out of range, or the request is not a WebSocket upgrade. |
| `503` | The session's audio server could not start the stream. |
| `429` | The session already has as many streams of that kind open as it allows (see Limits). |

Closing a stream, or a stream failing, never ends the session.

## MCP tools

| Tool | What it does |
|---|---|
| `audio_record` | Records the speaker for `seconds` (default 5, at most 120) at `sampleRate` (default 48000) and saves a WAV file (16-bit mono) as an artifact. Returns a download link and the peak and RMS level, so an agent can tell silence from sound. |
| `audio_play` | Plays a WAV, MP3, FLAC or Ogg file into the microphone, from `url` (http or https, public addresses only) or `base64`, at most 32 MiB. Returns when playback ends; `wait=false` returns once it has started. |

Both name the session with `sessionId` or use the current one. On a session
without audio they answer `session … has no audio: start one with
session_create audio true`.

Sessions from `session_create audio=true` do not idle-sleep, so a call they
are listening to keeps playing between tool calls.

## Example: speech to text

Stream a session's speaker at 16 kHz into any speech-to-text program that
reads raw PCM on standard input. With [websocat](https://github.com/vi/websocat):

```sh
websocat --binary -H "X-BB-API-Key: $OPENBASE_API_KEY" \
  "wss://openbase.example.com/v1/x/sessions/$SESSION/audio/speaker?rate=16000" \
  | your-stt-program --format s16le --rate 16000 --channels 1
```

Or in Python, to handle each 20 ms frame yourself:

```python
import asyncio, os, websockets

async def main():
    url = f"wss://openbase.example.com/v1/x/sessions/{os.environ['SESSION']}/audio/speaker?rate=16000"
    async with websockets.connect(url, additional_headers={"X-BB-API-Key": os.environ["OPENBASE_API_KEY"]}) as ws:
        async for frame in ws:  # 640 bytes: 320 samples, 20 ms
            handle(frame)

asyncio.run(main())
```

To save the audio instead, pipe it to ffmpeg:
`ffmpeg -f s16le -ar 16000 -ac 1 -i - call.wav`.

## Example: speak in a web call

1. Create an audio session and open the call's page; sign in through the
   live view if it asks (`handoff` in MCP), and join the call.
2. Send speech into the microphone. From MCP:

   ```
   audio_play url=https://example.com/hello.mp3
   ```

   From your own program, stream PCM to the microphone socket, for example
   the output of a text-to-speech program:

   ```sh
   your-tts-program "Hello everyone" --format s16le --rate 16000 --channels 1 \
     | websocat --binary -H "X-BB-API-Key: $OPENBASE_API_KEY" \
       "wss://openbase.example.com/v1/x/sessions/$SESSION/audio/mic?rate=16000"
   ```

3. Listen to the others on the speaker stream, as in the example above.

Sessions send no direct UDP, so WebRTC calls connect through the call
service's TCP or TLS relays.

## Limits

| Limit | Value |
|---|---|
| Speaker streams and `audio_record` recordings open at once, per session (a duplex stream counts as one) | 4 |
| Microphone streams and `audio_play` playbacks at once, per session (a duplex stream counts as one) | 2 |
| One `audio_record` | 120 seconds |
| One `audio_play` file | 32 MiB |
| One microphone message | 64 KiB |
| Speaker audio held for a slow client | 1 second (duplex stream: `queueMs`), then the oldest is dropped |
| Microphone audio queued on a duplex stream | 30 seconds, then the socket is held back |

## Not included

- A camera: add `"camera": true` for one ([camera.md](camera.md)).
- Separate tracks per speaker: the speaker stream is everything the browser
  plays, mixed.
- Audio in session recordings: recordings and `record_flow` videos are
  silent.

## How it works

The session's agent starts a PulseAudio server inside the sandbox, with no
network access and no system or user configuration. A null sink is
Chromium's output (the speaker); a second null sink feeds a source that is
Chromium's input (the microphone). The speaker stream reads the sink's
monitor; the microphone stream and `audio_play` write into the second sink.
The browser image includes `pulseaudio` and `pulseaudio-utils`.
