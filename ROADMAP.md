# Oretrace macOS roadmap

## Foreground SOCKS5 client

- [x] Import share links, Base64 subscriptions and standalone Xray outbounds.
- [x] Import a URL in the TUI with an optional Remnawave device ID.
- [x] Save subscription sources in a private store and refresh by collection ID.
- [x] Replace a collection atomically after a successful fetch and parse.
- [x] Filter by collection and profile details. Keep the active profile separate from the cursor and pending target.
- [x] Confirm that the local SOCKS5 listener answers before verifying remote traffic.
- [x] Check the proxy path periodically, recheck when macOS wakes, and bound core restarts.
- [x] Remember the last verified profile and expose a local `doctor` command.
- [x] Verify a replacement profile before switching the TUI's local SOCKS5 listener. Keep the active profile and its TCP connections on candidate failure.
- [ ] Run an isolated session with the supported Xray build. Verify normal startup, a port collision, mixed subscription entries and an offline probe endpoint.
- [ ] Check sleep and wake, Wi-Fi changes, cancellation during startup and profile switching on macOS with an isolated proxy port.

## Daily profile management

- [x] Reuse ETags on refresh and skip reparsing identical subscription payloads.
- [x] Refresh up to four subscriptions concurrently and retain unambiguous profile focus after an update.
- [ ] Display the last refresh outcome for each subscription and expose a retry from the same view.
- [ ] Let users rename or remove a collection with an explicit confirmation for deletion.
- [ ] Add favorites and recent profiles without automatically connecting on launch.
- [ ] Add an opt-in latency check with bounded concurrency. Label the measurement as proxy round-trip time or connection time according to what the probe measured.
- [ ] Move stored URL and HWID secrets to an optional macOS Keychain backend with an explicit migration path from private files.
- [ ] Bring the GROT dashboard and Servers layout into the working client using real session and collection events.

Happ’s release notes track separate fixes for refresh, selection persistence and recovery after sleep. V2RayN and V2Mac organize subscriptions, measurement and connection controls as separate actions. [Happ releases](https://github.com/Happ-proxy/happ-desktop/releases) · [V2RayN](https://github.com/2dust/v2rayN) · [V2Mac](https://github.com/v2macapp/v2mac)

## System networking on macOS

- [x] Recheck SOCKS and HTTP when the default network path changes while macOS is awake.
- [x] Implement opt-in system SOCKS5, per-service snapshots, conflict-aware rollback and explicit journal recovery.
- [x] Implement IPv4/IPv6 packet forwarding and tunnel DNS through a Network Extension with a pinned Xray peer.
- [x] Implement session-scoped route protection through `includeAllNetworks` and retain capture after a detectable local forwarding failure while the provider remains active.
- [x] Add source templates for Developer ID entitlements and explicit system extension activation.
- [ ] Build, sign and provision the host and provider. Verify install and removal on an isolated Mac.
- [ ] Verify proxy rollback after normal exit, a forced exit, a location change and a conflicting settings write.
- [ ] Measure IPv4, IPv6 and DNS routing during tunnel startup, shutdown, sleep, interface changes, and core and provider failure. Confirm platform exceptions and verify what happens with another VPN present.
- [ ] Evaluate persistent fail-closed and policies for specific apps or domains after the session-scoped mode is validated.

Apple provides wake notifications and network-path updates. The Xray TUN documentation calls out macOS system DNS as separate work. [Apple wake notification](https://developer.apple.com/documentation/AppKit/NSWorkspace/didWakeNotification) · [Apple network-path monitor](https://developer.apple.com/documentation/network/nwpathmonitor) · [Xray TUN](https://xtls.github.io/en/config/inbounds/tun.html)
