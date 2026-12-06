### Passkeys

- `browserSettings.passkeys: true` (and `passkeys` on `session_create`) relays
  the passkey requests of a session's pages to the person in control, who
  answers each one with their own authenticator from `<openbase-browser>` or
  the handoff page. A request made while the agent holds control is refused
  at once. New events `passkey.requested` and `passkey.ended`, endpoints
  `/live/{id}/passkeys`, and `answerPasskey` in `@openbase/embed`
  ([docs/passkeys.md](../docs/passkeys.md)).
- The control link the MCP `live_view` tool returns is now the agent's: it
  still watches and sends input, but it cannot take control as a person,
  answer passkey requests, or approve a held action unless
  `safeActions.mcpApprove` lets the agent approve (`403`). Embed control
  tokens, the control links of `GET /v1/sessions/{id}/debug` and handoff
  links work as before. The live view's actions list adds `canApprove`.
