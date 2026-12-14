import Darwin
import Foundation
import NetworkExtension

/// Adapts the public NetworkExtension packet API to a datagram descriptor with
/// the same four-byte address-family prefix that Xray expects on Darwin.
/// Every call and callback is serialized by the provider's queue.
final class PacketBridge {
    static let mtu = 1280

    private let queue: DispatchQueue
    private var packetFD: Int32
    private(set) var engineFD: Int32
    private var source: DispatchSourceRead?
    private var flow: NEPacketTunnelFlow?
    private var onFailure: (() -> Void)?
    private var onStop: (() -> Void)?

    init(queue: DispatchQueue) throws {
        self.queue = queue
        var descriptors: [Int32] = [-1, -1]
        guard socketpair(AF_UNIX, SOCK_DGRAM, 0, &descriptors) == 0 else {
            throw TunnelProviderError.packetSocket
        }
        packetFD = descriptors[0]
        engineFD = descriptors[1]
        guard Self.configure(packetFD), Self.configure(engineFD) else {
            close(packetFD)
            close(engineFD)
            packetFD = -1
            engineFD = -1
            throw TunnelProviderError.packetSocket
        }
    }

    private static func configure(_ fd: Int32) -> Bool {
        var enabled: Int32 = 1
        let flags = fcntl(fd, F_GETFL)
        return flags >= 0 && fcntl(fd, F_SETFL, flags | O_NONBLOCK) != -1 &&
            fcntl(fd, F_SETFD, FD_CLOEXEC) != -1 &&
            setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &enabled, socklen_t(MemoryLayout<Int32>.size)) == 0
    }

    /// Xray owns its own duplicated endpoint after a successful start.
    func releaseEngineFD() {
        if engineFD >= 0 {
            close(engineFD)
            engineFD = -1
        }
    }

    func start(flow: NEPacketTunnelFlow, onFailure: @escaping () -> Void) {
        self.flow = flow
        self.onFailure = onFailure
        let fd = packetFD
        let source = DispatchSource.makeReadSource(fileDescriptor: fd, queue: queue)
        source.setEventHandler { [weak self] in self?.drainCorePackets() }
        source.setCancelHandler { [weak self] in
            close(fd)
            let completion = self?.onStop
            self?.onStop = nil
            completion?()
        }
        self.source = source
        source.resume()
        readFlow()
    }

    func stop(completion: @escaping () -> Void) {
        flow = nil
        onFailure = nil
        let fd = packetFD
        packetFD = -1
        releaseEngineFD()
        if let source {
            onStop = completion
            self.source = nil
            source.cancel()
        } else {
            if fd >= 0 { close(fd) }
            completion()
        }
    }

    private func readFlow() {
        flow?.readPackets { [weak self] packets, protocols in
            guard let self else { return }
            self.queue.async { [weak self] in
                self?.forwardToCore(packets, protocols)
            }
        }
    }

    private func forwardToCore(_ packets: [Data], _ protocols: [NSNumber]) {
        guard packetFD >= 0, flow != nil else { return }
        guard packets.count == protocols.count else {
            onFailure?()
            return
        }
        for (packet, proto) in zip(packets, protocols) {
            guard let family = Self.family(packet), proto.int32Value == family, packet.count <= Self.mtu else { continue }
            var frame = Data([0, 0, 0, UInt8(family)])
            frame.append(packet)
            var sent: Int
            repeat {
                sent = frame.withUnsafeBytes { bytes in Darwin.send(packetFD, bytes.baseAddress, bytes.count, 0) }
            } while sent == -1 && errno == EINTR
            if sent == frame.count { continue }
            // Both sides use a bounded datagram buffer. Drop under pressure as
            // ordinary IP packet loss, rather than retaining unbounded memory.
            if sent == -1 && (errno == EAGAIN || errno == EWOULDBLOCK || errno == ENOBUFS) { continue }
            onFailure?()
            return
        }
        readFlow()
    }

    private func drainCorePackets() {
        guard packetFD >= 0, let flow else { return }
        // The extra byte lets us detect a datagram that was truncated on read.
        var frame = [UInt8](repeating: 0, count: Self.mtu + 5)
        var packets: [Data] = []
        var protocols: [NSNumber] = []
        var drained = false
        for _ in 0..<32 {
            var count: Int
            repeat {
                count = frame.withUnsafeMutableBytes { bytes in
                    Darwin.recv(packetFD, bytes.baseAddress, bytes.count, 0)
                }
            } while count == -1 && errno == EINTR
            if count == -1 && (errno == EAGAIN || errno == EWOULDBLOCK) {
                drained = true
                break
            }
            guard count > 0 else {
                onFailure?()
                return
            }
            guard count > 4, count <= Self.mtu + 4, frame[0] == 0, frame[1] == 0, frame[2] == 0 else { continue }
            let packet = Data(frame[4..<count])
            guard let family = Self.family(packet), frame[3] == UInt8(family) else { continue }
            packets.append(packet)
            protocols.append(NSNumber(value: family))
        }
        if !packets.isEmpty && !flow.writePackets(packets, withProtocols: protocols) {
            onFailure?()
            return
        }
        if !drained {
            queue.async { [weak self] in self?.drainCorePackets() }
        }
    }

    private static func family(_ packet: Data) -> Int32? {
        guard let first = packet.first else { return nil }
        switch first >> 4 {
        case 4 where packet.count >= 20: return AF_INET
        case 6 where packet.count >= 40: return AF_INET6
        default: return nil
        }
    }
}
