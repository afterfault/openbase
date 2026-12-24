### Hung pages and browsers

- A page that stops answering no longer costs the session. After a page tool
  runs into its deadline, OpenBase checks the page and says whether it answers
  again, is still busy, or is stuck. When a later call on the same page, within
  5 minutes, gets no answer either, it stops the script that holds the page, so
  the tab works again with its logins. It never does while a person has
  control, or in a tab that is another agent's. Heavy pages, such as a chat page while an answer
  streams in, are the usual case.
- Text that was still arriving when a script was stopped is cut off. Every
  result from that page starts with `page may be incomplete` until the tab
  loads a page again, so a partial answer is not taken for a full one.
- `evaluate` ends after 2 minutes and `check_page` after 4 (plus
  `timeoutMs`), so a promise that never settles cannot hold a tab. Tidying up
  after a call has a time limit too. Both could leave a tab "still busy" for
  good.
- Each call that ran into its page deadline is a warning in the log, with the
  tool, the session and what was found.

### Local mode

- A local browser that stopped answering while its process still ran (seen on
  Windows after the display driver restarted) was handed to every new session,
  and all of them failed with "connect to the local browser ... deadline
  exceeded" until someone stopped it. The daemon now checks the browsers in
  use, closes a silent one, and starts a new one for the next call.
- Calls that wait for a local browser that does not start fail together, within
  90 seconds. They used to try one after the other, so many calls at once could
  hang for half an hour.
- `check_page` works in local mode, without a server. With safe actions on it
  needs `inTab=true`.
- On Windows a new daemon starts when the last one's log is still open.
  Before, it failed with "daemon.log: The file exists".
- A localhost address that does not load no longer suggests `openbase tunnel`
  in local mode: the browser is on your machine already.

### Extract

- Markdown keeps text in its place when a table cell, heading, link or list
  item holds block elements. Before, the text came first and the table row or
  heading after it was empty, and a nested list came before its parent.
- `extract` of a link or a button returns its text.
