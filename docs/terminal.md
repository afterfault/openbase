# Terminal client

`openbase term` shows a live OpenBase browser session inside your terminal and
lets you drive it with the mouse and keyboard. It ships in the same static
binary as the server, for Linux, macOS and Windows on amd64 and arm64.

![openbase term in kitty](media/term/linux-kitty.png)

[![openbase term browsing Wikipedia in kitty](media/demos/terminal-wikipedia.png)](media/demos/terminal-wikipedia.mp4)

*Browsing Wikipedia: scroll, edit the URL, go back ([MP4](media/demos/terminal-wikipedia.mp4), [2x still on MDN](media/demos/terminal-kitty.png)).*

## Install

Download the `openbase` binary for your platform from a release, or build it:

```sh
CGO_ENABLED=0 go build -o openbase ./cmd/openbase                       # this machine
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o openbase.exe ./cmd/openbase
```

## Usage

```sh
export OPENBASE_API_KEY=...                       # or BROWSERBASE_API_KEY
export OPENBASE_BASE_URL=https://openbase.example # or OPENBASE_URL, or BROWSERBASE_BASE_URL; default http://localhost:8080

openbase term https://example.com         # create a session, open the URL, release it on exit
openbase term --session SESSION_ID        # attach to a running session (left running on exit)
openbase term --readonly --session ID     # watch an agent-driven session; Ctrl+] c takes control
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--session ID` | | Attach to a running session instead of creating one |
| `--renderer` | `auto` | `auto`, `kitty`, `iterm`, `sixel`, `blocks` (truecolor half blocks) or `blocks256` |
| `--readonly` | off | Watch only: no input reaches the page until you take control |
| `--keep` | off | Leave a session this command created running on exit |
| `--fps N` | 30 | Frame-rate cap (1-60) |
| `--timeout S` | 3600 | Timeout of a created session in seconds |
| `--viewport WxH` | fits the terminal | Viewport of a created session |
| `--cell-size WxH` | detected | Cell size in pixels, for terminals that do not report it |

The client talks to the session through the live-view endpoints
(`/live/{id}/ws` and `/live/{id}/pages`) with the session's signing key, like
the dashboard's live view. A viewer is never counted as a session client, so
attaching or detaching does not keep a session alive or end it. A session the
command created is released when you quit unless you pass `--keep`; with
`--keep` it runs until its timeout or until something releases it. The release
also happens when the terminal goes away (SIGHUP: a closed window or tmux pane,
a dropped ssh connection), on SIGINT and SIGTERM, and after an internal error;
the terminal is always restored first.

### Keys

Mouse clicks, double clicks, drags and the wheel (Shift+wheel scrolls
sideways) go to the page, and so do keys with their modifiers. Text that is not
on a US keyboard (IME output, accented letters, emoji) and pasted text are
inserted as text, so input methods work. Commands use a leader key that
terminals and shells leave alone:

| Keys | Action |
| --- | --- |
| `Ctrl+]` `l` | Edit the URL (Enter opens it, Esc cancels); clicking the URL does the same |
| `Ctrl+]` `b` / `f` / `r` | Back, forward, reload (also the ← → ↻ buttons) |
| `Ctrl+]` `t` | Tab list; arrows or a digit, then Enter |
| `Ctrl+]` `n` / `p` / `1`-`9` | Next, previous or numbered tab |
| `Ctrl+]` `c` | Take control of a watched session, or give it back |
| `Ctrl+]` `]` | Send Ctrl+] to the page |
| `Ctrl+]` `q` | Quit and restore the terminal |
| `Ctrl+C` or `Ctrl+]` `q` while starting | Stop waiting for the session; a created one is released |

The mouse's back and forward buttons go back and forward in the page's
history. Pasted text goes to the page as one insertion, in pieces of at most
1 MiB. If a terminal loses the end of a bracketed paste, the paste ends after
half a second without input, on a mouse report, or on `Ctrl+]`, so the client
never gets stuck in it. Page titles, URLs and server messages are cleaned before
they are shown: control characters become spaces, and bidi overrides and other
invisible format characters show as U+FFFD, so a page cannot spoof its URL.

## How it draws

At start the client asks the terminal what it supports: XTVERSION, a kitty
graphics query, DECRQM for SGR pixel mouse mode (1016), the kitty keyboard
protocol, cell and window size in pixels (`CSI 16t` / `CSI 14t`) and primary
device attributes, which every terminal answers. `auto` then picks the
first of:

1. **kitty** graphics protocol when the terminal answers the query (kitty,
   ghostty, WezTerm with kitty graphics, Konsole).
2. **iTerm2** inline images for iTerm2 and WezTerm.
3. **sixel** when device attributes include 4 (xterm `-ti vt340`, foot,
   mlterm, Windows Terminal 1.22+, WezTerm).
4. **blocks**: Unicode upper half blocks with 24-bit color, two pixels per cell.
5. **blocks256**: the same with the 256-color palette, when the terminal shows
   no sign of truecolor.

The page sits between a toolbar on the first row and a status line on the last.
The last row stays free of graphics so sixel images never scroll the screen.
The page keeps its aspect ratio, using the cell size the terminal reports (or
the pixel size in `TIOCGWINSZ`, or `--cell-size`, or 9x18). Frames come from
the browser's screencast at the size the renderer needs and are acknowledged
after drawing, which paces the browser to the terminal.

**Damage only:** the image protocols split the frame into stripes of three cell
rows and resend only stripes whose pixels changed, replacing each kitty stripe
in place by image id. Half blocks redraw only changed cells. A still page costs
nothing (the status line shows `0KB/s`).

**Adaptive quality:** when drawing a frame takes longer than the frame budget
three times in a row, the client steps down a ladder of JPEG quality, scale and
frame rate (82%/100%/30 fps down to 40%/50%/8 fps) and steps back up after a run
of fast frames. The status line shows the renderer, fps, throughput and level
(`q0`-`q3`). Frames are wrapped in synchronized output (mode 2026) so
terminals that support it never show half-drawn frames.

### tmux

Inside tmux (`$TMUX` set), graphics go through tmux passthrough, which needs:

```tmux
set -g allow-passthrough on
```

tmux does not pass the terminal's replies back, and it claims sixel support
itself whatever the outer terminal can do. So inside tmux `auto` picks kitty
only when `KITTY_WINDOW_ID` was inherited from kitty, and otherwise falls back
to half blocks, which tmux renders as text. In kitty mode inside tmux the client
uses virtual placements shown by Unicode placeholder cells, so tmux positions
the image like text. Sixel inside tmux is not supported: with tmux 3.4 and xterm
nothing is shown, so use the default fallback or run outside tmux.

## Support matrix

What was verified, and where. "Verified" means the client ran against a real
OpenBase session, the page rendered, and clicks and typing reached the page.

| Terminal | Platform | Renderer (auto) | Status | Screenshot |
| --- | --- | --- | --- | --- |
| kitty 0.32 | Linux (Ubuntu 24.04, Xvfb) | kitty | Verified | [kitty](media/term/linux-kitty.png), [typing](media/term/linux-kitty-input.png) |
| xterm 390, `-ti vt340`, 256 color registers | Linux (Xvfb) | sixel | Verified | [xterm](media/term/linux-xterm-sixel.png) |
| Alacritty 0.13 | Linux (Xvfb) | blocks (truecolor) | Verified | [alacritty](media/term/linux-alacritty-blocks.png) |
| tmux 3.4 in kitty | Linux (Xvfb) | kitty (Unicode placeholders) | Verified | [tmux](media/term/linux-tmux-kitty.png) |
| tmux 3.4 in xterm | Linux (Xvfb) | blocks (fallback) | Verified | [tmux](media/term/linux-tmux-xterm-auto.png) |
| Any terminal through a PTY (CI) | Linux | blocks and kitty, forced | Verified by `TestTerminalClient` | |
| Windows Terminal 1.25, PowerShell 7.6 | Windows 11 Enterprise evaluation (KVM VM) | sixel | Verified | [sixel](media/term/windows-terminal-sixel.png), [typing](media/term/windows-terminal-input.png) |
| Console host (conhost.exe), PowerShell 7.6 | Windows 11 (KVM VM) | blocks (truecolor) | Rendering, keys and quit verified; mouse not tried | [conhost](media/term/windows-conhost-blocks.png) |
| iTerm2, WezTerm, Terminal.app, ghostty | macOS | iterm / kitty / blocks256 | Not verified | |

### Windows notes

`openbase.exe` uses the console's virtual-terminal input and output modes, so
it needs a current Windows 10 or 11. Windows Terminal answers the sixel device
attribute and gets sixel; the classic console host gets truecolor half blocks.
The VM used for the matrix is built by `scripts/vm/windows.sh` (see
[`scripts/vm/README.md`](../scripts/vm/README.md)); the frame rates in its
screenshots are low because the VM shared a heavily loaded host.

### macOS notes

No macOS machine was available, so nothing on macOS was run. The darwin build
compiles and uses the same termios code as Linux (`TIOCGETA`/`TIOCSETA`,
`TIOCGWINSZ`, `SIGWINCH`). What to expect from the detection code:
- iTerm2 is found by `TERM_PROGRAM=iTerm.app` or `LC_TERMINAL=iTerm2` and gets
  inline images.
- WezTerm answers XTVERSION and gets inline images.
- ghostty and kitty answer the kitty query.
- Terminal.app has no graphics protocol and no truecolor, so it gets
  `blocks256`.

## Tests

- `go test ./internal/term`: golden outputs for every encoder; decoders that
  turn kitty and sixel output back into pixels; damage-only redraw; the input
  parser (golden events, and the same events when bytes arrive one at a time);
  the key mapping to CDP events (golden); renderer selection from real terminal
  replies; mouse mapping and aspect-ratio layout. Run with `-update` to rewrite
  goldens after checking a change.
- `TestTerminalClient` (integration, Linux): builds the binary, runs it in a
  pseudo-terminal against a real session, decodes the half-block and kitty
  output to check that the page rendered, clicks and types through the PTY, and
  checks through the live-view API that the page received them. It also checks
  watch mode, takeover, release on quit and that the terminal is restored.

## Credits

The approach to terminal probing, input modes and damage-only redraw follows
[zenbu-labs/terminal-browser](https://github.com/zenbu-labs/terminal-browser)
(MIT), which renders a local Electron browser with the kitty protocol. No code
was copied from it. This client adds sixel, iTerm2 and half-block output, runs
natively on Windows, and drives remote OpenBase sessions.
