### Connect Claude and other hosted assistants

- `OPENBASE_OAUTH=on` serves a sign-in for hosted assistants: add
  `https://your-server/mcp` as a custom connector in Claude, approve it on
  your server's own page with a project API key, and it can use that
  project's browsers and saved logins. Off by default; it needs an `https`
  public URL. [Guide](docs/guides/assistants.md).
- `openbase assistants list` and `openbase assistants revoke ID` (and
  `/v1/x/assistants`) show and end that access. Revoking closes the browsers
  the assistant opened.
- `wait_for_human` waits at most 200 seconds per call for an assistant that
  signed in, because hosted assistants give up on longer tool calls.
- `session_create` for a login another session holds says which session that is
  and how to continue in it, and a session `navigate` starts by itself names
  the project's saved logins.
