### Stealth

- Service workers install in stealth sessions. Before, `navigator.serviceWorker.register` never finished there, and sites that wait for a service worker could hang.
- Logging a value runs a page's own code as often as in a browser with no DevTools client, also for errors inside objects and arrays, and `console.table` is no longer much slower than `console.log`. A test compares a stealth session with an ordinary Chromium on every change. A CDP client now receives a stealth session's tables as `log` messages.
- The MCP tools type and click in a stealth session with real pointer movement and key presses by default: about 0.2 seconds a click and 25 ms a character. `browserSettings.humanInput: false` sends input at once as before; `true` is a person's pace.
- Typed keys carry their code, key code and Shift with `humanInput: true`.
- Web Bluetooth is present, as in Chrome on Windows.
- [Stealth](docs/stealth.md) says what sites check, how a stealth session answers, and how it compares with hosted stealth browsers.

### Sessions

- Every session with a display gets a desktop-sized screen that its window fits on, not only stealth ones ([#237](https://github.com/afterfault/openbase/issues/237)). The viewport is as before.
