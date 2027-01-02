# Stealth: agents that browse as your own Chrome

Stealth lets an agent use the web as you do: signed in as you, from your own
internet connection, in a browser that presents one consistent desktop
Chrome. It is part of the open-source server, on by default for
saved logins, with no stealth tier and no per-hour price.

- **26 of 30** large retail, airline, hotel and bank pages loaded clean
  through a [home exit](home-exit.md), and one more with a CAPTCHA widget on
  it. The address does most of that work, which is why OpenBase can use yours:
  from a data-centre address, 21 loaded clean
  ([results](benchmarks.md#real-sites)).
- **Passes BrowserScan, deviceandbrowserinfo.com and bot.sannysoft.com**
  ([detectors](benchmarks.md#detectors) lists every page tested, including
  the ones that still flag something).
- **Compared with an ordinary Chromium on every change.** A
  [parity test](benchmarks.md#parity-with-an-ordinary-chromium) loads one page
  in a stealth session and in the same Chromium started by hand, and fails
  when any of 296 answers differ.
- **Your address, not a shared pool.** A home exit sends the session through
  your own laptop or home machine, so a site sees the connection you already
  use.
- **A person when a site asks for one.** OpenBase spots a CAPTCHA or bot check
  and hands your agent a link; you answer it in the real page and the agent
  carries on.

## Quick start

```sh
openbase login https://example.com/login   # sign in once, in a live view
openbase exit create home                  # optional: browse from your own connection
```

`openbase login` saves a personal context with your locale and time zone.
Every session that uses it runs in stealth:

```json
POST /v1/sessions
{"browserSettings": {"context": {"id": "CONTEXT_ID"}}, "egress": {"exit": "home"}}
```

Without a saved login, ask for it: `{"browserSettings": {"stealth": true}}`.
Over MCP, `session_create` takes the same `stealth` field.

## What sites check, and what OpenBase does

| What a site checks | In a stealth session | Checked by |
|---|---|---|
| **Where you connect from.** Data-centre addresses are refused most | A [home exit](home-exit.md) or your own proxy; the time zone and language follow it | [30 real sites](benchmarks.md#real-sites-from-a-home-exit-2-december-2026) |
| **The TLS and HTTP/2 handshake** | Chromium's own, end to end. Nothing imitates it, and the proxy relays it untouched | `TestFingerprintMatchesChromium` |
| **Browser identity**: user agent, Client Hints, platform, GPU, fonts, voices, screen | One desktop Chrome on Windows, the same in headers, pages, frames and every kind of worker | `TestStealthIdentityInChromium` |
| **Traces of remote control**: automation flags, console and DevTools probes, slow `console.table` | For every probe in the test, the same answer as a Chromium nobody is controlling | `TestStealthParityWithOrdinaryChromium` |
| **How you type and click** | A pointer that travels, a button that is held, and real key presses with their codes | `TestRealBriskInput` |
| **Whether a person is there** | The challenge is found and handed to you ([below](#captchas-and-bot-challenges)) | `TestChallengeDetector` |

## OpenBase or a hosted stealth browser

| | OpenBase | Hosted stealth browsers, such as [Steel](https://steel.dev/blog/stealth-browser) and [Browser Use Cloud](https://docs.browser-use.com/cloud/browser/stealth) |
|---|---|---|
| Runs on | Your laptop, server or Kubernetes | The vendor's cloud |
| Your logins are kept | Encrypted on your own machine | With the vendor |
| Leaves from | Your own connection (home exit) or your proxy | The vendor's network or proxies |
| CAPTCHAs | Handed to you, in the live page | Solved by the vendor's service |
| What the agent may do | [Safe-action holds](safe-actions.md), [navigation policies](navigation-policies.md) and signed [receipts](receipts.md) work the same in stealth | Depends on the vendor |
| Price | Free and open source | Per browser-hour or by plan |

Choose OpenBase when an agent acts for you, in your accounts. Choose a hosted
service when you need a pool of residential addresses or automatic CAPTCHA
solving, which OpenBase does not offer.

## Personal or automation

A session can run in one of two ways:

- **Personal.** The browser is the person's own: their saved login, their
  locale and time zone, leaving through their network or their proxy. This is
  stealth mode.
- **Automation.** Tests, evals, CI checks and agents working for themselves.
  These sessions can sign their requests as an agent with
  [Web Bot Auth](web-bot-auth.md), so a site that welcomes agents can let them
  in on purpose.

Stealth does not change what a session is allowed to do. Use it for your own
accounts and for automation a site's terms allow.

## When stealth is on

| Session | Stealth |
|---|---|
| `browserSettings.stealth: true` or `false` | what it says, always |
| `browserSettings.advancedStealth: true` (the Browserbase name) | on |
| `browserSettings.mode: "personal"` | on |
| `browserSettings.mode: "automation"` | off |
| started with a context from `openbase login`, or any context created with `"personal": true` | on |
| anything else (test forks, plain API sessions) | off |

`openbase verify` (and its GitHub Action), the eval tasks and the bench send
`mode: "automation"`, so they never run in stealth, even when a check starts
from a login saved by `openbase login`.

The project's default can change the last three rows:

```sh
curl -X PUT "$OPENBASE_URL/v1/x/stealth/settings" -H "X-BB-API-Key: $KEY" \
  -H 'content-type: application/json' \
  -d '{"defaultMode": "personal"}'
```

`defaultMode` is `personal` (the default: on for personal sessions only),
`on` (every session not marked `automation`) or `off` (only sessions that
ask with `stealth: true`). `GET` reads the settings and `DELETE` restores
the defaults.

Stealth and Web Bot Auth do opposite things: one looks like a person's
browser, the other identifies an agent. A session that asks for both
(`stealth: true` and `botAuth`) is refused with `400`. A session that only
gets stealth by default and asks for `botAuth` signs, with stealth off.

## What a site sees

In a stealth session, a page reads a desktop Chrome on Windows:

- **Chrome on Windows.** Web APIs that Chrome has on Windows and Chromium on
  Linux leaves out (Web Share and Web Bluetooth) are present. Some sites refuse Chrome on Linux from a server's
  address, since a Linux desktop is rare among people and common among bots,
  and let the same browser in as Windows. A stealth session says Windows
  everywhere a page or a server can read it: the `User-Agent` header and
  `navigator.userAgent` (`Windows NT 10.0; Win64; x64`, as Chrome on Windows 11
  sends), `navigator.platform` (`Win32`), and the platform in
  `navigator.userAgentData` and `Sec-CH-UA-Platform` (`Windows`, version
  `19.0.0`), in pages, frames and workers, from the first request. Sessions
  without stealth keep Chromium's own Linux identity.

- **No automation flags.** `navigator.webdriver` is `false`, there is no
  "controlled by automated test software" bar, and the user agent never says
  `HeadlessChrome`: stealth sessions always run the full, headed Chromium on
  a virtual display, and refuse the headless-shell image.
- **Chrome's brands.** OpenBase ships Chromium, which reports itself as
  "Chromium" in User-Agent Client Hints. A stealth session reports the
  same-major Google Chrome (`Sec-CH-UA`, `navigator.userAgentData` and its
  high-entropy values), with the brand order and GREASE values Chrome uses
  for that version, in pages and in workers.
- **A screen the window fits on.** The virtual display is a common desktop
  size (1366x768 up to 3840x2160), the smallest that holds the window and a
  taskbar, so `screen`, `screen.avail*`, the window's outer size and the
  viewport agree, and the window sits at the screen's corner like a maximized
  one. The viewport you ask for stays exactly as asked.
- **The person's locale and time zone.** The time zone of `Date` and `Intl`,
  `navigator.languages` and `Accept-Language` follow, in order: the session's proxy geolocation
  (below); the profile's locale and time zone, which `openbase login` records
  from the machine it runs on; where the session's exit address is
  ([exit lookup](#exit-lookup)); the server's defaults. Each field comes from the
  first of these that states it, so a proxy that names only its time zone
  keeps the person's locale. The language list is the one Chrome keeps for one
  chosen language (`de-DE,de`). A time zone is any name the tz database knows:
  `Europe/Berlin`, and also `GMT`, `EST5EDT` or `Japan`. If the server refuses
  the machine's zone, `openbase login` saves the login without one. `Intl`'s
  default locale stays `en-US`, the browser's interface language: the image
  ships Chromium's English interface only, as Chrome installed in English has.
- **Plugins, `window.chrome` and permissions** are Chrome's own: OpenBase
  does not overwrite them with JavaScript. The PDF viewer plugins and
  `window.chrome` are present, and `Notification.permission` agrees with
  `navigator.permissions`.
- **Windows fonts, no Linux ones.** Arial, Times New Roman and Courier New
  are present with their exact metrics (the Liberation fonts), and Calibri
  and Cambria with theirs (Carlito and Caladea). A stealth session's browser
  reads a font configuration that hides the Linux names of those fonts and
  of the image's other fonts (Liberation, DejaVu, Noto), so a page that
  probes for a font by its Linux name finds none, as on Windows. Sessions
  without stealth see the image's fonts as they are.
- **A GPU that fits the rest.** With no GPU in the sandbox, Chromium renders
  WebGL with SwiftShader, and a renderer string naming SwiftShader on a
  Windows Chrome marks a server. A stealth session reports an Intel UHD
  Graphics 620 through ANGLE Direct3D 11 (`WEBGL_debug_renderer_info`), and
  the limits, shader precisions and extensions that GPU reports on Windows,
  so the string and the parameters agree. A limit is never reported above
  what the renderer supports: where SwiftShader's is lower (texture,
  renderbuffer and viewport sizes are 8192), its own value is reported, so
  a page that allocates up to a reported limit succeeds. Drawing still runs
  on SwiftShader, so a canvas or WebGL image hash is SwiftShader's.
- **Speech voices.** Chromium in the image has no speech engine, so a
  stealth session lists the voices Chrome on Windows lists: the Microsoft
  voices Windows installs for the session's language, and Google's network
  voices. Speaking produces no sound.
- **The same answers everywhere.** Pages, iframes (same-site and
  cross-site), dedicated, shared and service workers read the same platform,
  user agent, Client Hints, GPU and `hardwareConcurrency` (at most 8, the
  threads of a laptop CPU paired with that GPU). The agent sets them up
  before the first script of each frame or worker runs.
- **No trace of the DevTools connection.** While a DevTools client listens,
  Chromium formats errors a page logs, which runs the page's
  `Error.prepareStackTrace` and `name` getters; detection scripts count
  those calls. In a stealth session an error passed to a console method
  (the logging, grouping and timing methods, on `console` and on the
  consoles `console.context()` returns) is logged as its name and message,
  so nothing runs. Scripts that a CDP client
  evaluates in a stealth session (`Runtime.evaluate`,
  `Runtime.callFunctionOn`, `Runtime.compileScript`,
  `Page.addScriptToEvaluateOnNewDocument`) lose a trailing
  `//# sourceURL=` comment, which clients such as Puppeteer add and which
  shows in a stack trace the page can read. Functions the identity script
  replaces show their native source, also to the
  `Function.prototype.toString` of another same-origin frame, and keep
  their native name, length and property layout; errors from them carry no
  frame of the script.

What stealth does not change:

- **Rendered pixels.** Canvas, WebGL and emoji images are drawn by
  SwiftShader and the image's fonts. Segoe UI, Segoe UI Emoji and other
  Windows-only fonts with no metric-compatible free font are not in the
  image. Set `browserSettings.softwareWebGL: false` to have no WebGL at all.
- **An error thrown out of a console call.** When converting an argument for
  `%s` throws, the page's `Error.prepareStackTrace` runs as the error leaves
  the call, not when the page first reads its stack. An error logged inside an
  object has its stack formatted without the page's function.
- **TCP.** The packets come from the machine the session leaves through. From
  a Linux server they look like Linux; through a home exit they are that
  machine's own.
- **WebGPU, cameras and microphones.** The sandbox has none, so
  `requestAdapter()` answers `null` and `enumerateDevices()` is empty.
- **JavaScript inspection.** The identity script replaces functions with
  proxies of the native ones. A script that knows how V8 treats proxies can
  still tell some of them apart from native functions. In particular, page
  code that a replaced function calls back while converting an argument
  (an object passed where a number or string is expected, whose `valueOf`
  or `toString` then runs) sees two frames of the identity script in a
  stack trace it takes there.
- **Scripts that read the page through CDP.** A client such as Playwright or
  Puppeteer enables CDP domains and injects its own helper scripts; how much
  of that a page can see is up to the client. OpenBase's own recorder and
  tools read pages from isolated worlds. The stealth bench checks the known
  console-serialisation probe against every release.

## Input

The MCP tools pace a stealth session's input so a page sees a mouse and a
keyboard: the pointer moves to a point near the element's center, the button
is held, and text arrives key by key with each key's code and Shift, as a US
keyboard sends it. That costs about 0.2 seconds a click and 25 ms a
character. Text over 64 characters goes in at once, and a character a US
keyboard does not have is inserted without key events.

| `browserSettings.humanInput` | Input from the MCP tools |
|---|---|
| not set | paced briskly in a stealth session, sent at once in any other |
| `true` | a person's pace: curved pointer paths, pauses between words, scrolling in wheel steps (slower) |
| `false` | sent at once, which is fastest |

Clicks and keystrokes you send over CDP, as Playwright and Puppeteer do,
arrive as you send them.

## Network

The bandwidth diet and the egress proxy relay a stealth session's traffic
untouched: TLS is end to end between Chromium and the site, so the TLS and
HTTP/2 fingerprint a site sees is Chromium's own, whatever proxy the session
leaves through. A diet setting on a stealth session changes nothing on the
wire.

### Bring your own proxy

A session's `proxies` can name your upstream proxy, `http`, `https` or
`socks5`, with credentials:

```json
{
  "browserSettings": { "stealth": true },
  "proxies": [
    {
      "type": "external",
      "server": "socks5://proxy.example.net:1080",
      "username": "me",
      "password": "secret",
      "geolocation": { "country": "DE", "city": "Berlin" }
    }
  ]
}
```

`geolocation` says where the proxy exits. It sets the session's time zone and
locale (from the country, or `timezone` and `locale` when you give them), so
the clock and language agree with the address a site sees. A field it does
not set stays the profile's.

A project can save default proxies for its stealth sessions; a session that
names no proxies of its own (no `proxies`, or `null`) uses them, and
`proxies: false` means no proxy at all. Passwords are sealed at rest and
masked when read back:

```sh
curl -X PUT "$OPENBASE_URL/v1/x/stealth/settings" -H "X-BB-API-Key: $KEY" \
  -H 'content-type: application/json' \
  -d '{"defaultMode": "personal", "proxies": [{"type": "external", "server": "http://proxy.example.net:3128", "username": "me", "password": "secret"}]}'
```

OpenBase does not sell or pool residential addresses. The proxy is yours, or
the person's own connection.

### Exit lookup

A stealth session whose locale or time zone is still unset after the proxy
geolocation and the profile asks where its traffic leaves before the
browser starts: the agent fetches `OPENBASE_STEALTH_GEO_URL` the way the
session's traffic leaves (its upstream proxy or home exit, or directly) and
reads the country and, when the
answer has one, the time zone. The country gives the locale and time zone
it is best known by (`DE`: `de-DE` and `Europe/Berlin`); a time zone in the
answer wins over the country's. A field set earlier stays as it is.

The default is Cloudflare's trace page,
`https://www.cloudflare.com/cdn-cgi/trace`, which answers with the
requesting address's country (`loc=DE`). Any URL answering in that format,
or JSON with `country_code` (or `countryCode`, `country`) and `timezone`
(or `time_zone`), works. Set `OPENBASE_STEALTH_GEO_URL=off` to skip the
lookup; the server's defaults then apply. The lookup takes at most four
seconds and runs while the agent prepares the profile, before the browser
starts; when it fails, the session starts
with the server's defaults and the agent logs a warning. Sessions without
stealth never make it.

The lookup is the agent's own request: it is never reported as one of the
session's navigation violations. It is not made, and the server's defaults
apply, when the session's `allowedDomains` or navigation policy would refuse
the lookup URL, when a strict resource map keeps the session off the
network, and when the session's proxies are chosen per domain
(`domainPattern`), since then no single exit stands for the session. In
those cases, pass `locale` and `timezone` with the session.

## CAPTCHAs and bot challenges

Stealth makes challenges rarer, not impossible. OpenBase does not solve
CAPTCHAs. When a challenge appears, OpenBase finds it and tells your agent,
which can hand the step to a person.

**Detection.** A stealth session's agent checks its pages every two seconds
for Cloudflare's challenge page and Turnstile, reCAPTCHA (v2, the image
puzzle, and invisible v3), hCaptcha, DataDome and HUMAN (PerimeterX). It reads
the page's markup from an isolated world the page's scripts cannot see. Each
challenge has an `id`, a `vendor`, a `kind` (`interstitial`, `widget`,
`puzzle` or `invisible`), the page `url`, the widget's `siteKey` when it
shows one, and its `box` on the page in CSS pixels.

- **Webhooks:** `session.challenge.detected` when one appears and
  `session.challenge.resolved` when it is gone, with `sessionId` and the
  challenge ([webhooks](webhooks.md)).
- **API:** `GET /v1/x/sessions/{id}/challenges` checks any running session's
  pages now; `?screenshots=1` adds a JPEG of each page (`screenshot`,
  base64).
- **MCP:** `list_challenges` lists them with a screenshot.

**Then a person.** Many challenges pass on their own in a stealth session
within a few seconds, as they do for the person in their own browser. When
one does not, hand the session to the person: `handoff` (MCP) or
`POST /v1/x/sessions/{id}/handoffs` returns a live-view link where they
answer it in the real page, and `wait_for_human` resumes the agent when they
are done ([handoffs](mcp.md)). `browserSettings.solveCaptchas` is refused
with `400`.

## Results

[Benchmarks: stealth](benchmarks.md#stealth) compares the same sessions with
stealth off and on, on fingerprint test pages and 30 public retail, airline,
hotel and bank login pages. `bench/stealth/run.ts` reproduces it, through your
own proxy with `BENCH_PROXY`.
