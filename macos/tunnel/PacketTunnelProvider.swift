import Darwin
import Foundation
import NetworkExtension

#if canImport(OretraceTunnelBridge)
import OretraceTunnelBridge
#endif

enum TunnelProviderError: Int, LocalizedError, CustomNSError {
    case invalidOptions = 1, missingEngine, unsupportedOutbound, engineStartup
    case packetSocket, networkSettings, stoppedDuringStartup, busy, packetIO, engineStopped

    static var errorDomain: String { "oretrace.native-tunnel" }
    var errorCode: Int { rawValue }
    var errorUserInfo: [String: Any] {
        [NSLocalizedDescriptionKey: errorDescription ?? "The Oretrace tunnel provider failed."]
    }
    var errorDescription: String? {
        switch self {
        case .invalidOptions: return "Invalid Oretrace tunnel settings. Start the session from Oretrace."
        case .missingEngine: return "The signed tunnel extension does not contain its Xray packet engine."
        case .unsupportedOutbound: return "This profile has no supported standalone Xray outbound for macOS TUN."
        case .engineStartup: return "Xray could not start the packet engine."
        case .packetSocket: return "Could not open the packet bridge."
        case .networkSettings: return "macOS did not install the tunnel network settings."
        case .stoppedDuringStartup: return "The tunnel was stopped while starting."
        case .busy: return "The Oretrace tunnel provider already has an active operation."
        case .packetIO: return "The packet bridge stopped forwarding traffic."
        case .engineStopped: return "The Xray packet engine stopped."
        }
    }
}

final class PacketTunnelProvider: NEPacketTunnelProvider {
    private enum Phase: Equatable { case idle, starting, running, blocked, stopping }

    private let queue = DispatchQueue(label: "oretrace.native-tunnel")
    private var phase = Phase.idle
    private var bridge: PacketBridge?
    private var strict = false
    private var engineRunning = false
    private var monitor: DispatchSourceTimer?
    private var installingSettings = false
    private var settingsMayExist = false
    private var clearingSettings = false
    private var stoppingEngine = false
    private var startCompletion: ((Error?) -> Void)?
    private var stopCompletions: [() -> Void] = []
    private var startError: TunnelProviderError?

    override func startTunnel(options: [String: NSObject]?, completionHandler: @escaping (Error?) -> Void) {
        queue.async {
            guard self.phase == .idle else {
                completionHandler(TunnelProviderError.busy)
                return
            }
            guard let launch = TunnelLaunch(options, protocolConfiguration: self.protocolConfiguration) else {
                completionHandler(TunnelProviderError.invalidOptions)
                return
            }
            self.phase = .starting
            self.strict = launch.strict
            self.startCompletion = completionHandler
            self.start(launch)
        }
    }

    override func stopTunnel(with reason: NEProviderStopReason, completionHandler: @escaping () -> Void) {
        queue.async {
            if self.phase == .idle {
                completionHandler()
                return
            }
            self.stopCompletions.append(completionHandler)
            self.beginStop(self.phase == .starting ? .stoppedDuringStartup : nil)
        }
    }

    private func start(_ launch: TunnelLaunch) {
        #if canImport(OretraceTunnelBridge)
        let bridge: PacketBridge
        do {
            bridge = try PacketBridge(queue: queue)
        } catch {
            beginStop(.packetSocket)
            return
        }
        self.bridge = bridge
        let status = launch.outbound.withUnsafeBytes { bytes in
            launch.endpoint.value.withCString { endpoint in
                OretraceCoreStart(
                    bridge.engineFD,
                    UnsafeMutablePointer(mutating: bytes.bindMemory(to: UInt8.self).baseAddress),
                    bytes.count,
                    UnsafeMutablePointer(mutating: endpoint)
                )
            }
        }
        bridge.releaseEngineFD()
        guard status == 0 else {
            beginStop(status == 1 ? .unsupportedOutbound : .engineStartup)
            return
        }
        engineRunning = true
        installingSettings = true
        settingsMayExist = true
        setTunnelNetworkSettings(launch.networkSettings()) { [weak self] error in
            guard let self else { return }
            self.queue.async { self.finishedInstalling(error == nil) }
        }
        #else
        beginStop(.missingEngine)
        #endif
    }

    private func finishedInstalling(_ installed: Bool) {
        installingSettings = false
        if phase == .stopping {
            clearSettings()
            return
        }
        guard installed, let bridge else {
            beginStop(.networkSettings)
            return
        }
        #if canImport(OretraceTunnelBridge)
        guard OretraceCoreRunning() != 0 else {
            beginStop(.engineStopped)
            return
        }
        #endif
        bridge.start(flow: packetFlow) { [weak self] in self?.runtimeFailure(.packetIO) }
        phase = .running
        watchEngine()
        let completion = startCompletion
        startCompletion = nil
        completion?(nil)
    }

    private func watchEngine() {
        #if canImport(OretraceTunnelBridge)
        let monitor = DispatchSource.makeTimerSource(queue: queue)
        monitor.schedule(deadline: .now() + .seconds(2), repeating: .seconds(2))
        monitor.setEventHandler { [weak self] in
            if OretraceCoreRunning() == 0 { self?.runtimeFailure(.engineStopped) }
        }
        self.monitor = monitor
        monitor.resume()
        #endif
    }

    private func runtimeFailure(_ error: TunnelProviderError) {
        guard phase == .running else { return }
        if strict {
            // Hold the installed capture while the extension still owns this
            // session. Stopping the provider here could restore direct routing.
            phase = .blocked
            reasserting = true
            stopDataPlane()
            return
        }
        beginStop(nil)
        cancelTunnelWithError(error)
    }

    private func beginStop(_ error: TunnelProviderError?) {
        if phase == .stopping {
            clearSettings()
            return
        }
        phase = .stopping
        startError = error
        stopDataPlane()
    }

    private func stopDataPlane() {
        guard !stoppingEngine else { return }
        monitor?.cancel()
        monitor = nil
        stoppingEngine = true
        if let bridge {
            // Close the packet socket peer first. Xray resets active flows on
            // close and must not wait on a full queue with no remaining reader.
            bridge.stop { [weak self] in self?.finishEngineStop() }
        } else {
            finishEngineStop()
        }
    }

    private func finishEngineStop() {
        bridge = nil
        #if canImport(OretraceTunnelBridge)
        if engineRunning { OretraceCoreStop() }
        #endif
        engineRunning = false
        stoppingEngine = false
        if phase == .stopping { clearSettings() }
    }

    private func clearSettings() {
        guard !installingSettings, !clearingSettings, !stoppingEngine else { return }
        guard settingsMayExist else {
            finishStop()
            return
        }
        clearingSettings = true
        setTunnelNetworkSettings(nil) { [weak self] _ in
            guard let self else { return }
            self.queue.async {
                self.clearingSettings = false
                self.settingsMayExist = false
                self.finishStop()
            }
        }
    }

    private func finishStop() {
        phase = .idle
        strict = false
        reasserting = false
        let start = startCompletion
        let stops = stopCompletions
        let error = startError ?? .stoppedDuringStartup
        startCompletion = nil
        stopCompletions = []
        startError = nil
        start?(error)
        for completion in stops { completion() }
    }
}

private struct TunnelLaunch {
    let outbound: Data
    let endpoint: TunnelAddress
    let dnsServers: [String]
    let strict: Bool

    init?(_ options: [String: NSObject]?, protocolConfiguration: NEVPNProtocol) {
        guard let config = protocolConfiguration as? NETunnelProviderProtocol,
              config.providerConfiguration?["oretraceOwner"] as? String == "oretrace-v1",
              let outbound = options?["oretraceOutbound"] as? Data,
              !outbound.isEmpty, outbound.count <= (2 << 20),
              let value = options?["oretraceEndpoint"] as? String,
              let endpoint = TunnelAddress(value), config.serverAddress == value else { return nil }
        let strict = (options?["oretraceStrict"] as? NSNumber)?.boolValue ?? false
        if #available(macOS 11.0, *) {
            guard config.includeAllNetworks == strict, strict || config.enforceRoutes else { return nil }
        } else {
            return nil
        }
        let dnsServers = options?["oretraceDNSServers"] as? [String] ?? ["1.1.1.1", "1.0.0.1"]
        guard !dnsServers.isEmpty, dnsServers.count <= 4 else { return nil }
        let validated = dnsServers.compactMap(TunnelAddress.init)
        guard validated.count == dnsServers.count,
              validated.allSatisfy({ !$0.isLoopback && $0.canonical != endpoint.canonical }) else { return nil }
        self.outbound = outbound
        self.endpoint = endpoint
        self.dnsServers = validated.map(\.canonical)
        self.strict = strict
    }

    func networkSettings() -> NEPacketTunnelNetworkSettings {
        let settings = NEPacketTunnelNetworkSettings(tunnelRemoteAddress: endpoint.value)
        let ipv4 = NEIPv4Settings(addresses: ["198.18.0.1"], subnetMasks: ["255.255.255.252"])
        ipv4.includedRoutes = [NEIPv4Route.default()]
        let ipv6 = NEIPv6Settings(addresses: ["fd00:6f72:6574::1"], networkPrefixLengths: [64])
        ipv6.includedRoutes = [NEIPv6Route.default()]
        // In strict mode NetworkExtension owns the VPN-server exclusion. Explicit
        // routes handle the equivalent endpoint exclusion in ordinary mode.
        if !strict {
            if endpoint.family == AF_INET {
                ipv4.excludedRoutes = [NEIPv4Route(destinationAddress: endpoint.value, subnetMask: "255.255.255.255")]
            } else {
                ipv6.excludedRoutes = [NEIPv6Route(destinationAddress: endpoint.value, networkPrefixLength: 128)]
            }
        }
        settings.ipv4Settings = ipv4
        settings.ipv6Settings = ipv6
        let dns = NEDNSSettings(servers: dnsServers)
        dns.matchDomains = [""]
        settings.dnsSettings = dns
        settings.mtu = NSNumber(value: PacketBridge.mtu)
        return settings
    }
}

private struct TunnelAddress {
    let value: String
    let canonical: String
    let family: Int32
    let isLoopback: Bool

    init?(_ value: String) {
        guard !value.utf8.contains(0), value.utf8.count < Int(INET6_ADDRSTRLEN) else { return nil }
        var ipv4 = in_addr()
        var ipv6 = in6_addr()
        var normalized = [CChar](repeating: 0, count: Int(INET6_ADDRSTRLEN))
        if inet_pton(AF_INET, value, &ipv4) == 1 {
            let address = UInt32(bigEndian: ipv4.s_addr)
            guard address != 0, address >> 24 < 224 else { return nil }
            guard inet_ntop(AF_INET, &ipv4, &normalized, socklen_t(INET6_ADDRSTRLEN)) != nil else { return nil }
            family = AF_INET
            isLoopback = address >> 24 == 127
        } else if inet_pton(AF_INET6, value, &ipv6) == 1 {
            let bytes = withUnsafeBytes(of: ipv6) { Array($0) }
            let firstTenZero = bytes.prefix(10).allSatisfy { $0 == 0 }
            guard !bytes.allSatisfy({ $0 == 0 }), bytes[0] != 0xff,
                  !(firstTenZero && bytes[10] == 0xff && bytes[11] == 0xff) else { return nil }
            guard inet_ntop(AF_INET6, &ipv6, &normalized, socklen_t(INET6_ADDRSTRLEN)) != nil else { return nil }
            family = AF_INET6
            isLoopback = bytes.prefix(15).allSatisfy { $0 == 0 } && bytes[15] == 1
        } else {
            return nil
        }
        self.value = value
        canonical = String(cString: normalized)
    }
}
