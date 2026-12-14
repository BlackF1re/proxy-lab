# Continuous catalog engine (experimental)

The catalog engine is an opt-in alternative to the existing full-round checker.
It does not replace the default or remove legacy observations. Keep a private
SQLite backup and stop the old service before switching engines. Use one
writer service per directory, including legacy mode.

## Activation

Upgrade the managed VPS publisher first; it must advertise catalog_expiry.
On OpenWrt enable the catalog engine in the service settings (engine=catalog).
For a desktop run use PROXY_LAB_ENGINE=catalog with the normal launch command.
Configure subscription input, local saving, quality policy and continuous mode.
Disable force_full and skipped probes. The existing start/pause controls apply.
For a one-time source-only import use proxy-lab -f /path/to/config.yaml -catalog-import.
The legacy engine remains selectable; rollback is not a database downgrade.

## How it works

* Source discovery and independent due-source batches persist normalized
  configurations, memberships, HTTP validators and refresh/backoff state.
  Failed fetches preserve the previous snapshot. 304 and matching body hashes
  skip parsing; random UA and dual-variant representations disable unsafe reuse.
  Unchanged snapshots progressively slow refresh (up to 8x base, capped at
  24h unless the configured base is longer). A change restores the base cadence.
* Availability and quality workers claim indexed SQLite jobs with fenced leases.
  The engine owns a renewable directory lease; a new owner recovers unfinished
  jobs. Network and policy identity fence observations. Primary scheduling
  reserves 30% working, 60% discovery, 10% retries, borrowing unused shares.
  Quality alternates between eligible working nodes and other candidates.
* A direct connectivity check guards negative results; it is a heuristic,
  not a proof of connectivity to all test endpoints. Cancellation releases jobs.
  Rolling quality samples and timestamps determine eligibility. Legacy known
  working nodes receive priority on acquisition but must pass new observations.
  The node/history API reads catalog observations in catalog mode; detailed
  observations are retained for 30 days and never include connection credentials.
* Every minute the engine can publish a bounded generation (512 nodes on
  low-memory, otherwise 4096; additional serialized size limit). Freshness
  expires independently for sources, availability and quality. After the
  first catalog publication, a confirmed empty pool is authoritative.
  Managed VPS and local catalog HTTP endpoints enforce per-node expiry even
  without another generation. Existing tokens and revision checks are retained.
  Legacy static exports and file copies do not enforce individual expiry.
* Cleanup is incremental: orphan quarantine 7 days, failed tombstones 30 days,
  old policy state 30 days, stale source snapshots 30 days, three generations.
  SQLite reuses freed pages; it does not run automatic VACUUM. Legacy tables
  are untouched. An oversized active catalog pauses ingestion rather than
  destroying active data.
* The bilingual dashboard exposes catalog state and resource pressure.
  Settings are reloaded by restarting subsystems when a valid new control
  policy is detected. Old round reports remain separate from catalog metrics.

## Resource controls

OpenWrt settings and equivalent environment variables:

| Setting | Environment | Default |
| --- | --- | --- |
| engine | PROXY_LAB_ENGINE | legacy |
| catalog_max_mib | PROXY_LAB_CATALOG_MAX_MIB | 8192 |
| quality_refresh_minutes | PROXY_LAB_QUALITY_REFRESH_MINUTES | 360 |
| quality_mib_per_hour | PROXY_LAB_QUALITY_MIB_PER_HOUR | 2048 in low-memory mode |
| health_url | PROXY_LAB_HEALTH_URL | https://example.com/ |

Existing worker ceilings and Go memory settings are honored. CPU/cgroup/Go
memory pressure reduces admissions; disk pressure pauses new ingestion at
90% of the logical budget or below 128 MiB free on Linux. Quality traffic
admission uses estimated test bytes, not a strict total WAN-byte cap.
Chronic failures retry on a 7–180 day adaptive horizon; configured shorter
backoff applies before three failures. Finite capacity does not guarantee
that every incoming configuration will be tested.

## Verification and rollout gates

Normal CI exercises catalog snapshots, conditional fetches, leases, policy
changes, rolling quality, retention, lock ownership and publisher expiry.
The synthetic scale job builds one million configuration rows and ten million
memberships and exercises scheduler transactions. It reports database/WAL
size and Go memory snapshots, not actual router peak RSS or real WAN load.
Run it locally with PROXY_LAB_CATALOG_SCALE=1 go test -tags=headless ./check
-run '^TestCatalogScale$' -v -timeout=25m.

Before making this the default, verify sustained operation on actual OpenWrt
with real subscriptions, repeated abrupt power loss, WAN outages, high arrival
rates, disk exhaustion and resource contention. The parser still materializes
one source response at a time; malformed URI lists may be partially parsed.
The catalog node/history API does not combine previous round reports with
current observations; full cross-engine historical-report parity remains open. Do not
treat successful cross-builds or synthetic storage tests as hardware approval.
