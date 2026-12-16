#!/bin/sh
# Runs only in the disposable OpenWrt image.
set -eu
reported=0
fail(){ echo "BENCH_ERROR $*"; exit 1; }
trap 'rc=$?; if [ "$reported" = 0 ]; then echo "BENCH_FINISH $rc"; fi' EXIT
. /root/bench-settings
# This guest is disposable and has no external network. The module is
# pinned by SHA-256 on the host AND checked again inside the image. The
# release package signing key is absent from this rootfs, so accept only
# this exact local package in this single offline transaction; never alter
# trusted keys or production package installation policy.
/root/install-bench-nic.sh || fail "install pinned e1000 driver"
modprobe e1000 || fail "load e1000 driver"
sleep 2
lan=""
wan=""
for dev in /sys/class/net/*; do
 case "$(cat "$dev/address")" in
  52:54:00:10:00:01) lan="${dev##*/}";;
  52:54:00:10:00:02) wan="${dev##*/}";;
 esac
done
[ -n "$lan" ] && [ -n "$wan" ] || fail "two NICs required"
for dev in "$lan" "$wan"; do
 [ "$(basename "$(readlink "/sys/class/net/$dev/device/driver")")" = e1000 ] || fail "unexpected NIC driver"
done
echo "BENCH_NIC e1000"
uci set network.lan.device="$lan"
uci set network.wan.device="$wan"
uci commit network
/etc/init.d/network restart
/etc/init.d/firewall restart
echo 1 > /proc/sys/net/ipv4/ip_forward
for i in $(seq 1 30); do
 ping -c 1 -W 1 198.51.100.1 >/dev/null 2>&1 && break
 sleep 1
done
ping -c 1 -W 2 198.51.100.1 >/dev/null || fail "WAN fixture unreachable"
# Exactly the same pure sizing helper used by the OpenWrt package.
requested_cpu="$CPU"
requested_mem="$MEM"
limits="$(/root/proxy-lab-resources "$MEM" "$CPU" auto)" || fail "automatic resource sizing"
set -- $limits
MEM="$1"; CPU="$2"; INITIAL="$3"; cpus="$4"
echo "BENCH_LIMITS $MEM $CPU $INITIAL $cpus"
[ -f /sys/fs/cgroup/cgroup.controllers ] || mount -t cgroup2 none /sys/fs/cgroup
cg=/sys/fs/cgroup/proxy-lab
grep -qw memory /sys/fs/cgroup/cgroup.controllers || fail "memory controller unavailable"
grep -qw memory /sys/fs/cgroup/cgroup.subtree_control || echo +memory > /sys/fs/cgroup/cgroup.subtree_control
if grep -qw cpu /sys/fs/cgroup/cgroup.controllers; then
 grep -qw cpu /sys/fs/cgroup/cgroup.subtree_control || (echo +cpu > /sys/fs/cgroup/cgroup.subtree_control) || true
fi
mkdir -p "$cg"
echo $((MEM*1048576)) > "$cg/memory.max"
echo 0 > "$cg/memory.swap.max"
[ ! -f "$cg/memory.high" ] || echo $((MEM*1048576*9/10)) > "$cg/memory.high"
[ ! -f "$cg/cpu.weight" ] || echo 10 > "$cg/cpu.weight"
quota=$((CPU*cpus*1000))
managed=0
group="$cg"
if [ -f "$cg/cpu.max" ] && printf '%s 100000\n' "$quota" > "$cg/cpu.max"; then
 if grep -qw cpu "$cg/cgroup.subtree_control" || (echo +cpu > "$cg/cgroup.subtree_control"); then
  mkdir -p "$cg/workload"
  group="$cg/workload"
  if printf '%s 100000\n' "$quota" > "$group/cpu.max"; then managed=1; fi
 fi
fi
echo "BENCH_SYSTEM $(uname -m) $(uname -r) cpus=$cpus managed=$managed mem=$(awk '/^MemTotal:/{print $2}' /proc/meminfo)"
pid=0
stresspid=0
cleanup(){
 if [ "$stresspid" -gt 0 ]; then kill "$stresspid" 2>/dev/null || true; fi
 rm -f /tmp/bench-pressure
 if [ "$pid" -gt 0 ]; then kill "$pid" 2>/dev/null || true; fi
}
trap 'rc=$?; cleanup; if [ "$reported" = 0 ]; then echo "BENCH_FINISH $rc"; fi' EXIT
trap 'exit 130' INT TERM
readnum(){ if [ -r "$1" ]; then cat "$1"; else echo -1; fi; }
sample(){
 avail=$(awk '/^MemAvailable:/{print $2}' /proc/meminfo)
 rss=0
 if [ "$pid" -gt 0 ] && [ -r "/proc/$pid/status" ]; then rss=$(awk '/^VmRSS:/{print $2}' "/proc/$pid/status"); fi
 usage=$(awk '$1=="usage_usec"{print $2}' "$cg/cpu.stat")
 oom=$(awk '$1=="oom_kill"{print $2}' "$cg/memory.events")
 target=-1
 if [ -r "$group/cpu.max" ]; then
  target=$(awk -v n="$cpus" '$1!="max"{printf "%d",$1*100/($2*n)} $1=="max"{print -1}' "$group/cpu.max")
 fi
 echo "BENCH_SAMPLE $1 $(date +%s) $(readnum "$cg/memory.current") $(readnum "$cg/memory.peak") ${avail:-0} ${rss:-0} ${usage:-0} ${oom:-0} $target"
}
phase(){
 name="$1"; duration="$2"; busy="$3"
 if [ "$busy" = 1 ]; then
  dd if=/dev/zero of=/tmp/bench-pressure bs=1048576 count=24 2>/dev/null
  yes >/dev/null & stresspid=$!
 elif [ "$busy" = 2 ]; then
  # Allocate only reclaimable fixture-owned tmpfs bytes, below the
  # available headroom and filesystem limit. Never run the host out of RAM.
  total=$(awk '/^MemTotal:/{printf "%d",$2/1024}' /proc/meminfo)
  avail=$(awk '/^MemAvailable:/{printf "%d",$2/1024}' /proc/meminfo)
  reserve=$((total/8))
  [ "$reserve" -ge 32 ] || reserve=32
  count=$((avail-reserve-24))
  disk=$(df -k /tmp | awk 'END{printf "%d",$4/1024}')
  [ "$count" -le "$((disk-8))" ] || count=$((disk-8))
  [ "$count" -ge 16 ] || fail "insufficient safe memory stress headroom"
  dd if=/dev/zero of=/tmp/bench-pressure bs=1048576 count="$count" 2>/dev/null || fail "memory stress allocation"
  echo "BENCH_MEMORY_STRESS $name $count"
 fi
 echo "BENCH_PHASE $name"
 end=$(( $(date +%s)+duration ))
 while [ "$(date +%s)" -lt "$end" ]; do
  if [ "$pid" -gt 0 ] && ! kill -0 "$pid" 2>/dev/null; then
   echo "BENCH_CASE_FAILED early-exit-$name"
   break
  fi
  sample "$name"
  sleep 2
 done
 if [ "$stresspid" -gt 0 ]; then kill "$stresspid" 2>/dev/null || true; wait "$stresspid" 2>/dev/null || true; stresspid=0; fi
 rm -f /tmp/bench-pressure
}
# Exercise actual OpenWrt tmpfs/bind mount behavior in the disposable guest.
# The same mount planner is used by the package launcher.
/root/storage-smoke.sh || fail "storage smoke"
# Fail before measuring if the real parser, SQLite, TLS or adapter is broken.
env PROXY_LAB_ROUTER_BENCH=1 SUB_CHECK_TRUST_PRIVATE_NETWORK=1 SSL_CERT_FILE=/root/fixture.crt \
 /root/check-storage.test -test.run '^TestRouterFixturePreflight$' -test.v -test.timeout=3m || fail "fixture preflight"
# Only in this disposable guest: don't let the unconstrained preflight
# charge the executable's cached pages outside the measured cgroup.
sync
echo 3 > /proc/sys/vm/drop_caches
phase baseline-light 30 0
phase baseline-busy 30 1
if [ "$SMOKE" = 1 ]; then
 /root/launcher-smoke.sh || fail "volatile service launch"
 echo "BENCH_SMOKE_OK"
 reported=1
 echo "BENCH_FINISH 0"
 sync
 exit 0
fi
# Independent memory-pressure control with the checker not running.
# Same residual memory headroom and offered traffic as active phases.
phase baseline-memory 38 2
phase baseline-memory-recovery 50 0
mkdir -p /root/bench-data
(
 echo $$ > /dev/null
 # The child enters the same resource hierarchy as the packaged service.
 exec sh -c 'echo $$ > "$1/cgroup.procs"; shift; exec "$@"' sh "$group" \
 env GOMEMLIMIT="$((MEM*2/3))MiB" PROXY_LAB_MEMORY_CAP_MIB="$MEM" GOGC=50 PROXY_LAB_LOW_MEMORY="$([ "$MEM" -le 192 ] && echo 1 || echo 0)" \
 PROXY_LAB_ENGINE=catalog PROXY_LAB_STORAGE_MANAGED=1 PROXY_LAB_STORAGE_MODE=block PROXY_LAB_CATALOG_MAX_MIB=128 PROXY_LAB_STORAGE_RESERVE_MIB=8 PROXY_LAB_WRITE_BATCH_MS="$([ "$requested_cpu" = auto ] && echo 150 || echo 1000)" PROXY_LAB_CPU_CEILING="$CPU" PROXY_LAB_CPU_CORES="$cpus" \
 PROXY_LAB_CPU_MANAGED="$managed" PROXY_LAB_INITIAL_CPU_PERCENT="$INITIAL" \
 PROXY_LAB_ROUTER_BENCH=1 ROUTER_BENCH_CPU="$([ "$requested_cpu" = auto ] && echo 0 || echo "$CPU")" ROUTER_BENCH_SECONDS=600 ROUTER_BENCH_NODES="$NODES" \
 SUB_CHECK_AUDIT_DIR=/root/bench-data SUB_CHECK_TRUST_PRIVATE_NETWORK=1 \
 SSL_CERT_FILE=/root/fixture.crt PROXY_LAB_QUALITY_MIB_PER_HOUR=2048 \
 nice -n 10 /root/check-storage.test -test.run '^TestRouterPerformance$' -test.v -test.timeout=12m
) &
pid=$!
echo "BENCH_PHASE warmup"
# Real elapsed cold-start time and resource peaks remain in the report.
end=$(( $(date +%s)+310 ))
while [ "$(date +%s)" -lt "$end" ]; do
 sample warmup
 if [ -s /root/bench-data/bench-ready ]; then break; fi
 if ! kill -0 "$pid" 2>/dev/null; then break; fi
 sleep 2
done
# The atomic readiness file is the sole guest-side start condition.
if [ ! -s /root/bench-data/bench-ready ]; then
 touch /root/bench-data/bench-stop
 set +e
 wait "$pid"
 code=$?
 set -e
 pid=0
 sample final
 reported=1
 echo "BENCH_CASE_FAILED warmup"
 [ "$code" -ne 0 ] || code=1
 echo "BENCH_FINISH $code"
 exit 1
fi
# A ready marker alone must not start phases after the engine has exited.
kill -0 "$pid" 2>/dev/null || fail "engine exited after readiness"
phase light 42 0
phase busy 30 1
phase recovery 80 0
phase memory 38 2
phase memory-recovery 50 0
touch /root/bench-data/bench-stop
set +e
wait "$pid"
code=$?
set -e
pid=0
sample final
reported=1
echo "BENCH_FINISH $code"
sync
