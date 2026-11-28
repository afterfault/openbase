# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

"""Exercise the browser-use Python adapter without starting a browser or making model calls."""

import asyncio
import json
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import AsyncMock, Mock

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "browser_use"))
from runner import Request, execute  # noqa: E402


async def main():
    req = Request.model_validate_json(sys.stdin.read())
    browser = Mock(start=AsyncMock(), stop=AsyncMock())
    adopt_tab = Mock()
    result = Mock(
        status="completed",
        final_result=Mock(return_value="Example Domain"),
        usage={"input": 50, "output": 8, "cache_read": 5, "cache_write": 3, "reasoning": 2},
    )
    agent = Mock(run=AsyncMock(return_value=result), close=AsyncMock())
    model = object()
    make_browser = Mock(return_value=browser)
    make_agent = Mock(return_value=agent)
    make_model = Mock(return_value=model)
    with TemporaryDirectory() as directory:
        reply = await execute(req, Path(directory), make_model, make_browser, make_agent, adopt_tab)
    make_model.assert_called_once_with("openai/gpt-5.4-mini")
    assert req.cdp_url == "ws://127.0.0.1:9999/devtools/browser/example"
    make_browser.assert_called_once_with(cdp_url=req.cdp_url, keep_alive=True)
    assert make_agent.call_args.kwargs["browser"] is browser
    assert make_agent.call_args.kwargs["llm"] is model
    assert req.goal in make_agent.call_args.kwargs["task"]
    assert req.start_url in make_agent.call_args.kwargs["task"]
    assert req.upload_path in make_agent.call_args.kwargs["task"]
    browser.start.assert_awaited_once()
    adopt_tab.assert_called_once_with(browser, req.start_url)
    agent.run.assert_awaited_once_with(max_steps=35, timeout=200)
    agent.close.assert_awaited_once()
    browser.stop.assert_awaited_once()

    remote = req.model_copy(update={"upload_content": "quarter,total\n"})
    with TemporaryDirectory() as directory:
        await execute(remote, Path(directory), make_model, make_browser, make_agent, adopt_tab)
        copy = Path(directory) / "uploads" / Path(req.upload_path).name
        assert copy.read_text() == "quarter,total\n"
        assert str(copy) in make_agent.call_args.kwargs["task"]
        assert req.upload_path not in make_agent.call_args.kwargs["task"]

    agent.run.side_effect = TimeoutError("test timeout")
    with TemporaryDirectory() as directory:
        try:
            await execute(req, Path(directory), make_model, make_browser, make_agent, adopt_tab)
        except TimeoutError:
            pass
        else:
            raise AssertionError("Agent failure should reach the boundary")
    assert agent.close.await_count == 3
    assert browser.stop.await_count == 3
    print(json.dumps(reply))


asyncio.run(main())
