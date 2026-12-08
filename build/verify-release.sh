#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."

tools="${SIA_TOOLCHAIN_DIR:-$HOME/.cache/sia/toolchains}"
qemu="$tools/debian/usr/bin/qemu-aarch64-static"
seven_zip="$tools/debian/usr/lib/7zip/7z"
sdk="$tools/sdk-build/android-15"
export JAVA_HOME="$tools/jdk"
export PATH="$JAVA_HOME/bin:$PATH"
scratch=$(mktemp -d)
trap 'rm -r -- "$scratch"' EXIT

version=$(sed -n 's/^const version = "\([0-9.]*\)".*$/\1/p' core/model.go)
test -n "$version"
android="dist/SIA-$version-Android-arm64-v8a.apk"
"$sdk/apksigner" verify --verbose "$android" | grep -E 'Verifies|v[23] scheme'
"$sdk/zipalign" -c -P 16 4 "$android"
"$sdk/aapt2" dump badging "$android" | grep -E 'package:|minSdkVersion:|native-code:'
unzip -tq "$android"
unzip -oq "$android" 'lib/*' -d "$scratch/android"
for file in "$scratch"/android/lib/arm64-v8a/*.so; do
    readelf -h "$file" | grep -q 'Machine:.*AArch64'
    test "$(readelf -lW "$file" | awk '/ LOAD / { print $NF }' | sort -u)" = 0x4000
done
if [[ "${1:-}" == --android ]]; then exit 0; fi

for arch in amd64 arm64; do
    package="dist/SIA-$version-Linux-$arch.deb"
    test "$(dpkg-deb -f "$package" Architecture)" = "$arch"
    dpkg-deb -x "$package" "$scratch/linux-$arch"
    test -x "$scratch/linux-$arch/usr/bin/sia"
done
"$qemu" "$scratch/linux-arm64/usr/bin/sia" version
"$scratch/linux-amd64/usr/bin/sia" version
python3 build/verify.py "$scratch/linux-amd64/usr/bin/sia" "$scratch/linux-amd64/usr/lib/sia"

mkdir "$scratch/windows"
"$seven_zip" t "dist/SIA-$version-Windows-x64-Setup.exe"
"$seven_zip" x -aoa -y -o"$scratch/windows" "dist/SIA-$version-Windows-x64-Setup.exe"
cmp "$scratch/windows/sia.exe" .build/release/sia-windows-x64.exe
file "$scratch/windows/sia.exe"
