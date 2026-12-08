from pathlib import Path
import shutil

root = Path(__file__).resolve().parents[1]
out = root / ".build" / "notices"
out.mkdir(parents=True, exist_ok=True)
for name, path in [
    ("Mihomo.txt", "references/mihomo/LICENSE"),
    ("sing-box.txt", "references/sing-box/LICENSE"),
    ("HEV.txt", "references/hev-socks5-tunnel/LICENSE"),
    ("PassWall-2-reference.txt", "references/passwall2/LICENSE"),
    ("OpenClash-reference.txt", "references/openclash/LICENSE"),
]:
    shutil.copyfile(root / path, out / name)
for module in ("lwip", "yaml", "hev-task-system"):
    parent = root / "references/hev-socks5-tunnel/third-part" / module
    license_file = next((parent / name for name in ("LICENSE", "COPYING", "COPYRIGHT") if (parent / name).is_file()), None)
    if license_file:
        shutil.copyfile(license_file, out / (module + ".txt"))
core = root / "references/hev-socks5-tunnel/src/core/LICENSE"
if core.is_file():
    shutil.copyfile(core, out / "hev-socks5-core.txt")
shutil.copyfile(root / "THIRD-PARTY.md", out / "THIRD-PARTY.md")
shutil.copyfile(root / "packaging/licenses/domain-list-community.txt", out / "domain-list-community.txt")
