#!/usr/bin/env bash
# QEMU is an Ubuntu package; unrelated runner repositories must not affect CI.
set -euo pipefail
case "${1:-}" in
  qemu-user|qemu-user-static) package="$1" ;;
  *) echo "Expected qemu-user or qemu-user-static" >&2; exit 2 ;;
esac
source_file=/etc/apt/sources.list.d/ubuntu.sources
if [[ ! -s "$source_file" ]]; then
  echo "Expected official Ubuntu deb822 sources: $source_file" >&2
  exit 1
fi
# Use only the runner's signed Ubuntu archive (including updates/security).
# Keep normal signature checks and fail when any selected index fails.
apt_options=(
  -o "Dir::Etc::sourcelist=$source_file"
  -o "Dir::Etc::sourceparts=-"
  -o "Acquire::Retries=3"
  -o "APT::Update::Error-Mode=any"
)
sudo apt-get "${apt_options[@]}" update -qq
sudo apt-get "${apt_options[@]}" install -y --no-install-recommends "$package"
case "$package" in
  qemu-user) command -v qemu-mips; command -v qemu-mipsel ;;
  qemu-user-static) command -v qemu-aarch64-static ;;
esac
