#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
tools_dir="${SIA_TOOLCHAIN_DIR:-$HOME/.cache/sia/toolchains}"
signing="${SIA_SIGNING_DIR:-$HOME/.local/share/sia/signing}"
ndk="$tools_dir/ndk/android-ndk-r27d"
gobin="$tools_dir/go/bin/go"
sdk="$tools_dir/sdk-build/android-15"
android_jar="$tools_dir/sdk-platform/android-35/android.jar"
export JAVA_HOME="$tools_dir/jdk"
export PATH="$JAVA_HOME/bin:$tools_dir/debian/usr/bin:$PATH"
export GOTOOLCHAIN=local

version=$(sed -n 's/^const version = "\([0-9.]*\)".*$/\1/p' core/model.go)
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
IFS=. read -r major minor patch <<<"$version"
version_code=$((major * 1000000 + minor * 1000 + patch))
((minor < 1000 && patch < 1000 && version_code > 4 && version_code <= 2100000000))
read -r mihomo_tag sing_box_tag < <(python3 - <<'PY'
import json
from pathlib import Path

urls = {asset['name']: asset['url'] for asset in json.loads(Path('build/assets.json').read_text())}
print(urls['mihomo-android.gz'].split('/')[-2], urls['sing-box-source.tar.gz'].split('/')[-1])
PY
)
[[ $mihomo_tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $sing_box_tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]

temp=$(mktemp -d)
trap 'rm -r -- "$temp"' EXIT
output="$root/.build/android"
mkdir -p "$output" dist

build_native() {
    local flags="-s -w -linkmode=external -extldflags=-Wl,-z,max-page-size=16384"
    export GOOS=android GOARCH=arm64 CGO_ENABLED=1
    export CC="$ndk/toolchains/llvm/prebuilt/linux-x86_64/bin/aarch64-linux-android26-clang"
    "$gobin" build -trimpath -buildmode=pie -ldflags "$flags" -o "$temp/libsiad.so" ./core
    (
        cd references/sing-box
        "$gobin" build -trimpath -buildmode=pie -tags 'with_utls,with_clash_api,badlinkname,tfogo_checklinkname0' \
            -ldflags "$flags -checklinkname=0 -X github.com/sagernet/sing-box/constant.Version=${sing_box_tag#v}" \
            -o "$temp/libsiasingbox.so" ./cmd/sing-box
    )
    cp -a references/hev-socks5-tunnel "$temp/tunnel"
    "$ndk/ndk-build" -C "$temp/tunnel" NDK_PROJECT_PATH="$temp/tunnel" \
        APP_BUILD_SCRIPT="$temp/tunnel/Android.mk" APP_ABI=arm64-v8a APP_PLATFORM=android-26 \
        APP_OPTIM=release NDK_APP_LIBS=hev-socks5-tunnel -j4
    cp "$temp/libsiad.so" "$temp/libsiasingbox.so" "$temp/tunnel/libs/arm64-v8a/libhev-socks5-tunnel.so" "$output/"
}

if [[ "${1:-}" != package ]]; then
    build_native
fi

mkdir -p "$temp"/{assets/geo,generated,classes,dex,zip/lib/arm64-v8a}
cp .build/geo/*.mrs .build/geo/*.srs "$temp/assets/geo/"
cp .build/cores/android-arm64/mihomo "$temp/zip/lib/arm64-v8a/libsiamihomo.so"
cp "$output"/*.so "$temp/zip/lib/arm64-v8a/"
cp -r .build/notices "$temp/assets/licenses"
printf '{"version":"v%s","cores":{"mihomo":"%s","sing-box":"%s"}}\n' \
    "$version" "$mihomo_tag" "$sing_box_tag" > "$temp/assets/versions.json"

"$sdk/aapt2" compile --dir android/res -o "$temp/resources.zip"
"$sdk/aapt2" link --manifest android/AndroidManifest.xml -I "$android_jar" \
    --version-name "$version" --version-code "$version_code" \
    --java "$temp/generated" -A "$temp/assets" -o "$temp/raw.apk" "$temp/resources.zip"
find android/src "$temp/generated" -name '*.java' -print0 \
    | xargs -0 javac -encoding UTF-8 -source 8 -target 8 -classpath "$android_jar" -d "$temp/classes"
(cd "$temp/classes" && jar cf "$temp/classes.jar" .)
"$sdk/d8" --lib "$android_jar" --min-api 26 --output "$temp/dex" "$temp/classes.jar"
cp "$temp/dex/classes.dex" "$temp/zip"
(cd "$temp/zip" && zip -q -0 -r "$temp/raw.apk" classes.dex lib)
"$sdk/zipalign" -P 16 -f 4 "$temp/raw.apk" "$temp/aligned.apk"

umask 077
mkdir -p "$signing"
if [[ ! -f "$signing/android.p12" ]]; then
    if [[ ! -f "$signing/android-password" ]]; then
        openssl rand -hex 28 > "$signing/android-password"
    fi
    keytool -genkeypair -keystore "$signing/android.p12" -storetype PKCS12 \
        -storepass:file "$signing/android-password" -keyalg RSA -keysize 3072 -validity 10000 \
        -alias sia -dname 'CN=SIA Android'
fi
package="dist/SIA-$version-Android-arm64-v8a.apk"
"$sdk/apksigner" sign --v4-signing-enabled false --ks "$signing/android.p12" --ks-key-alias sia \
    --ks-pass "file:$signing/android-password" --out "$package" "$temp/aligned.apk"
"$sdk/apksigner" verify --verbose --print-certs "$package"
"$sdk/zipalign" -c -P 16 4 "$package"
