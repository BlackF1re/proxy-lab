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

Visit http://127.0.0.1:18299/admin. The API key is in `/mnt/storage/proxy-lab/state/config.yaml`. Select quality rules, continuous mode and the optional CPU ceiling (0 = automatic).

The catalog service uses a dedicated account, WAN-only IPv4 nftables isolation, nice +10, low cgroup CPU weight and a hard memory cap calculated from Linux MemTotal/MemAvailable at startup. CPU starts at 20% and adapts to measured pressure; the Go soft memory target and concurrency change at runtime. Set `memory_mib`, `cpu_ceiling` and `cpu_initial` to `auto` to enable automatic sizing. Existing numeric settings are retained as optional bounds; the memory cap is clamped to safe startup headroom. The service refuses to start if fewer than 64 MiB can safely be assigned. The [Router Performance Lab](router-performance.md) validates behavior, not a universal optimal profile. Change system limits in `/etc/config/proxy-lab` and restart the service. Upgrades and removal preserve state.

### Upgrade from 0.1.x

The existing UCI configuration is preserved during package upgrades. Existing numeric CPU and memory settings continue to act as bounds. To explicitly opt into the automatic envelope for catalog mode:

```sh
uci set proxy-lab.main.memory_mib='auto'
uci set proxy-lab.main.cpu_ceiling='auto'
uci set proxy-lab.main.cpu_initial='auto'
uci commit proxy-lab
/etc/init.d/proxy-lab restart
```

Set the optional CPU ceiling in the web panel to 0 (automatic) as well. The legacy round engine remains the default; switching engines is a separate explicit decision.

[Catalog architecture and settings](continuous-catalog.md).

> [!IMPORTANT]
> Use a trusted package feed, keep the panel private, and upgrade the managed VPS publisher before switching engines. Stop the old service and back up the database.

> [!WARNING]
> Validate sustained operation and memory use on your router before relying on the new engine unattended.

For a standalone Linux deployment, use a dedicated service/cgroup when possible. The executable lowers its Linux thread priority to nice +10 in catalog mode; systemd may additionally use `Nice=10`, `CPUWeight=10`, `IOWeight=10` and an administrator-owned memory ceiling. The application does not modify unrelated cgroups or host sysctls. Without a writable dedicated CPU quota it uses adaptive admission only; hard OOM isolation requires the service cgroup.
