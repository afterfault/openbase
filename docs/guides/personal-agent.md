# Give your personal agent a browser

Your own assistant (a script, a Telegram or Slack bot, a home server agent)
can use websites the way you do: through a real Chrome on your machine, with
your saved logins, without sending your sessions to a hosted browser.

## Use case

Every morning your agent checks three sites you use (your bank's statement
page, a school portal, a delivery tracker), reads what changed, and messages
you a summary. When a site asks for a login, the agent calls `handoff`; you
sign in once in the window it opens, and the agent carries on. With a saved
login, later runs start signed in, and the login stays on your machine.

## Setup

1. Install the CLI:

   ```sh
   brew install afterfault/tap/openbase
   ```

2. Your agent starts `openbase mcp` as an MCP server over stdio. With
   `OPENBASE_MODE=local` it drives a Chrome on this machine and needs no
   server or key.

3. Give the model the OpenBase tools and run the usual tool loop. The
   example asks for the browse profile, which lists `session_create` so the
   model can open a saved login; the default core profile lists 13 tools.

## Minimal agent

[examples/personal-agent](../../examples/personal-agent/main.py) is a
complete agent in Python: the official MCP client, the Anthropic SDK and
about 50 lines of loop. The core:

```python
from mcp import ClientSession, StdioServerParameters
from mcp.client.stdio import stdio_client

OPENBASE = StdioServerParameters(
    command="openbase",
    args=["mcp", "--profile", "browse"],
    env={**os.environ, "OPENBASE_MODE": "local"},
)

async with stdio_client(OPENBASE) as (read, write), ClientSession(read, write) as mcp:
    await mcp.initialize()
    tools = [
        {"name": t.name, "description": t.description or "", "input_schema": t.input_schema}
        for t in (await mcp.list_tools()).tools
    ]
    messages = [{"role": "user", "content": task}]
    while True:
        reply = client.messages.create(
            model="claude-opus-5-5", max_tokens=16000, system=SYSTEM, tools=tools, messages=messages
        )
        if reply.stop_reason != "tool_use":
            break
        messages.append({"role": "assistant", "content": reply.content})
        results = []
        for block in reply.content:
            if block.type == "tool_use":
                out = await mcp.call_tool(block.name, block.input)
                text = "\n".join(c.text for c in out.content if c.type == "text")
                results.append({"type": "tool_result", "tool_use_id": block.id,
                                "content": text or "(no text)", "is_error": bool(out.is_error)})
        messages.append({"role": "user", "content": results})
```

Run it with a scripted stand-in model (no API key), then with Claude:

```sh
cd examples/personal-agent
uv run main.py "What is the title of https://example.com?"
uv run main.py --live "What changed on https://news.ycombinator.com since this morning?"
```

The example pins `mcp==2.3.0`, where tool schemas are `input_schema`; on the
1.x Python SDK the field is `inputSchema`. The same loop works with any
model API that takes JSON Schema tools, and with any framework that loads MCP
servers (LangGraph, the OpenAI Agents SDK, CrewAI and others).

## What to tell the model

The tools work best with a short system prompt:

> You have a real Chrome browser (the OpenBase tools). Start with
> session_create, then navigate and snapshot. Release the session with
> session_release when you are done. If a page needs a login or a CAPTCHA,
> call handoff and wait for the person instead of guessing.

## Keeping logins

Without a saved login, each `openbase mcp` starts with an empty browser
context and forgets its cookies when it exits. Name a saved login in the
agent's `env` to keep them between runs:

```python
env={**os.environ, "OPENBASE_MODE": "local", "OPENBASE_LOCAL_LOGIN": "personal"},
```

Every session then starts with the cookies and localStorage last saved under
`personal` and writes back what changes after each action. When a site asks
for a sign-in, the agent calls `handoff` with `login: "personal"`; you sign
in once in the window it opens, and later runs start signed in. For an MCP
client such as Claude Code, `openbase connect <client> --local --login
personal` writes the same variable into its config.

Saved logins stay in `~/.openbase/local/logins/`, readable only by you and
encrypted with your OS keychain or keyring where there is one
([saved logins](../local-mode.md#saved-logins)). Use one login per account or
kind of work, and none for work that should start signed out.

To share logins between machines or people, run a server and use a named
context (saved cookies and storage, encrypted at rest) instead:

```sh
openbase up                                  # Docker; saves an API key for this machine
openbase login https://bank.example.com --context bank   # sign in once in the live view, press Done
openbase contexts list
```

Drop `OPENBASE_MODE=local` from the agent's `env` (so `openbase mcp` uses the
server and the key `openbase up` saved), and tell the model which context to
use:

> Start with session_create with contextId "bank" and persistContext true.

With `persistContext: true`, a name no context has yet creates it, so the
first run that signs in keeps the login for the next
([MCP tools](../mcp.md#session-lifetime)). Shell scripts get the same on a
single machine with `openbase b --profile NAME`
([saved logins](../local-mode.md#saved-logins)).

## Benefits

- Nothing to host to get started: the browser is the Chrome on your machine,
  and the agent starts it on demand. Add `openbase up` when several machines
  or people need the same logins.
- Your sessions and logins never leave your machine.
- A person is one `handoff` away whenever a site needs one.
- Running several agents costs about 55 MB each, not a browser each.