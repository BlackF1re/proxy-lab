#!/usr/bin/env bash
set -Eeuo pipefail
version="$(cat VERSION)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
install -d "$tmp/root/usr/share/proxy-lab" "$tmp/root/usr/libexec" "$tmp/root/etc/init.d"
unzip -q "dist/proxy-lab-$version-$TARGET.zip" proxy-lab -d "$tmp"
gzip -n -c "$tmp/proxy-lab" > "$tmp/root/usr/share/proxy-lab/proxy-lab.gz"
sha256sum "$tmp/proxy-lab" | cut -d ' ' -f1 > "$tmp/root/usr/share/proxy-lab/binary.sha256"
install -m0644 LICENSE NOTICE.md "$tmp/root/usr/share/proxy-lab/"
install -m0755 packaging/openwrt/proxy-lab.init "$tmp/root/etc/init.d/proxy-lab"
install -m0755 packaging/openwrt/proxy-lab-launch packaging/openwrt/proxy-lab-guard "$tmp/root/usr/libexec/"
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
# The feed independently re-signs these APKs with its pinned trusted key.
docker run --rm --platform linux/amd64 \
  -v "$tmp:/work" -v "$PWD/packaging/openwrt:/scripts:ro" -v "$PWD/dist:/out" \
  alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 sh -euc '
    mkdir /staging
    cp -a /work/root/. /staging/
    chown -R 0:0 /staging
    mkdir /keys; cp /work/test.pem /keys/key.pem
    apk mkpkg --info name:proxy-lab --info "version:$1-r0" --info "arch:$2" \
      --info "description:BlackFire Proxy Lab checker" --info "license:GPL-3.0-or-later" \
      --info "depends:ca-bundle firewall4" --script post-install:/scripts/post-install \
      --script post-upgrade:/scripts/post-upgrade --script pre-deinstall:/scripts/pre-deinstall \
      --files /staging --sign-key /work/key.pem --output "/out/proxy-lab-$1-r0_$2.apk"
    apk --keys-dir /keys verify "/out/proxy-lab-$1-r0_$2.apk"
    chmod a+r "/out/proxy-lab-$1-r0_$2.apk"
  ' sh "$version" "$APK_ARCH"
