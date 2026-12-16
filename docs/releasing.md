# Release procedure

The main branch CI publishes only the current verified commit after native Linux/Windows, cross-compilation, browser and OpenWrt installation checks. It creates an explicit immutable version tag, uploads to a draft, verifies all 20 asset SHA-256 digests (9 Linux/Windows ZIP archives, 5 OpenWrt APKs, 5 router payloads, and SHA256SUMS) and only then publishes. Stale runs do not publish. Failed draft uploads can be resumed; published assets and tags are never overwritten.

Normally the built-in job token with contents: write suffices. GitHub may reject creating a tag for an older commit with different workflow files; the workflow checks main before tagging. If repository policy still rejects the current commit, review repository tag rules and Actions permissions. Only if necessary, configure a fine-grained token restricted to this repository with Contents write (and Workflows write only if explicitly required by the policy) as the Actions secret PROXY_LAB_RELEASE_TOKEN. Never commit credentials. See the GitHub Actions log for the exact failed operation.

The separate OpenWrt feed polls published stable releases and verifies package digests, signature and installation before deployment.

The ARM64 package smoke test uses the digest-pinned OpenWrt 25.12.6 generic ARM64 rootfs, enables the compatible Cortex-A53 package architecture, and verifies a signed install, signed test-only upgrade, uninstall and reinstall. It verifies account IDs, package payload digest, disabled autostart and preserved configuration. The upgrade fixture and temporary key are removed before artifact upload. This tests APK lifecycle in an unbooted rootfs, not real router network/firewall or procd operation.
