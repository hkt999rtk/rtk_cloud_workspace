#!/bin/sh
# Offline integration fixture. Uses only tmpfs and the image already in Docker.
set -eu
cd "$(dirname "$0")"
docker run --rm --pull=never --platform linux/amd64 --network none --user 100:1000 \
  --tmpfs /openbao/audit:size=8m,uid=100,gid=1000,mode=0700 \
  --tmpfs /run/openbao-pki/private:uid=100,gid=1000,mode=0700 \
  --mount "type=bind,src=$PWD/dev-openbao-audit.sh,dst=/rotate.sh,readonly" \
  --entrypoint /bin/sh -i quay.io/openbao/openbao@sha256:436eaf9778cad75507ff70ea26ace30dcbe15606e619ac3823495663d7f7c115 -es <<'TEST'
export HOME=/tmp BAO_ADDR=http://127.0.0.1:8200
cd /openbao/audit
cat >/tmp/fixture.hcl <<'HCL'
disable_mlock = true
listener "tcp" {
  address = "127.0.0.1:8200"
  tls_disable = true
}
storage "file" {
  path = "/tmp/backend"
}
audit "file" "deployment-audit" {
  options {
    file_path = "/openbao/audit/audit.jsonl"
    log_raw = "false"
  }
}
HCL
bao server -config=/tmp/fixture.hcl >/tmp/fixture.log 2>&1 &
pid=$!
echo "$pid" > /run/openbao-pki/private/openbao.pid
for i in $(seq 1 30); do
    if bao status 2>/dev/null | grep -q Initialized; then break; fi
    sleep 1
done
fixture=$(bao operator init -key-shares=1 -key-threshold=1)
# Exercise a normal service boot, separate from first-time initialization.
kill -TERM "$pid"
wait "$pid"
bao server -config=/tmp/fixture.hcl >/tmp/fixture.log 2>&1 &
pid=$!
echo "$pid" > /run/openbao-pki/private/openbao.pid
for i in $(seq 1 30); do
    if bao status 2>/dev/null | grep -q Initialized; then break; fi
    sleep 1
done
bao operator unseal "$(echo "$fixture" | awk '/Unseal Key 1:/ {print $NF}')" >/dev/null
export BAO_TOKEN=$(echo "$fixture" | awk '/Initial Root Token:/ {print $NF}')
bao token lookup >/dev/null
# Docker Desktop exposes the emulator as /proc/PID/exe on Apple Silicon.
case "$(readlink "/proc/$pid/exe")" in
    /run/rosetta/rosetta) sed 's@= /bin/bao @= /run/rosetta/rosetta @' /rotate.sh >/tmp/check.sh ;;
    /bin/bao) cp /rotate.sh /tmp/check.sh ;;
    *) exit 1 ;;
esac
old=$(stat -c %i audit.jsonl)
sh -s check </tmp/check.sh
test ! -e rotated
sh /tmp/check.sh once
test "$(stat -c %i audit.jsonl)" = "$old"
cp audit.jsonl /tmp/original
sh /tmp/check.sh force
gzip -dc rotated/*.gz | cmp - /tmp/original
test "$(stat -c %i audit.jsonl)" != "$old"
bao token lookup >/dev/null
test -s audit.jsonl
mv audit.jsonl rotation.pending
echo 1 > /run/openbao-pki/private/openbao.pid
if sh /tmp/check.sh once; then exit 1; fi
test -s rotation.pending
echo "$pid" > /run/openbao-pki/private/openbao.pid
touch untouched.gz rotated/other.gz
for i in $(seq 1 25); do echo fixture | gzip > "rotated/10000000$i-37.gz"; done
sh /tmp/check.sh once
test ! -e rotation.pending
test -e untouched.gz && test -e rotated/other.gz
test ! -e rotated/100000001-37.gz
test "$(ls rotated/[0-9]*.gz | wc -l)" = 24
# Exercise the scheduled tick under disk pressure, below the file size limit.
dd if=/dev/zero of=unrelated bs=1048576 count=6 2>/dev/null
if sh -s check </tmp/check.sh; then exit 1; fi
test "$(ls rotated/[0-9]*.gz | wc -l)" = 24
sh /tmp/check.sh watch &
watcher=$!
for i in $(seq 1 10); do
    if test "$(ls rotated/[0-9]*.gz | wc -l)" = 1; then break; fi
    sleep 1
done
test "$(ls rotated/[0-9]*.gz | wc -l)" = 1
test -s unrelated && test -s audit.jsonl && test -e rotated/other.gz
kill -0 "$watcher"
if timeout 3 sh /tmp/check.sh watch; then exit 1; else test "$?" -eq 1; fi
echo "PASS rotate, reopen, resume, bounded retention, automatic pressure cleanup, singleton"
TEST
