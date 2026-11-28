# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

"""Anthropic tool use on OpenBase.

Standard Browserbase code with one change: base_url points at your OpenBase
server. The model is a scripted stand-in so this runs without an LLM key;
replace `ScriptedClient()` with `anthropic.Anthropic()`.

    eval "$(openbase up | grep '^  export')"   # or export the two variables by hand
    uv run main.py
"""

import os

from anthropic.types import Message
from browserbase import Browserbase
from playwright.sync_api import sync_playwright

# The only OpenBase-specific line is base_url.
bb = Browserbase(
    api_key=os.environ["BROWSERBASE_API_KEY"],
    base_url=os.environ.get("BROWSERBASE_BASE_URL", "http://localhost:8080"),
)
URL = os.environ.get("EXAMPLE_URL", "https://example.com")

TOOLS = [{
    "name": "page_title",
    "description": "Open a URL in a cloud browser and return the page title.",
    "input_schema": {"type": "object", "properties": {"url": {"type": "string"}}, "required": ["url"]},
}]


def page_title(url: str) -> str:
    session = bb.sessions.create()
    try:
        with sync_playwright() as p:
            browser = p.chromium.connect_over_cdp(session.connect_url)
            context = browser.contexts[0]
            page = context.pages[0] if context.pages else context.new_page()
            page.goto(url)
            return page.title()
    finally:
        bb.sessions.update(session.id, status="REQUEST_RELEASE")


class ScriptedClient:
    """Stand-in for anthropic.Anthropic(): asks for the tool, then answers with its result."""

    class messages:  # noqa: N801 - mirrors client.messages.create
        @staticmethod
        def create(**request) -> Message:
            last = request["messages"][-1]["content"]
            results = [b for b in last if isinstance(b, dict) and b.get("type") == "tool_result"] if isinstance(last, list) else []
            if results:
                content, stop = [{"type": "text", "text": f"The page title is {results[0]['content']!r}."}], "end_turn"
            else:
                content, stop = [{"type": "tool_use", "id": "toolu_1", "name": "page_title", "input": {"url": URL}}], "tool_use"
            return Message.model_validate({
                "id": "msg_scripted", "type": "message", "role": "assistant", "model": request["model"],
                "content": content, "stop_reason": stop, "stop_sequence": None,
                "usage": {"input_tokens": 0, "output_tokens": 0},
            })


def run(client) -> str:
    messages = [{"role": "user", "content": f"What is the title of {URL}?"}]
    while True:
        reply = client.messages.create(model="claude-opus-4-1", max_tokens=1024, tools=TOOLS, messages=messages)
        if reply.stop_reason != "tool_use":
            return "".join(b.text for b in reply.content if b.type == "text")
        messages.append({"role": "assistant", "content": [b.model_dump() for b in reply.content]})
        messages.append({"role": "user", "content": [
            {"type": "tool_result", "tool_use_id": b.id, "content": page_title(**b.input)}
            for b in reply.content if b.type == "tool_use"
        ]})


if __name__ == "__main__":
    print(run(ScriptedClient()))
