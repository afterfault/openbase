### Privacy

- A step's stored output no longer keeps a field's value from the change report after an action: the new value and the old one in `(was ...)` are stored as `[N chars]`, as the step's input and page text already were. Before, the text typed with `type` or `fill` could be read back from the step.
