# Activity event schemas

One JSON Schema (draft 2020-12) per event type of the session activity stream
(`GET /v1/x/sessions/{id}/events`). Every event has the same envelope:

| Field | Meaning |
|---|---|
| `v` | Envelope version, `1`. A breaking change gets a new version. |
| `seq` | Per-session sequence number, increasing by one per event. Resume with `Last-Event-ID` or `?after=`. |
| `type` | The event type, the schema file's name. |
| `time` | When the server stored the event (RFC 3339). |
| `sessionId` | The session. |
| `data` | The type's fields. New optional fields may be added in version 1, so ignore fields you don't know. |

`docs/embed.md` describes each event. The integration test `TestEmbed`
validates every event the server sends against these files.
