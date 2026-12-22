# Guides

Task-first guides for builders: pick the place your agent runs, follow the
steps, and end with an agent that has its own real browser. Each guide has a
use case, the setup, the smallest config or code that works, and what you get
from it.

| Guide | For you if |
|---|---|
| [Use OpenBase with T3 Code](t3-code.md) | You run coding agents in T3 Code and want them to test the app they change |
| [Claude Code, Codex, Cursor and other coding agents](coding-agents.md) | You want one command that gives your coding agent a browser |
| [Give your personal agent a browser](personal-agent.md) | You wrote your own assistant (a script, a bot, a Claude or OpenAI tool loop) and want it to use websites |
| [Connect Claude or another hosted assistant](assistants.md) | You use Claude on the web, desktop or phone and want it to use your own server's browsers, signed in to your sites |
| [Build OpenBase into your agent product or ADE](agent-product.md) | You ship an app that runs agents for other people and need a browser per agent, live view and take control |
| [AgentRun's `openbase` browser provider](agentrun.md) | You run [AgentRun](https://github.com/Parcha-ai/agentrun) and want its `browser` tool on your own machines |
| [Run OpenBase for a team](self-hosting.md) | Several people or many agents share one browser server |

## Why OpenBase for an agent's browser

- **Self-hosted.** Sessions, cookies and saved logins stay on machines you
  run: your laptop in [local mode](../local-mode.md), or your own server. No
  vendor sees the pages your agents open.
- **Cheap to add another agent.** Each agent's `openbase mcp` is ready in
  tens of milliseconds, and in local mode every extra agent costs about
  55 MB, because agents share one Chrome and each gets a browser context of
  its own (10 agents with a page open each: about 930 MB PSS, Chrome
  included; measured on Linux with v0.3.2 and Chrome 158).
- **A short tool list by default.** `openbase mcp` lists 13 core tools
  (navigate, snapshot, click, fill and the like) and still answers the
  others by name. `--profile browse` lists the 22 tools for using websites,
  and `--profile full` adds console, network and dev-server tunnels.
- **Results written for a model.** `navigate` answers with the title, the
  HTTP status and an outline of the page; `snapshot` takes `interactive` to
  list only what can be clicked or typed into, and `find` to search the page.
- **People when the agent needs them.** A page that asks for a login, a
  CAPTCHA or a payment can be handed to a person with `handoff`, and the
  agent carries on in the same session.
- **The same server for coding agents and products.** MCP over stdio or
  Streamable HTTP, CDP for Playwright and Puppeteer, and the Browserbase v1
  API for existing SDKs ([compatibility](../compatibility.md)).
