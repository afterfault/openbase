### Sessions

- `browserSettings.camera: true` gives a session a virtual camera. `PUT /v1/x/sessions/{id}/camera` shows a PNG, JPEG or GIF image (an animated GIF loops), a YUV4MPEG2 video or an MJPEG video; `GET /v1/x/sessions/{id}/camera/frames` is a WebSocket that shows each JPEG or PNG frame you send. Pages already using the camera switch at once. No kernel module is needed. Sessions without it are unchanged. See [docs/camera.md](../docs/camera.md).
- `POST /v1/x/sessions/{id}/permissions` grants an origin the camera, microphone, notifications, clipboard or geolocation for the rest of the session; `DELETE` resets the grants.

### MCP

- `session_create` takes `camera`. New tools `camera_set` (a file from a URL or base64 onto the camera) and `permissions_grant` (an origin's permissions, so no prompt appears).
