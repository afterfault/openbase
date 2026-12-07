### Server

- `openbase serve` logs a warning at start when `OPENBASE_PUBLIC_URL` is `http` or `OPENBASE_CONNECT_URL` is `ws` on a host other than loopback: API keys and session signing keys would cross the network unencrypted. The loopback default (`openbase up`) gets no warning.
