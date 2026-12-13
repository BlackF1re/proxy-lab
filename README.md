# BlackFire Proxy Lab

Multi-platform proxy subscription checker with a local web console. [Русский](README.ru.md)

## Install and use

1. Download the archive for your OS and architecture from [Releases](https://github.com/BlackF1re/proxy-lab/releases).
2. Extract it into a private writable directory and run `proxy-lab -f config.yaml` (Windows: `proxy-lab.exe -f config.yaml`).
3. Open `http://127.0.0.1:18299/admin`. The generated API key is in `config.yaml`. Select EN or RU.
4. Import HTTPS sources from one or more files, optionally add the bundled [public candidate catalog](docs/public-sources.md), choose checking rules and start a run. Enable continuous mode only after validating the settings.

For an OpenWrt device, use the [BlackF1re APK feed](https://github.com/BlackF1re/openwrt-repo) when a signed package for its architecture is available. The router package is opt-in and requires persistent storage; see [OpenWrt setup](docs/openwrt.md).

## Features

- Exact configuration deduplication, bounded fetches, concurrent availability/content/speed checks.
- Persistent SQLite observations, failure backoff, priorities, source attribution and per-node history.
- Configurable quality targets, naming templates, country/protocol filters and subscription profiles.
- For VLESS TCP with REALITY, the checker can recover missing encryption settings from a share-link variant when the same subscription identifies the node unambiguously.
- English/Russian console with selectable report charts, throughput percentiles, searchable sources and node diagnostics.
- Local exports and explicit compatible Global/Preferred publication to a remote publisher.

New quality settings require two of the three default content targets to pass. Set the minimum to `0` to require every configured target. The standard HTTPS 204 availability probe has a fallback endpoint.

Quality checks download a fixed-size payload through each proxy from the Cloudflare Speed Test endpoint by default. The Mbps threshold uses the time spent receiving the complete response bodies. When confirmation is enabled and the initial download takes under two seconds, the larger measurement determines the primary rate. Cloudflare measurements above 10 MiB use multiple requests within the same timeout. The report distinguishes an unavailable node, a failed download and a measured rate below the threshold.

## Build

Go 1.27.5: `CGO_ENABLED=0 go build -tags=headless -trimpath -o proxy-lab .`. See CI for supported targets and native SQLite builds. No old source checkout is needed after the one-time migration.

Keep configurations and the SQLite database private. Run untrusted configurations in a network-isolated environment. The console binds to loopback by default; use SSH forwarding for remote management. A passing build does not establish performance on every router.

## License

GPL-3.0; includes adapted [subs-check](https://github.com/beck-8/subs-check) code and the Mihomo engine. See LICENSE and [attribution](NOTICE.md).

Interactive terminal startup prints the full admin URL and API token. Noninteractive service or redirected output never prints the token; read it from the private configuration instead. A busy HTTP port fails startup immediately.
