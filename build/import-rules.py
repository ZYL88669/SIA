"""Convert a rule export to a local SIA routing file."""
from pathlib import Path
import argparse
import json
import re
import tempfile

GROUPS = [
    "节点选择", "常用国外网站", "谷歌服务", "游戏平台", "社交媒体",
    "Telegram", "流媒体", "AI 服务", "微软服务",
]
TYPES = {
    "域名后缀": "domain_suffix", "完整域名": "domain",
    "关键词": "domain_keyword", "域名关键词": "domain_keyword",
    "IP 段": "ip_cidr", "IPv6 段": "ip_cidr",
}
WIDGETS = re.compile(
    r"(?P<type>域名后缀|完整域名|域名关键词|关键词|IPv6 段|IP 段)"
    r" (?P<value>\S+) (?P<label>.*?) (?P<action>直连|代理|拒绝) 修改 删除"
)

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("attachment", type=Path)
    parser.add_argument("--output", type=Path, required=True)
    options = parser.parse_args()
    if options.attachment.resolve() == options.output.resolve():
        parser.error("The export and destination must be different files")
    raw = options.attachment.read_bytes()
    normalized = " ".join(raw.decode("utf-8-sig").split())
    rows = list(WIDGETS.finditer(normalized))
    if WIDGETS.sub("", normalized).strip() or not rows or len(rows) > 4096:
        raise SystemExit("Expected a complete rule export containing 1 to 4096 rules")
    rules = []
    for index, row in enumerate(rows, 1):
        kind, value, label, action = (
            row["type"], row["value"], row["label"], row["action"]
        )
        if action == "代理":
            outbound = "谷歌服务" if label == "Google 中国服务" else label
            if outbound not in GROUPS:
                raise SystemExit(f"Unknown outbound label in rule {index}")
        else:
            outbound = {"直连": "DIRECT", "拒绝": "REJECT"}[action]
        rules.append({
            "type": TYPES[kind], "value": value, "label": label,
            "outbound": outbound,
        })
    options.output.parent.mkdir(parents=True, exist_ok=True)
    content = json.dumps({"rules": rules}, indent=2, ensure_ascii=False) + "\n"
    if len(content.encode("utf-8")) > 1 << 20:
        raise SystemExit("The local rules file exceeds 1 MiB")
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=options.output.parent, delete=False) as file:
        temporary = Path(file.name)
        file.write(content)
    try:
        temporary.replace(options.output)
    finally:
        temporary.unlink(missing_ok=True)
    print(f"Saved {len(rules)} rules to the local file")

if __name__ == "__main__":
    main()
