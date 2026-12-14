import Foundation
import NetworkExtension
import Network
import Darwin
import Security

private func identity(_ token: Data?) -> GuardPolicy.Identity? {
    guard let token, token.count == MemoryLayout<audit_token_t>.size else { return nil }
    var path = [CChar](repeating: 0, count: 4096)
    var uid: UInt32 = 0
    let n = token.withUnsafeBytes { bytes in
        oretrace_identity(bytes.baseAddress, bytes.count, &uid, &path, 4096)
    }
    if n > 0 { return .init(uid:uid,path:String(cString:path)) }
    var code: SecCode?
    var file: SecStaticCode?
    var location: CFURL?
    if SecCodeCopyGuestWithAttributes(nil, [kSecGuestAttributeAudit:token] as CFDictionary, [], &code) == errSecSuccess,
       let code, SecCodeCopyStaticCode(code,[],&file) == errSecSuccess,
       let file, SecCodeCopyPath(file,[],&location) == errSecSuccess, let location {
        return .init(uid:uid,path:(location as URL).path)
    }
    return .init(uid:uid,path:nil)
}

private func liveLinks() -> [GuardLink] {
    var head: UnsafeMutablePointer<ifaddrs>?
    guard getifaddrs(&head) == 0, let head else { return [] }
    defer { freeifaddrs(head) }
    var groups: [String:Set<Data>] = [:]
    var cursor: UnsafeMutablePointer<ifaddrs>? = head
    while let pointer = cursor {
        let row = pointer.pointee
        cursor = row.ifa_next
        guard row.ifa_flags & UInt32(IFF_UP) != 0, let addr = row.ifa_addr else { continue }
        let name = String(cString: row.ifa_name)
        guard name.hasPrefix("utun") else { continue }
        switch Int32(addr.pointee.sa_family) {
        case AF_INET:
            var a = UnsafeRawPointer(addr).load(as: sockaddr_in.self).sin_addr
            groups[name,default: []].insert(Data(bytes:&a,count:4))
        case AF_INET6:
            var a = UnsafeRawPointer(addr).load(as: sockaddr_in6.self).sin6_addr
            groups[name,default: []].insert(Data(bytes:&a,count:16))
        default: break
        }
    }
    return groups.map { GuardLink(name:$0.key,addresses:$0.value) }
}

private func localAddress(_ socket: NEFilterSocketFlow) -> Data? {
    if #available(macOS 15, *) {
        guard case let .hostPort(host, _) = socket.localFlowEndpoint else { return nil }
        switch host {
        case .ipv4(let a): return a.rawValue
        case .ipv6(let a): return a.rawValue
        default: return nil
        }
    } else {
        guard let h = (socket.localEndpoint as? NWHostEndpoint)?.hostname else { return nil }
        return IPv4Address(h)?.rawValue ?? IPv6Address(h)?.rawValue
    }
}

final class GuardFilter: NEFilterDataProvider {
    private let lock = NSLock()
    private var last: (Data,GuardPolicy,Data)?
    private func snapshot() -> (policy:GuardPolicy, marker:Data?)? {
        lock.lock()
        defer { lock.unlock() }
        // A corrupt refresh must not cause a system-wide outage, or
        // authorize protected traffic using the previous policy marker.
        guard let bytes = filterConfiguration.vendorConfiguration?["policy"] as? Data else {
            return last.map { ($0.1,nil) }
        }
        if let (prior,policy,marker) = last, prior == bytes { return (policy,marker) }
        guard let policy = GuardPolicy.decode(bytes) else { return last.map { ($0.1,nil) } }
        let marker = GuardPolicy.marker(bytes)
        last = (bytes,policy,marker)
        return (policy,marker)
    }

    override func startFilter(completionHandler: @escaping (Error?) -> Void) {
        guard snapshot()?.marker != nil else {
            completionHandler(NSError(domain:"OretraceGuard",code:1))
            return
        }
        apply(NEFilterSettings(rules:[], defaultAction:.filterData), completionHandler:completionHandler)
    }

    override func handleNewFlow(_ flow: NEFilterFlow) -> NEFilterNewFlowVerdict {
        guard let socket = flow as? NEFilterSocketFlow,
              socket.socketFamily == AF_INET || socket.socketFamily == AF_INET6 else { return .allow() }
        guard let state = snapshot() else { return .drop() }
        let source = identity(flow.sourceAppAuditToken)
        let actual = flow.sourceProcessAuditToken == nil || flow.sourceProcessAuditToken == flow.sourceAppAuditToken
            ? source : identity(flow.sourceProcessAuditToken)
        switch state.policy.classify(source:source,process:actual) {
        case .allow: return .allow()
        case .deny: return .drop()
        case .inspect: break
        }
        guard flow.direction == .outbound, let marker = state.marker,
              GuardLink.canInspect(liveLinks(),marker:marker,local:localAddress(socket))
        else { return .drop() }
        return .filterDataVerdict(withFilterInbound:false, peekInboundBytes:0, filterOutbound:true, peekOutboundBytes:1)
    }

    override func handleOutboundData(from flow: NEFilterFlow, readBytesStartOffset offset: Int,
                                     readBytes: Data) -> NEFilterDataVerdict {
        // Never return .allow() here. UDP sockets in particular may outlive
        // a VPN session. Re-evaluate the interface before every data verdict.
        guard let socket = flow as? NEFilterSocketFlow,
              let marker = snapshot()?.marker,
              GuardLink.canSend(liveLinks(),marker:marker,local:localAddress(socket)) else { return .drop() }
        return NEFilterDataVerdict(passBytes:readBytes.count,peekBytes:1)
    }
}
