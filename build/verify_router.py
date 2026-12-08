"""Run only inside the fresh network namespace created by verify-router.sh."""

import json
import os
import subprocess
import time
from pathlib import Path

from verify import call, fixture, free_port, write_test_rules


def run(*args):
    reply = subprocess.run(args, text=True, capture_output=True)
    if reply.returncode:
        print(reply.stderr, end="", flush=True)
        reply.check_returncode()
    return reply.stdout


def check(root, user_net):
    bin_path = root / "usr/bin/sia"
    assets = root / "usr/lib/sia"
    options = ["-platform", "openwrt", "-state", str(root / "config"), "-assets", str(assets)]
    write_test_rules(root / "config")
    port = free_port()
    options += ["-port", str(port)]
    with fixture(b"fixture-main") as main, fixture(b"fixture-ai") as ai, fixture(b"other") as origin:
        origin.main_port, origin.ai_port = main.server_port, ai.server_port
        child = subprocess.Popen([str(bin_path), "serve", *options])
        try:
            secret = root / "config/session.key"
            for _ in range(75):
                if secret.is_file():
                    break
                time.sleep(0.1)
            token = secret.read_text().strip()

            def mutate(action, **kwargs):
                request = {"method": "change", "body": {"body": {"action": action, **kwargs}}}
                rpc = subprocess.run([str(bin_path), "rpc", *options], text=True, check=True,
                                     input=json.dumps(request), capture_output=True)
                reply = json.loads(rpc.stdout)
                assert "error" not in reply, (action, reply)
                return reply

            assert call(port, "/api/status")[0] == 401
            status = mutate("subscription", url=f"http://127.0.0.1:{origin.server_port}/subscription")
            mutate("select", group="AI 服务", id=status["nodes"][1]["id"])
            assert "sia_router" not in run("nft", "list", "ruleset")
            mutate("lan", enabled=True, clients="192.168.77.2")
            mutate("start")
            nft = run("nft", "list", "table", "inet", "sia_router")
            assert 'iifname "sia-lan" ip saddr 192.168.77.2' in nft, nft
            print("PASS OpenWrt nftables rebuild with absent table", flush=True)
            mutate("stop")
            assert "sia_router" not in run("nft", "list", "ruleset")
            run("nft", "add", "table", "inet", "sia_router")
            mutate("start")
            nft = run("nft", "list", "table", "inet", "sia_router")
            assert 'iifname "sia-lan" ip saddr 192.168.77.2' in nft, nft
            print("PASS OpenWrt nftables rebuild with existing table", flush=True)
            for engine in ("mihomo", "sing-box"):
                mutate("engine", engine=engine)
                nft = run("nft", "list", "table", "inet", "sia_router")
                assert 'iifname "sia-lan" ip saddr 192.168.77.2' in nft, nft
                assert "redirect to :17687" in nft and "ct status dnat accept" in nft, nft
                test = run(*user_net, "curl", "-fsS", "--noproxy", "*", "--max-time", "6",
                           "--resolve", "api.openai.com:80:198.51.100.42", "http://api.openai.com/probe")
                assert test == "fixture-ai", (engine, test)
                print(f"PASS OpenWrt RPC and IPv4 TCP nftables redirect, {engine}", flush=True)
            mutate("stop")
            assert "sia_router" not in run("nft", "list", "ruleset")
            print("PASS OpenWrt stop removes SIA nftables table", flush=True)
        finally:
            child.terminate()
            child.wait(timeout=8)


if __name__ == "__main__":
    root = Path(os.environ["SIA_ROUTER_TEST_ROOT"])
    lab = subprocess.Popen(["unshare", "--net", "--", "sleep", "180"])
    try:
        device = Path(f"/proc/{lab.pid}/ns/net")
        initial = Path("/proc/self/ns/net").readlink()
        for _ in range(40):
            if device.readlink() != initial:
                break
            time.sleep(0.05)
        ns = ["nsenter", "-t", str(lab.pid), "-n", "--"]
        run("ip", "link", "set", "sia-client", "netns", str(lab.pid))
        run(*ns, "ip", "addr", "add", "192.168.77.2/24", "dev", "sia-client")
        run(*ns, "ip", "link", "set", "sia-client", "up")
        run(*ns, "ip", "route", "add", "default", "via", "192.168.77.1")
        check(root, ns)
    finally:
        lab.terminate()
        lab.wait(timeout=5)
