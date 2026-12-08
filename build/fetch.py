"""Fetch pinned SIA build inputs into the local cache."""
from concurrent.futures import ThreadPoolExecutor, as_completed
from hashlib import sha1, sha256
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
CACHE = ROOT / ".build" / "downloads"
CURL = shutil.which("curl.exe") or shutil.which("curl")
if not CURL:
    raise SystemExit("curl is required")
ASSETS = json.loads((ROOT / "build" / "assets.json").read_text(encoding="utf-8"))

def digest(file, expected):
    h = sha1() if len(expected) == 40 else sha256()
    with file.open("rb") as handle:
        for block in iter(lambda: handle.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()

def fetch(spec):
    dest = CACHE / spec["name"]
    expected = spec["digest"]
    if dest.is_file() and (not expected or digest(dest, expected) == expected):
        return dest.name, dest.stat().st_size
    temp = dest.with_suffix(dest.suffix + ".partial")
    subprocess.run([CURL, "-fLsS", "--connect-timeout", "12", "--max-time", "1250",
                    "--retry", "2", "-o", str(temp), spec["url"]], check=True)
    if expected and digest(temp, expected) != expected:
        raise ValueError(f"Digest mismatch for {dest.name}")
    os.replace(temp, dest)
    return dest.name, dest.stat().st_size

def main():
    CACHE.mkdir(parents=True, exist_ok=True)
    wanted = set(sys.argv[1:])
    sources = [item for item in ASSETS if not wanted or item["name"] in wanted]
    if wanted - {item["name"] for item in sources}:
        raise SystemExit("Unknown asset")
    failed = False
    with ThreadPoolExecutor(max_workers=6) as workers:
        pending = {workers.submit(fetch, item): item["name"] for item in sources}
        for task in as_completed(pending):
            try:
                name, size = task.result()
                print(f"ready {name} {size}", flush=True)
            except Exception as error:
                failed = True
                print(f"failed {pending[task]}: {error}", file=sys.stderr, flush=True)
    return int(failed)

if __name__ == "__main__":
    sys.exit(main())
