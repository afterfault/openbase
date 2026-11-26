# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

"""Exercise the official Python client and send wire responses over a private pipe."""

import json
import os
import sys

import httpx
from browserbase import Browserbase

CREATE_PATH = "/v1/sessions"


def smoke() -> bool:
    session_id = None

    def capture(response: httpx.Response) -> None:
        nonlocal session_id
        response.read()
        try:
            body = response.json()
        except ValueError:
            body = response.text or None
        request = response.request
        if (
            request.method == "POST"
            and request.url.path == CREATE_PATH
            and response.is_success
            and isinstance(body, dict)
            and isinstance(body.get("id"), str)
        ):
            # Retain the ID even if SDK deserialization fails.
            session_id = body["id"]
        print(json.dumps({
            "method": request.method,
            "path": request.url.raw_path.decode("ascii").split("?", 1)[0],
            "status": response.status_code,
            "media": response.headers.get("content-type", "").split(";", 1)[0].strip().lower(),
            "body": body,
        }, allow_nan=False), flush=True)

    transport = httpx.Client(event_hooks={"response": [capture]}, follow_redirects=False, timeout=12)
    with Browserbase(
        api_key=os.environ["CONFORMANCE_API_KEY"],
        base_url=os.environ["CONFORMANCE_BASE_URL"],
        max_retries=0,
        http_client=transport,
        timeout=12,
    ) as client:
        try:
            session = client.sessions.create(api_timeout=60)
            fetched = client.sessions.retrieve(session.id)
            session_ok = fetched.id == session.id and fetched.status == "RUNNING"
        finally:
            if session_id is not None:
                released = client.sessions.update(session_id, status="REQUEST_RELEASE")
        return session_ok and session_id is not None and released.status == "COMPLETED"


if __name__ == "__main__":
    try:
        sys.exit(0 if smoke() else 1)
    except Exception:
        # SDK exceptions can include raw response bodies and signing URLs.
        sys.exit(1)
