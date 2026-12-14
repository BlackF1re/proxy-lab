# Router Performance Lab

Run **Router Performance Lab** in GitHub Actions. The workflow also runs on relevant pull requests.

## Test environment

OpenWrt 25.12.6, QEMU Malta MIPS32 little-endian, 256 MiB RAM, one emulated CPU, persistent ext4. The benchmark uses the hEX toolchain and actual catalog engine. An isolated LAN/WAN fixture forwards traffic through the guest firewall; no external proxy or test service is used.

Profiles on the same runner: CPU 25/35/50/75% at 96 MiB; RAM 80/96/112 MiB at 35%. Each starts with a fresh guest and 100 deterministic 100-node source snapshots (5% eligible, 5% available but wrong content, 90% unavailable). A 2,000-node quick run is available.

## Phases

1. End-to-end fixture preflight (HTTPS, streaming parser, SQLite, availability, quality).
2. Light and busy routing baselines, checker stopped.
3. Cold start (up to 300 s) until the real engine publishes an eligible node and atomically writes the shared readiness marker. Record startup time and resource peaks.
4. Light routing, checker running.
5. Competing CPU and RAM load + higher routed traffic.
6. Recovery to light traffic.

The summary reports cgroup peak/mean memory, RSS, system memory reserve, CPU time, rate, classification coverage and errors, dynamic target, p95/p99 RTT, packet loss and throughput. CSV samples and raw traces are Actions artifacts.

## Select a profile

Reject incomplete, OOM, misclassification, insufficient RAM reserve and routing-regression cases. A rejected profile does not stop the remaining profiles. An infrastructure error invalidates the final recommendation. Among feasible profiles within 10% of the highest measured probe rate, choose the smallest memory and CPU ceiling. The report exports `recommendation.json`.

Apply the candidate initial target via `proxy-lab.main.cpu_initial`, ceiling via `proxy-lab.main.cpu_ceiling`, and memory via `proxy-lab.main.memory_mib`; restart the service. The runtime adjusts from that point using Linux pressure and transit counters.

> [!IMPORTANT]
> Malta is not a cycle-accurate MT7621A model. The benchmark validates the MIPS engine, resource envelope and forwarding behavior in an emulated system. Calibrate throughput and final limits on the physical hEX. Offloaded traffic may bypass Linux forwarding counters.

[Kernel PSI](https://docs.kernel.org/accounting/psi.html) · [cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html) · [OpenWrt Malta images](https://downloads.openwrt.org/releases/25.12.6/targets/malta/le/).
