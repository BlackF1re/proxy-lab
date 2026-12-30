# Continuous catalog engine

## Start

1. The catalog engine is the default on desktop and [OpenWrt](openwrt.md).
2. Select subscription input, local saving, continuous mode and quality rules. Disable full rounds and skipped probes.
3. Leave the CPU budget at 0 (automatic) in the web panel and start. Set a nonzero ceiling only when an explicit administrative limit is needed.

> [!IMPORTANT]
> Use one writer per data directory. Select sources and quality rules, then start the catalog. The requested running state survives clean shutdown and reboot (even with volatile catalog data); an explicit stop remains persistent. The experimental round engine is not the production mode.

## Pipeline

```mermaid
flowchart LR
  A[Sources] --> B[SQLite catalog]
  B --> C[Availability]
  C --> E[Fresh HTTPS pool]
  C --> D[Quality rules]
  D --> G[Custom profiles]
  G --> F
  E --> F[Local / VPS]
  C -->|Retry| B
  D -->|Retry| B
```

- Conditional source refresh, deduplication, partial-snapshot recovery and adaptive backoff.
- Availability requires two independent HTTPS successes, including a validated public IP or a page marker. An isolated router performance fixture uses its local endpoint only. On first upgrade, previously live rows require revalidation before inclusion and the subscription may temporarily shrink to zero.
- Quality: content, stability, latency and throughput under the configured rules. Negative observations require a healthy control path and an unpressured checker. Inconclusive checks are retried without renewing previous evidence.
- Persistent leases, recovery after interruption, source/network/policy-scoped observations.
- Independent expiry of source, availability and quality evidence. Global publishes configurations with fresh successful HTTPS probes and active sources, independently of optional speed tests. Preferred also requires a measured public egress IP and a matching country. Custom quality profiles continue to require the quality policy. Per-node expiry is enforced on local and managed VPS endpoints.
- Incremental retention: observations and stale snapshots 30 days, orphan quarantine 7 days, three publication generations.

## Resources

The OpenWrt launcher grants the service group traversal of its own cgroup directories. The parent CPU ceiling remains root-owned. The service can change the child quota within that ceiling. If delegation fails, the software controller scales concurrency proportionally on CPU overshoot. Network congestion, competing traffic and critical memory pressure retain priority. Check cpu_hard_limit for successful child quota control, quota_throttled_percent for the fraction of throttled periods in the last sample, and gc_cpu_fraction for the Go runtime GC share since startup.

The CPU slider is an optional ceiling (0 = automatic). The governor normally starts at 20%, samples Linux every two seconds, decreases quickly under pressure and recovers slowly. It reserves 20% CPU capacity and at least 32 MiB (or 12.5%) system memory when possible. It uses MemAvailable, PSI, softirq, softnet and forwarding counters. Heavy transfers pause during sustained transit traffic; critical pressure cancels running work without failed observations. On OpenWrt the launcher sizes a hard memory cap from installed and available RAM at startup; runtime adjusts the CPU quota, Go memory target and worker admission. Nice +10 and low cgroup scheduler weight give foreground work priority. A numeric setting is an optional administrative bound, not a benchmark-derived optimum.

| Setting | Environment | Default |
| --- | --- | --- |
| `cpu_ceiling` (OpenWrt) | `PROXY_LAB_CPU_CEILING` | 60% on new OpenWrt installs |
| `cpu_initial` (OpenWrt) | `PROXY_LAB_INITIAL_CPU_PERCENT` | auto (20% starting target) |
| Forwarding threshold | `PROXY_LAB_FORWARD_BUSY_PPS` | 250 packets/s per CPU (low-memory mode) |
| `memory_mib` (OpenWrt) | Go memory limit + cgroup | auto (safe startup envelope, 64–2048 MiB) |
| `catalog_max_mib` | `PROXY_LAB_CATALOG_MAX_MIB` | auto on managed OpenWrt; 8192 elsewhere |
| `quality_refresh_minutes` | `PROXY_LAB_QUALITY_REFRESH_MINUTES` | 360 |
| `quality_mib_per_hour` | `PROXY_LAB_QUALITY_MIB_PER_HOUR` | 0 (unlimited) |
| `health_url` | `PROXY_LAB_HEALTH_URL` | https://example.com/ |

In the load panel, a blank traffic field inherits the launcher setting. Zero disables the hourly quality budget. A positive integer in MiB/h must cover at least one complete check. CPU zero removes the optional application cap while retaining adaptive routing protection and the service ceiling. Existing installations retain explicit UCI values. The hEX upgrade preset in scripts/hex-budgets.uci applies before service startup.

Probe leases are issued in batches of 8-48, with approximate shares of 50% discovery, 30% live, 15% confirmation and 5% failed. When confirmations lag by a minute, discovery yields part of its allocation and keeps one third of the batch. Unused live slots go to confirmations first. Discovery uses a bounded FIFO window ranked by recent source and transport yield. Speed checks share one separate slot.

A reachable direct HTTPS target allows negative observations during regional filtering. All controls failing defers negative decisions. A new endpoint has 3 seconds for the initial screen. A confirmation starts two requests and races alternatives halfway through its 6-8 second budget. Two HTTPS responses including a known page are required first. A fresh connection must then retrieve a known page again. For VLESS, VMess, Trojan, plain SS and Hysteria2 the second pass uses the exported URI parsed by Mihomo. A working original with a failed export remains eligible for YAML only. This approximates Happ compatibility. Exit country lookup uses additional providers in the background. Managed routers schedule live checks within 5 minutes subject to capacity and expire results after 12 minutes. Existing live records require revalidation on migration. Publications are evaluated every 16 seconds under normal load.

Small routers with at least 64 MiB in their memory envelope admit up to 128 probe workers. Growth above 32 requires memory usage below 65%. Administrative CPU ceilings still apply. Compare new_probe_rate, new_web_passes, oldest_probe_at, queue_wait_ms, web_probe_ms and write_ms with traffic, pressure, OOM counters and forwarding latency on the actual device. Chronic failures (6 or more) use an adaptive 7–180 day retry horizon.

Low-memory mode uses one in-flight source, a disk spool for common YAML and URI lists, and streaming content verification. Publications have byte budgets. If the fresh pool exceeds its byte budget, the previous generation retains its original expiry.

> [!NOTE]
> The router catalog streams common URI lists, Base64 and block-style Clash proxies up to 32 MiB through a rotating disk window. Streamed imports are partial and cannot retire unseen entries. Complex full-document decoding remains bounded. Split unsupported large documents at the source.

## Verification

`PROXY_LAB_CATALOG_SCALE=1 go test -tags=headless ./check -run '^TestCatalogScale$' -v -timeout=25m`

CI covers one million configurations, ten million memberships, recovery, selection, expiry and resource control. The separate [Router Performance Lab](router-performance.md) validates automatic adaptation and forwarding under competing CPU/RAM load; it does not choose a fixed deployment profile.

> [!WARNING]
> Validate peak memory, WAN throughput, resource contention and recovery on the target router before making the engine the default.

## Design references

[Netflix concurrency-limits](https://github.com/Netflix/concurrency-limits) · [Kubernetes probes](https://kubernetes.io/docs/concepts/configuration/liveness-readiness-startup-probes/) · [Prometheus blackbox exporter](https://github.com/prometheus/blackbox_exporter) · [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html) · [Mihomo](https://github.com/MetaCubeX/mihomo).

## Bounded router catalogs
Managed OpenWrt deployments limit one source transaction and retain at most three detailed observations per kind per configuration on subsequent writes. The rolling quality window is independent. Source snapshots truncated by the storage budget are partial, not authoritative; a full catalog can continue refreshing existing members and revalidating its pool. Aged confirmed failures and superseded acquisition scopes are reclaimed incrementally under pressure. This is a bounded working set, not a complete copy of the Internet's public configurations.

Managed source windows persist a per-source ordinal cursor and wrap after the tail. The source may change between windows; the cursor is a best-effort exploration position, not a proof of complete snapshot coverage. Only a complete untruncated snapshot can renew its HTTP validators or remove absent members.

## Publication

Catalog availability workers attempt a short HTTPS exit lookup through each passing proxy. Names use the measured exit country and IP. When no country is known, the label shows `🌐Unknown`, and a stable short configuration ID is used when the exit IP is unavailable. The default name format is `🇺🇸USA | 203.0.113.42 | vless+reality`.

Local network sharing is optional in **Subscriptions and publishing**. It opens a separate subscription-only listener (default TCP 18300). The admin panel remains on loopback. It accepts actual socket peers in RFC1918, IPv6 ULA, loopback and 100.64.0.0/10, and requires a randomly generated independent URL token. Copy the Global, Preferred or custom profile URL displayed for the reachable LAN or private VPN address. Routed downstream networks work when routing and firewall policy allow it. No WAN port forwarding is needed or configured. HTTP is unencrypted; use a trusted LAN or encrypted private VPN. Disabling and re-enabling sharing revokes old URLs.

Managed VPS deployment and attachment enable automatic publication. Freshness is based on the original observations, not download time. A subscription is a snapshot; clients must refresh it to receive changes.

The catalog retains bounded publication generations and per-node evidence in SQLite. Large diagnostic round CSVs (nodes, memberships and detailed quality) are disabled by default; select the explicit diagnostics checkbox only when using experimental round mode. Aggregate source and quality reports remain available in round mode.

Desktop catalog storage is also bounded by `PROXY_LAB_CATALOG_MAX_MIB` (default 8192 MiB); the main-file ceiling is 75% and the used-page discovery watermark is 55%. At saturation, aged failures and retired acquisition scopes are reclaimed incrementally. Desktop source commits have larger rotating windows than routers. Publication staging directories abandoned by a crashed process are removed under the engine lock. Successful VPS delivery progress is a volatile hint; retrying an identical manifest after a restart is idempotent. Publisher credentials and preferences remain persistent, not a constantly rewritten delivery cursor.

## Router throughput and web evidence

- Publication, control samples, source lookups and status use a separate query-only SQLite connection. Live and quality selections use the due and priority indexes. Readers see committed results only.
- Network work has 45 seconds. Completion has its own 75-second budget under the engine context. Claims are limited to 48 per batch with a four-minute lease. A lease is released early if insufficient time remains.
- Managed imports stage at most 384 rows per window and seed partial jobs from that window. Expiry examines 512 memberships per maintenance transaction. Neither limit caps Global.
- The governor reports db_worker_limit. A queued backlog of 24 writes or a four-second write reduces the ceiling by a quarter. Fast writes restore four slots per sample. Host safety limits take precedence.
- First acceptance requires two HTTPS targets including known page content. A separate connection must retrieve a known page again. When a share URI is available it is reimported for that repeat. If only the original works, YAML and Happ counts may differ. The live and quality views exclude expired and suspect rows.
- A separate bounded dispatcher schedules quality checks on fresh confirmed jobs. Content, stability and speed criteria remain distinct from Global. Stability and its control use the same pair of alternative HTTPS pages.

Local headless tests cover stalled targets, misleading HTTP responses, concurrent WAL reads, publication quarantine, expiry cursor progression and governor recovery. Throughput and the number of recoverable nodes require a new router sample.

## Egress country checks

Workers select pending checks from the stored observations of active nodes. Missing and expired countries take priority over routine refreshes. Failed checks become eligible again after 45 seconds. The scheduler uses one to four workers depending on router load and staggers parallel provider requests within a shared 12-second deadline. A worker takes the next available task as soon as its current lookup finishes. Each batch contains up to three tasks per worker. The panel separates transport failures, timeouts, HTTP errors and unusable responses.

## Speed and storage

Slow Cloudflare headers leave at least half the initial time budget for a CacheFly range request. The fallback validates the returned range and byte count. Larger transfers use chunks up to 10 MiB under the same deadline. A failed transfer does not remove a working node from Global.

The catalog reads canonical JSON directly and retains the legacy YAML decoder. Publication files with a .yaml extension now contain JSON compatible with YAML 1.2. The database governor responds immediately to a large backlog and requires two slow windows for moderate queues. Measure throughput, write delays and fallback counts on the router after deployment.

Confirmed results are due for refresh after five minutes and expire after twelve minutes. A connectivity check alone cannot extend that deadline. A changed exit IP invalidates the previous country. The dashboard shows pending and active checks, successful lookups and failure categories.

## Dispatch and measurement diagnostics

The dispatcher selects a read snapshot and releases it before decoding and ranking. One conditional write reserves the selected jobs. Only returned IDs may be dispatched. The writer rechecks job state, source activity and lease expiry. Single operations use transaction rollback directly. Multi-operation batches retain separate savepoints.

The panel reports mean queue wait per write request and mean processing time per batch, including WAL maintenance. Probe completion latency includes waiting and is not the SQLite execution time.

The speed test can reuse connections only within one candidate's primary measurements. The Cloudflare fallback timer now covers the first body byte. A partial response still fails the test. The negative control uses the same range service when the candidate used it. Size limits and pass thresholds are unchanged.

Global YAML includes working original configurations. The Happ text feed excludes failed share checks and nodes without an exportable URI. Compare both responses at the same time because individual entries expire.
