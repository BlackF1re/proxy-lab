# OpenWrt 25.12 storage-aware deployment (development branch)

The signed APK is a small service/launcher plus a pinned release descriptor. On first explicit service start it verifies and materializes the exact upstream router-only gzip payload. No large compressed copy is stored in overlay. The launcher can reuse a previously verified binary on persistent storage; a RAM-backed binary is fetched again after reboot. Initial download requires WAN connectivity and sufficient space for the executable and reserved working storage (streamed decompression, no archive copy). There is no unsigned fallback and no automatic formatting, extroot setup or repartitioning.

## Install

Use the signed [feed](https://github.com/BlackF1re/openwrt-repo). The service is not enabled automatically.

```sh
apk update
apk add proxy-lab
uci set proxy-lab.main.mount='auto'
uci set proxy-lab.main.directory='auto'
uci set proxy-lab.main.engine='catalog'
uci set proxy-lab.main.catalog_max_mib='auto'
uci commit proxy-lab
/etc/init.d/proxy-lab start
```

Open the loopback web panel through SSH forwarding (`ssh -L 18299:127.0.0.1:18299 root@ROUTER`). The API key and preferences are in `/etc/proxy-lab/config.yaml`; quality and lab policy JSON files are beside it. Only explicit settings are retained on the internal overlay. Output, cache, telemetry and catalog publication generations are bounded RAM files. New router installs default to the continuous catalog engine; legacy round mode requires persistent storage. On a reboot the catalog regenerates publications from fresh, eligible evidence. A previously published remote generation remains subject to its original expiry. Existing persistent catalog data is not deleted. On first migration the configuration is copied from the old state directory when it exists; inspect the original if switching disks.

| Layout | Auto policy |
|---|---|
| Local ext4/f2fs/btrfs/xfs block root, extroot or separate mounted disk under /mnt or /media | Private data directory on selected filesystem; pinned bind mount |
| Large UBIFS | Conservative flash budget and longer batching |
| SPI NOR/JFFS2, no eligible disk, or explicit volatile | Bounded tmpfs; persistent preferences only; catalog and binary lost on reboot |
| Explicit mount missing/read-only/too small | Fail without falling back into overlay |

Only mounted local POSIX filesystems are eligible. Set `mount` to an exact mountpoint to override selection; leave `directory=auto` for its private proxy-lab subdirectory. With no suitable local disk, the launcher selects volatile mode **only when there is enough RAM to hold the compact executable and a bounded catalog, after reserving resources for the router**. A small router that cannot fit even this envelope is not supported as a full checker; use a different host. Volatile mode is not persistent and cannot retain a million-config catalog.

Storage budgets are calculated from available space with a reserve; explicit numeric settings are ceilings. Active catalog growth stops before the reserve is exhausted. The database has a page ceiling, and high-frequency job writes are grouped into transactions. Storage pressure may pause discovery and probes; previously published evidence expires normally.

Do not switch a running service's storage. Stop first, back up data and upgrade the managed VPS publisher before enabling the catalog engine. Test sustained forwarding, RAM, disk exhaustion and unplug behavior on the physical device before enabling automatic startup. [Catalog architecture](continuous-catalog.md).

The router-specific payload uses upstream Mihomo's `no_tailscale,no_zerotier,no_easytier` build tags; those three mesh protocols are excluded from new source snapshots on routers. Desktop ZIPs keep the full build. The new release publishes five additional gzip payloads with the existing signed APKs and verified SHA256SUMS. The full runtime still has a minimum RAM requirement; insufficient RAM can rule out local checking.

The Router Storage Lab checks topology selection, payload integrity, SQLite page exhaustion and transaction coalescing; it records process write bytes and fsync/fdatasync counts for identical direct/batched workloads. The Router Performance Lab additionally checks real bounded tmpfs and bind mount behavior in OpenWrt, and runs its catalog with the write batcher enabled. A logical catalog ceiling pauses discovery earlier than the physical disk reserve; revalidation can continue while sufficient working space remains. Under catalog pressure old diagnostic observations may be deleted early. Clean SIGTERM drains active workers within the 25-second shutdown budget. Forced power loss may lose recent observations; volatile mode loses the entire catalog on reboot.

The MIPS VM smoke additionally starts the actual service in volatile mode using an offline hash-verified router payload, checks the web panel, privilege drop, no-new-privileges, and clean SIGTERM. This is not a hardware endurance test.

Managed SQLite uses a 75% main-file page budget, a 55% admission watermark, capped individual source snapshots, grouped writes and an explicit WAL checkpoint watermark. An incomplete snapshot cannot remove missing members or certify them through HTTP validators. Saturation restricts new acquisitions but allows revalidating existing snapshots; small maintenance batches reclaim obsolete acquisition policies and aged confirmed failures. Detailed managed observations retain the last three per kind and configuration, while rolling eligibility samples remain in the job table. Legacy round finalization no longer writes the duplicate membership table; existing copies are not destroyed automatically. WAL watermarks are pre-transaction admission thresholds, not hard upper bounds on an active SQLite transaction. Never delete a WAL manually.

Managed preference changes use deterministic gzip in /etc/proxy-lab/lab-control.json.gz, with a 2 MiB expanded request limit and 256 KiB persistent compressed limit. Previous plain lab-control.json is read as a fallback until the first save. This reduces space and write amplification for large source lists. A bounded RAM spool may retain only a partial source snapshot; the router is not expected to hold the entire multi-million-entry collection.

Large source snapshots are consumed in rotating windows. The next offset is persisted with the partial snapshot, wraps after the tail, and never implies an authoritative deletion. This allows a bounded router to explore later parts of large sources without holding the complete source's expanded candidate list.

## Local network subscriptions

In the panel, enable local network sharing under Subscriptions and publishing and save. The separate subscription listener uses TCP 18300 by default and tokenized links, not the admin port. The default LAN zone normally permits input; if your firewall policy blocks it, allow the configured port only from trusted LAN/private VPN zones. Do not open it to WAN. Routed downstream RFC1918 networks and tailnet IPv4/ULA peers are accepted, provided the route and input firewall permit them. The checker does not alter firewall or VPN configuration. HTTP is unencrypted outside an encrypted tunnel. The subscription token is independent of the admin API key.
