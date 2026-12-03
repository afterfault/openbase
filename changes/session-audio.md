### Sessions

- `browserSettings.audio: true` gives a session a virtual speaker and microphone. Pages play sound and get the microphone without a prompt. Sessions without it are unchanged and run no audio server. See [docs/audio.md](../docs/audio.md).
- `GET /v1/x/sessions/{id}/audio/speaker` streams what the session plays, and `GET /v1/x/sessions/{id}/audio/mic` plays what you send into its microphone: WebSockets of raw 16-bit mono PCM at 48000 Hz, or 8000, 16000 or 24000 with `rate`.
- The browser image includes `pulseaudio` and `pulseaudio-utils`.

### MCP

- `session_create` takes `audio`. New tools `audio_record` (the speaker for up to 120 seconds, saved as a WAV file) and `audio_play` (a WAV, MP3, FLAC or Ogg file from a URL or base64 into the microphone).
