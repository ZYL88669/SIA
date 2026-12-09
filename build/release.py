from __future__ import annotations

import argparse
import hashlib
import json
import re
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DIST = ROOT / "dist"
DOWNLOADS = ROOT / ".build/downloads"


def write_android_versions(package: Path, version: str) -> str:
    with zipfile.ZipFile(package) as archive:
        versions = json.loads(archive.read("assets/versions.json"))
    cores = versions["cores"]
    if versions["version"] != f"v{version}" or set(cores) != {"mihomo", "sing-box"} or any(
        re.fullmatch(r"v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}", tag) is None for tag in cores.values()
    ):
        raise SystemExit("Invalid core versions in the Android APK")
    with package.open("rb") as handle:
        versions["apk_sha256"] = hashlib.file_digest(handle, "sha256").hexdigest()
    filename = f"SIA-{version}-Android-versions.json"
    (DIST / filename).write_text(json.dumps(versions, indent=2) + "\n", encoding="utf-8")
    return filename


def write_source(output: Path, include_references: bool) -> None:
    directories = ("android", "build", "core", "docs", "packaging", "web")
    if include_references:
        directories += ("references/hev-socks5-tunnel",)
    with zipfile.ZipFile(output, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=6) as archive:
        for name in (".gitattributes", ".gitignore", "go.mod", "go.sum", "assets.go", "LICENSE", "README.md", "THIRD-PARTY.md"):
            archive.write(ROOT / name, "SIA/" + name)
        for directory in directories:
            for path in sorted((ROOT / directory).rglob("*")):
                relative = path.relative_to(ROOT)
                if not path.is_file() or path.is_symlink() or any(
                    part in (".git", ".build", "__pycache__", ".local-signing") for part in relative.parts
                ):
                    continue
                if path.name in ("profile.json", "session.key") or path.name.endswith(
                    (".local.json", ".pem", ".key", ".conf", ".log", ".pyc")
                ):
                    continue
                archive.write(path, str(Path("SIA") / relative).replace("\\", "/"))
        if include_references:
            for name in ("mihomo-source", "sing-box-source", "passwall2-source", "openclash-source"):
                filename = name + ".tar.gz"
                archive.write(DOWNLOADS / filename, "SIA/sources/" + filename)
            for filename in ("cn-domains.list", "cn-ips.list"):
                archive.write(DOWNLOADS / filename, "SIA/sources/" + filename)


def main() -> None:
    parser = argparse.ArgumentParser(description="Collect SIA release files and SHA-256 hashes.")
    target = parser.add_mutually_exclusive_group()
    target.add_argument("--openwrt", action="store_true", help="Prepare the OpenWrt release and public source archive.")
    target.add_argument("--windows", action="store_true", help="Prepare the Windows release and public source archive.")
    target.add_argument("--android", action="store_true", help="Prepare the Android release and public source archive.")
    options = parser.parse_args()
    match = re.search(r'^const version = "(\d+\.\d+\.\d+)"$', (ROOT / "core/model.go").read_text(encoding="utf-8"), re.M)
    if match is None:
        raise SystemExit("Cannot read the SIA application version")
    version = match[1]
    windows = (f"SIA-{version}-Windows-x64-Setup.exe", f"SIA-{version}-Windows-x64-Portable.zip")
    openwrt = (f"SIA-{version}-OpenWrt-NanoPi-R28S-aarch64_generic.apk", "SIA-OpenWrt-signing.pem.pub")
    android = (f"SIA-{version}-Android-arm64-v8a.apk",)
    packages = (*windows, *openwrt, *android, f"SIA-{version}-Linux-amd64.deb", f"SIA-{version}-Linux-arm64.deb")
    manifest = "SHA256SUMS.txt"
    if options.windows:
        packages, manifest = windows, f"SIA-{version}-Windows-SHA256SUMS.txt"
    elif options.openwrt:
        packages, manifest = openwrt, f"SIA-{version}-OpenWrt-SHA256SUMS.txt"
    elif options.android:
        packages, manifest = android, f"SIA-{version}-Android-SHA256SUMS.txt"
    for package in packages:
        path = DIST / package
        if not path.is_file() or path.stat().st_size < 100:
            raise SystemExit(f"Missing or incomplete package {path.name}")
    source = f"SIA-{version}-Source.zip"
    write_source(DIST / source, include_references=not (options.openwrt or options.windows or options.android))
    outputs = (*packages, source)
    if android[0] in packages:
        outputs += (write_android_versions(DIST / android[0], version),)
    if not (options.windows or options.android):
        readme = (ROOT / "README.md").read_text(encoding="utf-8")
        if options.openwrt:
            instructions = f"SIA-{version}-OpenWrt-Install.md"
            source_url = f"https://github.com/ZYL88669/SIA/blob/v{version}/"
        else:
            instructions = "安装说明.md"
            source_url = "../"
        readme = readme.replace("](docs/", f"]({source_url}docs/")
        readme = readme.replace("](THIRD-PARTY.md)", f"]({source_url}THIRD-PARTY.md)")
        (DIST / instructions).write_text(readme, encoding="utf-8")
        outputs += (instructions,)
    records = []
    for name in sorted(outputs):
        with (DIST / name).open("rb") as handle:
            digest = hashlib.file_digest(handle, "sha256").hexdigest()
        records.append(f"{digest}  {name}")
    (DIST / manifest).write_text("\n".join(records) + "\n", encoding="utf-8")
    print(f"Release {version}: {len(records)} files hashed")


if __name__ == "__main__":
    main()
