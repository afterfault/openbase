# Out-of-process iframes

With site isolation, Chromium runs a cross-site iframe in a renderer process of its own, with its own
DevTools target. The page's session cannot read that frame's accessibility tree or act on its elements,
so by default a snapshot lists such a frame without its content:

```
- iframe [ref=e12]
  - (cross-origin frame: content not inspected)
```

Set `OPENBASE_OOPIF=1` (also `true`, `on` or `yes`) where the browser driver runs (the server, or the
`openbase mcp` process in local mode) to read and act on these frames. It applies to connections opened
after it is set.

## What changes when it is on

- Each tab auto-attaches its iframe targets (`Target.setAutoAttach` with flat sessions), and each frame
  attaches the frames nested in it. Other targets the page starts, such as workers, are let go at once.
- A snapshot walks each frame's accessibility tree on the frame's own session and inlines it under its
  `iframe` line, as it already did for same-origin frames. `find=` searches frame content too, and
  `ref=` can scope a snapshot to an element inside a frame.
- Elements of such a frame get refs that name the frame: `f2e42` is element 42 of the tab's second
  attached frame. Page elements, and elements of same-origin frames, keep refs like `e42`.
- click, type, fill, hover, select_option, drag, scroll and element screenshots accept frame refs. The
  command goes to the frame's session; element boxes are moved into the page's viewport coordinates
  (the iframe element's content box, through every enclosing frame), so mouse input still goes to the
  page, and the browser delivers it to the frame.
- A frame gets a new number each time it attaches and each time it loads a new document. Chromium keeps a
  frame's target and session when the frame navigates, even to another site, so the frame's
  `Page.frameStartedNavigating` and `Page.frameNavigated` are what retire its refs. Refs of a frame that closed or navigated then answer that
  the element is no longer on the page, instead of acting on whatever the new document numbered the same.
- A command waiting on a frame that is removed, or whose renderer crashes, ends at once with an error
  (Chromium never answers commands of such a session). Refs of a crashed frame say the frame crashed, and
  snapshots list it without content until it loads a new document.

## Limits

- Selectors (`selector:`) still search the page's own document, not frames.
- Change reports after an action describe the page's tree, not a frame's: take a snapshot (or
  `find=`) to read what changed inside a frame. When the page itself did not change and frames are
  attached, the report says that changes inside cross-site frames are not reported, rather than "no change".
- An iframe a snapshot waited for and that never attached (past the 64-frame cap, or a browser that does not
  auto-attach) is listed without content from then on, without waiting again.
- Frame offsets follow the iframe element's box; CSS transforms on the iframe element are not applied.
- JavaScript dialogs opened by a cross-site frame are not answered by `handle_dialog`.
- Console messages and network requests of cross-site frames are not recorded.
- A tab keeps at most 64 frames attached; a snapshot inlines at most 10 frames.
