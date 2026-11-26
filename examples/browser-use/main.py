# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

"""browser-use on OpenBase.

Standard Browserbase code with one change: base_url points at your OpenBase
server. The model is a scripted stand-in so this runs without an LLM key;
pass `llm="anthropic:claude-..."` (or any model) to Agent instead.

    eval "$(openbase up | grep '^  export')"   # or export the two variables by hand
    uv run main.py
"""

import asyncio
import os
import tempfile

from browserbase import Browserbase
from browser_use import Agent, Browser
from pydantic_ai.messages import ModelMessage, ModelResponse, TextPart, ToolCallPart, ToolReturnPart
from pydantic_ai.models.function import AgentInfo, FunctionModel

os.environ.setdefault("ANONYMIZED_TELEMETRY", "false")
# The only OpenBase-specific line is base_url.
bb = Browserbase(
    api_key=os.environ["BROWSERBASE_API_KEY"],
    base_url=os.environ.get("BROWSERBASE_BASE_URL", "http://localhost:8080"),
)
URL = os.environ.get("EXAMPLE_URL", "https://example.com")


def scripted(messages: list[ModelMessage], info: AgentInfo) -> ModelResponse:
    """Stand-in for a model: run one REPL cell that opens the page, then finish with what it printed."""
    returns = [p for m in messages for p in getattr(m, "parts", []) if isinstance(p, ToolReturnPart) and p.tool_name == "python"]
    if not returns:
        code = f"goto_url({URL!r})\nwait_for_load()\njs('document.title')"
        return ModelResponse(parts=[ToolCallPart("python", {"code": code})])
    out = returns[-1].content
    printed = " ".join(map(str, out)) if isinstance(out, list) else str(out)
    return ModelResponse(parts=[TextPart(f"The page title is {printed.strip()!r}.")])


async def main() -> None:
    session = bb.sessions.create(keep_alive=True)
    with tempfile.TemporaryDirectory() as workspace:
        # browser-use keeps its CDP daemon's state here; a private directory per run.
        os.environ.setdefault("BH_HOME", os.path.join(workspace, "browser-harness"))
        os.environ.setdefault("BH_RUNTIME_DIR", os.path.join(workspace, "browser-harness-runtime"))
        browser = Browser(cdp_url=session.connect_url, keep_alive=True)
        try:
            agent = Agent(task=f"What is the title of {URL}?", llm=FunctionModel(scripted), browser=browser, workspace=workspace)
            result = await agent.run(max_steps=5, timeout=120)
            print(result.final_result())
        finally:
            await browser.stop()
            bb.sessions.update(session.id, status="REQUEST_RELEASE")


if __name__ == "__main__":
    asyncio.run(main())
