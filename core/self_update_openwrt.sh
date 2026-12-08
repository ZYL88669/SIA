#!/bin/sh
set -eu
umask 077

stage=$1
package=$2
previous=$3
next=$4
result=$5
state=/etc/sia
test "$(dirname "$stage")" = "$state/software-updates"
case "$(basename "$stage")" in update-[0-9]*) ;; *) exit 1 ;; esac
test "$result" = "$state/software-updates/result"
test "$package" = "$stage/SIA-$next-OpenWrt-NanoPi-R28S-aarch64_generic.apk"
cd "$stage"
started=0
complete=0

apk_local() { apk --no-network --repositories-file /dev/null --keys-dir "$stage/keys" "$@"; }
status() { ubus -t 5 call sia status '{}' 2>/dev/null; }
field() { jsonfilter -e "@.$1"; }
installed() {
    apk list --installed sia | grep -Fq "sia-$1-r1 aarch64_generic " &&
        test "$(/usr/bin/sia version)" = "$1"
}
broken_packages() {
    awk 'BEGIN { RS=""; FS="\n" }
        {
            name=flags="";
            for (i=1;i<=NF;i++) {
                if ($i ~ /^P:/) name=substr($i,3);
                if ($i ~ /^f:/) flags=substr($i,3);
            }
            if (name != "" && flags ~ /[fsx]/) print name ":" flags;
        }' /lib/apk/db/installed | sort
}
apk_result() {
    code=$1
    log=$2
    cat "$log"
    if grep -Eq '^[[:space:]]*(ERROR|WARNING):' "$log"; then return 1; fi
    if [ "$code" -eq 0 ]; then return 0; fi
    test "$code" -eq 1 && test -n "$baseline" && grep -Eq '^[0-9]+ error; ' "$log"
}
start_panel() {
    wanted=$1
    if [ "$enabled" = true ]; then
        /etc/init.d/sia enable || return 1
    else
        /etc/init.d/sia disable || return 1
    fi
    /etc/init.d/sia start || return 1
    for attempt in $(seq 1 20); do
        current=$(status || :)
        if [ "$(printf '%s' "$current" | field version 2>/dev/null || :)" = "$wanted" ]; then
            break
        fi
        sleep 1
    done
    test "$(printf '%s' "$current" | field version)" = "$wanted" || return 1
    if [ "$proxy_running" = true ] && [ "$(printf '%s' "$current" | field running)" != true ]; then
        ubus -t 55 call sia change '{"body":{"action":"start"}}' >/dev/null || return 1
    fi
    current=$(status) || return 1
    test "$(printf '%s' "$current" | field running)" = "$proxy_running" || return 1
    if [ "$proxy_running" = true ] && [ "$lan" = true ]; then
        nft list table inet sia_router >/dev/null || return 1
    fi
}
restore_previous() {
    /etc/init.d/sia stop || :
    if ! installed "$previous"; then
        code=0
        apk_local add "$stage/previous.apk" > rollback.log 2>&1 || code=$?
        apk_result "$code" rollback.log && installed "$previous" || return 1
    fi
    for file in profile.json rules.local.json; do
        if [ -f "$file.before" ]; then
            cmp -s "$file.before" "$state/$file" || cp -p "$file.before" "$state/$file" || return 1
        fi
    done
    start_panel "$previous"
}
finish() {
    trap - EXIT INT TERM
    outcome=FAILED
    if [ "$complete" -eq 1 ]; then
        outcome=UPDATED
    elif [ "$started" -eq 1 ] && restore_previous; then
        outcome=ROLLED_BACK
    fi
    printf '%s\n' "$outcome" > "$result.$$"
    mv "$result.$$" "$result"
    if [ "$outcome" != FAILED ] || [ "$started" -eq 0 ]; then
        rm -f -- "$package" previous.apk sia-release.pem.pub keys/sia-release.pem.pub apply.sh \
            plan.log install.log rollback.log profile.json.before rules.local.json.before
        rmdir keys 2>/dev/null || :
        rmdir "$stage" 2>/dev/null || :
    fi
}
trap finish EXIT
trap 'exit 1' INT TERM

grep -qx aarch64_generic /etc/apk/arch
installed "$previous"
mkdir -m 0700 keys
cp sia-release.pem.pub keys/
apk_local verify "$package" "$stage/previous.apk"
baseline=$(broken_packages)
code=0
apk_local --simulate add "$package" > plan.log 2>&1 || code=$?
apk_result "$code" plan.log
grep -Fx "(1/1) Upgrading sia ($previous-r1 -> $next-r1)" plan.log

before=$(status)
test "$(printf '%s' "$before" | field version)" = "$previous"
enabled=false
if /etc/init.d/sia enabled; then enabled=true; fi
proxy_running=$(printf '%s' "$before" | field running)
lan=$(printf '%s' "$before" | field lan)
for file in profile.json rules.local.json; do
    if [ -f "$state/$file" ]; then cp -p "$state/$file" "$file.before"; fi
done
started=1
/etc/init.d/sia stop
code=0
apk_local add "$package" > install.log 2>&1 || code=$?
apk_result "$code" install.log
test "$(broken_packages)" = "$baseline"
installed "$next"
start_panel "$next"
for file in profile.json rules.local.json; do
    if [ -f "$file.before" ]; then cmp -s "$file.before" "$state/$file"; fi
done
complete=1
