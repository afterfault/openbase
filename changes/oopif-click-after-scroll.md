### Browser

- With out-of-process iframes on (`OPENBASE_OOPIF`), a click or hover on an element inside a cross-site frame waits until the page has drawn after scrolling the element into view. On a busy machine such a click used to be sent before the page redrew, landed where the frame had been, and was lost without an error.
