# Proxy Lab 0.2.0

## Continuous catalog (opt-in)

- Persistent deduplicated SQLite catalog, conditional refresh, independent availability and quality queues, failure confirmation, durable leases and restart recovery.
- Rolling eligibility and expiry-aware publication locally and to the managed VPS.
- Automatic Linux resource sizing, adaptive CPU and Go memory targets, worker admission, low process priority and routing protection on OpenWrt.
- Updated bilingual web console and catalog diagnostics.

## Upgrade

The legacy round engine remains the default. Existing package configuration and data are retained. Back up state and upgrade the managed VPS publisher before enabling the new engine. Follow [catalog setup](continuous-catalog.md) and [OpenWrt upgrade instructions](openwrt.md). Existing numeric resource limits remain optional ceilings; opt into automatic sizing explicitly if upgrading an existing configuration.

## Verification and limits

The tested implementation at `cdc26e6` passed [all 18 standard CI jobs](https://github.com/BlackF1re/proxy-lab/actions/runs/49330359153) and [all four OpenWrt adaptation scenarios](https://github.com/BlackF1re/proxy-lab/actions/runs/49330359279), including 192/256/512 MiB automatic envelopes and a manual limit. The suite observed no packet loss, OOM kills, NIC watchdogs or classification errors. Peak measured cgroup usage was 52.5 MiB. The scale suite exercises one million configurations and ten million memberships.

OpenWrt tests used a one-vCPU Malta/MIPS emulator with up to 4 Mbit/s forwarded traffic, not a physical hEX. Physical-device sustained throughput, hardware offload and prolonged operation remain to be validated. Standalone Linux without a dedicated cgroup has adaptive admission rather than hard memory isolation.
