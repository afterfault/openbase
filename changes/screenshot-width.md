### MCP

- `screenshot` returns an image at most 1280 px wide. Local mode's 1920 px
  viewport costs a model 2,349 tokens at full size and 1,061 at 1280 px, on
  every turn after the screenshot. `fullSize: true` returns every pixel; the
  copy `save` stores stays full size.
