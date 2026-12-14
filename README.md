# BlackFire Proxy Lab

Multi-platform proxy subscription checker with a local web console. [Русский](README.ru.md)

## Start

1. Download the archive for your architecture from [Releases](https://github.com/BlackF1re/proxy-lab/releases).
2. Extract to a private writable directory and run `proxy-lab -f config.yaml` (Windows: `proxy-lab.exe -f config.yaml`).
3. Open http://127.0.0.1:18299/admin. The API key is printed on interactive startup or stored in `config.yaml`.
4. Import HTTPS sources, choose quality rules and start checking.

Enable the new continuous engine with `PROXY_LAB_ENGINE=catalog`. See [catalog setup](docs/continuous-catalog.md) and [OpenWrt setup](docs/openwrt.md).

## Features

- Persistent SQLite catalog, exact deduplication and independent source updates.
- Availability, content, stability, latency and throughput checks; failure confirmation and adaptive retries in catalog mode.
- Automatic Linux resource sizing, adaptive CPU/RAM budgets and concurrency, low-memory disk spooling in catalog mode.
- Country/protocol filters, naming templates, subscription profiles, local and managed VPS publication.
- English/Russian panel, reports and diagnostics.

Quality defaults to two of three content targets (`0` requires all). Throughput uses full response bodies; confirmation downloads improve short measurements.

## Build

Go 1.27.5: `CGO_ENABLED=0 go build -tags=headless -trimpath -o proxy-lab .`. See CI for architectures and native SQLite builds.

> [!IMPORTANT]
> Keep the SQLite database and configuration private. Run untrusted configurations in an isolated network and access the panel through SSH forwarding.

[Public candidate sources](docs/public-sources.md) · [Attribution](NOTICE.md). GPL-3.0; includes adapted [subs-check](https://github.com/beck-8/subs-check) code and Mihomo.
