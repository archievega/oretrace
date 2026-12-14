import Darwin
import Dispatch
import Foundation
import NetworkExtension

private let ownerKey = "oretraceOwner"
private let ownerValue = "oretrace-v1"
private let sessionKey = "oretraceSession"
private let maxLaunchBytes = 2 << 20

private struct LaunchRequest: Decodable {
    let outbound: Data
    let endpoint: String
    let dnsServers: [String]?
    let strict: Bool
    let lease: String
}

private enum HostError: Error, CustomStringConvertible {
    case message(String)
    case cleanFailure(String)
    case noOwnedTunnel
    var description: String {
        switch self {
        case .message(let value), .cleanFailure(let value): value
        case .noOwnedTunnel: "No Oretrace packet tunnel session to stop"
        }
    }

    var status: Int32 {
        switch self {
        case .message: 1
        case .cleanFailure: 2
        case .noOwnedTunnel: 3
        }
    }
}

private final class StopSignal: @unchecked Sendable {
    private let lock = NSLock()
    private var stopped = false
    private var sources: [DispatchSourceSignal] = []

    init() {
        for value in [SIGINT, SIGTERM, SIGHUP] {
            signal(value, SIG_IGN)
            let source = DispatchSource.makeSignalSource(signal: value, queue: .global())
            source.setEventHandler { [weak self] in self?.set() }
            source.resume()
            sources.append(source)
        }
    }

    private func set() {
        lock.lock()
        stopped = true
        lock.unlock()
    }

    var requested: Bool {
        lock.lock()
        defer { lock.unlock() }
        return stopped
    }
}

@available(macOS 14.0, *)
@main
struct TunnelHost {
    static func main() async {
        do {
            guard CommandLine.arguments.count == 2,
                  let providerID = Bundle.main.object(forInfoDictionaryKey: "OretraceProviderBundleIdentifier") as? String,
                  !providerID.isEmpty else {
                throw HostError.message("Use the signed Oretrace app bundle with its configured packet tunnel provider")
            }
            switch CommandLine.arguments[1] {
            case "install":
                let activation = TunnelActivation()
                try await activation.activate(providerID: providerID)
                print("Oretrace system extension activated")
            case "status":
                let manager = try await findOwned(providerID)
                print(manager.map { "Oretrace packet tunnel: \(describe($0.connection.status))" }
                    ?? "Oretrace packet tunnel: no saved session")
            case "stop":
                let stopped = try await withPreferenceLock {
                    if let manager = try await findOwned(providerID) {
                        try await stopAndRemove(manager, providerID)
                        return true
                    }
                    return false
                }
                if stopped {
                    print("Oretrace packet tunnel stopped")
                } else {
                    throw HostError.noOwnedTunnel
                }
            case "connect":
                try await connect(readRequest(), providerID: providerID, stop: StopSignal())
            default:
                throw HostError.message("Expected install, connect, status or stop")
            }
        } catch {
            let message = (error as? HostError)?.description
                ?? (error as? TunnelActivationError)?.errorDescription
                ?? "Network Extension operation failed"
            FileHandle.standardError.write(Data((message + "\n").utf8))
            exit((error as? HostError)?.status ?? 1)
        }
    }

    private static func readRequest() throws -> LaunchRequest {
        let input = FileHandle.standardInput
        var data = Data()
        while let chunk = try input.read(upToCount: 65536), !chunk.isEmpty {
            guard data.count <= maxLaunchBytes - chunk.count else {
                throw HostError.message("Tunnel launch request exceeds the supported size")
            }
            data.append(chunk)
        }
        let request = try JSONDecoder().decode(LaunchRequest.self, from: data)
        guard !request.outbound.isEmpty, isIP(request.endpoint),
              request.lease.utf8.count >= 24, request.lease.utf8.count <= 64,
              request.lease.utf8.allSatisfy({ (65...90).contains($0) || (50...55).contains($0) }),
              (request.dnsServers?.allSatisfy { isIP($0) && $0 != request.endpoint } ?? true) else {
            throw HostError.message("An IP endpoint and distinct numeric DNS addresses are required")
        }
        return request
    }

    private static func isIP(_ value: String) -> Bool {
        var v4 = in_addr(), v6 = in6_addr()
        return inet_pton(AF_INET, value, &v4) == 1 || inet_pton(AF_INET6, value, &v6) == 1
    }

    private static func connect(_ request: LaunchRequest, providerID: String, stop: StopSignal) async throws {
        if stop.requested { return }

        let manager = NETunnelProviderManager()
        let identity = UUID().uuidString
        let configuration = NETunnelProviderProtocol()
        configuration.providerBundleIdentifier = providerID
        configuration.providerConfiguration = [ownerKey: ownerValue, sessionKey: identity]
        configuration.serverAddress = request.endpoint
        configuration.includeAllNetworks = request.strict
        configuration.enforceRoutes = !request.strict
        configuration.excludeLocalNetworks = false
        configuration.excludeAPNs = false
        configuration.excludeCellularServices = false
        if #available(macOS 14.4, *) {
            configuration.excludeDeviceCommunication = false
        }
        manager.protocolConfiguration = configuration
        manager.localizedDescription = "Oretrace Packet Tunnel"
        manager.isOnDemandEnabled = false
        manager.isEnabled = true

        var failure: Error?
        do {
            let connection: NETunnelProviderSession? = try await withPreferenceLock {
                try verifyLaunchLease(request.lease)
                guard try await findOwned(providerID) == nil else {
                    throw HostError.message("An Oretrace VPN configuration already exists. Use oretrace tunnel stop to remove it")
                }
                if stop.requested { return nil }
                try await save(manager)
                try await reload(manager)
                guard ownIdentity(manager, providerID) == identity,
                      let connection = manager.connection as? NETunnelProviderSession else {
                    throw HostError.message("Saved Oretrace VPN configuration could not be verified")
                }
                if stop.requested { return nil }
                var options: [String: NSObject] = [
                    "oretraceOutbound": request.outbound as NSData,
                    "oretraceEndpoint": request.endpoint as NSString,
                    "oretraceStrict": NSNumber(value: request.strict),
                ]
                if let dns = request.dnsServers { options["oretraceDNSServers"] = dns as NSArray }
                try connection.startTunnel(options: options)
                return connection
            }
            if let connection {
                try await monitor(connection, strict: request.strict, stop: stop)
            }
        } catch {
            failure = error
        }

        // A failed save can still leave an owned configuration behind; find it
        // again by the exact identity allocated by this invocation.
        do {
            try await withPreferenceLock {
                if let owned = try await findOwned(providerID, identity: identity) {
                    try await stopAndRemove(owned, providerID)
                }
            }
        } catch {
            throw HostError.message("Oretrace tunnel cleanup needs attention · oretrace tunnel stop")
        }
        if let failure {
            throw HostError.cleanFailure((failure as? HostError)?.description ?? "Could not start Oretrace packet tunnel")
        }
        print("Oretrace packet tunnel stopped")
    }

    private static func accountStatePath() throws -> String {
        guard let account = getpwuid(geteuid()) else {
            throw HostError.message("Could not locate Oretrace account state")
        }
        return String(cString: account.pointee.pw_dir) + "/.oretrace-session-locks"
    }

    private static func verifyLaunchLease(_ token: String) throws {
        let path = try accountStatePath() + "/macos-tunnel-recovery"
        let fd = open(path, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK)
        guard fd >= 0 else { throw HostError.message("Start a tunnel through the Oretrace CLI") }
        defer { close(fd) }
        var metadata = stat()
        guard fstat(fd, &metadata) == 0, metadata.st_uid == geteuid(), metadata.st_nlink == 1,
              Int32(metadata.st_mode) & S_IFMT == S_IFREG, metadata.st_mode & 0o7777 == 0o600 else {
            throw HostError.message("Packet tunnel launch marker is invalid")
        }
        var bytes = [UInt8](repeating: 0, count: 65)
        let n = bytes.withUnsafeMutableBytes { read(fd, $0.baseAddress, $0.count) }
        guard n == token.utf8.count, Data(bytes.prefix(n)) == Data(token.utf8) else {
            throw HostError.message("Packet tunnel launch no longer owns its recovery marker")
        }
    }

    private static func withPreferenceLock<T>(_ work: () async throws -> T) async throws -> T {
        let uid = geteuid()
        let directory = try accountStatePath()
        if mkdir(directory, 0o700) != 0 && errno != EEXIST {
            throw HostError.message("Could not create Oretrace account state")
        }
        let root = open(directory, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard root >= 0 else { throw HostError.message("Could not open private Oretrace account state") }
        defer { close(root) }
        var metadata = stat()
        guard fstat(root, &metadata) == 0, metadata.st_uid == uid, metadata.st_mode & 0o7777 == 0o700 else {
            throw HostError.message("Oretrace account state must be private")
        }
        let fd = openat(root, "macos-tunnel-preferences.lock", O_RDWR | O_CREAT | O_NOFOLLOW | O_CLOEXEC, 0o600)
        guard fd >= 0 else { throw HostError.message("Could not open Oretrace VPN preferences lock") }
        defer { close(fd) }
        guard fstat(fd, &metadata) == 0, metadata.st_uid == uid, metadata.st_nlink == 1,
              Int32(metadata.st_mode) & S_IFMT == S_IFREG, metadata.st_mode & 0o7777 == 0o600 else {
            throw HostError.message("Oretrace VPN preferences lock is not a private regular file")
        }
        let clock = ContinuousClock()
        let deadline = clock.now + .seconds(15)
        while flock(fd, LOCK_EX | LOCK_NB) != 0 {
            guard [EINTR, EWOULDBLOCK].contains(errno), clock.now < deadline else {
                throw HostError.message("Oretrace VPN preferences are busy")
            }
            try await Task.sleep(nanoseconds: 50_000_000)
        }
        return try await work()
    }

    private static func monitor(_ connection: NETunnelProviderSession, strict: Bool, stop: StopSignal) async throws {
        let clock = ContinuousClock()
        let deadline = clock.now + .seconds(25)
        var previous = NEVPNStatus.invalid
        var started = false
        while !stop.requested {
            let state = connection.status
            if state == .connected || (strict && state == .reasserting) {
                started = true
            }
            if state != previous {
                previous = state
                if state == .connected {
                    print(strict ? "Local packet engine started · macOS full-route policy requested" : "Local packet engine started")
                } else if state == .reasserting {
                    print("Packet tunnel reasserting")
                }
            }
            if started && (state == .disconnected || state == .invalid) {
                throw HostError.message("Packet tunnel stopped unexpectedly")
            }
            if !started && clock.now >= deadline {
                throw HostError.message("Packet tunnel did not reach running state")
            }
            try await Task.sleep(nanoseconds: 250_000_000)
        }
    }

    private static func stopAndRemove(_ manager: NETunnelProviderManager, _ providerID: String) async throws {
        guard let id = ownIdentity(manager, providerID) else {
            throw HostError.message("VPN configuration is not owned by Oretrace")
        }
        let connection = manager.connection
        let clock = ContinuousClock()
        let deadline = clock.now + .seconds(12)
        connection.stopVPNTunnel()
        while connection.status != .disconnected && connection.status != .invalid {
            if clock.now >= deadline { throw HostError.message("Oretrace tunnel did not stop in time") }
            try await Task.sleep(nanoseconds: 250_000_000)
        }
        try await reload(manager)
        guard ownIdentity(manager, providerID) == id,
              manager.connection.status == .disconnected || manager.connection.status == .invalid else {
            throw HostError.message("Oretrace VPN configuration changed during cleanup")
        }
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            manager.removeFromPreferences { error in
                if let error { continuation.resume(throwing: error) }
                else { continuation.resume() }
            }
        }
    }

    private static func ownIdentity(_ manager: NETunnelProviderManager, _ providerID: String) -> String? {
        guard let configuration = manager.protocolConfiguration as? NETunnelProviderProtocol,
              configuration.providerBundleIdentifier == providerID,
              configuration.providerConfiguration?[ownerKey] as? String == ownerValue,
              let id = configuration.providerConfiguration?[sessionKey] as? String,
              UUID(uuidString: id) != nil else { return nil }
        return id
    }

    private static func findOwned(_ providerID: String, identity: String? = nil) async throws -> NETunnelProviderManager? {
        let managers: [NETunnelProviderManager] = try await withCheckedThrowingContinuation { continuation in
            NETunnelProviderManager.loadAllFromPreferences { managers, error in
                if let error { continuation.resume(throwing: error) }
                else { continuation.resume(returning: managers ?? []) }
            }
        }
        let owned = managers.filter { manager in
            guard let found = ownIdentity(manager, providerID) else { return false }
            return identity == nil || found == identity
        }
        guard owned.count <= 1 else {
            throw HostError.message("Multiple Oretrace VPN configurations need manual review")
        }
        return owned.first
    }

    private static func save(_ manager: NETunnelProviderManager) async throws {
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            manager.saveToPreferences { error in
                if let error { continuation.resume(throwing: error) }
                else { continuation.resume() }
            }
        }
    }

    private static func reload(_ manager: NETunnelProviderManager) async throws {
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            manager.loadFromPreferences { error in
                if let error { continuation.resume(throwing: error) }
                else { continuation.resume() }
            }
        }
    }

    private static func describe(_ state: NEVPNStatus) -> String {
        switch state {
        case .invalid: "invalid"
        case .disconnected: "disconnected"
        case .connecting: "connecting"
        case .connected: "connected"
        case .reasserting: "reasserting"
        case .disconnecting: "disconnecting"
        @unknown default: "unknown"
        }
    }
}
