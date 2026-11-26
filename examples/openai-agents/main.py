# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

"""OpenAI Agents SDK on OpenBase.

Standard Browserbase code with one change: base_url points at your OpenBase
server. The model is a scripted stand-in so this runs without an LLM key;
drop `model=ScriptedModel()` to use an OpenAI model.

    eval "$(openbase up | grep '^  export')"   # or export the two variables by hand
    uv run main.py
"""

import asyncio
import json
import os

from agents import Agent, Runner, Usage, function_tool, set_tracing_disabled
from agents.items import ModelResponse
from agents.models.interface import Model
from browserbase import Browserbase
from openai.types.responses import ResponseFunctionToolCall, ResponseOutputMessage, ResponseOutputText
from playwright.async_api import async_playwright

# The only OpenBase-specific line is base_url.
bb = Browserbase(
    api_key=os.environ["BROWSERBASE_API_KEY"],
    base_url=os.environ.get("BROWSERBASE_BASE_URL", "http://localhost:8080"),
)
URL = os.environ.get("EXAMPLE_URL", "https://example.com")


@function_tool
async def page_title(url: str) -> str:
    """Open a URL in a cloud browser and return the page title."""
    session = bb.sessions.create()
    try:
        async with async_playwright() as p:
            browser = await p.chromium.connect_over_cdp(session.connect_url)
            context = browser.contexts[0]
            page = context.pages[0] if context.pages else await context.new_page()
            await page.goto(url)
            return await page.title()
    finally:
        bb.sessions.update(session.id, status="REQUEST_RELEASE")


class ScriptedModel(Model):
    """Stand-in for a model: call the tool, then answer with its output."""

    async def get_response(self, system_instructions, input, model_settings, tools, output_schema, handoffs, tracing, **_):
        outputs = [i for i in input if isinstance(i, dict) and i.get("type") == "function_call_output"]
        if outputs:
            text = ResponseOutputText(annotations=[], text=f"The page title is {outputs[-1]['output']!r}.", type="output_text")
            item = ResponseOutputMessage(id="msg-1", content=[text], role="assistant", status="completed", type="message")
        else:
            item = ResponseFunctionToolCall(
                id="fc-1", call_id="call-1", name="page_title", arguments=json.dumps({"url": URL}),
                type="function_call", status="completed",
            )
        return ModelResponse(output=[item], usage=Usage(), response_id=None)

    def stream_response(self, *args, **kwargs):
        raise NotImplementedError("this example does not stream")


set_tracing_disabled(True)
agent = Agent(name="Researcher", instructions="Answer with the page title.", tools=[page_title], model=ScriptedModel())

if __name__ == "__main__":
    print(asyncio.run(Runner.run(agent, f"What is the title of {URL}?")).final_output)
