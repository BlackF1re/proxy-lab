#!/bin/sh
# Runs only in the isolated OpenWrt VM. No physical mounts or host writes.
set -eu
base=/tmp/proxy-lab-storage-test
disk=/root/proxy-lab-storage-test
mkdir -p "$base/src" "$base/pinned" "$base/ram" "$disk"
cleanup(){
 umount "$base/pinned" 2>/dev/null || true
 umount "$base/src" 2>/dev/null || true
 umount "$base/ram" 2>/dev/null || true
 rm -rf "$base" "$disk"
}
trap cleanup EXIT
# Small RAM filesystem must fail bounded writes rather than consume all RAM.
mount -t tmpfs -o size=1m,nosuid,nodev storage-smoke "$base/ram"
if dd if=/dev/zero of="$base/ram/too-large" bs=1048576 count=2 2>/dev/null; then
 echo "tmpfs did not enforce capacity" >&2; exit 1
fi
rm -f "$base/ram/too-large"
umount "$base/ram"
# Real ext4 backing, exposed as a removable-mount-shaped path.
mount --bind "$disk" "$base/src"
plan="$(/root/proxy-lab-storage "$base/src")"
case "$plan" in "block $base/src "*) ;; *) echo "unexpected block plan $plan"; exit 1;; esac
mount --bind "$base/src" "$base/pinned"
umount "$base/src"
if /root/proxy-lab-storage "$base/src" >/dev/null 2>&1; then
 echo "accepted missing mount" >&2; exit 1
fi
# Pinned path must still reference original backing, never empty fallback.
echo verified > "$base/pinned/probe"
test "$(cat "$disk/probe")" = verified
test ! -e "$base/src/probe"
test "$(/root/proxy-lab-storage volatile)" = "volatile - 0 8 100"
echo "BENCH_STORAGE_SMOKE_OK"
