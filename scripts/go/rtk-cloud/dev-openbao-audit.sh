#!/bin/sh
# Runs as the OpenBao user in the dev file-storage container.
set -eu
set -o pipefail
umask 077
cd /openbao/audit
pidfile=/run/openbao-pki/private/openbao.pid
active=audit.jsonl
pending=rotation.pending
limit=268435456
keep=24

# Only this worker's completed archives are eligible, oldest first.
prune() {
    set -- rotated/[0-9]*-[0-9]*.gz
    while [ "$#" -gt 1 ]; do
        used=$(df -Pk . | awk 'END {gsub(/%/, "", $5); print $5}')
        if [ "$#" -le "$keep" ] && [ "$used" -lt 70 ]; then break; fi
        [ -f "$1" ] && [ ! -L "$1" ] || return 1
        if echo "$1" | grep -Eq '^rotated/[0-9]+-[0-9]+\.gz$'; then
            echo "openbao-audit expiring $1"
            rm "$1"
        fi
        shift
    done
}

attached() {
    [ -f "$1" ] && [ ! -L "$1" ] || return 1
    for fd in /proc/"$pid"/fd/*; do
        if [ "$fd" -ef "$1" ]; then return 0; fi
    done
    return 1
}

tick() {
    exec 9<.
    flock -n 9
    pid=$(cat "$pidfile")
    case "$pid" in ''|*[!0-9]*|0|1) return 1;; esac
    [ "$(readlink "/proc/$pid/exe")" = /bin/bao ]
    if [ "$mode" = check ]; then
        attached "$active"
        [ ! -e "$pending" ]
        df -Pk . | awk 'END {exit !($4 > 0 && $5+0 < 70)}'
        return
    fi
    [ ! -L "$pending" ]
    [ ! -L rotated ]
    mkdir -p rotated
    prune
    if [ ! -e "$pending" ]; then
        attached "$active"
        size=$(stat -c %s "$active")
        if [ "$size" -lt "$limit" ] && [ "$mode" != force ]; then return 0; fi
        mv "$active" "$pending"
    fi
    # Retry incomplete rotations without renaming a second file.
    [ -f "$pending" ] || return 1
    if attached "$pending"; then
        kill -HUP "$pid"
        for delay in 1 2 3 4 5 6 7 8 9 10; do
            sleep 1
            if attached "$active" && ! attached "$pending"; then break; fi
        done
    fi
    attached "$active"
    if attached "$pending"; then return 1; fi
    archive=rotated/$(stat -c '%Y-%i' "$pending").gz
    if [ ! -f "$archive" ]; then
        [ ! -L rotated/.compressing ]
        gzip -1 -c "$pending" > rotated/.compressing
        gzip -dc rotated/.compressing | cmp - "$pending"
        mv rotated/.compressing "$archive"
    else
        gzip -dc "$archive" | cmp - "$pending"
    fi
    sync -f "$archive"
    rm "$pending"
    echo "openbao-audit verified $archive"
    prune
}

mode=${1:-once}
case "$mode" in
    check|once|force) tick ;;
    watch)
        exec 8>.rotation-watch.lock
        flock -n 8
        while :; do
            set +e
            (set -e; tick)
            result=$?
            set -e
            if [ "$result" != 0 ]; then echo "openbao-audit rotation failed, retry in 300s" >&2; fi
            sleep 300
        done ;;
    *) exit 2 ;;
esac
