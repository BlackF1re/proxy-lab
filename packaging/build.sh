#!/usr/bin/env bash
set -Eeuo pipefail
version="$(cat VERSION)"
mkdir -p dist
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
case "$TARGET_OS" in
  linux|windows) ;;
  *) echo "Unsupported target OS: $TARGET_OS (Linux and Windows only)" >&2; exit 1 ;;
esac
export GOOS="$TARGET_OS" GOARCH="$TARGET_ARCH" CGO_ENABLED=0
if [[ "$TARGET_ARCH" == arm ]]; then export GOARM="${TARGET_ARM:-7}"; fi
tags=headless
ld="-s -w -X main.Version=$version -X main.CurrentCommit=$(git rev-parse --short HEAD)"
exe=proxy-lab
[[ "$GOOS" != windows ]] || exe=proxy-lab.exe
if [[ -n "${TOOLCHAIN:-}" ]]; then
  filename="openwrt-toolchain-25.12.6-${TOOLCHAIN_NAME}_gcc-14.3.0_musl.Linux-x86_64.tar.zst"
  curl -fSL --retry 4 "https://downloads.openwrt.org/releases/25.12.6/targets/$TOOLCHAIN/$filename" -o "$stage/toolchain.tar.zst"
  printf '%s  %s\n' "$TOOLCHAIN_SHA" "$stage/toolchain.tar.zst" | sha256sum -c -
  tar --zstd -xf "$stage/toolchain.tar.zst" -C "$stage"
  export CC="$(find "$stage" -name '*-openwrt-linux-musl-gcc' -o -name '*-openwrt-linux-musl-gcc-14.3.0' | head -n1)"
  test -x "$CC"
  export STAGING_DIR="$(dirname "$(dirname "$CC")")"
  export PATH="$(dirname "$CC"):$PATH"
  export GOMIPS=softfloat CGO_ENABLED=1
  tags=headless,sqlite_cgo,netgo,osusergo,sqlite_omit_load_extension
  ld="$ld -linkmode external -extldflags=-static"
  test_tags="$tags"
  if [[ -n "${ROUTER_APK:-}${ROUTER_TEST:-}" ]]; then test_tags="$tags,no_tailscale,no_zerotier,no_easytier,router_lite"; fi
  go test -c -tags="$test_tags" -mod=readonly -ldflags='-linkmode external -extldflags=-static' -o dist/check-storage.test ./check
fi
go build -tags="$tags" -mod=readonly -trimpath -buildvcs=false -ldflags="$ld" -o "$stage/$exe" .
cp LICENSE NOTICE.md "$stage/"
(cd "$stage"; zip -q "$OLDPWD/dist/proxy-lab-$version-$TARGET.zip" "$exe" LICENSE NOTICE.md)
file "$stage/$exe"
if [[ -n "${ROUTER_APK:-}" ]]; then
  router_tags="$tags,no_tailscale,no_zerotier,no_easytier,router_lite"
  go build -tags="$router_tags" -mod=readonly -trimpath -buildvcs=false -ldflags="$ld" -o "$stage/proxy-lab-router" .
  gzip -n -c "$stage/proxy-lab-router" > "dist/proxy-lab-$version-$TARGET-router.gz"
  full_size="$(wc -c < "$stage/$exe")"
  router_size="$(wc -c < "$stage/proxy-lab-router")"
  printf 'Full binary: %s bytes; router binary: %s bytes\n' "$full_size" "$router_size"
  test "$router_size" -lt "$full_size" || { echo "router build is not smaller" >&2; exit 1; }
fi
