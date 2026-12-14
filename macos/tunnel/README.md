# macOS packet tunnel provider

`PacketTunnelProvider` receives IPv4 and IPv6 packets through Apple's `NEPacketTunnelFlow`. `PacketBridge` carries them over a private Unix datagram socket pair with the four-byte address-family prefix the pinned Xray core expects on Darwin. The embedded core handles application traffic using one standalone Xray outbound. The bridge has bounded socket buffers and drops packets under pressure.

The host sets `NETunnelProviderProtocol.serverAddress` to the selected numeric peer and passes the outbound as launch-time `NSData`. Oretrace supplies IPv4 and IPv6 default routes and directs DNS through the tunnel. In ordinary mode the peer address has a specific route exclusion. In strict mode macOS applies `includeAllNetworks` and its own VPN-server exception. The bridge pins the connection to the same IP while preserving the original TLS name and applicable HTTP authority. A profile that requires a second endpoint, a dynamic ECH resolver, or custom socket routing fails before Oretrace installs network settings.

The provider reports readiness after Xray starts and NetworkExtension installs the settings. This verifies the local startup sequence. Remote reachability and traffic forwarding require a live check with the signed extension. A detectable runtime packet bridge or core failure in strict mode stops forwarding and keeps the installed capture while the provider remains active. An explicit stop releases it. macOS retains mandatory traffic exceptions. Protection after an extension crash or OS teardown remains unverified.

## Packaged target

- The macOS Network Extension system target includes `main.swift`, `PacketTunnelProvider.swift`, and `PacketBridge.swift`. Its `NetworkExtension` → `NEProviderClasses` mapping associates `com.apple.networkextension.packet-tunnel` with `$(PRODUCT_MODULE_NAME).PacketTunnelProvider`.
- Compile the Go bridge for each target architecture from the Oretrace root with `CGO_ENABLED=1 go build -buildmode=c-archive -o <build-directory>/libOretraceTunnelBridge.a ./macos/tunnel/corebridge`. Configure Swift to import the Clang module from `macos/tunnel/corebridge`, and link the archive into the same system extension. An extension built without the bridge reports an explicit startup error before changing routes.
- Host and extension bundle identities, entitlements, signing and activation belong to the distribution package. The provider implementation and the pinned dependencies were reviewed as source. Building, signing, activation, packet forwarding and route protection have not been verified on macOS.
