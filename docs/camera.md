# Session camera

A camera session has a virtual camera. Pages that call `getUserMedia`
get a video track that shows what you send it: a still image, a looping
video file, or frames you push one by one. You can change what it shows at
any time, and pages already using the camera switch at once, without
asking again. With [audio](audio.md) on as well, an agent can take part in
a web call with both a picture and a voice.

The camera is off unless you ask for it. A session without it starts
exactly as before. It needs no kernel module on the host (no
v4l2loopback): the camera lives inside the session's sandbox.

## Turn it on

REST:

```json
POST /v1/sessions
{"browserSettings": {"camera": true}}
```

MCP: `session_create camera=true`. Add `"audio": true` for a microphone.

The camera starts showing a dark grey picture. Pages see one camera; its
label is the path of the camera's file inside the sandbox. A camera session
always starts a new browser rather than one from the warm pool, which adds
the browser's normal start time (about a second). It is not available with
the headless-shell image.

## Permissions

A page needs the site's permission to use the camera or the microphone.
Grant it before the page asks, so no prompt appears:

```json
POST /v1/x/sessions/{id}/permissions
{"origin": "https://meet.example.com", "permissions": ["camera", "microphone"]}
```

- `origin` is an http or https origin; a full URL is cut to its origin.
- `permissions` takes `camera`, `microphone` (or `mic`),
  `notifications`, `clipboard` and `geolocation`, or the Chrome DevTools
  names (`videoCapture`, `audioCapture`, `clipboardReadWrite`,
  `clipboardSanitizedWrite`). Any other name is refused with `400`.
- Add `browserContextId` to grant in one browser context; by default the
  grant is for the browser's default context.
- A grant replaces earlier grants for the same origin and lasts for the
  rest of the session. If the browser restarts, the session's grants are
  made again with the next permissions call.
- `DELETE /v1/x/sessions/{id}/permissions` removes the default context's
  grants; add `?browserContextId=` to reset another context.
- Answers `204`.

Grants work in any session, with or without a camera.

A session with [audio](audio.md) on works differently: every page in it
can use the microphone (and the camera) without a grant and without a
prompt, because the audio session's browser accepts every media request.
Grants and `DELETE` change nothing there. To make pages need a grant,
create the session without audio (`browserSettings.audio` false, the
default) and grant each origin you trust; the page then gets no microphone
and, in a camera session, only the camera you granted.

MCP: `permissions_grant origin=https://meet.example.com permissions=["camera","microphone"]`.
It grants in the browser context the MCP connection drives.

## Show a file: `PUT /v1/x/sessions/{id}/camera`

Send the file as the request body. The answer says what the camera shows:

```sh
curl -X PUT --data-binary @face.png -H "X-BB-API-Key: $OPENBASE_API_KEY" \
  "https://openbase.example.com/v1/x/sessions/$SESSION/camera"
```

```json
{"source": "image", "format": "png", "frames": 1, "fps": 30, "width": 1280, "height": 720}
```

| Format | Shown as |
|---|---|
| PNG, JPEG | A still image. |
| GIF | A still image, or a loop at the GIF's own frame delays when animated. |
| YUV4MPEG2 (`.y4m`, 4:2:0) | A loop at the file's frame rate. |
| MJPEG (JPEG images one after another) | A loop at `?fps=` (1 to 60, default 10). |

The camera is 1280x720 at 30 frames a second. Pictures of another size are
scaled to fit and centred on black. Every PUT replaces what was shown
before; a loop plays until the next one.

To turn any video into a file the camera takes, use ffmpeg:

```sh
ffmpeg -i clip.mp4 -t 4 -vf "fps=15,scale=1280:720" -pix_fmt yuv420p clip.y4m
```

`GET /v1/x/sessions/{id}/camera` returns the same JSON for what is shown
now (`"source": "default"` before anything was sent).

## Push frames: `GET /v1/x/sessions/{id}/camera/frames`

A WebSocket, authenticated like any other call. Send each frame as one
binary message holding a JPEG or PNG image, at most 8 MiB. The camera shows
each frame as it arrives and keeps showing the last one, so you can send at
any rate up to 30 a second. A message that is not a JPEG or PNG image closes
the socket. The first frame stops a playing loop; a later PUT takes over
from the stream.

## MCP tools

| Tool | What it does |
|---|---|
| `camera_set` | Shows a file from `url` (http or https, public addresses only) or `base64` on the camera, in any format above; `fps` sets the rate of an MJPEG video. |
| `permissions_grant` | Grants a site's `origin` the `permissions` above, for the rest of the session. |

Both take `sessionId` or use the current session. Sessions from
`session_create camera=true` do not idle-sleep.

## Errors

| Status | When |
|---|---|
| `409` | The session was created without a camera (the camera calls only). |
| `404` | No such session in your project. |
| `400` | Bad `fps`, origin or permission name. |
| `413` | The file is empty or over 64 MiB. |
| `415` | The file is not one of the formats above, or a loop is too long. |
| `429` | A frame stream is already open on this session, or another file is still being shown (one `PUT` at a time). |
| `501` | The session's browser image is too old for the camera. |

## Limits

| Limit | Value |
|---|---|
| One file | 64 MiB |
| Frames in a loop | 64 (about 2 seconds at 30 fps, longer at lower rates) |
| A picture's size | 3840x2160 pixels (8.3 million), any shape |
| All of a GIF's frames together | 59 million pixels (64 frames of 1280x720) |
| A YUV4MPEG2 video's width or height | 7680, and 3840x2160 pixels in all |
| `PUT`s decoding at once, per session | 1 |
| One pushed frame | 8 MiB |
| Frame streams open at once, per session | 1 |

## How it works

Chromium's file-backed fake camera reads one 1280x720 YUV4MPEG2 frame from a
file in the sandbox, again and again. The session's agent writes each new
picture over that frame in place, so the page's track switches without
being stopped. Only Chromium's video capture service is started with the
fake camera, so the microphone stays the session's real audio input.
