#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

"""Serves the verify dogfood site on one origin a session can reach.

/fixture/ is the fixture page (and its POST /fixture/api/signup), and
/dashboard/ and /v1/ are passed through to the OpenBase API, which listens on
127.0.0.1 only. CI only: it binds the session network's gateway address, and
answers only clients in --allow (the session network's subnet), since other
containers on the host can reach the gateway too.
"""

import argparse
import http.client
import http.server
import ipaddress
import json
import pathlib
import urllib.parse

MAX_BODY = 1 << 20

HOP = {"connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailers",
       "transfer-encoding", "upgrade", "host", "content-length"}


def handler(root: pathlib.Path, upstream: urllib.parse.SplitResult, allow: ipaddress.IPv4Network):
    class Handler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def send(self, status, body, ctype):
            self.send_response(status)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(body)

        def length(self):
            """The request body's length, or None after answering a bad one."""
            try:
                n = int(self.headers.get("Content-Length") or 0)
            except ValueError:
                n = -1
            if n < 0:
                self.send(400, b"bad Content-Length\n", "text/plain")
                return None
            if n > MAX_BODY:
                self.send(413, b"request body too large\n", "text/plain")
                return None
            return n

        def fixture(self):
            path = urllib.parse.urlsplit(self.path).path
            if self.command == "POST" and path == "/fixture/api/signup":
                n = self.length()
                if n is None:
                    return None
                try:
                    email = str(json.loads(self.rfile.read(n) or b"{}").get("email", ""))
                except ValueError:
                    email = ""
                if "@" not in email:
                    return self.send(400, json.dumps({"error": "that is not an email address"}).encode(), "application/json")
                return self.send(200, json.dumps({"email": email}).encode(), "application/json")
            if self.command == "GET" and path in ("/fixture", "/fixture/", "/fixture/index.html"):
                return self.send(200, (root / "index.html").read_bytes(), "text/html; charset=utf-8")
            return self.send(404, b"not found\n", "text/plain")

        def proxy(self):
            n = self.length()
            if n is None:
                return None
            body = self.rfile.read(n) if n else None
            headers = {k: v for k, v in self.headers.items() if k.lower() not in HOP}
            conn = http.client.HTTPConnection(upstream.hostname, upstream.port, timeout=30)
            try:
                conn.request(self.command, self.path, body=body, headers=headers)
                res = conn.getresponse()
                data = res.read()
            finally:
                conn.close()
            self.send_response(res.status)
            for k, v in res.getheaders():
                if k.lower() not in HOP:
                    self.send_header(k, v)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def route(self):
            if ipaddress.ip_address(self.client_address[0]) not in allow:
                self.close_connection = True
                print(f"denied {self.client_address[0]}", flush=True)
                return self.send(403, b"forbidden\n", "text/plain")
            path = urllib.parse.urlsplit(self.path).path
            if path == "/fixture" or path.startswith("/fixture/"):
                return self.fixture()
            if path.startswith("/dashboard/") or path.startswith("/v1/"):
                return self.proxy()
            return self.send(404, b"not found\n", "text/plain")

        do_GET = do_POST = do_PATCH = do_DELETE = do_HEAD = route

        def log_message(self, fmt, *args):
            # The request line only: no headers, so no keys in the log.
            print(f"{self.command} {urllib.parse.urlsplit(self.path).path}", flush=True)

    return Handler


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--host", required=True)
    p.add_argument("--port", type=int, required=True)
    p.add_argument("--root", required=True)
    p.add_argument("--upstream", required=True)
    p.add_argument("--allow", required=True, type=ipaddress.IPv4Network,
                   help="the only clients answered, such as the session network's subnet")
    a = p.parse_args()
    up = urllib.parse.urlsplit(a.upstream)
    if up.scheme != "http" or up.hostname not in ("127.0.0.1", "localhost"):
        raise SystemExit("--upstream must be the local stack's http://127.0.0.1 URL")
    srv = http.server.ThreadingHTTPServer((a.host, a.port), handler(pathlib.Path(a.root), up, a.allow))
    srv.serve_forever()


if __name__ == "__main__":
    main()
