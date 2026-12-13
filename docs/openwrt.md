# OpenWrt 25.12

Install the signed `proxy-lab` package from the BlackF1re feed when available for your architecture.

```sh
apk update
apk add proxy-lab
uci set proxy-lab.main.mount='/mnt/storage'
uci set proxy-lab.main.directory='/mnt/storage/proxy-lab'
uci commit proxy-lab
/etc/init.d/proxy-lab enable
/etc/init.d/proxy-lab start
```

The mount must already exist on persistent storage (ext4/f2fs/btrfs/xfs). Adjust memory and workers in `/etc/config/proxy-lab`. The service runs under a dedicated account, with a memory limit and a WAN-only IPv4 nftables policy. It is not started automatically at installation. Do not enable it on the same device alongside another heavy checker until resources have been measured.

Use SSH port forwarding from the desktop:

```sh
ssh -L 18299:127.0.0.1:18299 root@ROUTER
```

Open http://127.0.0.1:18299/admin and read the key locally in `/mnt/storage/proxy-lab/state/config.yaml`. Do not expose the panel publicly. Upgrades preserve data and restart only an enabled service. Removing the package leaves state intact.

The raw release APKs use a temporary build key; install from the trusted feed rather than trusting that temporary key. Actual router capacity must be validated before a large run.

The low-memory profile bounds candidate metadata to 8,192 unique configurations per round, decompressed subscriptions to 4 MiB, and uses small pipeline buffers. Oversized candidate rounds fail explicitly without silently publishing a partial result. Split huge catalogs or use a desktop until disk-backed streaming rounds have been validated. This is a resource guard, not a claim that a million-node round fits into 96 MiB.
