#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
project=$PWD
tools_dir="$HOME/.cache/sia/toolchains"
mkdir -p "$tools_dir" .build/cores .build/geo references

unpack_tar() {
    local input=$1 target=$2 marker="$tools_dir/$2/.unpacked"
    if [[ ! -f "$marker" ]]; then
        mkdir -p "$tools_dir/$target"
        tar -xf "$project/.build/downloads/$input" -C "$tools_dir/$target" --strip-components=1
        touch "$marker"
    fi
}
unpack_zip() {
    local input=$1 target=$2
    if [[ ! -f "$tools_dir/$target/.unpacked" ]]; then
        mkdir -p "$tools_dir/$target"
        unzip -oq "$project/.build/downloads/$input" -d "$tools_dir/$target"
        touch "$tools_dir/$target/.unpacked"
    fi
}
portable_apt() {
    local package
    for package in "$@"; do
        if [[ ! -f "$tools_dir/debian/.$package" ]]; then
            mkdir -p "$tools_dir/debian/downloads"
            ( cd "$tools_dir/debian/downloads"
              apt download "$package"
              dpkg-deb -x "$package"_*.deb "$tools_dir/debian"
            )
            touch "$tools_dir/debian/.$package"
        fi
    done
}
case "$1" in
    go) unpack_tar go-linux.tar.gz go ;;
    android)
        unpack_tar jdk17.tar.gz jdk
        unpack_zip android-ndk.zip ndk
        unpack_zip android-platform35.zip sdk-platform
        unpack_zip android-build35.zip sdk-build
        portable_apt make
        ;;
    sdk)
        portable_apt zstd nsis-common nsis zip qemu-user-static
        ;;
    *) printf 'Select go, android or sdk\n' >&2; exit 2 ;;
esac
