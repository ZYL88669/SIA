#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ "${1:-}" != --isolated ]]; then
    exec unshare --net -- bash "$0" --isolated
fi
export SIA_ROUTER_TEST_ROOT=$(mktemp -d)
trap 'rm -r -- "$SIA_ROUTER_TEST_ROOT"' EXIT
root="$SIA_ROUTER_TEST_ROOT"
dpkg-deb -x dist/SIA-0.1.3-Linux-amd64.deb "$root"
mkdir "$root/mock"
cat > "$root/mock/ubus" <<'EOF'
#!/bin/sh
[ "$*" = 'call network.interface.lan status' ] || exit 1
printf '%s\n' '{"up":true,"l3_device":"sia-lan"}'
EOF
chmod 0755 "$root/mock/ubus"
export PATH="$root/mock:$PATH"
ip link set lo up
ip link add sia-lan type veth peer name sia-client
ip addr add 192.168.77.1/24 dev sia-lan
ip link set sia-lan up
ip link add sia-wan type dummy
ip link set sia-wan up
ip route add 198.51.100.0/24 dev sia-wan
python3 build/verify_router.py
