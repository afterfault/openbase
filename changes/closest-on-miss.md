### MCP and browser

- When a selector matches nothing, the error now names the elements on the page closest to what it asked for, by role and name with a ref the next call can use, for example `closest on this page: button "Sign in" [ref=e42]`. Words in the selector's quoted text, id, classes and attribute values are matched against each element's accessible name; a weak match is left out rather than offered. When nothing is close, the error lists the page's landmarks as before.
