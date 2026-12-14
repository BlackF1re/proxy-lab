# OpenWrt 25.12

Install from the signed [BlackF1re feed](https://github.com/BlackF1re/openwrt-repo) for your architecture. Prepare persistent storage (ext4/f2fs/btrfs/xfs).

```sh
apk update
apk add proxy-lab
uci set proxy-lab.main.mount='/mnt/storage'
uci set proxy-lab.main.directory='/mnt/storage/proxy-lab'
uci set proxy-lab.main.engine='catalog'
uci commit proxy-lab
/etc/init.d/proxy-lab enable
/etc/init.d/proxy-lab start
```

Open the panel through SSH forwarding:

```sh
ssh -L 18299:127.0.0.1:18299 root@ROUTER
```

Visit http://127.0.0.1:18299/admin. The API key is in `/mnt/storage/proxy-lab/state/config.yaml`. Select quality rules, continuous mode and the maximum CPU budget (75% by default).

The service uses a dedicated account, WAN-only IPv4 nftables isolation and a 96 MiB memory limit. The CPU ceiling defaults to 75%; the initial target is 35%. Use the [Router Performance Lab](router-performance.md) recommendation to tune `cpu_initial` and `memory_mib`. Change system limits in `/etc/config/proxy-lab` and restart the service. Upgrades and removal preserve state.

[Catalog architecture and settings](continuous-catalog.md).

> [!IMPORTANT]
> Use a trusted package feed, keep the panel private, and upgrade the managed VPS publisher before switching engines. Stop the old service and back up the database.

> [!WARNING]
> Validate sustained operation and memory use on your router before relying on the new engine unattended.
