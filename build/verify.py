#!/usr/bin/env python3
"""Validate the packaged supervisor, subscriptions, and routing with local fixtures."""

import argparse
import base64
import contextlib
import http.client
import http.server
import json
import os
import socket
import subprocess
import tempfile
import threading
import time
from pathlib import Path


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def send_bytes(self, status, payload):
        self.send_response(status)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def do_GET(self):
        self.server.agents.append(self.headers.get("User-Agent", ""))
        if self.path == "/subscription":
            payload = json.dumps({"proxies": [
                {"type": "http", "name": "主节点", "server": "127.0.0.1", "port": self.server.main_port},
                {"type": "http", "name": "AI 节点", "server": "127.0.0.1", "port": self.server.ai_port},
                {"type": "unsupported", "name": "bad", "server": "127.0.0.1", "port": 9999},
            ]}).encode()
            self.send_bytes(200, payload)
        elif self.path == "/client-format":
            if self.headers.get("User-Agent", "").startswith("Clash/"):
                self.send_bytes(200, b"proxies: []\n")
            else:
                node = b"anytls://fixture-credential@127.0.0.1:9?sni=example.invalid&insecure=1&type=tcp#sample"
                self.send_bytes(200, base64.b64encode(node).rstrip(b"="))
        elif self.path == "/encoded":
            raw = f"http://127.0.0.1:{self.server.main_port}#main\nhttp://127.0.0.1:{self.server.ai_port}#ai"
            self.send_bytes(200, base64.urlsafe_b64encode(raw.encode()).rstrip(b"="))
        elif self.path == "/empty":
            self.send_bytes(200, b"proxies: []\nproxy-groups: []\n")
        elif self.path == "/bad":
            self.send_bytes(403, b"denied")
        else:
            self.send_bytes(200, self.server.marker)

    def do_CONNECT(self):
        self.send_response_only(200, "Connection Established")
        self.end_headers()

    def log_message(self, fmt, *args):
        pass


@contextlib.contextmanager
def fixture(marker):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    server.daemon_threads = True
    server.marker = marker
    server.agents = []
    worker = threading.Thread(target=server.serve_forever, daemon=True)
    worker.start()
    try:
        yield server
    finally:
        server.shutdown()
        server.server_close()


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def call(port, path, token="", payload=None, origin=""):
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=75)
    try:
        headers = {"Authorization": "Bearer " + token}
        if origin:
            headers["Origin"] = origin
        if payload is not None:
            headers["Content-Type"] = "application/json"
            headers["X-SIA-Request"] = "1"
        connection.request("POST" if payload is not None else "GET", path,
                           None if payload is None else json.dumps(payload), headers)
        response = connection.getresponse()
        return response.status, json.loads(response.read())
    finally:
        connection.close()


def proxy_get(host):
    connection = http.client.HTTPConnection("127.0.0.1", 17689, timeout=12)
    try:
        connection.request("GET", f"http://{host}/probe")
        response = connection.getresponse()
        return response.status, response.read()
    finally:
        connection.close()


def write_test_rules(state):
    rules = [
        {"type": "domain_suffix", "value": "example.test", "outbound": "DIRECT"},
        {"type": "domain_suffix", "value": "openai.com", "outbound": "AI 服务"},
    ]
    state.mkdir(parents=True, exist_ok=True)
    (state / "rules.local.json").write_text(json.dumps({"rules": rules}), encoding="utf-8")
    return rules


def check(binary, assets):
    port = free_port()
    with tempfile.TemporaryDirectory(prefix="sia-self-test-") as state, \
         fixture(b"main-upstream") as main, fixture(b"ai-upstream") as ai, fixture(b"direct-origin") as target:
        target.main_port, target.ai_port = main.server_port, ai.server_port
        subscription = f"http://127.0.0.1:{target.server_port}"
        rules = write_test_rules(Path(state))
        child = subprocess.Popen([str(binary), "serve", "-assets", str(assets), "-state", state, "-port", str(port)],
                                 stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        secret = Path(state) / "session.key"
        token = ""
        try:
            for _ in range(60):
                if secret.exists():
                    token = secret.read_text().strip()
                    break
                if child.poll() is not None:
                    raise AssertionError(child.stderr.read().decode(errors="replace"))
                time.sleep(0.1)
            assert token, "supervisor did not start"

            def change(action, **args):
                code, reply = call(port, "/api/change", token, {"action": action, **args})
                assert code == 200, (action, code, reply)
                return reply

            assert call(port, "/api/status")[0] == 401
            assert call(port, "/api/change", token, {"action": "start"}, "http://example.invalid")[0] == 403
            status = change("subscription", url=subscription + "/subscription")
            assert len(status["nodes"]) == 2 and status["skipped"] == 1
            assert status["rules"] == rules and len(status["groups"]) == 9
            assert "127.0.0.1" not in json.dumps(status["nodes"])
            assert "subscription" not in status

            change("select", group="AI 服务", id=status["nodes"][1]["id"])
            before_bad = len(target.agents)
            code, _ = call(port, "/api/change", token, {"action": "subscription", "url": subscription + "/bad"})
            assert code == 400
            assert len(target.agents) == before_bad + 1
            assert target.agents[-1].startswith("Clash/mihomo SIA/0.1.6")
            code, reply = call(port, "/api/change", token, {"action": "subscription", "url": subscription + "/empty"})
            assert code == 400 and "空节点列表" in reply.get("error", ""), (code, reply)
            assert call(port, "/api/status", token)[1]["nodes"] == status["nodes"]
            assert change("subscription")["nodes"] == status["nodes"]
            change("start")

            for engine in ("mihomo", "sing-box"):
                change("engine", engine=engine)
                observed = proxy_get("api.openai.com")
                assert observed == (200, b"ai-upstream"), (engine, observed)
                assert proxy_get("example.invalid") == (200, b"main-upstream"), engine + " global fallback"
                assert proxy_get(f"127.0.0.1:{target.server_port}") == (200, b"direct-origin"), engine + " LAN"
                change("rule-add", rule={"type": "domain_suffix", "value": "openai.com", "outbound": "节点选择"})
                assert proxy_get("api.openai.com") == (200, b"main-upstream"), engine + " custom priority"
                change("rule-delete", index=0)
                assert proxy_get("api.openai.com") == (200, b"ai-upstream"), engine + " priority restored"
                print(f"PASS {engine}: AI, fallback, LAN, custom priority", flush=True)

            assert len(change("subscription", url=subscription + "/encoded")["nodes"]) == 2
            assert not change("stop")["running"]
            before_fallback = len(target.agents)
            converted = change("subscription", url=subscription + "/client-format")
            assert [node["kind"] for node in converted["nodes"]] == ["anytls"]
            assert len(target.agents) == before_fallback + 2
            assert target.agents[-2].startswith("Clash/mihomo SIA/0.1.6")
            assert target.agents[-1] == "SIA/0.1.6"
            loaded = json.loads((Path(state) / "profile.json").read_text(encoding="utf-8"))
            assert loaded["nodes"][0]["Insecure"] is True
            print("PASS empty Clash profile falls back to generic AnyTLS links", flush=True)
            change("mode", mode="direct")
            change("start")
            assert proxy_get(f"127.0.0.1:{target.server_port}") == (200, b"direct-origin")
            print("PASS subscription formats, failure rollback, local authentication, direct mode", flush=True)
        finally:
            if token and child.poll() is None:
                try:
                    call(port, "/api/shutdown", token, {})
                    child.wait(timeout=8)
                except (OSError, subprocess.TimeoutExpired):
                    child.terminate()
            if child.poll() is None:
                child.terminate()
                child.wait(timeout=5)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("assets", type=Path)
    args = parser.parse_args()
    check(args.binary.resolve(), args.assets.resolve())
