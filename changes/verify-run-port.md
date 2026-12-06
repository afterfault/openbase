### MCP

- `verify_run` works on a server whose public URL names another port or host
  than the one it listens on, such as a stack started with
  `openbase up --port 9090`. It used to fail with "could not reach OpenBase";
  it now calls its own API and sessions on its listen address. Proofs and
  dashboard links still show the public URL.
