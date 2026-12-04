### Passkeys

- `browserSettings.passkeys: true` (and `passkeys` on `session_create`) relays
  the passkey requests of a session's pages to the person in control, who
  answers each one with their own authenticator from `<openbase-browser>` or
  the handoff page. A request made while the agent holds control is refused
  at once. New events `passkey.requested` and `passkey.ended`, endpoints
  `/live/{id}/passkeys`, and `answerPasskey` in `@openbase/embed`
  ([docs/passkeys.md](../docs/passkeys.md)).
