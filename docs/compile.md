# Compiled functions

An agent does a workflow once over MCP; OpenBase compiles that run into a
compiled function: a typed, parameterized program that repeats the workflow
with no model. Later runs use no model tokens. When the site changes, the
run pauses at the one step that stopped working, gets a repair for that step
only, checks the result and saves the repaired function as a new version.

- **Durable locators.** Elements are found by role and accessible name, label,
  text, placeholder or test id, with the run's own selector kept only when
  it is not a generated id or CSS class (`css-1x2y3z`, `sc-bdVaJa`,
  `#q-8f3a9c2b1d7e`).
- **Inputs and output from the network.** Values typed or chosen become typed
  inputs (string, number, email, date, URL). Where a step's effect is one XHR,
  `fetch()` or GraphQL call, the call becomes the step: made from the page
  with its cookies, with the inputs in the URL, body or variables, and its JSON
  answer's shape becomes the function's output schema.
- **Page state stays in the page.** A CSRF token the page shows (a meta tag, a
  hidden input or a readable cookie named like `csrf`, `xsrf` or `token`)
  is read fresh on each run. A call that carries a credential the page does not
  show, or a value from a step that was not compiled, stays a UI step that
  waits for the call.
- **Two forms.** The manifest runs on the server (`run_function`,
  `openbase compiled run`); the same function is also available as a Playwright
  program for [Functions](functions.md).

## Compile a run

Every MCP connection is recorded as a run (see [mcp.md](mcp.md#eval-runs)).
A run keeps what compiling needs only when you ask for it: start the run with
`compile=true`, do the workflow once, then compile it:

```text
run_start task="search the shop" compile=true
compile_run name=search
```

Without `compile=true` a run keeps the elements acted on but, of each call the
page made, only its method, address without the query, and the types of its
body fields: it compiles to UI steps only.

```text
compiled search (id cfn_c8731ffe6ebb69b9, version 1) for https://shop.example
inputs: {"type":"object","properties":{"searchProducts":{"type":"string","description":"Search products"}},"required":["searchProducts"]}
output: {"type":"object","properties":{"items":{"type":"array", ...}}}
steps:
- s1 ui: open shop.example/search
- s2 protocol: call GET /api/search
```

`compile_run` compiles this connection's run; `runId` names another run of the
project. From the CLI or HTTP:

```sh
openbase compile RUN_ID --name search
curl -X POST "$OPENBASE_URL/v1/x/runs/$RUN_ID/compile" \
  -H "X-BB-API-Key: $OPENBASE_API_KEY" -H 'Content-Type: application/json' -d '{"name":"search"}'
```

Names are lowercase letters, digits, `-` and `_`, up to 40 characters, do not
start with `cfn_` (that is how ids start), and are unique in the project; without one the name comes from the run's task. Input names come
from the field's label (`searchProducts`), at most 16 inputs. Compiling the same
name again answers `409`; delete the function first.

What becomes a step:

| Recorded tool | Compiled step |
| --- | --- |
| `navigate` | open the URL (`reload` opens the last URL; `back` and `forward` are left out) |
| `click`, `hover`, `press` | the same action on a durable locator |
| `type`, `fill`, `select_option` | the same action with an input as its value |
| `extract`, `query` | a read whose result is the function's output |
| `wait_for` with a selector | the same wait; a `wait_for` on text is left out, since typed text is not stored (each step already waits for the page to settle) |
| steps since the last page load whose effect is one JSON call | one protocol step: the call, made from the page |

Read-only tools (`snapshot`, `screenshot`, `console_logs` and the like) are left
out. Tools that cannot be repeated without a person (`handoff`, `evaluate`, file
uploads) are left out with a warning; the result lists the warnings.

A step whose calls change data (`POST`, `PUT`, `PATCH`, `DELETE`, a GraphQL
mutation), or that loaded a page by a form post, is marked mutating. A mutating
step is never done twice in a run: once its action was done or its call sent,
a failure (no answer, a `5xx`, an answer that is not JSON) fails the run
instead of trying a fallback locator or the page. A call the site refused
(`4xx`) is still tried through the page.

A step that only reads must stay that way: when a fallback locator or a
repair finds an element whose action sends a call to the site that changes
data, the run fails. The call is seen once it is sent, so the site may have
received it; this stops a run from going on, it does not undo the call.

## Run

```text
run_function function=search params={"searchProducts":"desk lamp"}
```

```sh
openbase compiled run search --param searchProducts="desk lamp"
curl -X POST "$OPENBASE_URL/v1/x/compiled/search/run" -H "X-BB-API-Key: $OPENBASE_API_KEY" \
  -H 'Content-Type: application/json' -d '{"params":{"searchProducts":"desk lamp"}}'
```

A run starts a session, runs the steps and releases the session; `sessionId`
runs it in an open session of the project instead. Inputs are checked against
the schema first: an unknown or missing input, or a number input that is not a
number, answers `400`. The call waits up to `waitMs` (default 60000, at most
300000) for the run to end or pause; `GET /v1/x/compiled-runs/{id}` reads it later.

A protocol step whose call fails falls back to its UI steps (the recorded
clicks and typing) and waits for the same call. An answer whose shape no
longer matches is a shape problem, repaired as below.

## Repair one step

A step that stops working pauses the run, and only that step is repaired:

- **Locator:** none of the step's locators finds its element. The repair is a
  new selector, and the problem shows the step's intent, the old selector and
  an accessibility snapshot of the page now.
- **Shape:** a call's answer lacks fields the output needs. The repair is a
  map from each missing output path to the path that holds it now
  (`{"items[].price": "items[].cost"}`); the problem lists the expected and
  present paths.

The `repair` option says who answers:

| `repair` | Who answers |
| --- | --- |
| `caller` (default) | You. The run pauses for up to 10 minutes; answer with `repair_step`, `openbase compiled repair` or `POST /v1/x/compiled-runs/{id}/repair`. |
| `command` | The server's repair command (`OPENBASE_COMPILE_REPAIR_COMMAND`), for example `claude -p`. It gets the problem on standard input and prints a JSON answer; it runs for at most 3 minutes and its last JSON object is read. |
| `none` | Nobody: the run fails with the problem. |

```text
run crun_3f1c...: paused (version 1)
paused at s2: click link "Pricing"
problem: no element matches the step's locators
old selector: role=link[name="Pricing"][exact]
page now:
- link "Plans" [ref=e13]
answer with repair_step runId=crun_3f1c... selector=... (or map=..., or abort=true)

repair_step runId=crun_3f1c... selector=role=link[name="Plans"][exact]
```

The run retries only that step; earlier steps are not run again and no agent
loop starts. After the last step the output is checked against the output
schema. If the run succeeds, the repaired manifest is saved as the next version:

- A repair from the caller is promoted: the result says
  `repaired; promoted version N` and later runs use it.
- A repair from the repair command is kept as a **candidate**: the result says
  `kept as candidate version N` and later runs keep using the current version until
  you promote it (`openbase compiled promote search --version N` or
  `POST /v1/x/compiled/search/versions/N/promote`). Promoting answers `409`
  when the version is not a candidate, or when another version was promoted
  since the candidate was made. A command repair made in a run whose session
  holds state-changing requests (`hold`) is promoted, since every request it
  sent was approved.

Repairs are checked before use:

- A repair selector is one selector: `role=` with a name, `text=`, `label=`,
  or an element by its attributes (`input[placeholder="Search"]`), optionally
  with `>> nth=N`. Anything else (CSS classes, generated ids, descendant
  chains, XPath, `:has()`) is refused when it is given (`repair_step` and the
  API answer `400`), and the run stays paused for another answer. A selector
  from the repair command that is refused fails the run.
- The selector must match exactly one element, with the role the step was
  recorded on (a step recorded on a link is repaired to a link); otherwise the
  run fails. Errors do not repeat the selector.
- A field map may only name output paths the step expects and paths present
  in the new answer.
- A step marked mutating is repaired only when the run's session holds
  state-changing requests for approval (`hold`: the session is created with
  `safeActions` mode `hold`, see [safe-actions.md](safe-actions.md)); otherwise
  the run fails. `hold` with a `sessionId` whose session does not hold
  answers `400` rather than running without it.
- A run that a server stopped in the middle of (a restart or a crash) is
  marked failed with "the server that ran it stopped" within about 2 minutes
  of its last progress; runs other servers are still running are left alone.
- A run makes at most 3 repairs.

## Versions and the Playwright program

Each version's manifest records the function's inputs and output schemas, its
origin, the run it was compiled from and each step's mode (`ui` or
`protocol`), its intent and its locators. `GET .../versions/{v}/playwright` (or
`openbase compiled get search --playwright --out index.ts`) returns the same steps
as a TypeScript program for [Functions](functions.md): `defineFn` with a `zod`
parameters schema, Playwright locators (`getByRole`, `getByText`, `.or()` for
fallbacks) and the protocol calls as `fetch()` from the page. A protocol call
that fails falls back to the recorded UI steps, as on the server, except for a
call that changes data and may have reached the site, which throws. Steps that
change data are marked with a comment, and a UI step that waits for a call
checks its status.

## HTTP API

All endpoints take the project's API key. Errors are `{"statusCode", "error", "message"}`.

| Endpoint | Does |
| --- | --- |
| `POST /v1/x/runs/{id}/compile` | Compiles a run: `{"name"}`. `201` with the function, its manifest and warnings. |
| `GET /v1/x/compiled` | The project's compiled functions. |
| `GET`, `DELETE /v1/x/compiled/{idOrName}` | One function (its latest manifest), or deletes it with its versions and runs. |
| `GET /v1/x/compiled/{idOrName}/versions` | Its versions, each with the reason it was made. |
| `GET /v1/x/compiled/{idOrName}/versions/{v}` | One version's manifest. |
| `GET /v1/x/compiled/{idOrName}/versions/{v}/playwright` | That version as a Playwright program (`text/plain`). |
| `POST /v1/x/compiled/{idOrName}/versions/{v}/promote` | Promotes a candidate version. `409` when it is not a candidate or another version was promoted since. |
| `POST /v1/x/compiled/{idOrName}/run` | Runs it: `{"params", "version", "sessionId", "repair", "hold", "waitMs"}`. |
| `GET /v1/x/compiled/{idOrName}/runs` | Its recent runs. |
| `GET /v1/x/compiled-runs/{id}` | One run; `?waitMs=` waits for it to end or pause. |
| `POST /v1/x/compiled-runs/{id}/repair` | Answers a paused run: `{"selector"}`, `{"map"}` or `{"abort": true}`, with `waitMs`. `409` when the run is not paused. |

## What is recorded

Compiling needs more than a run's usual steps, so in a run started with
`compile=true` each browser step's stored output also holds a capture: the elements it acted on (role, name, label,
tag, test id and which selectors found them) and the XHR and fetch calls the
page made during it, as templates. In a template, values you typed are
replaced by placeholders (`{{t1}}`) and CSRF tokens by a reference to where
the page shows them; cookies, `User-Agent`, `Origin` and `Referer` are not kept, and
a call carrying another credential keeps only its masked URL. Of an answer
only its shape is kept (field names and types), never its values. Typed
values themselves stay in the MCP connection's memory and are not stored.
Values the page put in a call itself (a query, a header, a body field) are
stored in the template; that is why the capture is opt-in. A run without
`compile=true` stores of each call only its method, its address without the
query, its status and the types of its JSON or form fields.

Under the `strict` [privacy setting](privacy.md) nothing is captured and runs
cannot be compiled. [Local mode](local-mode.md) (`openbase mcp` driving a Chrome on your
own machine) does not record for compiling, and the compile tools are server only. Compiled runs are removed
after `OPENBASE_RETENTION_DAYS`; compiled functions stay until deleted.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `OPENBASE_COMPILE_REPAIR_COMMAND` | unset | Program that answers `repair=command` runs, as an absolute path or a name on `PATH`, e.g. `claude`. Unset: `repair=command` answers `400`. |
| `OPENBASE_COMPILE_REPAIR_ARGS` | none | Its arguments, split on spaces, e.g. `-p --model opus --output-format text`. |
| `OPENBASE_COMPILE_REPAIR_ENV` | none | Names of server environment variables the repair command also gets, separated by commas or spaces. |
| `OPENBASE_COMPILE_REPAIR_PROJECTS` | none | Project ids whose runs may use the repair command, separated by commas or spaces; `*` allows every project. Other projects' `repair=command` runs answer `400`. |
| `OPENBASE_COMPILE_REPAIR_CONCURRENCY` | `2` | How many repair commands run at once, 1 to 64. A repair that waits more than 30 seconds for a slot fails its run. |

The repair command gets the problem (the step's intent and action, the old
selector or the expected and present answer fields, the page's address and a
snapshot of the page) on standard input. The run's input values of 3 or more
characters are replaced with `[input NAME]` in the address and the snapshot,
and secret query values are removed from the address; cookies and keys are never
in it. The same text is what a paused run shows its caller.

The command's environment has only what a program needs to run (`PATH`,
`HOME`, the user, locale and temporary-directory variables) and the variables
named in `OPENBASE_COMPILE_REPAIR_ENV`, never the server's keys or database
address. It runs in a new empty directory, removed afterwards, not the
server's working directory. It is stopped after 3 minutes; the server waits at
most 5 seconds more for programs it started to let go of its output.

The problem includes text from the page, which the site controls. Give the
command no tools, so a page cannot make it act: for example a wrapper script
set as `OPENBASE_COMPILE_REPAIR_COMMAND`:

```sh
#!/bin/sh
# The repair reads the problem and prints a JSON answer; it cannot run tools.
exec claude -p --tools "" --output-format text
```
