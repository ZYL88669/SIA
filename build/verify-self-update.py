"""Exercise the router upgrade transaction with isolated package and service fixtures."""

import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
PREVIOUS = "0.1.21"
NEXT = "0.1.22"

MOCK = """#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

root = Path(os.environ["SIA_TEST_ROOT"])
mode = os.environ["SIA_TEST_MODE"]
name = Path(sys.argv[0]).name
args = sys.argv[1:]
version_file = root / "version"
running_file = root / "running"
version = version_file.read_text()
if name == "apk":
    if "list" in args:
        print(f"sia-{version}-r1 aarch64_generic [installed]")
    elif "verify" in args:
        assert Path(args[-1]).is_file() and Path(args[-2]).is_file()
    elif "--simulate" in args:
        if mode == "unrelated":
            print("(1/2) Upgrading another-package (1 -> 2)")
        else:
            print("(1/1) Upgrading sia (0.1.21-r1 -> 0.1.22-r1)")
        print("1 error; 100 MiB in 100 packages")
        sys.exit(1)
    elif "add" in args:
        version_file.write_text("0.1.21" if args[-1].endswith("previous.apk") else "0.1.22")
        if mode == "rollback" and version_file.read_text() == "0.1.22":
            (root / "sia" / "profile.json").write_text("changed")
        print("1 error; 100 MiB in 100 packages")
        sys.exit(1)
    else:
        sys.exit(2)
elif name == "sia-version":
    print(version)
elif name == "sia-init":
    if args == ["stop"]:
        running_file.write_text("false")
    elif args == ["start"] and mode == "rollback" and version == "0.1.22":
        sys.exit(1)
elif name == "ubus":
    if "change" in args:
        running_file.write_text("true")
    print(json.dumps({"version": version, "running": running_file.read_text() == "true", "lan": True}))
elif name == "jsonfilter":
    value = json.load(sys.stdin)[args[-1][2:]]
    print(str(value).lower() if isinstance(value, bool) else value)
elif name == "nft":
    sys.exit(0 if running_file.read_text() == "true" else 1)
else:
    sys.exit(3)
"""


def run(mode, outcome, installed):
    with TemporaryDirectory(prefix="sia-self-update-") as temporary:
        directory = Path(temporary)
        state = directory / "sia"
        stage = state / "software-updates" / "update-42"
        stage.mkdir(parents=True)
        package = stage / f"SIA-{NEXT}-OpenWrt-NanoPi-R28S-aarch64_generic.apk"
        for path in (package, stage / "previous.apk", stage / "sia-release.pem.pub"):
            path.write_text("fixture", encoding="utf-8")
        (directory / "version").write_text(PREVIOUS, encoding="utf-8")
        (directory / "running").write_text("true", encoding="utf-8")
        (directory / "arch").write_text("aarch64_generic\n", encoding="utf-8")
        (directory / "installed").write_text("P:luci-app-emmc-tools\nf:sS\n\n", encoding="utf-8")
        (state / "profile.json").write_text('{"mode":"rule"}', encoding="utf-8")
        (state / "rules.local.json").write_text('{"rules":[]}', encoding="utf-8")

        binary = directory / "bin"
        binary.mkdir()
        for command in ("apk", "ubus", "jsonfilter", "nft", "sia-version", "sia-init"):
            path = binary / command
            path.write_text(MOCK, encoding="utf-8")
            path.chmod(0o700)
        source = (ROOT / "core" / "self_update_openwrt.sh").read_text(encoding="utf-8")
        for path, fixture in {
            "state=/etc/sia": f"state={state}",
            "/etc/apk/arch": str(directory / "arch"),
            "/lib/apk/db/installed": str(directory / "installed"),
            "/usr/bin/sia": str(binary / "sia-version"),
            "/etc/init.d/sia": str(binary / "sia-init"),
        }.items():
            source = source.replace(path, fixture)
        program = stage / "apply.sh"
        program.write_text(source, encoding="utf-8")
        result = state / "software-updates" / "result"
        env = dict(os.environ, SIA_TEST_ROOT=temporary, SIA_TEST_MODE=mode, PATH=f"{binary}:{os.environ['PATH']}")
        trace = subprocess.run(
            ["sh", str(program), str(stage), str(package), PREVIOUS, NEXT, str(result)],
            env=env, capture_output=True, text=True, timeout=20,
        )
        assert result.read_text().strip() == outcome, trace.stdout + trace.stderr
        assert (directory / "version").read_text() == installed
        assert (state / "profile.json").read_text() == '{"mode":"rule"}'
        assert (state / "rules.local.json").read_text() == '{"rules":[]}'
        assert (directory / "running").read_text() == "true"


if __name__ == "__main__":
    run("success", "UPDATED", NEXT)
    run("rollback", "ROLLED_BACK", PREVIOUS)
    run("unrelated", "FAILED", PREVIOUS)
    print("OpenWrt transaction fixtures passed: update, rollback, and refusal of unrelated changes")
