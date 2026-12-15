#!/bin/sh
# Real package entrypoint, no external data disk. An exact release fixture
# is staged offline with the production verifier since this VM has no WAN.
set -eu
runtime=/tmp/proxy-lab-runtime
pid=0
cleanup(){
 if [ "$pid" -gt 0 ]; then kill -TERM "$pid" 2>/dev/null || true; fi
}
trap 'rc=$?; if [ "$rc" -ne 0 ] && [ -r /tmp/launcher-smoke.log ]; then cat /tmp/launcher-smoke.log; fi; cleanup' EXIT
/usr/libexec/proxy-lab-setup
uci set proxy-lab.main.mount=volatile
uci set proxy-lab.main.directory=auto
uci set proxy-lab.main.engine=catalog
uci set proxy-lab.main.memory_mib=auto
uci set proxy-lab.main.catalog_max_mib=auto
uci commit proxy-lab
# Pre-stage the payload as the launcher would, without weakening its check.
total="$(awk '/^MemTotal:/{printf "%d",$2/1024}' /proc/meminfo)"
available="$(awk '/^MemAvailable:/{printf "%d",$2/1024}' /proc/meminfo)"
reserve=$((total/8)); [ "$reserve" -ge 32 ] || reserve=32
cap=$((available-reserve-64)); [ "$cap" -le 512 ] || cap=512
[ "$cap" -ge 12 ]
mkdir -m0755 "$runtime"
mount -t tmpfs -o "size=${cap}m,mode=0755,nosuid,nodev" proxy-lab-runtime "$runtime"
mkdir -p "$runtime/volatile/package"
chmod 0755 "$runtime/volatile" "$runtime/volatile/package"
PROXY_LAB_PAYLOAD_RESERVE_BYTES=25165824 /usr/libexec/proxy-lab-payload "$runtime/volatile/package/proxy-lab" /usr/share/proxy-lab/payload.meta /root/router-payload.gz
# Exercise production launcher, UCI, privilege drop, guard, cgroups and
# application initialization; no subscription or private-network bypass.
 /usr/libexec/proxy-lab-launch >/tmp/launcher-smoke.log 2>&1 &
pid=$!
ready=0
for i in $(seq 1 60); do
 if ! kill -0 "$pid" 2>/dev/null; then break; fi
 if wget -T 2 -qO /tmp/launcher-smoke.html http://127.0.0.1:18299/admin; then ready=1; break; fi
 sleep 1
done
if [ "$ready" != 1 ]; then cat /tmp/launcher-smoke.log; exit 1; fi
test -s /etc/proxy-lab/config.yaml
test "$(find /etc/proxy-lab/config.yaml -maxdepth 0 -type f -user 998 -perm 0600 -print)" = /etc/proxy-lab/config.yaml
test "$(awk '/^Uid:/{print $2}' "/proc/$pid/status")" = 998
test "$(awk '/^NoNewPrivs:/{print $2}' "/proc/$pid/status")" = 1
test "$(cat "$runtime/layout")" = "volatile -"
test -x "$runtime/volatile/package/proxy-lab"
test ! -e /usr/share/proxy-lab/proxy-lab.gz
kill -TERM "$pid"
for i in $(seq 1 35); do
 if ! kill -0 "$pid" 2>/dev/null; then break; fi
 sleep 1
done
if kill -0 "$pid" 2>/dev/null; then kill -KILL "$pid"; echo "launcher shutdown timed out"; exit 1; fi
wait "$pid"
pid=0
mkdir -m0700 "$runtime/storage-fixture"
TMPDIR="$runtime/storage-fixture" /root/check-storage.test -test.run '^(TestStorageBoundedSnapshotKeepsOldMembership|TestStorageWALTruncatesReusedFile|TestStorageWALPinnedReader|TestStorageObservationWindow)$' -test.v -test.timeout=90s
rmdir "$runtime/storage-fixture"
echo "BENCH_LAUNCHER_SMOKE_OK"
