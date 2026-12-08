#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
tools_dir="${SIA_TOOLCHAIN_DIR:-$HOME/.cache/sia/toolchains}"
signing="${SIA_SIGNING_DIR:-$HOME/.local/share/sia/signing}"
go="$tools_dir/go/bin/go"
export PATH="$tools_dir/debian/usr/bin:$PATH"
export GOTOOLCHAIN=local
version=$(sed -n 's/^const version = "\([0-9.]*\)".*$/\1/p' core/model.go)
[[ -n $version ]]
temp=$(mktemp -d)
trap 'rm -r -- "$temp"' EXIT
mkdir -p dist .build/release

stage_assets() {
    local target=$1 platform=$2
    mkdir -p "$target/geo" "$target/licenses"
    if [[ $platform == windows-* ]]; then
        cp ".build/cores/$platform/"*.exe ".build/cores/$platform/libcronet.dll" "$target"
    else
        install -m 0755 ".build/cores/$platform/mihomo" ".build/cores/$platform/sing-box" "$target"
    fi
    cp .build/geo/*.mrs .build/geo/*.srs "$target/geo/"
    cp .build/notices/* "$target/licenses/"
    install -m 0644 THIRD-PARTY.md packaging/licenses/domain-list-community.txt "$target/licenses/"
    install -m 0644 LICENSE "$target/licenses/SIA.txt"
}

install_linux_panel() {
    local destination=$1 arch=$2
    install -Dm0755 "$temp/sia-$arch" "$destination/usr/bin/sia"
    stage_assets "$destination/usr/lib/sia" "linux-$arch"
    install -Dm0644 packaging/linux/sia.desktop "$destination/usr/share/applications/sia.desktop"
    install -Dm0644 THIRD-PARTY.md "$destination/usr/share/doc/sia/copyright"
}

package_linux() {
    local arch stage
    for arch in amd64 arm64; do
        stage="$temp/linux-$arch"
        env GOOS=linux GOARCH="$arch" CGO_ENABLED=0 "$go" build -trimpath -ldflags '-s -w' -o "$temp/sia-$arch" ./core
        install_linux_panel "$stage" "$arch"
        mkdir -p "$stage/DEBIAN"
        cat > "$stage/DEBIAN/control" <<EOF
Package: sia
Version: $version
Architecture: $arch
Section: net
Priority: optional
Maintainer: SIA Project <sia@localhost>
Depends: libc6, ca-certificates, xdg-utils
Installed-Size: $(du -sk "$stage" | cut -f1)
Description: SIA subscription proxy manager
 Local control panel for Mihomo and sing-box with built-in routing rules.
EOF
        dpkg-deb --root-owner-group --build "$stage" "dist/SIA-$version-Linux-$arch.deb"
        cp "$temp/sia-$arch" ".build/release/sia-linux-$arch"
    done
}

package_windows() {
    local stage="$temp/SIA"
    mkdir -p "$stage"
    env GOOS=windows GOARCH=amd64 CGO_ENABLED=0 "$go" build -trimpath \
        -ldflags '-s -w -H windowsgui' -o "$stage/sia.exe" ./core
    stage_assets "$stage/assets" windows-amd64
    install -m0644 packaging/windows/sia.ico "$stage/assets/sia.ico"
    NSISDIR="$tools_dir/debian/usr/share/nsis" makensis "-DSTAGE=$stage" "-DVERSION=$version" \
        "-DOUT=$root/dist/SIA-$version-Windows-x64-Setup.exe" packaging/windows/sia.nsi
    (cd "$temp" && python3 -m zipfile -c "$root/dist/SIA-$version-Windows-x64-Portable.zip" SIA)
    cp "$stage/sia.exe" ".build/release/sia-windows-x64.exe"
}

package_openwrt() {
    local stage="$temp/openwrt" apk="$tools_dir/openwrt-sdk/bin/apk"
    local view_revision="v${version//./_}"
    if [[ ! -x "$apk" ]]; then
        mkdir -p "$tools_dir/openwrt-sdk"
        tar --zstd -xf .build/downloads/openwrt-sdk.tar.zst -C "$tools_dir/openwrt-sdk" --strip-components=3 \
            --wildcards '*/staging_dir/host/bin/apk' '*/staging_dir/host/bin/.apk.bin' '*/staging_dir/host/lib/*'
    fi
    env GOOS=linux GOARCH=arm64 CGO_ENABLED=0 "$go" build -trimpath -ldflags '-s -w' -o "$temp/sia-router" ./core
    install -Dm0755 "$temp/sia-router" "$stage/usr/bin/sia"
    stage_assets "$stage/usr/lib/sia" openwrt-arm64
    install -Dm0755 packaging/openwrt/init "$stage/etc/init.d/sia"
    install -Dm0755 packaging/openwrt/rpc "$stage/usr/libexec/rpcd/sia"
    sed "s/@SIA_VIEW_REVISION@/$view_revision/g" packaging/openwrt/menu.json > "$temp/luci-app-sia.json"
    install -Dm0644 "$temp/luci-app-sia.json" "$stage/usr/share/luci/menu.d/luci-app-sia.json"
    install -Dm0644 packaging/openwrt/acl.json "$stage/usr/share/rpcd/acl.d/luci-app-sia.json"
    sed "s/@SIA_WEB_VERSION@/$version/g" packaging/openwrt/dashboard.js > "$temp/dashboard.js"
    install -Dm0644 "$temp/dashboard.js" "$stage/www/luci-static/resources/view/sia/$view_revision/dashboard.js"
    install -Dm0644 web/app.js "$stage/www/luci-static/resources/sia/app.js"
    install -Dm0644 web/app.css "$stage/www/luci-static/resources/sia/app.css"
    umask 077
    mkdir -p "$signing"
    if [[ ! -f "$signing/openwrt.pem" ]]; then
        openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:3072 -out "$signing/openwrt.pem"
    fi
    openssl pkey -in "$signing/openwrt.pem" -pubout -out dist/SIA-OpenWrt-signing.pem.pub
    chmod 0644 dist/SIA-OpenWrt-signing.pem.pub
    umask 022
    "$apk" mkpkg --compat 3 --compression deflate:9 --sign-key "$signing/openwrt.pem" \
        --files "$stage" --info name:sia --info version:"$version-r1" --info arch:aarch64_generic \
        --info 'description:SIA dual-core proxy manager for NanoPi R28S' --info 'depends:libc luci-base nftables ca-bundle' \
        --script "pre-deinstall:$root/packaging/openwrt/pre-deinstall.sh" \
        --output "$root/dist/SIA-$version-OpenWrt-NanoPi-R28S-aarch64_generic.apk"
    cp "$temp/sia-router" ".build/release/sia-openwrt-aarch64"
}

case "${1:-all}" in
    linux) package_linux ;;
    windows) package_windows ;;
    openwrt) package_openwrt ;;
    all) package_linux; package_windows; package_openwrt ;;
    *) printf 'Select linux, windows, openwrt or all\n' >&2; exit 2 ;;
esac
