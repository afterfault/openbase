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

Both streams are WebSockets on the API, authenticated like any other call
(`X-BB-API-Key` or `Authorization: Bearer`), and belong to one session.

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

### Errors

| Status | When |
|---|---|
| `409` | The session was created without audio. |
| `404` | No such session in your project. |
| `400` | `rate` is not one of the four rates, or the request is not a WebSocket upgrade. |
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
| Speaker streams and `audio_record` recordings open at once, per session | 4 |
| Microphone streams and `audio_play` playbacks at once, per session | 2 |
| One `audio_record` | 120 seconds |
| One `audio_play` file | 32 MiB |
| One microphone message | 64 KiB |
| Speaker audio held for a slow client | 1 second, then the oldest is dropped |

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
