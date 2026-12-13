#!/usr/bin/env bash
set -euo pipefail
fixture=$(mktemp -d)
foreign="proxy-lab-fixture-${GITHUB_RUN_ID:-$$}"
cleanup() {
    if [[ -f "$fixture/sshd.pid" ]]; then sudo kill "$(cat "$fixture/sshd.pid")" || true; fi
    docker volume rm "$foreign" >/dev/null 2>&1 || true
    rm -rf "$fixture"
}
trap cleanup EXIT
if [[ ! -x /usr/sbin/sshd ]]; then
    sudo apt-get update -qq
    sudo apt-get install -y openssh-server
fi
sudo mkdir -p /run/sshd
ssh-keygen -q -t ed25519 -N '' -f "$fixture/host"
ssh-keygen -q -t ed25519 -N '' -f "$fixture/client"
printf '%s\n' 'Port 2222' 'ListenAddress 127.0.0.1' "HostKey $fixture/host" \
    "PidFile $fixture/sshd.pid" "AuthorizedKeysFile $fixture/client.pub" \
    'PasswordAuthentication no' 'StrictModes no' 'UsePAM yes' \
    "AllowUsers $USER" > "$fixture/sshd.conf"
sudo /usr/sbin/sshd -f "$fixture/sshd.conf" -E "$fixture/sshd.log"
docker volume create "$foreign" >/dev/null
export PROXY_LAB_VPS_TEST_SSH_KEY="$fixture/client"
PROXY_LAB_VPS_TEST_FINGERPRINT=$(ssh-keygen -lf "$fixture/host.pub" | cut -d ' ' -f 2)
export PROXY_LAB_VPS_TEST_FINGERPRINT
go test -tags=headless -mod=readonly ./app -run '^TestVPSDockerLifecycle$' -v
docker volume inspect "$foreign" >/dev/null
