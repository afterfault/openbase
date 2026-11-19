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
    browser = Mock(stop=AsyncMock())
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
        reply = await execute(req, Path(directory), make_model, make_browser, make_agent)
    make_model.assert_called_once_with("openai/gpt-5.4-mini")
    assert req.cdp_url == "ws://127.0.0.1:9999/devtools/browser/example"
    make_browser.assert_called_once_with(cdp_url=req.cdp_url, keep_alive=True)
    assert make_agent.call_args.kwargs["browser"] is browser
    assert make_agent.call_args.kwargs["llm"] is model
    assert req.goal in make_agent.call_args.kwargs["task"]
    assert req.start_url in make_agent.call_args.kwargs["task"]
    assert req.upload_path in make_agent.call_args.kwargs["task"]
    agent.run.assert_awaited_once_with(max_steps=35, timeout=200)
    agent.close.assert_awaited_once()
    browser.stop.assert_awaited_once()

    agent.run.side_effect = TimeoutError("test timeout")
    with TemporaryDirectory() as directory:
        try:
            await execute(req, Path(directory), make_model, make_browser, make_agent)
        except TimeoutError:
            pass
        else:
            raise AssertionError("Agent failure should reach the boundary")
    assert agent.close.await_count == 2
    assert browser.stop.await_count == 2
    print(json.dumps(reply))


asyncio.run(main())
