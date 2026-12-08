#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ "${1:-}" != --isolated ]]; then
    exec unshare --net --mount --propagation private -- bash "$0" --isolated
fi

tools="${SIA_TOOLCHAIN_DIR:-$HOME/.cache/sia/toolchains}"
apk="$tools/openwrt-sdk/bin/apk"
qemu="$tools/debian/usr/bin/qemu-aarch64-static"
version=$(sed -n 's/^const version = "\([0-9.]*\)".*$/\1/p' core/model.go)
test -n "$version"
view_revision="v${version//./_}"
package="dist/SIA-$version-OpenWrt-NanoPi-R28S-aarch64_generic.apk"
scratch=$(mktemp -d)
trap 'rm -r -- "$scratch"' EXIT

test -x "$apk"
test -x "$qemu"
test -f "$package"
cp dist/SIA-OpenWrt-signing.pem.pub "$scratch/"
key_sha256=$(openssl pkey -pubin -in "$scratch/SIA-OpenWrt-signing.pem.pub" -outform DER | sha256sum | cut -d' ' -f1)
test "$key_sha256" = 487554c23d22686dce217ef765e34ce99fbefdd3d28dd6f04a0df38a007c4f58
"$apk" --keys-dir "$scratch" verify "$package"
"$apk" --keys-dir "$scratch" adbdump "$package" > "$scratch/manifest"
grep -E '^[[:space:]]*(name:|version:|arch:|installed-size:|depends:)' "$scratch/manifest"
grep -q 'name: sia' "$scratch/manifest"
grep -Fq "version: $version-r1" "$scratch/manifest"
grep -q 'arch: aarch64_generic' "$scratch/manifest"

mkdir "$scratch/root"
"$apk" --keys-dir "$scratch" extract --destination "$scratch/root" "$package"
test ! -e "$scratch/root/etc/sia/profile.json"
test ! -e "$scratch/root/etc/sia/rules.local.json"
test ! -e "$scratch/root/etc/sia/session.key"
for file in usr/bin/sia usr/lib/sia/mihomo usr/lib/sia/sing-box \
            etc/init.d/sia usr/libexec/rpcd/sia usr/share/luci/menu.d/luci-app-sia.json \
            usr/share/rpcd/acl.d/luci-app-sia.json \
            www/luci-static/resources/sia/app.js www/luci-static/resources/sia/app.css; do
    test -f "$scratch/root/$file"
done
test -x "$scratch/root/usr/bin/sia"
test -x "$scratch/root/usr/lib/sia/mihomo"
test -x "$scratch/root/usr/lib/sia/sing-box"
cmp packaging/openwrt/init "$scratch/root/etc/init.d/sia"
cmp packaging/openwrt/rpc "$scratch/root/usr/libexec/rpcd/sia"
cmp <(sed "s/@SIA_VIEW_REVISION@/$view_revision/g" packaging/openwrt/menu.json) "$scratch/root/usr/share/luci/menu.d/luci-app-sia.json"
cmp packaging/openwrt/acl.json "$scratch/root/usr/share/rpcd/acl.d/luci-app-sia.json"
cmp <(sed "s/@SIA_WEB_VERSION@/$version/g" packaging/openwrt/dashboard.js) "$scratch/root/www/luci-static/resources/view/sia/$view_revision/dashboard.js"
cmp web/app.js "$scratch/root/www/luci-static/resources/sia/app.js"
cmp web/app.css "$scratch/root/www/luci-static/resources/sia/app.css"
bash -n "$scratch/root/etc/init.d/sia"
bash -n "$scratch/root/usr/libexec/rpcd/sia"
"$scratch/root/usr/libexec/rpcd/sia" list | python3 -m json.tool > /dev/null
"$qemu" "$scratch/root/usr/bin/sia" version | grep -Fxq "$version"
"$qemu" "$scratch/root/usr/lib/sia/mihomo" -v
"$qemu" "$scratch/root/usr/lib/sia/sing-box" version | head -3

printf '127.0.0.1 localhost\n::1 localhost\n' > "$scratch/hosts"
printf 'nameserver 127.0.0.1\noptions timeout:1 attempts:1\n' > "$scratch/resolv.conf"
mount --bind "$scratch/hosts" /etc/hosts
mount --bind "$scratch/resolv.conf" /etc/resolv.conf
export SIA_ROUTER_TEST_ROOT="$scratch/root"
export SIA_QEMU="$qemu"
export SIA_ROUTER_TEST_VERSION="$version"
python3 build/verify_openwrt_dns.py
