#!/bin/sh
set -eu
fail(){ echo "OpenWrt smoke: $*" >&2; exit 1; }
version="${1:?version required}"
arch=aarch64_cortex-a53
pkg="/dist/proxy-lab-$version-r0_$arch.apk"
upgrade="/dist/.smoke/proxy-lab-$version-r1_$arch.apk"
grep -qx "$arch" /etc/apk/arch || echo "$arch" >> /etc/apk/arch
mkdir -p /etc/apk/keys
cp "/dist/proxy-lab-test-$arch.pem" /etc/apk/keys/proxy-lab-test.pem
apk update
# Intentionally exercise the real unbooted rootfs, not a pre-created lock dir.
echo "SMOKE: install signed APK"
apk add "$pkg"
check_install(){
  [ "$(id -u proxylab)" = 998 ] || fail "wrong UID"
  [ "$(id -g proxylab)" = 998 ] || fail "wrong GID"
  [ "$(grep -c '^proxylab:' /etc/passwd)" = 1 ] || fail "duplicate user"
  [ "$(grep -c '^proxylab:' /etc/group)" = 1 ] || fail "duplicate group"
  [ -f /etc/config/proxy-lab ] || fail "missing UCI config"
  [ -x /etc/init.d/proxy-lab ] || fail "missing init script"
  for f in setup launch guard nnp resources storage payload; do
    [ -x "/usr/libexec/proxy-lab-$f" ] || fail "missing $f"
  done
  if /etc/init.d/proxy-lab enabled; then fail "unexpected autostart"; fi
  apk info -L proxy-lab >/dev/null
  [ ! -e /usr/share/proxy-lab/proxy-lab.gz ] || fail "duplicate payload in package"
  mkdir -p /tmp/proxy-lab-smoke
  /usr/libexec/proxy-lab-payload /tmp/proxy-lab-smoke/proxy-lab /usr/share/proxy-lab/payload.meta "/dist/proxy-lab-$version-linux-arm64-router.gz"
  test -x /tmp/proxy-lab-smoke/proxy-lab
  /usr/libexec/proxy-lab-payload /tmp/proxy-lab-smoke/proxy-lab /usr/share/proxy-lab/payload.meta "/does-not-exist"
  rm -rf /tmp/proxy-lab-smoke
}
check_install
# Verify the common setup is idempotent, and upgrade never overwrites config.
printf '\n# smoke-retain-config\n' >> /etc/config/proxy-lab
before="$(sha256sum /etc/config/proxy-lab)"
/usr/libexec/proxy-lab-setup
echo "SMOKE: upgrade signed APK"
apk add "$upgrade"
apk info -v | grep -Fx "proxy-lab-$version-r1"
check_install
[ "$(sha256sum /etc/config/proxy-lab)" = "$before" ] || fail "upgrade overwrote config"
echo "SMOKE: uninstall"
apk del proxy-lab
if apk info -e proxy-lab; then fail "package still installed"; fi
[ "$(sha256sum /etc/config/proxy-lab)" = "$before" ] || fail "uninstall removed config"
echo "SMOKE: reinstall"
apk add "$pkg"
check_install
[ "$(sha256sum /etc/config/proxy-lab)" = "$before" ] || fail "reinstall overwrote config"
echo "OPENWRT-SMOKE-OK"
