# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

"""CrewAI on OpenBase.

Standard Browserbase code with one change: base_url points at your OpenBase
server. The model is a scripted stand-in so this runs without an LLM key;
set `llm="anthropic/claude-..."` (or any model) on the Agent instead.

    eval "$(openbase up | grep '^  export')"   # or export the two variables by hand
    uv run main.py
"""

import os

os.environ.setdefault("CREWAI_DISABLE_TELEMETRY", "true")
os.environ.setdefault("OTEL_SDK_DISABLED", "true")

from browserbase import Browserbase  # noqa: E402
from crewai import Agent, BaseLLM, Crew, Task  # noqa: E402
from crewai.tools import BaseTool  # noqa: E402
from playwright.sync_api import sync_playwright  # noqa: E402

# The only OpenBase-specific line is base_url.
bb = Browserbase(
    api_key=os.environ["BROWSERBASE_API_KEY"],
    base_url=os.environ.get("BROWSERBASE_BASE_URL", "http://localhost:8080"),
)
URL = os.environ.get("EXAMPLE_URL", "https://example.com")


class PageTitle(BaseTool):
    name: str = "page_title"
    description: str = "Open a URL in a cloud browser and return the page title."

    def _run(self, url: str) -> str:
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


class ScriptedLLM(BaseLLM):
    """Stand-in for a model: call the tool, then give the observation as the answer."""

    def call(self, messages, tools=None, callbacks=None, available_functions=None, **kwargs):
        if available_functions and "page_title" in available_functions:
            title = available_functions["page_title"](url=URL)
            return f"The page title is {title!r}."
        # Without native tool calls CrewAI runs a ReAct loop: it appends the tool's
        # result to the model's last message as "Observation: ...".
        said = [m.get("content", "") for m in messages if m.get("role") == "assistant"] if isinstance(messages, list) else []
        if said and "\nObservation: " in said[-1]:
            title = said[-1].rsplit("\nObservation: ", 1)[1].strip().splitlines()[0]
            return f"Thought: I now know the final answer\nFinal Answer: The page title is {title!r}."
        return f'Thought: I should open the page\nAction: page_title\nAction Input: {{"url": "{URL}"}}'

    def supports_function_calling(self) -> bool:
        return False


researcher = Agent(
    role="Researcher",
    goal="Read web pages",
    backstory="Uses a cloud browser.",
    tools=[PageTitle()],
    llm=ScriptedLLM(model="scripted"),
    verbose=False,
)
task = Task(description=f"What is the title of {URL}?", expected_output="The page title", agent=researcher)

if __name__ == "__main__":
    print(Crew(agents=[researcher], tasks=[task]).kickoff().raw)
