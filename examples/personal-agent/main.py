# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

"""A personal agent with a browser: Claude plus OpenBase over MCP.

The agent starts `openbase mcp` in local mode (a Chrome on this machine, no
server, Docker or key), hands Claude the OpenBase tools, and runs the usual
tool-use loop. The model is a scripted stand-in unless you pass --live, so
this runs without an API key:

    uv run main.py "What is the title of https://example.com?"
    uv run main.py --live "Find the cheapest flight from SFO to JFK next Friday"

--live uses anthropic.Anthropic(), which reads ANTHROPIC_API_KEY (or the
credentials `ant auth login` saved).
"""

import asyncio
import os
import re
import sys

import anthropic
from anthropic.types import Message
from mcp import ClientSession, StdioServerParameters
from mcp.client.stdio import stdio_client

MODEL = "claude-opus-5-5"
SYSTEM = (
    "You are a personal assistant with a real Chrome browser (the OpenBase tools). "
    "Start with session_create, then navigate and snapshot. Release the session with "
    "session_release when you are done. If a page needs a login or a CAPTCHA, call "
    "handoff and wait for the person instead of guessing."
)

# Local mode: drive a Chrome on this machine. Set OPENBASE_URL and
# OPENBASE_API_KEY instead to use an OpenBase server.
OPENBASE = StdioServerParameters(
    command=os.environ.get("OPENBASE_BIN", "openbase"),
    args=["mcp", "--profile", "browse"],
    env={**os.environ, "OPENBASE_MODE": os.environ.get("OPENBASE_MODE", "local")},
)


async def run(client, task: str) -> str:
    async with stdio_client(OPENBASE) as (read, write), ClientSession(read, write) as mcp:
        await mcp.initialize()
        tools = [
            {"name": t.name, "description": t.description or "", "input_schema": t.input_schema}
            for t in (await mcp.list_tools()).tools
        ]
        messages = [{"role": "user", "content": task}]
        while True:
            reply = client.messages.create(
                model=MODEL, max_tokens=16000, system=SYSTEM, tools=tools, messages=messages
            )
            if reply.stop_reason != "tool_use":
                return "".join(b.text for b in reply.content if b.type == "text")
            messages.append({"role": "assistant", "content": reply.content})
            results = []
            for block in reply.content:
                if block.type != "tool_use":
                    continue
                out = await mcp.call_tool(block.name, block.input)
                text = "\n".join(c.text for c in out.content if c.type == "text")
                results.append({
                    "type": "tool_result", "tool_use_id": block.id,
                    "content": text or "(no text)", "is_error": bool(out.is_error),
                })
            messages.append({"role": "user", "content": results})


class ScriptedClient:
    """Stand-in for anthropic.Anthropic(): opens a session, reads the page, answers."""

    class messages:  # noqa: N801 - mirrors client.messages.create
        @staticmethod
        def create(**request) -> Message:
            msgs = request["messages"]
            step = sum(1 for m in msgs if m["role"] == "assistant")
            url = re.search(r"https?://[^\s?]+", msgs[0]["content"])
            plan = [
                ("session_create", {}),
                ("navigate", {"url": url.group(0) if url else "https://example.com"}),
                ("session_release", {}),
            ]
            if step < len(plan):
                name, args = plan[step]
                content = [{"type": "tool_use", "id": f"toolu_{step}", "name": name, "input": args}]
                stop = "tool_use"
            else:
                # navigate answers with `tab t1: "<title>" <url>` on its first line.
                seen = re.search(r'tab \w+: "(.*)"', msgs[4]["content"][0]["content"])
                title = seen.group(1) if seen else "unknown"
                content, stop = [{"type": "text", "text": f"The page title is {title!r}."}], "end_turn"
            return Message.model_validate({
                "id": "msg_scripted", "type": "message", "role": "assistant", "model": request["model"],
                "content": content, "stop_reason": stop, "stop_sequence": None,
                "usage": {"input_tokens": 0, "output_tokens": 0},
            })


if __name__ == "__main__":
    live = "--live" in sys.argv
    args = [a for a in sys.argv[1:] if a != "--live"]
    task = " ".join(args) or "What is the title of https://example.com?"
    print(asyncio.run(run(anthropic.Anthropic() if live else ScriptedClient(), task)))
