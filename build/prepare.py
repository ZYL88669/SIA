import gzip
import json
import shutil
import subprocess
import sys
import tarfile
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
CACHE = ROOT / ".build"
DOWNLOADS = CACHE / "downloads"


def extract_binary(name, container, output):
    target = CACHE / "cores" / f"{container}/{name}"
    target.parent.mkdir(parents=True, exist_ok=True)
    filename = DOWNLOADS / output
    if output.endswith(".zip"):
        with zipfile.ZipFile(filename) as archive:
            member = next(entry for entry in archive.namelist() if Path(entry).name == name or (name == "mihomo.exe" and entry.startswith("mihomo-") and entry.endswith(".exe")))
            with archive.open(member) as source, target.open("wb") as dest:
                shutil.copyfileobj(source, dest)
    elif output.endswith(".tar.gz"):
        with tarfile.open(filename) as archive:
            member = next(entry for entry in archive if entry.isfile() and Path(entry.name).name == name)
            with archive.extractfile(member) as source, target.open("wb") as dest:
                shutil.copyfileobj(source, dest)
    else:
        with gzip.open(filename) as source, target.open("wb") as dest:
            shutil.copyfileobj(source, dest)
    target.chmod(0o755)


def extract_reference(asset, folder):
    target = ROOT / "references" / folder
    if target.is_dir() and any(target.iterdir()):
        return
    with tarfile.open(DOWNLOADS / asset) as archive:
        for member in archive:
            parts = Path(member.name).parts[1:]
            if not parts or ".." in parts or not member.isfile():
                continue
            path = target.joinpath(*parts)
            path.parent.mkdir(parents=True, exist_ok=True)
            with archive.extractfile(member) as source, path.open("wb") as dest:
                shutil.copyfileobj(source, dest)


def build_geo():
    directory = CACHE / "geo"
    directory.mkdir(exist_ok=True)
    suffixes, domains, cidrs = [], [], []
    for entry in (DOWNLOADS / "cn-domains.list").read_text("utf-8").splitlines():
        if entry.startswith("+."):
            suffixes.append(entry[2:])
        elif entry and not entry.startswith("#"):
            domains.append(entry)
    for entry in (DOWNLOADS / "cn-ips.list").read_text("utf-8").splitlines():
        if entry and not entry.startswith("#"):
            cidrs.append(entry)
    platform = "windows-amd64" if sys.platform == "win32" else "linux-amd64"
    ext = ".exe" if sys.platform == "win32" else ""
    mihomo = CACHE / "cores" / platform / ("mihomo" + ext)
    sing = CACHE / "cores" / platform / ("sing-box" + ext)
    for name, kind, source in [
        ("cn-domains", "domain", "cn-domains.list"),
        ("cn-ips", "ipcidr", "cn-ips.list"),
    ]:
        subprocess.run([mihomo, "convert-ruleset", kind, "text", DOWNLOADS / source, directory / (name + ".mrs")], check=True)
    for name, groups in [
        ("cn-domains", [("DOMAIN-SUFFIX", "domain_suffix", suffixes), ("DOMAIN", "domain", domains)]),
        ("cn-ips", [("IP-CIDR", "ip_cidr", cidrs)]),
    ]:
        data = {"version": 3, "rules": [{field: items} for _, field, items in groups if items]}
        source = directory / (name + ".json")
        source.write_text(json.dumps(data, ensure_ascii=False), encoding="utf-8")
        subprocess.run([sing, "rule-set", "compile", "--output", directory / (name + ".srs"), source], check=True)
    print(f"CN fallback rules: {len(suffixes)} suffixes, {len(domains)} domains, {len(cidrs)} networks")


if __name__ == "__main__":
    for platform, mihomo, sing in [
        ("windows-amd64", "mihomo-win.zip", "sing-win.zip"),
        ("linux-amd64", "mihomo-x64.gz", "sing-x64.tar.gz"),
        ("linux-arm64", "mihomo-arm64.gz", "sing-arm64.tar.gz"),
        ("android-arm64", "mihomo-android.gz", "sing-android.tar.gz"),
        ("openwrt-arm64", "mihomo-arm64.gz", "sing-musl.tar.gz"),
    ]:
        extension = ".exe" if platform.startswith("windows") else ""
        extract_binary("mihomo" + extension, platform, mihomo)
        extract_binary("sing-box" + extension, platform, sing)
        if extension:
            extract_binary("libcronet.dll", platform, sing)
    extract_reference("passwall2-source.tar.gz", "passwall2")
    extract_reference("openclash-source.tar.gz", "openclash")
    extract_reference("mihomo-source.tar.gz", "mihomo")
    extract_reference("sing-box-source.tar.gz", "sing-box")
    build_geo()
