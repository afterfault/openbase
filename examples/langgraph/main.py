# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

"""LangGraph on OpenBase.

Standard Browserbase code with one change: base_url points at your OpenBase
server. The model is a scripted stand-in so this runs without an LLM key; replace
`model` with `ChatAnthropic(...).bind_tools([page_title])` (or any chat model).

    eval "$(openbase up | grep '^  export')"   # or export the two variables by hand
    uv run main.py
"""

import os

from browserbase import Browserbase
from langchain_core.messages import AIMessage, HumanMessage
from langchain_core.tools import tool
from langgraph.graph import END, START, MessagesState, StateGraph
from langgraph.prebuilt import ToolNode, tools_condition
from playwright.sync_api import sync_playwright

# The only OpenBase-specific line is base_url.
bb = Browserbase(
    api_key=os.environ["BROWSERBASE_API_KEY"],
    base_url=os.environ.get("BROWSERBASE_BASE_URL", "http://localhost:8080"),
)
URL = os.environ.get("EXAMPLE_URL", "https://example.com")


@tool
def page_title(url: str) -> str:
    """Open a URL in a cloud browser and return the page title."""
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


def model(state: MessagesState) -> dict:
    """Stand-in for a tool-calling chat model: call the tool, then answer."""
    last = state["messages"][-1]
    if last.type == "tool":
        return {"messages": [AIMessage(content=f"The page title is {last.content!r}.")]}
    call = {"name": "page_title", "args": {"url": URL}, "id": "call-1"}
    return {"messages": [AIMessage(content="", tool_calls=[call])]}


graph = StateGraph(MessagesState)
graph.add_node("model", model)
graph.add_node("tools", ToolNode([page_title]))
graph.add_edge(START, "model")
graph.add_conditional_edges("model", tools_condition)
graph.add_edge("tools", "model")
graph.add_edge("model", END)
agent = graph.compile()

if __name__ == "__main__":
    result = agent.invoke({"messages": [HumanMessage(f"What is the title of {URL}?")]})
    print(result["messages"][-1].content)
