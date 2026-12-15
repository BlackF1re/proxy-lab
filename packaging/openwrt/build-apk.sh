#!/usr/bin/env bash
set -Eeuo pipefail
version="$(cat VERSION)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
install -d "$tmp/root/usr/share/proxy-lab" "$tmp/root/usr/libexec" "$tmp/root/etc/init.d"
archive="dist/proxy-lab-$version-$TARGET-router.gz"
gzip -dc "$archive" > "$tmp/proxy-lab"
# The package contains only the release identity and exact payload digests,
# not a second compressed copy of the large Go executable.
printf '%s %s %s %s %s %s\n' "$version" "$TARGET" "$(wc -c < "$archive")" "$(wc -c < "$tmp/proxy-lab")" "$(sha256sum "$archive" | cut -d ' ' -f1)" "$(sha256sum "$tmp/proxy-lab" | cut -d ' ' -f1)" > "$tmp/root/usr/share/proxy-lab/payload.meta"
install -m0644 LICENSE NOTICE.md "$tmp/root/usr/share/proxy-lab/"
install -m0755 packaging/openwrt/proxy-lab.init "$tmp/root/etc/init.d/proxy-lab"
install -m0755 packaging/openwrt/proxy-lab-launch packaging/openwrt/proxy-lab-guard packaging/openwrt/proxy-lab-setup packaging/openwrt/proxy-lab-resources packaging/openwrt/proxy-lab-storage packaging/openwrt/proxy-lab-payload "$tmp/root/usr/libexec/"
install -m0644 packaging/openwrt/settings "$tmp/root/usr/share/proxy-lab/settings"
# Build a tiny privilege-drop trampoline separately from the checker.
export CGO_ENABLED=0 GOOS=linux GOARCH="$TARGET_ARCH"
if [[ "$GOARCH" == mips* ]]; then export GOMIPS=softfloat; fi
if [[ "$GOARCH" == arm ]]; then export GOARM="${TARGET_ARM:-7}"; fi
go build -trimpath -ldflags="-s -w" -o "$tmp/root/usr/libexec/proxy-lab-nnp" packaging/openwrt/nnp.go
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$tmp/key.pem" 2>/dev/null
openssl pkey -in "$tmp/key.pem" -pubout -out "$tmp/test.pem"
# Public verification key for the CI-only rootfs installation test.
cp "$tmp/test.pem" "dist/proxy-lab-test-$APK_ARCH.pem"
# Create fixture directory as the runner, so cleanup does not need sudo.
if [[ "$APK_ARCH" == aarch64_cortex-a53 ]]; then mkdir -p dist/.smoke; fi
# The feed independently re-signs these APKs with its pinned trusted key.
docker run --rm --platform linux/amd64 \
  -v "$tmp:/work" -v "$PWD/packaging/openwrt:/scripts:ro" -v "$PWD/dist:/out" \
  alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 sh -euc '
    mkdir /staging
    cp -a /work/root/. /staging/
    chown -R 0:0 /staging
    mkdir /keys; cp /work/test.pem /keys/key.pem
    make_package() {
      apk mkpkg --info name:proxy-lab --info "version:$1" --info "arch:$2" \
        --info "description:BlackFire Proxy Lab checker" --info "license:GPL-3.0-or-later" \
        --info "depends:ca-bundle firewall4 uclient-fetch" --script post-install:/scripts/post-install \
        --script post-upgrade:/scripts/post-upgrade --script pre-deinstall:/scripts/pre-deinstall \
        --files /staging --sign-key /work/key.pem --output "$3"
      apk --keys-dir /keys verify "$3"
      chmod a+r "$3"
    }
    make_package "$1-r0" "$2" "/out/proxy-lab-$1-r0_$2.apk"
    # An upgrade fixture with the same signing key is never published.
    if [ "$2" = aarch64_cortex-a53 ]; then
      mkdir -p /out/.smoke
      make_package "$1-r1" "$2" "/out/.smoke/proxy-lab-$1-r1_$2.apk"
    fi
  ' sh "$version" "$APK_ARCH"

# Prevent accidental reintroduction of the full checker into the system APK.
apk_bytes="$(wc -c < "dist/proxy-lab-$version-r0_$APK_ARCH.apk")"
printf 'Router bootstrap APK: %s bytes\n' "$apk_bytes"
test "$apk_bytes" -le 2097152 || { echo "bootstrap APK exceeds 2 MiB" >&2; exit 1; }
