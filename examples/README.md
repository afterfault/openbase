# Examples

Each example is the usual Browserbase integration for one framework, with one
change: the base URL points at your OpenBase server. Models are scripted
stand-ins, so every example runs without an LLM key; each file says which line
to swap for a real model.

| Example | Run | Swap in a real model |
|---|---|---|
| [LangGraph](langgraph/main.py) | `cd langgraph && uv run main.py` | `ChatAnthropic(...).bind_tools([page_title])` |
| [CrewAI](crewai/main.py) | `cd crewai && uv run main.py` | `llm="anthropic/claude-..."` |
| [OpenAI Agents SDK](openai-agents/main.py) | `cd openai-agents && uv run main.py` | drop `model=ScriptedModel()` |
| [Anthropic tool use](anthropic/main.py) | `cd anthropic && uv run main.py` | `anthropic.Anthropic()` |
| [browser-use](browser-use/main.py) | `cd browser-use && uv run main.py` | `llm="anthropic:claude-..."` |
| [Stagehand](node/stagehand.ts) | `cd node && bun install && bun stagehand.ts` | `model` in `Stagehand.create` |
| [Playwright](node/playwright.mjs) (connectOverCDP) | `cd node && node playwright.mjs` | no model |
| [Puppeteer](node/puppeteer.ts) | `cd node && bun puppeteer.ts` | no model |
| [Raw REST and CDP](node/cdp.ts), no SDK | `cd node && bun cdp.ts` | no model |
| [MCP: Claude Code, Cursor, stdio](mcp/README.md) | `cd node && bun mcp.ts` checks the configs | your coding agent |
| [Personal agent](personal-agent/main.py): Claude plus OpenBase over MCP, local mode | `cd personal-agent && uv run main.py` (no server needed) | `--live` uses `anthropic.Anthropic()` |
| [Embed a live browser in an ADE](embed-ade/README.md) | `cd embed-ade && bun install && bun server.ts` | no model: a scripted agent over MCP |
| [Duplex audio stream](audio-stream/main.go), Go | `go run ./audio-stream -page https://example.com` | no model: plug in your speech-to-text and text-to-speech |

Start OpenBase and export its key and URL first:

```sh
openbase up
eval "$(openbase up | grep '^  export')"   # BROWSERBASE_API_KEY, BROWSERBASE_BASE_URL, OPENBASE_API_KEY
```

`smoke.sh` runs them all (or the ones you name) and checks each one read the
page title; CI runs it against `openbase up` on every change. It unsets
provider keys first, so it never makes a model call.

```sh
examples/smoke.sh
examples/smoke.sh langgraph playwright
```

The Python examples are separate uv projects because the frameworks pin
conflicting versions of shared dependencies (browser-use and CrewAI need
different pydantic versions).

## License

The examples are licensed under the [Apache License 2.0](LICENSE), unlike the
OpenBase server (AGPL-3.0-only), so you can copy them into your own code. See
[docs/licensing.md](../docs/licensing.md).
