### Live view in local mode

- The live view no longer opens black on a page that is not moving, and no
  longer shows the picture before the latest one: Chromium shows a streamed
  frame only once the next one arrives, so the last frame is now sent twice.
- On a high-density screen the view is sharp: a page that is not moving is
  drawn at twice its scale, up to 2560 pixels wide, in the browser page and in
  the in-conversation view. The page itself does not notice.
- A view of a page wider than 1280 pixels that was scrolled down could start
  with a picture of the top of the page. It shows what is on screen.
