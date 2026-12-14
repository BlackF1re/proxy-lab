# Self-maintaining Proxy Lab — experimental branch

Base: b4433dd. This branch intentionally preserves the existing round engine
and its publication semantics. The first executable milestone is independent
subscription acquisition and a persistent catalog, not a replacement checker.

## Try the source catalog

Stop the existing service before using its data directory and make a private
SQLite backup (use SQLite's backup operation or stop all writers and copy the
database together with any WAL). Build normally, then run:

    proxy-lab -f /path/to/config.yaml -catalog-import

This performs one due-source pass and exits. It initializes the usual config
and DNS, but starts no HTTP server, checker workers or publisher. Repeating it
respects per-source refresh and failure retry intervals. Existing ForceFull
forces refresh and decoding. Explicit source lists and the existing remote list
discovery are supported; remote lists themselves are still fetched per pass.
The low-memory source worker limit and existing per-response byte limit still
apply. Do not remove them.

The private lab.sqlite gains additive catalog tables. Old nodes, memberships,
observations and reports remain unchanged. Catalog config identity uses exactly
the same SHA-256 JSON fields as ConfigID, stored as 32 bytes. Numeric IDs
connect configs and sources. Names are membership metadata. A source snapshot
is replaced in one transaction with disk-backed staging, keeping other sources'
memberships and retaining orphans for later GC. Failed downloads and known
malformed snapshots retain the last successful membership set. A matching body
hash skips decoding and preserves the snapshot; dual-variant Reality responses
deliberately do not use primary-body-only caching. This is not HTTP 304 support.

URLs and config payloads may contain credentials. Never expose the database
or WAL through reports or web endpoints. The existing service does not yet
consume this new catalog.

## Target invariants and remaining implementation

1. **Acquisition** — independent source schedules, bounded parsing, conditional
   HTTP requests (validators keyed by representation/UA and committed with
   snapshots), source inventory retirement and stale membership policy.
   Existing parser can silently discard malformed URI lines; do not consider
   arbitrary partially parsed responses authoritative until parser validation
   is strengthened. A single large source still materializes in memory.
2. **Probe scheduler** — separate config identity from state keyed by network
   and probe policy. Store indexed next-due times and durable task leases;
   reserve budget for known working, new, and retry queues. A cancellation or
   local network outage must not count as a remote node failure. On restart,
   reclaim expired leases, and fence completion by lease token. Select bounded
   batches, never load the full catalog.
3. **Quality and publication** — retain existing quality semantics and policy
   versioning; independent queue and bandwidth limit. Publish from fresh
   passing observations, not a single round. Build bounded complete generations,
   validate before swapping atomically, retain last-good generation on an
   infrastructure error, and prevent expired nodes from being silently advertised.
   Adapt the existing VPS publisher only after local generation is correct.
4. **Resource controller** — preserve static OpenWrt limits; measure cgroup
   memory, CPU, local connectivity, bandwidth, disk free space and WAL growth.
   Reduce concurrency with hysteresis, reserve resources for routing, enforce
   storage retention and incremental cleanup. No automatic VACUUM on a hot path.
5. **UI and rollout** — distinguish catalog size, queue age, throughput, working
   pool freshness, publication health and system errors. Keep the legacy engine
   until parity tests pass. Support crash recovery and migration rollback.

## Acceptance gates

* Repeat imports of the same data do not create duplicates or rewrite memberships.
* Empty valid snapshot removes only that source's memberships; transient
  failures and cancellation cannot erase committed snapshots.
* Network/policy changes do not reuse incompatible probe results.
* Kill/restart tests during acquisition, lease processing and publication.
* Synthetic 1M distinct configurations / 10M memberships: measure peak RSS,
  SQLite size/WAL and update latency; then verify on actual OpenWrt.
* Test sustained arrival rate above capacity, prolonged source outages,
  network loss, disk full, stale output and recovery. Never claim a working pool
  is healthy merely because the process is running.

Only the first acquisition milestone is implemented here. The remaining
invariants are requirements for subsequent changes, not guarantees of this
branch.
