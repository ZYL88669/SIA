#!/usr/bin/env python3
"""Verify the signed OpenWrt package's LAN DNS behavior in isolated namespaces."""

import base64
import hashlib
import http.client
import json
import os
import select
import shutil
import socket
import socketserver
import ssl
import struct
import subprocess
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from verify import write_test_rules

import yaml


MANAGED_IP = "192.168.77.2"
OTHER_IP = "192.168.77.3"
ROUTER_IP = "192.168.77.1"
MANAGED_IP6 = "fd00:77::2"
OTHER_IP6 = "fd00:77::3"
ROUTER_IP6 = "fd00:77::1"
REMOTE_FOREIGN = "203.0.113.80"
REMOTE_CHATGPT = "203.0.113.53"
LOCAL_DIRECT = "192.0.2.88"
LOCAL_CN = "192.0.2.10"
LOCAL_PRIVATE = "192.0.2.20"
LOCAL_REVERSE = "host.lan."
GOOGLE_HOST_OVERRIDES = [
    "www.google.com",
    "google.com",
    "www.google.com.hk",
    "google.com.hk",
    "www.gstatic.com",
    "fonts.gstatic.com",
    "fonts.googleapis.com",
]
INERT_PASSWALL2 = """\
add table inet passwall2
add chain inet passwall2 input { type filter hook input priority 10; policy accept; }
add chain inet passwall2 forward { type filter hook forward priority 10; policy accept; }
add set inet passwall2 psw2_cache { type ipv4_addr; }
"""


def run(*args, timeout=20, check=True):
    reply = subprocess.run(args, text=True, capture_output=True, timeout=timeout)
    if check and reply.returncode:
        raise AssertionError(
            f"command failed ({reply.returncode}): {' '.join(map(str, args))}\n{reply.stdout}{reply.stderr}"
        )
    return reply


def run_nft(script, check=True):
    reply = subprocess.run(
        ["nft", "-f", "-"], input=script, text=True, capture_output=True, timeout=20
    )
    if check and reply.returncode:
        raise AssertionError(
            f"nft script failed ({reply.returncode}):\n{script}\n{reply.stdout}{reply.stderr}"
        )
    return reply


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def interface_mac(client, name):
    fields = run(*client.ns, "ip", "-o", "link", "show", "dev", name).stdout.split()
    return fields[fields.index("link/ether") + 1]


def dns_name(value):
    out = bytearray()
    for label in value.rstrip(".").split("."):
        raw = label.encode()
        out.append(len(raw))
        out.extend(raw)
    out.append(0)
    return bytes(out)


class QuietHTTPServer(ThreadingHTTPServer):
    def handle_error(self, request, client_address):
        if isinstance(sys.exc_info()[1], ConnectionResetError):
            return
        super().handle_error(request, client_address)


def read_dns_name(packet, offset):
    labels = []
    while True:
        size = packet[offset]
        offset += 1
        if size == 0:
            return ".".join(labels), offset
        labels.append(packet[offset : offset + size].decode())
        offset += size


def dns_response(query, answer=None, rcode=0):
    qname, end = read_dns_name(query, 12)
    qtype, _ = struct.unpack("!HH", query[end : end + 4])
    question = query[12 : end + 4]
    answers = b""
    count = 0
    if answer is not None and rcode == 0:
        if qtype == 1:
            rdata = socket.inet_aton(answer)
            answers = b"\xc0\x0c" + struct.pack("!HHIH", 1, 1, 60, len(rdata)) + rdata
            count = 1
        elif qtype == 12:
            rdata = dns_name(answer)
            answers = b"\xc0\x0c" + struct.pack("!HHIH", 12, 1, 60, len(rdata)) + rdata
            count = 1
    flags = 0x8180 | (rcode & 0xF)
    header = query[:2] + struct.pack("!HHHHH", flags, 1, count, 0, 0)
    return header + question + answers, qname, qtype


class LocalDNS:
    def __init__(self):
        self.queries = []
        self.lock = threading.Lock()
        self.udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.udp.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.udp.bind(("127.0.0.1", 53))
        self.tcp = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.tcp.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.tcp.bind(("127.0.0.1", 53))
        self.tcp.listen()
        self.stop_event = threading.Event()
        threading.Thread(target=self.serve_udp, daemon=True).start()
        threading.Thread(target=self.serve_tcp, daemon=True).start()

    def answer(self, name, qtype):
        with self.lock:
            self.queries.append((name.lower().rstrip("."), qtype))
        name = name.lower().rstrip(".")
        if qtype == 12 and name.endswith("in-addr.arpa"):
            return LOCAL_REVERSE, 0
        if name in {"fixture.cn", "www.fixture.cn"}:
            return LOCAL_CN, 0
        if name in {"main.sia.lan", "ai.sia.lan"}:
            return "127.0.0.1", 0
        if name == "www.google.com":
            return LOCAL_DIRECT, 0
        if name == "localhost":
            return "127.0.0.1", 0
        if any(name == suffix or name.endswith("." + suffix) for suffix in (
            "lan", "local", "home.arpa", "in-addr.arpa", "ip6.arpa"
        )):
            return LOCAL_PRIVATE, 0
        return None, 3

    def reply(self, packet):
        try:
            _, end = read_dns_name(packet, 12)
            qtype = struct.unpack("!H", packet[end : end + 2])[0]
            name, _ = read_dns_name(packet, 12)
            answer, rcode = self.answer(name, qtype)
            return dns_response(packet, answer, rcode)[0]
        except Exception:
            return dns_response(packet, rcode=1)[0]

    def serve_udp(self):
        while not self.stop_event.is_set():
            try:
                packet, peer = self.udp.recvfrom(4096)
                self.udp.sendto(self.reply(packet), peer)
            except OSError:
                return

    def serve_tcp(self):
        while not self.stop_event.is_set():
            try:
                conn, _ = self.tcp.accept()
            except OSError:
                return
            threading.Thread(target=self.serve_tcp_conn, args=(conn,), daemon=True).start()

    def serve_tcp_conn(self, conn):
        with conn:
            while True:
                head = conn.recv(2)
                if len(head) != 2:
                    return
                size = struct.unpack("!H", head)[0]
                packet = b""
                while len(packet) < size:
                    part = conn.recv(size - len(packet))
                    if not part:
                        return
                    packet += part
                reply = self.reply(packet)
                conn.sendall(struct.pack("!H", len(reply)) + reply)

    def close(self):
        self.stop_event.set()
        self.udp.close()
        self.tcp.close()


class DoHHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def send_dns(self, packet):
        name, end = read_dns_name(packet, 12)
        qtype = struct.unpack("!H", packet[end : end + 2])[0]
        with self.server.lock:
            self.server.queries.append((name, qtype))
        if self.server.unavailable:
            self.send_response(503)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if qtype == 1 and name.lower().rstrip(".") == "chatgpt.com":
            answer = REMOTE_CHATGPT
        elif qtype == 1:
            answer = REMOTE_FOREIGN
        else:
            answer = None
        reply = dns_response(packet, answer)[0]
        self.send_response(200)
        self.send_header("Content-Type", "application/dns-message")
        self.send_header("Content-Length", str(len(reply)))
        self.end_headers()
        self.wfile.write(reply)

    def do_GET(self):
        query = urllib.parse.parse_qs(urllib.parse.urlsplit(self.path).query)
        encoded = query.get("dns", [""])[0]
        try:
            packet = base64.urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4))
        except Exception:
            self.send_error(400)
            return
        self.send_dns(packet)

    def do_POST(self):
        size = int(self.headers.get("Content-Length", "0"))
        self.send_dns(self.rfile.read(size))

    def log_message(self, fmt, *args):
        pass


class DoHServer:
    def __init__(self, certificate, key):
        self.queries = []
        self.lock = threading.Lock()
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certificate, key)
        context.set_alpn_protocols(["http/1.1"])
        context.minimum_version = ssl.TLSVersion.TLSv1_2

        owner = context

        class TLSServer(QuietHTTPServer):
            def get_request(self):
                sock, addr = self.socket.accept()
                return owner.wrap_socket(sock, server_side=True), addr

        self.server = TLSServer(("127.0.0.1", 0), DoHHandler)
        self.server.queries = self.queries
        self.server.lock = self.lock
        self.server.unavailable = False
        self.port = self.server.server_port
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def set_available(self, available):
        self.server.unavailable = not available

    def clear_queries(self):
        with self.lock:
            self.queries.clear()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class ProxyHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_CONNECT(self):
        with self.server.lock:
            self.server.connects.append(self.path)
        if self.path in ("localhost:443", "www.gstatic.com:443"):
            upstream = socket.create_connection(("127.0.0.1", self.server.probe_port), timeout=8)
            self.send_response_only(200, "Connection Established")
            self.end_headers()
            self.connection.setblocking(False)
            upstream.setblocking(False)
            sockets = [self.connection, upstream]
            try:
                while True:
                    readable, _, _ = select.select(sockets, [], [], 8)
                    if not readable:
                        return
                    for source in readable:
                        data = source.recv(65536)
                        if not data:
                            return
                        (upstream if source is self.connection else self.connection).sendall(data)
            finally:
                upstream.close()
            return
        if self.path == "main.sia.lan:80":
            self.send_response_only(200, "Connection Established")
            self.end_headers()
            self.connection.settimeout(4)
            try:
                self.connection.recv(4096)
            except OSError:
                pass
            self.connection.sendall(b"HTTP/1.1 204 No Content\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            return
        if self.path == "api.openai.com:80":
            self.send_response_only(200, "Connection Established")
            self.end_headers()
            self.connection.settimeout(4)
            try:
                self.connection.recv(4096)
            except OSError:
                pass
            payload = self.server.marker.encode()
            self.connection.sendall(
                b"HTTP/1.1 200 OK\r\nContent-Length: " + str(len(payload)).encode()
                + b"\r\nConnection: close\r\n\r\n" + payload
            )
            return
        if self.path != "1.1.1.1:443":
            self.send_error(502)
            return
        upstream = socket.create_connection(("127.0.0.1", self.server.doh_port), timeout=8)
        self.send_response_only(200, "Connection Established")
        self.end_headers()
        self.connection.setblocking(False)
        upstream.setblocking(False)
        sockets = [self.connection, upstream]
        try:
            while True:
                readable, _, _ = select.select(sockets, [], [], 8)
                if not readable:
                    return
                for source in readable:
                    data = source.recv(65536)
                    if not data:
                        return
                    (upstream if source is self.connection else self.connection).sendall(data)
        finally:
            upstream.close()

    def do_GET(self):
        with self.server.lock:
            self.server.requests.append(self.path)
        payload = self.server.marker.encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, fmt, *args):
        pass


class Proxy:
    def __init__(self, name, marker, doh_port, probe_port):
        self.name = name
        self.connects = []
        self.requests = []
        self.lock = threading.Lock()
        self.server = QuietHTTPServer(("127.0.0.1", 0), ProxyHandler)
        self.server.connects = self.connects
        self.server.requests = self.requests
        self.server.lock = self.lock
        self.server.marker = marker
        self.server.doh_port = doh_port
        self.server.probe_port = probe_port
        self.port = self.server.server_port
        self.closed = False
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        if self.closed:
            return
        self.closed = True
        self.server.shutdown()
        self.server.server_close()


class ProbeHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def respond(self):
        time.sleep(0.010)
        self.send_response(204)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_HEAD(self):
        self.respond()

    def do_GET(self):
        self.respond()

    def log_message(self, fmt, *args):
        pass


class ProbeHTTPS:
    def __init__(self, certificate, key):
        self.server = QuietHTTPServer(("127.0.0.1", 0), ProbeHandler)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certificate, key)
        self.server.socket = context.wrap_socket(self.server.socket, server_side=True)
        self.port = self.server.server_port
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class SubscriptionHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_GET(self):
        if self.path != "/subscription":
            self.send_error(404)
            return
        with self.server.lock:
            self.server.requests += 1
        payload = json.dumps({"proxies": self.server.proxies}).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def do_CONNECT(self):
        self.send_error(405)

    def log_message(self, fmt, *args):
        pass


class Subscription:
    def __init__(self, proxies):
        self.requests = 0
        self.lock = threading.Lock()
        self.server = QuietHTTPServer(("127.0.0.1", 0), SubscriptionHandler)
        self.server.proxies = proxies
        self.server.requests = 0
        self.server.lock = self.lock
        self.port = self.server.server_port
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def count(self):
        return self.server.requests

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class MutableSubscriptionHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_GET(self):
        with self.server.lock:
            self.server.requests += 1
            failed = self.server.failed
            proxies = list(self.server.proxies)
        if failed:
            self.send_response(503)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        payload = json.dumps({"proxies": proxies}, ensure_ascii=False).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, fmt, *args):
        pass


class MutableSubscription:
    def __init__(self, proxies):
        self.requests = 0
        self.failed = False
        self.proxies = proxies
        self.lock = threading.Lock()
        self.server = QuietHTTPServer(("127.0.0.1", 0), MutableSubscriptionHandler)
        self.server.proxies = proxies
        self.server.requests = 0
        self.server.failed = False
        self.server.lock = self.lock
        self.port = self.server.server_port
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    @property
    def url(self):
        return f"http://127.0.0.1:{self.port}/subscription"

    def set(self, proxies=None, failed=None):
        with self.lock:
            if proxies is not None:
                self.proxies = proxies
                self.server.proxies = list(proxies)
            if failed is not None:
                self.failed = failed
                self.server.failed = failed

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class Client:
    def __init__(self, name, peer, address, address6):
        self.name = name
        self.peer = peer
        self.address = address
        self.address6 = address6
        self.mac = ""
        self.process = subprocess.Popen(["unshare", "--net", "--", "sleep", "600"])
        device = Path(f"/proc/{self.process.pid}/ns/net")
        initial = Path("/proc/self/ns/net").readlink()
        for _ in range(60):
            if device.readlink() != initial:
                break
            time.sleep(0.05)
        self.ns = ["nsenter", "-t", str(self.process.pid), "-n", "--"]

    def configure(self):
        run("ip", "link", "set", self.peer, "netns", str(self.process.pid))
        run(*self.ns, "ip", "link", "set", "lo", "up")
        run(*self.ns, "ip", "addr", "add", f"{self.address}/24", "dev", self.peer)
        run(*self.ns, "ip", "-6", "addr", "add", f"{self.address6}/64", "dev", self.peer)
        run(*self.ns, "ip", "link", "set", self.peer, "up")
        run(*self.ns, "ip", "route", "add", "default", "via", ROUTER_IP)
        run(*self.ns, "ip", "-6", "route", "add", "default", "via", ROUTER_IP6, "dev", self.peer)

    def close(self):
        self.process.terminate()
        self.process.wait(timeout=5)


class Service:
    def __init__(self, root, state, port, env):
        self.root = root
        self.state = state
        self.port = port
        self.expected_version = env.get("SIA_ROUTER_TEST_VERSION")
        self.state.mkdir(parents=True, exist_ok=True)
        self.log = open(self.state / "service.log", "wb")
        command = [
            os.environ["SIA_QEMU"],
            str(root / "usr/bin/sia"), "serve", "-platform", "openwrt",
            "-state", str(state), "-assets", str(root / "usr/lib/sia"),
            "-geo", str(root / "usr/lib/sia/geo"), "-port", str(port),
        ]
        self.process = subprocess.Popen(command, stdout=self.log, stderr=subprocess.STDOUT, env=env)
        self.token = self.wait_ready()

    def wait_ready(self):
        secret = self.state / "session.key"
        for _ in range(500):
            if self.process.poll() is not None:
                raise AssertionError((self.state / "service.log").read_text(errors="replace"))
            if secret.exists():
                token = secret.read_text().strip()
                try:
                    code, reply = self.request("/api/status", token=token)
                    if code == 200 and (self.expected_version is None or reply.get("version") == self.expected_version):
                        return token
                except OSError:
                    pass
            time.sleep(0.05)
        raise AssertionError("SIA service did not become ready")

    def request(self, path, token="", payload=None):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=75)
        try:
            headers = {"Authorization": "Bearer " + token}
            if payload is not None:
                headers["Content-Type"] = "application/json"
                headers["X-SIA-Request"] = "1"
            conn.request("POST" if payload is not None else "GET", path,
                         None if payload is None else json.dumps(payload), headers)
            reply = conn.getresponse()
            return reply.status, json.loads(reply.read())
        finally:
            conn.close()

    def status(self):
        code, reply = self.request("/api/status", token=self.token)
        assert code == 200, (code, reply)
        return reply

    def assert_log(self, expected):
        logs = self.status().get("logs")
        assert isinstance(logs, list), logs
        assert expected in "\n".join(logs), logs

    def change_raw(self, action, **kwargs):
        return self.request("/api/change", token=self.token, payload={"action": action, **kwargs})

    def change(self, action, **kwargs):
        code, reply = self.change_raw(action, **kwargs)
        assert code == 200, (action, code, reply)
        return reply

    def close(self):
        if self.process.poll() is None:
            self.process.terminate()
            try:
                self.process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=5)
        self.log.close()


def setup_network():
    run("ip", "link", "set", "lo", "up")
    run("ip", "link", "add", "br-lan", "type", "bridge")
    run("ip", "addr", "add", f"{ROUTER_IP}/24", "dev", "br-lan")
    run("ip", "-6", "addr", "add", f"{ROUTER_IP6}/64", "dev", "br-lan")
    run("ip", "link", "set", "br-lan", "up")
    managed = Client("managed", "sia-client", MANAGED_IP, MANAGED_IP6)
    run("ip", "link", "add", "sia-lan", "type", "veth", "peer", "sia-client")
    managed.configure()
    run("ip", "link", "set", "sia-lan", "master", "br-lan")
    run("ip", "link", "set", "sia-lan", "up")
    managed.mac = interface_mac(managed, "sia-client")

    other = Client("other", "sia-other", OTHER_IP, OTHER_IP6)
    run("ip", "link", "add", "sia-lan-other", "type", "veth", "peer", "sia-other")
    other.configure()
    run("ip", "link", "set", "sia-lan-other", "master", "br-lan")
    run("ip", "link", "set", "sia-lan-other", "up")
    other.mac = interface_mac(other, "sia-other")
    run("ip", "-4", "neigh", "replace", MANAGED_IP, "lladdr", managed.mac,
        "nud", "reachable", "dev", "br-lan")
    run("ip", "link", "add", "sia-wan", "type", "dummy")
    run("ip", "link", "set", "sia-wan", "up")
    run("ip", "route", "add", "198.51.100.0/24", "dev", "sia-wan")
    return managed, other


def wait_client_network(client):
    for _ in range(80):
        reply = run(*client.ns, "ip", "-4", "addr", "show", client.peer, check=False)
        reply6 = run(*client.ns, "ip", "-6", "addr", "show", client.peer, check=False)
        route = run(*client.ns, "ip", "route", "show", check=False)
        route6 = run(*client.ns, "ip", "-6", "route", "show", check=False)
        if (client.address in reply.stdout and client.address6 in reply6.stdout
                and "default via" in route.stdout and "default via" in route6.stdout):
            return
        time.sleep(0.05)
    raise AssertionError(f"{client.name} network not ready")


def query_client(client, transport, destination, port, name, qtype=1, timeout=8, ok=True):
    reply = run(
        *client.ns, "python3", os.environ["SIA_CLIENT_QUERY"],
        transport, destination, str(port), name, str(qtype), str(timeout),
        timeout=timeout + 5, check=False,
    )
    if not ok:
        assert reply.returncode != 0, reply.stdout
        return None
    assert reply.returncode == 0, (reply.stdout, reply.stderr)
    return json.loads(reply.stdout)


def expect_dns(client, transport, destination, name, expected, qtype=1, port=53):
    reply = query_client(client, transport, destination, port, name, qtype=qtype)
    values = reply["ips"] if qtype == 1 else reply["names"]
    assert reply["rcode"] == 0 and expected in values, (transport, destination, name, reply)
    return reply


def expect_failure(client, transport, destination, port):
    return query_client(client, transport, destination, port, "sia.test", timeout=1.5, ok=False)


def nft_rules():
    return run("nft", "list", "table", "inet", "sia_router", check=False)


def assert_nft(device_mac, unselected_mac):
    reply = nft_rules()
    assert reply.returncode == 0, reply.stderr
    rules = reply.stdout
    source = f'iifname "br-lan" ip saddr {MANAGED_IP}'
    assert "set managed_dns_macs {" in rules, rules
    assert "type ether_addr" in rules and "flags dynamic,timeout" in rules, rules
    assert "timeout 1h" in rules and "size 128" in rules, rules
    assert f"elements = {{ {device_mac}" in rules, rules
    assert unselected_mac not in rules, rules
    learn = f"{source} update @managed_dns_macs {{ ether saddr timeout 1h }}"
    assert learn in rules and "priority mangle - 2" in rules, rules
    dns6 = (f'iifname "br-lan" ether saddr @managed_dns_macs meta nfproto ipv6 '
            "meta l4proto { tcp, udp } th dport 53 redirect to :17686")
    dns4 = f"{source} meta nfproto ipv4 meta l4proto {{ tcp, udp }} th dport 53 redirect to :17686"
    tcp = f"{source} fib daddr type != local"
    assert dns6 in rules, rules
    assert dns4 in rules, rules
    assert tcp in rules, rules
    assert rules.index(dns6) < rules.index(tcp) and rules.index(dns4) < rules.index(tcp), rules
    guard4 = f"{source} meta nfproto ipv4 meta l4proto {{ tcp, udp }} th dport 17686 ct status dnat accept"
    guard6 = (f'iifname "br-lan" ether saddr @managed_dns_macs meta nfproto ipv6 '
              "meta l4proto { tcp, udp } th dport 17686 ct status dnat accept")
    assert guard4 in rules and guard6 in rules, rules
    assert f"{source} meta nfproto ipv4 tcp dport 17687 ct status dnat accept" in rules, rules
    assert "th dport { 17686, 17687 } drop" in rules, rules
    assert OTHER_IP not in rules, rules
    return rules


def assert_nft_all():
    reply = nft_rules()
    assert reply.returncode == 0, reply.stderr
    rules = reply.stdout
    source = 'iifname "br-lan" '
    assert "ip saddr" not in rules and "managed_dns_macs" not in rules, rules
    dns4 = source + "meta nfproto ipv4 meta l4proto { tcp, udp } th dport 53 redirect to :17686"
    dns6 = source + "meta nfproto ipv6 meta l4proto { tcp, udp } th dport 53 redirect to :17686"
    # nft can omit the redundant IPv4 qualifier before an IPv4 payload match.
    tcp_prefix = source + "fib daddr type != local "
    tcp = [line.strip() for line in rules.splitlines() if line.strip().startswith(tcp_prefix)]
    assert len(tcp) == 1 and "ip daddr != {" in tcp[0], rules
    assert tcp[0].endswith("meta l4proto tcp redirect to :17687"), rules
    assert dns4 in rules and dns6 in rules, rules
    assert rules.index(dns4) < rules.index(tcp[0]) and rules.index(dns6) < rules.index(tcp[0]), rules
    guard4 = source + "meta nfproto ipv4 meta l4proto { tcp, udp } th dport 17686 ct status dnat accept"
    guard6 = source + "meta nfproto ipv6 meta l4proto { tcp, udp } th dport 17686 ct status dnat accept"
    assert guard4 in rules and guard6 in rules, rules
    assert any(f"{source}meta nfproto ipv4 {match} 17687 ct status dnat accept" in rules
               for match in ("tcp dport", "meta l4proto tcp th dport")), rules
    assert "th dport { 17686, 17687 } drop" in rules, rules
    return rules


def assert_no_nft():
    reply = run("nft", "list", "ruleset")
    assert "table inet sia_router" not in reply.stdout, reply.stdout


def verify_inert_passwall2(service, managed, other):
    service.change("engine", engine="mihomo")
    service.change("mode", mode="rule")
    run_nft(INERT_PASSWALL2)
    try:
        entries = json.loads(run("nft", "-t", "-j", "list", "ruleset").stdout)["nftables"]
        tables, sets, rules = [], [], []
        for entry in entries:
            kind, item = next(iter(entry.items()))
            if kind == "table":
                tables.append(item)
            elif kind == "set":
                sets.append(item)
            elif kind == "rule":
                rules.append(item)
        assert any(item.get("family") == "inet" and item.get("name") == "passwall2"
                   for item in tables), tables
        assert any(item.get("table") == "passwall2" and item.get("name") == "psw2_cache"
                   for item in sets), sets
        assert not [item for item in rules if item.get("table") == "passwall2"], rules

        code, reply = service.change_raw("start")
        assert code == 200, (code, reply)
        assert_nft(managed.mac, other.mac)
        expect_dns(managed, "udp", ROUTER_IP, "host.home.arpa", LOCAL_PRIVATE)
        expect_dns(managed, "tcp", ROUTER_IP, "host.home.arpa", LOCAL_PRIVATE)
        expect_dns(managed, "udp", ROUTER_IP6, "host.home.arpa", LOCAL_PRIVATE)
        expect_dns(managed, "tcp", ROUTER_IP6, "host.home.arpa", LOCAL_PRIVATE)
        service.change("stop")
        assert_no_nft()

        run_nft(
            "add chain inet passwall2 PSW2_VPS\n"
            "add rule inet passwall2 forward jump PSW2_VPS\n"
        )
        code, reply = service.change_raw("start")
        assert code == 400 and "检测到其他路由代理规则" in reply.get("error", ""), (code, reply)
        service.assert_log(
            "操作失败 · 启动代理 · 检测到其他路由代理规则。请停用其透明代理后重试"
        )
        assert_no_nft()
        print("PASS inert passwall2 table allows LAN dual-stack DNS; real PSW2 jump rejects",
              flush=True)
    finally:
        run_nft("delete table inet passwall2\n", check=False)


def check_config(state, engine, mode):
    path = state / f"engine-{engine}.conf"
    raw = path.read_text()
    if engine == "mihomo":
        cfg = yaml.safe_load(raw)
        dns = cfg["dns"]
        assert dns["enable"] is True
        assert dns["listen"] == "[::]:17686", dns
        assert dns["proxy-server-nameserver"] == ["system://"], dns
        assert str(cfg["listeners"][0]["port"]) == "17687"
        if mode == "direct":
            assert dns["nameserver"] == ["system://"], dns
        else:
            assert dns["nameserver"] == ["https://1.1.1.1/dns-query#节点选择"], dns
            policy = dns["nameserver-policy"]
            for name in ("+.lan", "+.local", "+.home.arpa", "+.in-addr.arpa", "+.ip6.arpa"):
                assert policy[name] == "system://", policy
            if mode == "rule":
                assert policy["rule-set:sia-cn-domain"] == "system://", policy
            else:
                assert "rule-set:sia-cn-domain" not in policy, policy
        return

    cfg = json.loads(raw)
    dns = cfg["dns"]
    inbound = next(item for item in cfg["inbounds"] if item.get("tag") == "sia-dns")
    assert inbound["listen"] == "::" and inbound["listen_port"] == 17686, inbound
    assert inbound["network"] == ["tcp", "udp"], inbound
    assert any(item.get("inbound") == ["sia-dns"] and item.get("action") == "hijack-dns"
               for item in cfg["route"]["rules"]), cfg["route"]["rules"]
    route_rules = cfg["route"]["rules"]
    overrides = [item for item in route_rules if item.get("action") == "route-options"]
    expected_overrides = GOOGLE_HOST_OVERRIDES if mode != "direct" else []
    assert len(overrides) == len(expected_overrides), route_rules
    for item, host in zip(overrides, expected_overrides):
        assert item == {
            "inbound": ["sia-redirect"],
            "network": ["tcp"],
            "protocol": ["tls"],
            "port": [443],
            "domain": [host],
            "action": "route-options",
            "override_address": host,
        }, item
    assert cfg["route"]["final"] == ("DIRECT" if mode == "direct" else "节点选择")
    assert not any("fakeip" in json.dumps(item).lower() for item in route_rules)
    rules = dns["rules"]
    assert rules[0] == {
        "domain": ["localhost"],
        "action": "route",
        "server": "sia-local",
    }, rules
    private = next(item for item in rules if "domain_suffix" in item)
    assert private["server"] == "sia-local" and "home.arpa" in private["domain_suffix"], private
    remote = [item for item in dns["servers"] if item.get("tag") == "sia-remote"]
    if mode == "direct":
        assert not remote and dns["final"] == "sia-local", dns
    else:
        assert len(remote) == 1, dns
        assert remote[0]["detour"] == "节点选择" and remote[0]["server"] == "1.1.1.1", remote[0]
        assert remote[0]["tls"]["enabled"] is True and remote[0]["tls"].get("insecure", False) is False
        assert dns["final"] == "sia-remote", dns
        has_cn = any(item.get("rule_set") == ["sia-cn-domain"] for item in rules)
        assert has_cn is (mode == "rule"), rules


def profile_digest(state):
    return hashlib.sha256((state / "profile.json").read_bytes()).hexdigest()


def configure(service, subscription_url):
    status = service.change("subscription", url=subscription_url)
    by_name = {item["name"]: item["id"] for item in status["nodes"]}
    service.change("select", group="节点选择", id=by_name["主节点"])
    service.change("select", group="AI 服务", id=by_name["AI 节点"])
    service.change("lan", enabled=True, clients=MANAGED_IP, lan_scope="specific")
    status = service.status()
    assert status["selected"]["节点选择"] == by_name["主节点"]
    assert status["selected"]["AI 服务"] == by_name["AI 节点"]
    assert status["lan_scope"] == "specific" and status["clients"] == MANAGED_IP
    return status, by_name


def wait_subscription(service):
    for _ in range(120):
        status = service.status()
        task = status.get("subscription_task")
        if task and not task.get("running"):
            return status, task
        time.sleep(0.1)
    raise AssertionError("subscription task did not finish")


def verify_multi_source_subscriptions(root, env):
    shared = {"type": "http", "name": "共享 A", "server": "127.0.0.1", "port": 18081}
    only_a = {"type": "http", "name": "仅 A", "server": "127.0.0.1", "port": 18082}
    new_a = {"type": "http", "name": "新 A", "server": "127.0.0.1", "port": 18093}
    shared_b = {"type": "http", "name": "共享 B", "server": "127.0.0.1", "port": 18081}
    only_b = {"type": "http", "name": "仅 B", "server": "127.0.0.1", "port": 18083}
    edited_a = {"type": "http", "name": "编辑 A", "server": "127.0.0.1", "port": 18094}
    refreshed_a = {"type": "http", "name": "刷新 A", "server": "127.0.0.1", "port": 18095}
    source_a = MutableSubscription([shared, only_a])
    source_b = MutableSubscription([shared_b, only_b])
    source_c = MutableSubscription([edited_a])
    state = root / "multi-source-state"
    state.mkdir()
    service = Service(root, state, free_port(), env)
    try:
        service.change("engine", engine="sing-box")
        service.change("mode", mode="global")
        service.change("lan", enabled=True, clients=MANAGED_IP, lan_scope="all")
        service.change("subscription-add", name="线路 A", url=source_a.url + "?token=source-a-secret")
        wait_subscription(service)
        service.change("subscription-add", name="线路 B", url=source_b.url + "?token=source-b-secret")
        status, task = wait_subscription(service)
        assert task["succeeded"] == 1 and task["failed"] == 0, task
        assert len(status["subscription_sources"]) == 2, status["subscription_sources"]
        assert [node["name"] for node in status["nodes"]] == ["共享 A", "仅 A", "仅 B"], status["nodes"]
        source_a_view, source_b_view = status["subscription_sources"]
        source_a_id, source_b_id = source_a_view["id"], source_b_view["id"]
        old_a_updated = source_a_view["updated"]
        old_b_updated = source_b_view["updated"]
        old_b_ids = {
            node["id"] for node in status["nodes"] if node["name"] in {"共享 A", "仅 B"}
        }

        code, reply = service.change_raw(
            "subscription-add", name="重复线路",
            url=source_a.url + "?token=source-a-secret",
        )
        assert code == 400 and "已存在" in reply.get("error", ""), (code, reply)

        service.change(
            "subscription-edit", id=source_a_id, name="线路 A 编辑",
            url=source_c.url + "?token=source-c-secret",
        )
        status, task = wait_subscription(service)
        assert task["action"] == "replace" and task["succeeded"] == 1 and task["failed"] == 0, task
        assert [node["name"] for node in status["nodes"]] == ["编辑 A", "共享 B", "仅 B"], status["nodes"]
        source_a_view, source_b_view = status["subscription_sources"]
        edited_updated = source_a_view["updated"]
        assert source_a_view["count"] == 1 and not source_a_view["failed"], source_a_view
        assert source_b_view["count"] == 2 and source_b_view["updated"] == old_b_updated, source_b_view

        source_c.set([refreshed_a])
        time.sleep(1.1)
        service.change("subscription-update", id=source_a_id)
        status, task = wait_subscription(service)
        assert task["action"] == "update" and task["succeeded"] == 1 and task["failed"] == 0, task
        assert [node["name"] for node in status["nodes"]] == ["刷新 A", "共享 B", "仅 B"], status["nodes"]
        source_a_view, source_b_view = status["subscription_sources"]
        refreshed_updated = source_a_view["updated"]
        assert refreshed_updated != edited_updated and source_a_view["count"] == 1, source_a_view
        assert source_b_view["updated"] == old_b_updated, source_b_view

        code, reply = service.change_raw(
            "subscription-edit", id=source_b_id, name="重复编辑",
            url=source_c.url + "?token=source-c-secret",
        )
        assert code == 400 and "已存在" in reply.get("error", ""), (code, reply)

        source_c.set(failed=True)
        service.change(
            "subscription-edit", id=source_a_id, name="不应保存",
            url=source_c.url + "?token=source-c-failed-secret",
        )
        status, task = wait_subscription(service)
        assert task["action"] == "replace" and task["succeeded"] == 0 and task["failed"] == 1, task
        assert [node["name"] for node in status["nodes"]] == ["刷新 A", "共享 B", "仅 B"], status["nodes"]
        source_a_view, source_b_view = status["subscription_sources"]
        assert source_a_view["updated"] == refreshed_updated and source_a_view["failed"], source_a_view
        assert source_b_view["updated"] == old_b_updated, source_b_view

        source_c.set(failed=False)
        service.change(
            "subscription-edit", id=source_a_id, name="线路 A",
            url=source_a.url + "?token=source-a-secret",
        )
        status, task = wait_subscription(service)
        assert task["succeeded"] == 1 and task["failed"] == 0, task
        assert [node["name"] for node in status["nodes"]] == ["共享 A", "仅 A", "仅 B"], status["nodes"]

        source_a.set([new_a])
        source_b.set(failed=True)
        time.sleep(1.1)
        service.change("subscription-update-all")
        status, task = wait_subscription(service)
        assert task["succeeded"] == 1 and task["failed"] == 1, task
        assert "1 条订阅更新失败" in task["error"], task
        assert [node["name"] for node in status["nodes"]] == ["新 A", "共享 B", "仅 B"], status["nodes"]
        source_a_view, source_b_view = status["subscription_sources"]
        assert source_a_view["count"] == 1 and not source_a_view["failed"], source_a_view
        assert source_a_view["updated"] != old_a_updated, (source_a_view, old_a_updated)
        assert source_b_view["count"] == 2 and source_b_view["failed"], source_b_view
        assert source_b_view["updated"] == old_b_updated, source_b_view
        remaining_b_ids = {node["id"] for node in status["nodes"] if node["name"] == "仅 B"}
        assert remaining_b_ids <= old_b_ids, (old_b_ids, status["nodes"])
        assert status["engine"] == "sing-box" and status["mode"] == "global", status
        assert status["lan"] is True and status["lan_scope"] == "all", status

        serialized = json.dumps(status, ensure_ascii=False)
        for secret in (
            "source-a-secret", "source-b-secret", "source-c-secret",
            "source-c-failed-secret", "/subscription", "token=",
        ):
            assert secret not in serialized, secret
            assert all(secret not in line for line in status["logs"]), secret

        status = service.change("subscription-delete", id=source_b_id)
        assert len(status["subscription_sources"]) == 1, status
        assert [node["name"] for node in status["nodes"]] == ["新 A"], status["nodes"]
        print(
            "PASS two local HTTP subscriptions replace and refresh saved links, reject duplicates, "
            "preserve failed sources, and remove only deleted-source nodes",
            flush=True,
        )
    finally:
        service.close()
        source_a.close()
        source_b.close()
        source_c.close()


def assert_localhost_hosts():
    entries = set()
    for line in Path("/etc/hosts").read_text().splitlines():
        fields = line.split("#", 1)[0].split()
        if "localhost" in fields[1:]:
            entries.add(fields[0])
    assert {"127.0.0.1", "::1"} <= entries, (entries, Path("/etc/hosts").read_text())


def verify_localhost_cold_upstream_unavailable(service, managed, main_proxy, doh):
    assert_localhost_hosts()
    doh.set_available(False)
    doh.clear_queries()
    with main_proxy.lock:
        main_proxy.connects.clear()
    service.change("engine", engine="sing-box")
    service.change("mode", mode="global")
    service.change("lan", enabled=True, clients=MANAGED_IP, lan_scope="specific")
    service.change("stop")
    try:
        service.change("start")
        service.assert_log("核心就绪 · sing-box")
        expect_dns(managed, "udp", ROUTER_IP, "localhost", "127.0.0.1")
        with doh.lock:
            remote_queries = list(doh.queries)
        assert not any(name.lower().rstrip(".") == "localhost" for name, _ in remote_queries), remote_queries
        assert "1.1.1.1:443" not in main_proxy.connects, main_proxy.connects
        print("PASS sing-box cold start with unavailable DoH keeps localhost local", flush=True)
    finally:
        service.change("stop")
        doh.set_available(True)


def verify_engine(service, managed, other, ai_proxy, main_proxy, state, engine, mode):
    service.change("engine", engine=engine)
    service.change("mode", mode=mode)
    service.change("start")
    rules = assert_nft(managed.mac, other.mac)
    service.assert_log(
        "OpenWrt 转发规则已应用 · 指定 IP · 接口 br-lan · IPv4 TCP（192.168.77.2）"
        " · DNS IPv4/IPv6 TCP/UDP"
    )
    check_config(state, engine, mode)

    mac = managed.mac
    run("nft", "flush", "set", "inet", "sia_router", "managed_dns_macs")
    assert mac not in nft_rules().stdout
    expect_dns(managed, "udp", ROUTER_IP, "host.lan", LOCAL_PRIVATE)
    learned = nft_rules().stdout
    assert mac.lower() in learned.lower() and "timeout 1h" in learned, (mac, learned)

    if mode == "rule":
        expect_dns(managed, "udp", f"198.51.100.53", "www.google.com", REMOTE_FOREIGN)
        expect_dns(managed, "tcp", ROUTER_IP, "chatgpt.com", REMOTE_CHATGPT)
        expect_dns(managed, "udp", ROUTER_IP6, "www.google.com", REMOTE_FOREIGN)
        expect_dns(managed, "tcp", ROUTER_IP6, "chatgpt.com", REMOTE_CHATGPT)
        expect_dns(managed, "udp", ROUTER_IP, "fixture.cn", LOCAL_CN)
        expect_dns(managed, "tcp", ROUTER_IP6, "fixture.cn", LOCAL_CN)
        expect_dns(managed, "tcp", f"1.1.1.1", "host.home.arpa", LOCAL_PRIVATE)
        expect_dns(managed, "udp", ROUTER_IP, "20.2.0.192.in-addr.arpa", LOCAL_REVERSE, qtype=12)
        assert "1.1.1.1:443" in main_proxy.connects, main_proxy.connects
        plain = run(
            "curl", "-fsS", "--noproxy", "", "-x", "http://127.0.0.1:17689", "--max-time", "8",
            "http://api.openai.com/probe", check=False,
        )
        assert plain.returncode == 0 and plain.stdout == "fixture-ai", (
            plain.stdout, plain.stderr, ai_proxy.requests, ai_proxy.connects,
            main_proxy.requests, main_proxy.connects,
        )
        assert any("api.openai.com" in request for request in ai_proxy.requests + ai_proxy.connects), (
            ai_proxy.requests, ai_proxy.connects
        )
        expect_failure(managed, "tcp", ROUTER_IP, 17686)
        expect_failure(managed, "udp", ROUTER_IP, 17686)
        expect_failure(other, "tcp", ROUTER_IP, 17686)
        expect_failure(other, "udp", ROUTER_IP, 17686)
        expect_failure(managed, "tcp", ROUTER_IP6, 17686)
        expect_failure(managed, "udp", ROUTER_IP6, 17686)
        expect_failure(other, "tcp", ROUTER_IP6, 53)
        expect_failure(other, "udp", ROUTER_IP6, 53)
        expect_failure(managed, "tcp", "127.0.0.1", 17686)
    elif mode == "global":
        expect_dns(managed, "udp", ROUTER_IP, "fixture.cn", REMOTE_FOREIGN)
        expect_dns(managed, "tcp", ROUTER_IP6, "fixture.cn", REMOTE_FOREIGN)
        expect_dns(managed, "tcp", ROUTER_IP, "host.home.arpa", LOCAL_PRIVATE)
        expect_dns(managed, "udp", ROUTER_IP6, "host.home.arpa", LOCAL_PRIVATE)
        assert "1.1.1.1:443" in main_proxy.connects, main_proxy.connects
    else:
        expect_dns(managed, "udp", ROUTER_IP, "www.google.com", LOCAL_DIRECT)
        expect_dns(managed, "tcp", ROUTER_IP6, "www.google.com", LOCAL_DIRECT)
        expect_dns(managed, "tcp", ROUTER_IP, "host.home.arpa", LOCAL_PRIVATE)
        expect_dns(managed, "udp", ROUTER_IP6, "host.home.arpa", LOCAL_PRIVATE)
    service.change("stop")
    assert_no_nft()
    print(f"PASS {engine} {mode}: IPv4/IPv6 TCP/UDP DNS, MAC learning, guard, cleanup", flush=True)

    all_status = service.change("lan", enabled=True, clients=MANAGED_IP, lan_scope="all")
    assert all_status["lan_scope"] == "all" and all_status["clients"] == MANAGED_IP, all_status
    service.change("start")
    assert_nft_all()
    service.assert_log(
        "OpenWrt 转发规则已应用 · 所有设备 · 接口 br-lan · IPv4 TCP"
        " · DNS IPv4/IPv6 TCP/UDP"
    )
    expect_dns(other, "udp", ROUTER_IP, "host.home.arpa", LOCAL_PRIVATE)
    expect_dns(other, "tcp", ROUTER_IP, "host.home.arpa", LOCAL_PRIVATE)
    expect_dns(other, "udp", ROUTER_IP6, "host.home.arpa", LOCAL_PRIVATE)
    expect_dns(other, "tcp", ROUTER_IP6, "host.home.arpa", LOCAL_PRIVATE)
    service.change("stop")
    assert_no_nft()
    service.change("lan", enabled=True, clients=MANAGED_IP, lan_scope="specific")
    print(f"PASS {engine} {mode}: all-LAN IPv4 TCP and IPv4/IPv6 DNS, saved IP list preserved",
          flush=True)
    return rules


def verify_collision(service):
    service.change("engine", engine="mihomo")
    service.change("mode", mode="rule")
    tcp = socket.socket()
    tcp.bind(("0.0.0.0", 17686))
    tcp.listen()
    try:
        code, reply = service.change_raw("start")
        assert code == 400 and "DNS 端口 17686" in reply.get("error", ""), (code, reply)
        assert_no_nft()
    finally:
        tcp.close()
    udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    udp.bind(("0.0.0.0", 17686))
    try:
        code, reply = service.change_raw("start")
        assert code == 400 and "DNS 端口 17686" in reply.get("error", ""), (code, reply)
        assert_no_nft()
    finally:
        udp.close()
    tcp6 = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
    tcp6.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    tcp6.bind(("::", 17686))
    tcp6.listen()
    try:
        code, reply = service.change_raw("start")
        assert code == 400 and "DNS 端口 17686" in reply.get("error", ""), (code, reply)
        assert_no_nft()
    finally:
        tcp6.close()
    udp6 = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
    udp6.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    udp6.bind(("::", 17686))
    try:
        code, reply = service.change_raw("start")
        assert code == 400 and "DNS 端口 17686" in reply.get("error", ""), (code, reply)
        assert_no_nft()
    finally:
        udp6.close()
    print("PASS IPv4/IPv6 TCP and UDP port collisions leave no nft table", flush=True)


def verify_migration(root, env, state, subscription, expected, managed, other, engine):
    migrated = root / "migration-state"
    migrated.mkdir()
    shutil.copy2(state / "profile.json", migrated / "profile.json")
    shutil.copy2(state / "rules.local.json", migrated / "rules.local.json")
    profile_path = migrated / "profile.json"
    profile = json.loads(profile_path.read_text(encoding="utf-8"))
    profile.pop("lan_scope", None)
    profile_path.write_text(json.dumps(profile, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    before = profile_digest(migrated)
    requests = subscription.count()
    service = Service(root, migrated, free_port(), env)
    try:
        status = service.status()
        assert status["nodes"] == expected["nodes"], status["nodes"]
        assert status["selected"] == expected["selected"], status["selected"]
        assert status["rules"] == expected["rules"], status["rules"]
        assert (status["lan"] is True and status["clients"] == MANAGED_IP
                and status["lan_scope"] == "specific")
        assert subscription.count() == requests
        service.change("start")
        assert_nft(managed.mac, other.mac)
        assert profile_digest(migrated) == before
        service.change("stop")
        assert_no_nft()
        print(f"PASS saved 0.1.3-compatible profile loads without rewrite or subscription fetch ({engine})",
              flush=True)
    finally:
        service.close()


def core_children(service):
    reply = run("pgrep", "-P", str(service.process.pid), check=False)
    if reply.returncode not in (0, 1):
        raise AssertionError(reply.stderr)
    return sorted(int(value) for value in reply.stdout.split())


def verify_auto_failover(service, by_name, main_proxy):
    main_id = by_name["主节点"]
    candidate_id = by_name["AI 节点"]
    service.change("mode", mode="global")
    service.change("lan", enabled=False)
    service.change("select", group="节点选择", id=main_id)
    status = service.change(
        "failover", enabled=True, scope="specific", node_ids=[candidate_id],
    )
    assert status["failover"] == {
        "enabled": True,
        "scope": "specific",
        "node_ids": [candidate_id],
        "candidate_count": 1,
    }, status["failover"]

    for index, engine in enumerate(("mihomo", "sing-box")):
        service.change("engine", engine=engine)
        service.change("select", group="节点选择", id=main_id)
        service.change("start")
        before = core_children(service)
        assert len(before) == 1, before
        if index == 0:
            main_proxy.close()
        switched = None
        for _ in range(200):
            switched = service.status()
            if switched.get("selected", {}).get("节点选择") == candidate_id:
                break
            time.sleep(0.1)
        assert switched.get("selected", {}).get("节点选择") == candidate_id, switched
        after = core_children(service)
        assert after == before, (before, after)
        service.assert_log("自动切换节点")
        print(
            f"PASS {engine} automatic failover uses selector PUT/GET without replacing PID {before[0]}",
            flush=True,
        )
        service.change("stop")

    service.change("failover", enabled=False, scope="specific", node_ids=[candidate_id])
    service.change("lan", enabled=True, clients=MANAGED_IP, lan_scope="specific")


def main():
    root = Path(os.environ["SIA_ROUTER_TEST_ROOT"])
    assets = root / "usr/lib/sia"
    qemu = os.environ["SIA_QEMU"]
    for name in ("mihomo", "sing-box"):
        binary = assets / f"{name}.arm64"
        if not binary.exists():
            source = assets / name
            source.rename(binary)
            source.write_text(f'#!/bin/sh\nexec "{qemu}" "{binary}" "$@"\n')
            source.chmod(0o755)

    fixture = root / "fixtures"
    fixture.mkdir()
    run(
        "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
        "-subj", "/CN=SIA OpenWrt DNS Test CA", "-keyout", str(fixture / "ca.key"),
        "-out", str(fixture / "ca.pem"),
    )
    run(
        "openssl", "req", "-newkey", "rsa:2048", "-nodes",
        "-subj", "/CN=cloudflare-dns.com", "-keyout", str(fixture / "server.key"),
        "-out", str(fixture / "server.csr"),
    )
    (fixture / "server.ext").write_text(
        "subjectAltName=DNS:cloudflare-dns.com,DNS:localhost,DNS:www.gstatic.com,IP:1.1.1.1,IP:127.0.0.1\n"
        "extendedKeyUsage=serverAuth\n"
    )
    run(
        "openssl", "x509", "-req", "-in", str(fixture / "server.csr"),
        "-CA", str(fixture / "ca.pem"), "-CAkey", str(fixture / "ca.key"),
        "-CAcreateserial", "-days", "1", "-extfile", str(fixture / "server.ext"),
        "-out", str(fixture / "server.pem"),
    )

    mock = root / "mock"
    mock.mkdir()
    ubus = mock / "ubus"
    ubus.write_text(
        '#!/bin/sh\n[ "$*" = "call network.interface.lan status" ] || exit 1\n'
        'printf \'%s\\n\' \'{"up":true,"l3_device":"br-lan"}\'\n'
    )
    ubus.chmod(0o755)
    client_query = root / "client_dns.py"
    client_query.write_text(
        "import json,socket,struct,sys\n"
        "def name(v):\n"
        " o=bytearray()\n"
        " for x in v.rstrip('.').split('.'):\n"
        "  b=x.encode(); o.append(len(b)); o.extend(b)\n"
        " o.append(0); return bytes(o)\n"
        "def run(tr,d,p,n,q,to):\n"
        " i=0x5349; m=i.to_bytes(2,'big')+struct.pack('!HHHHH',0x0100,1,0,0,0)+name(n)+struct.pack('!HH',q,1)\n"
        " fam=socket.AF_INET6 if ':' in d else socket.AF_INET; addr=(d,int(p),0,0) if fam==socket.AF_INET6 else (d,int(p))\n"
        " s=socket.socket(fam,socket.SOCK_DGRAM if tr=='udp' else socket.SOCK_STREAM); s.settimeout(float(to))\n"
        " try:\n"
        "  if tr=='udp': s.sendto(m,addr); r=s.recvfrom(4096)[0]\n"
        "  else:\n"
        "   s.connect(addr); s.sendall(len(m).to_bytes(2,'big')+m); h=s.recv(2); z=struct.unpack('!H',h)[0]; r=b''\n"
        "   while len(r)<z: r+=s.recv(z-len(r))\n"
        " finally: s.close()\n"
        " if r[:2]!=m[:2]: raise RuntimeError('DNS id mismatch')\n"
        " rc=r[3]&15; ip=[]; names=[]\n"
        " def skip(o):\n"
        "  while r[o]:\n"
        "   if r[o]&192==192: return o+2\n"
        "   o+=1+r[o]\n"
        "  return o+1\n"
        " qo=12; qe=skip(qo)+4; o=qe\n"
        " for _ in range(struct.unpack('!H',r[6:8])[0]):\n"
        "  o=skip(o); typ,cls,ttl,ln=struct.unpack('!HHIH',r[o:o+10]); o+=10; data=r[o:o+ln]; o+=ln\n"
        "  if typ==1 and ln==4: ip.append(socket.inet_ntoa(data))\n"
        "  if typ==12:\n"
        "   q=[]; x=0\n"
        "   while data[x]:\n"
        "    z=data[x]; q.append(data[x+1:x+1+z].decode()); x+=z+1\n"
        "   names.append('.'.join(q)+'.')\n"
        " print(json.dumps({'rcode':rc,'ips':ip,'names':names}))\n"
        "run(sys.argv[1],sys.argv[2],sys.argv[3],sys.argv[4],int(sys.argv[5]),sys.argv[6])\n"
    )
    os.environ["SIA_CLIENT_QUERY"] = str(client_query)
    os.environ["PATH"] = str(mock) + os.pathsep + os.environ["PATH"]
    os.environ["SSL_CERT_FILE"] = str(fixture / "ca.pem")
    os.environ["GODEBUG"] = "netdns=go"
    os.environ["SIA_FAILOVER_INTERVAL"] = "200ms"
    os.environ["SIA_FAILOVER_PROBE_URL"] = "https://www.gstatic.com/generate_204"

    managed, other = setup_network()
    wait_client_network(managed)
    wait_client_network(other)
    local_dns = LocalDNS()
    doh = DoHServer(str(fixture / "server.pem"), str(fixture / "server.key"))
    probe_https = ProbeHTTPS(str(fixture / "server.pem"), str(fixture / "server.key"))
    main_proxy = Proxy("main", "fixture-main", doh.port, probe_https.port)
    ai_proxy = Proxy("ai", "fixture-ai", doh.port, probe_https.port)
    subscription = Subscription([
        {"type": "http", "name": "AI 节点", "server": "ai.sia.lan", "port": ai_proxy.port},
        {"type": "http", "name": "主节点", "server": "main.sia.lan", "port": main_proxy.port},
    ])
    state = root / "state"
    local_rules = write_test_rules(state)
    service = Service(root, state, free_port(), os.environ.copy())
    try:
        verify_multi_source_subscriptions(root, os.environ.copy())
        status, _ = configure(service, f"http://127.0.0.1:{subscription.port}/subscription")
        assert status["rules"] == local_rules, status["rules"]
        snapshot = {
            "nodes": status["nodes"],
            "selected": status["selected"],
            "rules": status["rules"],
        }
        saved_profile = root / "fixtures/profile-013.json"
        shutil.copy2(state / "profile.json", saved_profile)
        verify_localhost_cold_upstream_unavailable(service, managed, main_proxy, doh)
        verify_inert_passwall2(service, managed, other)
        for engine in ("mihomo", "sing-box"):
            verify_engine(service, managed, other, ai_proxy, main_proxy, state, engine, "rule")
        for engine in ("mihomo", "sing-box"):
            verify_engine(service, managed, other, ai_proxy, main_proxy, state, engine, "global")
        for engine in ("mihomo", "sing-box"):
            verify_engine(service, managed, other, ai_proxy, main_proxy, state, engine, "direct")
        verify_collision(service)
        assert profile_digest(state) == hashlib.sha256(saved_profile.read_bytes()).hexdigest()
        verify_migration(root, os.environ.copy(), state, subscription, snapshot, managed, other, "mihomo")
        verify_auto_failover(service, {
            item["name"]: item["id"] for item in service.status()["nodes"]
        }, main_proxy)
        service.change("stop")
        assert_no_nft()
        print("PASS final cleanup and no SIA nft table", flush=True)
    finally:
        service.close()
        subscription.close()
        ai_proxy.close()
        main_proxy.close()
        probe_https.close()
        doh.close()
        local_dns.close()
        managed.close()
        other.close()


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(f"FAIL {error}", file=sys.stderr, flush=True)
        raise
