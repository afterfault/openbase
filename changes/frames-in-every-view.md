### Page tools

- The compact snapshot, which `openbase mcp` returns by default, shows the
  content of iframes from the page's own site. It printed only
  `[e12] iframe`, so forms and players in one were invisible. `find`,
  outlines and the report after an action cover them too: an action in such
  a frame was reported as "no change on the page".
- An iframe from another site says that its content is not shown.
