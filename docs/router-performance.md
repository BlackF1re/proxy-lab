# Router Performance Lab

Run **Router Performance Lab** in GitHub Actions. It also runs on relevant pull requests. No universal CPU/RAM optimum is selected or applied.

## Test environment

OpenWrt 25.12.6, QEMU Malta MIPS32 little-endian, one emulated CPU and fresh persistent ext4. Actual catalog engine, hEX toolchain, isolated LAN/WAN fixture and real forwarded packets. Three automatic configurations (192, 256, 512 MiB guest RAM) and one manual safety ceiling (256 MiB guest, 35% CPU, 80 MiB RAM). Each uses the exact packaged Linux sizing helper and starts at an automatically chosen conservative CPU target. Deterministic subscriptions: 5% good, 5% available but wrong content, 90% dead. 

## Phases

1. End-to-end fixture preflight (HTTPS, parser, SQLite, availability, quality).
2. Baseline light/busy routing with checker stopped.
3. Bounded cold start until first real publication.
4. Light load, competing CPU plus RAM pressure and busy forwarded traffic, recovery, then an independent bounded tmpfs memory pressure/recovery phase.
5. Record effective CPU ceiling and target per phase, actual guest memory, cgroup usage, RSS, CPU time, classification, throughput and routing latency/loss.

All cases must pass. A controller that never grows, fails to yield or fails to recover cannot pass the suite. Incomplete measurements, OOM, unsafe memory envelopes, classification errors and routing regression fail CI; raw artifacts are retained. The independent memory phase observes the Go memory target via governor.csv. Deterministic unit tests also cover memory pressure and insufficient startup headroom.

The hard memory cap is set by the privileged launcher and bounds all process memory; runtime adapts Go's soft target and admission within that cap. Manual caps are optional overrides, not recommended profiles. The parent CPU cgroup and nice +10 protect competing processes.

> Malta is not a cycle-accurate MT7621A model. Actual throughput and behavior under physical WAN saturation and hardware offload require device validation. No software controller can guarantee against arbitrary competing memory allocations, kernel failures or traffic bursts. 

[Kernel PSI](https://docs.kernel.org/accounting/psi.html) · [cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html).

The guest uses the release-matched, SHA-256-pinned e1000 kernel module rather than PCnet, whose TX watchdog reset in prior trials. Routing measurements use independently timed UDP sender/receiver processes and ICMP; each phase has separate endpoint logs. Missing results, real packet loss, insufficient offered load or NIC watchdog resets fail the suite rather than aborting the remaining measurements.

Before the full four-case suite, a separate smoke run boots a 256 MiB guest, installs the hash-pinned network module, checks the actual parser/SQLite/TLS/adapter, and measures both forwarding baselines. A failure stops the long sweep and retains the exact startup error and serial trace. The isolated guest accepts only the SHA-256-pinned local E1000 APK in a single offline transaction (the release key is absent from the base rootfs); no installed-device package trust policy is modified. The smoke result is not a substitute for the four full workload cases.
