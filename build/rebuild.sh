#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
target=${1:-all}
case "$target" in
    all|openwrt) ;;
    *) printf 'Select openwrt or all\n' >&2; exit 2 ;;
esac
python3 build/fetch.py
bash build/bootstrap.sh go
bash build/bootstrap.sh sdk
if [[ $target == all ]]; then bash build/bootstrap.sh android; fi
python3 build/prepare.py

hev=references/hev-socks5-tunnel
if [[ ! -f "$hev/src/core/README.md" && ! -f "$hev/src/core/LICENSE" ]]; then
    git clone --branch 2.20.0 --depth 1 --recurse-submodules --shallow-submodules \
        https://github.com/heiher/hev-socks5-tunnel.git "$hev"
    test "$(git -C "$hev" rev-parse HEAD)" = 75dbc1e9ace6c70d3d1b94df7c283efe1de7effc
fi

python3 build/notices.py
bash build/package.sh "$target"
if [[ $target == openwrt ]]; then
    python3 build/release.py --openwrt
    exit 0
fi
bash build/android.sh
python3 build/release.py
